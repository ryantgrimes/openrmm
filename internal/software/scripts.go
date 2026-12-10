// Package software keeps installed applications current and installs missing
// ones (docs/27-software-lifecycle.md). The software inventory says what is
// installed; this package asks each device's package managers how it is
// maintained, routes the updates they offer through patch approval, and builds
// the jobs that install an application where it is missing.
//
// Everything here runs on the existing script jobs, so no agent has to be
// updated for it: the server sends a fixed script, the device runs it as it
// runs any job, and the output is read back when the result arrives.
package software

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/p1ngu/rmm/internal/models"
)

// Package managers, as stored in device_packages.manager and software_packages.
const (
	ManagerWinget   = "winget"    // Windows Package Manager, winget source
	ManagerMSStore  = "msstore"   // Microsoft Store, through winget: updates itself
	ManagerBrewCask = "brew-cask" // Homebrew casks: macOS applications
	ManagerApt      = "apt"       // Debian/Ubuntu: updated through Patches
	ManagerDnf      = "dnf"       // Fedora/RHEL: updated through Patches
)

// Markers the scripts print so that their output can be read back.
const (
	sectionMarker = "##openrmm-section "
	resultMarker  = "##openrmm-result\t"
)

// AppPatchPrefix starts the patch identifier of an application update, as
// opposed to an operating-system patch the agent's own scanner reports. Those
// updates are applied by this package's jobs, never sent to the agent's patch
// installer, which would refuse them.
const AppPatchPrefix = "app:"

// AppPatchIdentifier is the patch identifier of an update to one package.
func AppPatchIdentifier(manager, packageID string) string {
	return AppPatchPrefix + manager + ":" + packageID
}

// ParseAppPatchIdentifier splits an application patch identifier.
func ParseAppPatchIdentifier(id string) (manager, packageID string, ok bool) {
	rest, found := strings.CutPrefix(id, AppPatchPrefix)
	if !found {
		return "", "", false
	}
	manager, packageID, ok = strings.Cut(rest, ":")
	return manager, packageID, ok && manager != "" && packageID != ""
}

// Package ids are pasted into scripts, so they are held to the characters each
// manager uses and nothing a shell would read: no quote, space or separator.
var validPackageID = map[string]*regexp.Regexp{
	ManagerWinget:   regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.+_-]{0,127}$`),
	ManagerBrewCask: regexp.MustCompile(`^[a-z0-9][a-z0-9@._+-]{0,127}$`),
	ManagerApt:      regexp.MustCompile(`^[a-z0-9][a-z0-9.+-]{0,127}$`),
	ManagerDnf:      regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]{0,127}$`),
}

// ValidPackageID reports whether id is a well-formed package id for manager.
// A manager this package cannot install with has no valid ids.
func ValidPackageID(manager, id string) bool {
	re := validPackageID[manager]
	return re != nil && re.MatchString(id)
}

// ManagerOS is the operating system a manager installs on.
func ManagerOS(manager string) string {
	switch manager {
	case ManagerWinget, ManagerMSStore:
		return "windows"
	case ManagerBrewCask:
		return "darwin"
	case ManagerApt, ManagerDnf:
		return "linux"
	}
	return ""
}

// Updatable reports whether updates offered by manager are applied by this
// package. apt and dnf updates are operating-system patches already, and the
// Microsoft Store updates its applications itself.
func Updatable(manager string) bool {
	return manager == ManagerWinget || manager == ManagerBrewCask
}

// wingetPS finds winget.exe. Jobs run as SYSTEM, whose PATH does not hold the
// per-user App Installer alias, so the executable is looked up where Windows
// keeps the newest installed App Installer package.
const wingetPS = `$ErrorActionPreference = 'Continue'
[Console]::OutputEncoding = [System.Text.Encoding]::UTF8
function Find-Winget {
  $c = Get-Command winget.exe -ErrorAction SilentlyContinue
  if ($c) { return $c.Source }
  $d = Get-ChildItem -Path "$env:ProgramFiles\WindowsApps" -Filter 'Microsoft.DesktopAppInstaller_*__8wekyb3d8bbwe' -Directory -ErrorAction SilentlyContinue |
    Sort-Object { try { [version](($_.Name -split '_')[1]) } catch { [version]'0.0' } } -Descending |
    Where-Object { Test-Path (Join-Path $_.FullName 'winget.exe') } | Select-Object -First 1
  if ($d) { return (Join-Path $d.FullName 'winget.exe') }
  return $null
}
$w = Find-Winget
`

// windowsResultPS is what every Windows software job that reports results
// starts with: winget found, Report writing one result line, and Reason, which
// gives why winget failed in its own words: the last line of its output that
// says something ("the install technology is different…"), so the failure
// explains itself on the device's Software tab.
func windowsResultPS() string {
	return wingetPS +
		`function Report($id, $ok, $detail) { "` + resultMarker + `$id` + "`t" + `$(if ($ok) { 'ok' } else { 'fail' })` + "`t" + `$detail" }
` +
		"function Reason($out, $code) { $l = @(($out -split \"[`r`n]+\") | ForEach-Object { $_.Trim() } | " +
		"Where-Object { $_ -match '[A-Za-z]{3}' -and $_ -notmatch '^##' }); $m = ''; " +
		"if ($l.Count) { $m = ($l[-1] -replace \"`t\", ' ') }; if ($m.Length -gt 300) { $m = $m.Substring(0, 300) }; " +
		"if ($m) { 'winget exit code ' + $code + ': ' + $m } else { 'winget exit code ' + $code } }\n"
}

// brewSH finds Homebrew and the account that owns it. Homebrew refuses to run
// as root, which is how jobs run on a Mac, so every brew command runs as the
// owner of the Homebrew installation.
const brewSH = `brew=""
for b in /opt/homebrew/bin/brew /usr/local/bin/brew; do
  if [ -x "$b" ]; then brew="$b"; break; fi
done
owner=""
if [ -n "$brew" ]; then owner=$(stat -f%Su "$brew" 2>/dev/null); fi
runbrew() {
  sudo -u "$owner" -H env HOMEBREW_NO_ANALYTICS=1 HOMEBREW_NO_ENV_HINTS=1 HOMEBREW_NO_AUTO_UPDATE=1 "$brew" "$@"
}
`

// ScanScript is the read-only script that reports a device's packages: which
// installed applications a package manager knows, and the newer versions it
// offers. It changes nothing on the device beyond the managers' own caches.
func ScanScript(goos string) (shell, script string, err error) {
	switch goos {
	case "windows":
		return models.ShellPowerShell, wingetPS + `if (-not $w) { '` + sectionMarker + `unavailable'; 'winget is not installed'; exit 0 }
$tmp = Join-Path $env:TEMP ('openrmm-winget-' + [guid]::NewGuid().ToString() + '.json')
& $w export -o $tmp --include-versions --accept-source-agreements --disable-interactivity *> $null
'` + sectionMarker + `winget-export'
if (Test-Path $tmp) { Get-Content -Raw -Encoding UTF8 $tmp; Remove-Item $tmp -Force -ErrorAction SilentlyContinue }
'` + sectionMarker + `winget-list'
& $w list --accept-source-agreements --disable-interactivity
exit 0
`, nil
	case "darwin":
		return models.ShellBash, brewSH + `if [ -z "$brew" ]; then echo "` + sectionMarker + `unavailable"; echo "Homebrew is not installed"; exit 0; fi
if [ -z "$owner" ] || [ "$owner" = "root" ]; then echo "` + sectionMarker + `unavailable"; echo "Homebrew is owned by root, and Homebrew does not run as root"; exit 0; fi
runbrew update --quiet >/dev/null 2>&1
echo "` + sectionMarker + `brew-casks"
runbrew info --cask --json=v2 --installed 2>/dev/null
echo
echo "` + sectionMarker + `brew-outdated"
runbrew outdated --cask --json=v2 2>/dev/null
echo
exit 0
`, nil
	case "linux":
		return models.ShellBash, `if command -v dpkg-query >/dev/null 2>&1; then
  echo "` + sectionMarker + `dpkg"
  dpkg-query -W -f='${db:Status-Abbrev}\t${Package}\t${Version}\n' 2>/dev/null | awk -F'\t' '$1 ~ /^ii/ {print $2 "\t" $3}'
  echo "` + sectionMarker + `apt-upgradable"
  apt list --upgradable 2>/dev/null
elif command -v rpm >/dev/null 2>&1; then
  echo "` + sectionMarker + `rpm"
  rpm -qa --qf '%{NAME}\t%{VERSION}-%{RELEASE}\n' 2>/dev/null
  if command -v dnf >/dev/null 2>&1; then
    echo "` + sectionMarker + `dnf-updates"
    dnf -q check-update 2>/dev/null
  fi
else
  echo "` + sectionMarker + `unavailable"
  echo "neither dpkg nor rpm is installed"
fi
exit 0
`, nil
	}
	return "", "", fmt.Errorf("unsupported OS %q for a package scan", goos)
}

// Pkg names one package to install or update.
type Pkg struct {
	Manager string
	ID      string
}

// UpdateScript upgrades the given packages, one at a time, and prints a result
// line for each. Only winget and Homebrew cask packages are updated here.
func UpdateScript(goos string, pkgs []Pkg) (shell, script string, err error) {
	return actionScript(goos, pkgs, false)
}

// InstallScript installs the given packages and prints a result line for each.
func InstallScript(goos string, pkgs []Pkg) (shell, script string, err error) {
	return actionScript(goos, pkgs, true)
}

func actionScript(goos string, pkgs []Pkg, install bool) (string, string, error) {
	if len(pkgs) == 0 {
		return "", "", fmt.Errorf("no packages")
	}
	for _, p := range pkgs {
		if ManagerOS(p.Manager) != goos {
			return "", "", fmt.Errorf("%s packages cannot be installed on %s", p.Manager, goos)
		}
		if !ValidPackageID(p.Manager, p.ID) {
			return "", "", fmt.Errorf("%q is not a valid %s package id", p.ID, p.Manager)
		}
		if !install && !Updatable(p.Manager) {
			return "", "", fmt.Errorf("%s packages are not updated by a software job", p.Manager)
		}
	}
	var b strings.Builder
	switch goos {
	case "windows":
		b.WriteString(windowsResultPS())
		for _, p := range pkgs {
			ident := AppPatchIdentifier(p.Manager, p.ID)
			if !install {
				fmt.Fprintf(&b, `if (-not $w) { Report '%[1]s' $false 'winget is not installed' } else {
  $out = & $w upgrade --id '%[2]s' --exact --silent --accept-package-agreements --accept-source-agreements --disable-interactivity 2>&1 | Out-String
  $code = $LASTEXITCODE
  # -1978335189: no newer version applies, which leaves the package current.
  if ($code -eq 0 -or $code -eq -1978335189) { Report '%[1]s' $true '' } else { $out; Report '%[1]s' $false (Reason $out $code) }
}
`, ident, p.ID)
			} else {
				fmt.Fprintf(&b, `if (-not $w) { Report '%[1]s' $false 'winget is not installed' } else {
  $out = & $w install --id '%[2]s' --exact --silent --scope machine --accept-package-agreements --accept-source-agreements --disable-interactivity 2>&1 | Out-String
  $code = $LASTEXITCODE
  # A package with no machine-wide installer is installed the way it offers.
  if ($code -ne 0 -and $code -ne -1978335135) {
    $out = & $w install --id '%[2]s' --exact --silent --accept-package-agreements --accept-source-agreements --disable-interactivity 2>&1 | Out-String
    $code = $LASTEXITCODE
  }
  # -1978335135: the package is already installed.
  if ($code -eq 0 -or $code -eq -1978335135) { Report '%[1]s' $true '' } else { $out; Report '%[1]s' $false (Reason $out $code) }
}
`, ident, p.ID)
			}
		}
		b.WriteString("exit 0\n")
		return models.ShellPowerShell, b.String(), nil
	case "darwin":
		b.WriteString(brewSH)
		b.WriteString(`report() { printf '` + resultMarker + `%s\t%s\t%s\n' "$1" "$2" "$3"; }
`)
		verb := "upgrade"
		if install {
			verb = "install"
		}
		for _, p := range pkgs {
			fmt.Fprintf(&b, `if [ -z "$brew" ]; then report '%[1]s' fail 'Homebrew is not installed'
elif [ -z "$owner" ] || [ "$owner" = "root" ]; then report '%[1]s' fail 'Homebrew is owned by root'
elif runbrew %[3]s --cask '%[2]s' 2>&1; then report '%[1]s' ok ''
else report '%[1]s' fail 'brew %[3]s failed (an installer that needs an administrator password cannot run unattended)'
fi
`, AppPatchIdentifier(p.Manager, p.ID), p.ID, verb)
		}
		b.WriteString("exit 0\n")
		return models.ShellBash, b.String(), nil
	case "linux":
		b.WriteString(`report() { printf '` + resultMarker + `%s\t%s\t%s\n' "$1" "$2" "$3"; }
export DEBIAN_FRONTEND=noninteractive
`)
		for _, p := range pkgs {
			cmd := `apt-get update -qq >/dev/null 2>&1; apt-get install -y -q '` + p.ID + `'`
			if p.Manager == ManagerDnf {
				cmd = `dnf install -y -q '` + p.ID + `'`
			}
			fmt.Fprintf(&b, "if %s 2>&1; then report '%s' ok ''; else report '%s' fail '%s install failed'; fi\n",
				cmd, AppPatchIdentifier(p.Manager, p.ID), AppPatchIdentifier(p.Manager, p.ID), p.Manager)
		}
		b.WriteString("exit 0\n")
		return models.ShellBash, b.String(), nil
	}
	return "", "", fmt.Errorf("unsupported OS %q", goos)
}
