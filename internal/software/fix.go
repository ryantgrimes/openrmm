package software

import (
	"strings"

	"github.com/p1ngu/rmm/internal/models"
)

// An application update can fail for a reason the server knows how to fix:
// winget will not upgrade a package across install technologies (an MSI
// install to an MSIX release, say) and asks for the old one to be removed
// first. For the packages listed in installTypeFixes the server then runs the
// fix itself, once, as a job of kind KindFix: the update was approved, and the
// fix is how it gets applied.
const (
	KindFix = "fix"

	// wingetInstallTypeMismatch is winget's exit code for "a newer version was
	// found, but the install technology is different from the current version
	// installed".
	wingetInstallTypeMismatch = "-1978335090"

	// FixingInstallType is the error text an application update carries while
	// its fix runs, so the console can say so in the person's language.
	FixingInstallType = "fix:install-type"
)

// installTypeFixes are the packages whose install technology the server may
// switch on its own: removing and reinstalling an arbitrary application can
// lose its settings or its license, so a package is only listed once that is
// known to be safe.
var installTypeFixes = map[string]func() string{
	// PowerShell 7.7 and later ship only as MSIX; 7.6 and earlier were MSI.
	AppPatchIdentifier(ManagerWinget, "Microsoft.PowerShell"): powershellMSIXFix,
}

// InstallTypeFix returns the job that fixes a failed application update, when
// the failure is an install technology mismatch the server knows how to fix.
func InstallTypeFix(identifier, detail string) (shell, script string, ok bool) {
	fix, known := installTypeFixes[identifier]
	if !known || !strings.Contains(detail, wingetInstallTypeMismatch) {
		return "", "", false
	}
	return models.ShellPowerShell, fix(), true
}

// powershellMSIXFix switches PowerShell 7 from the machine-wide MSI to the
// MSIX. winget downloads the current MSIX and checks its hash; the MSIX is
// installed for every user of the PC (provisioned: it appears at each
// person's next sign-in) and checked, and only then is the old install
// removed, so a failure before that leaves the PC with the PowerShell it had.
//
// The old install is removed the way it was made. PowerShell's .exe installer
// (which winget uses) wraps the MSI and registers itself as well, as
// "PowerShell 7.x.y.0-x64" with its copy in the Package Cache; it is
// uninstalled through that copy, which removes its MSI with it. Removing only
// the MSI would leave that entry behind, and winget would go on seeing
// PowerShell 7.6 and offering the update. Any MSI left after that is removed
// with msiexec.
func powershellMSIXFix() string {
	ident := AppPatchIdentifier(ManagerWinget, "Microsoft.PowerShell")
	return windowsResultPS() + `$ErrorActionPreference = 'Continue'
$ProgressPreference = 'SilentlyContinue'
$ident = '` + ident + `'
function Done($ok, $detail) { if ($dir) { Remove-Item -LiteralPath $dir -Recurse -Force -ErrorAction SilentlyContinue }; Report $ident $ok $detail; exit 0 }
if (-not $w) { Done $false 'winget is not installed' }

` + powershellOldInstallPS + `
# 1. The current MSIX, downloaded and hash-checked by winget.
$dir = Join-Path $env:windir ('Temp\openrmm-fix-' + [guid]::NewGuid().ToString('N'))
New-Item -ItemType Directory -Path $dir -Force | Out-Null
$out = & $w download --id 'Microsoft.PowerShell' --exact --source winget --installer-type msix --download-directory $dir --accept-package-agreements --accept-source-agreements --disable-interactivity 2>&1 | Out-String
$code = $LASTEXITCODE
$file = Get-ChildItem -LiteralPath $dir -File -Recurse -ErrorAction SilentlyContinue |
  Where-Object { $_.Extension -match '^\.(msix|msixbundle|appx|appxbundle)$' } | Select-Object -First 1
if ($code -ne 0 -or -not $file) { $out; Done $false ('could not download the MSIX: ' + (Reason $out $code)) }

# A bundle must be named as one for Windows to read it.
try {
  Add-Type -AssemblyName System.IO.Compression.FileSystem
  $zip = [IO.Compression.ZipFile]::OpenRead($file.FullName)
  $bundle = @($zip.Entries | Where-Object { $_.FullName -eq 'AppxMetadata/AppxBundleManifest.xml' }).Count -gt 0
  $zip.Dispose()
  if ($bundle -and $file.Extension -ne '.msixbundle') { $file = Rename-Item -LiteralPath $file.FullName -NewName ($file.BaseName + '.msixbundle') -PassThru }
} catch { }

# 2. The MSIX, for every user.
try { Add-AppxProvisionedPackage -Online -PackagePath $file.FullName -SkipLicense -ErrorAction Stop | Out-Null }
catch { Done $false ('could not install the MSIX: ' + $_.Exception.Message) }
$prov = Get-AppxProvisionedPackage -Online | Where-Object { $_.DisplayName -eq 'Microsoft.PowerShell' } | Select-Object -First 1
if (-not $prov) { Done $false 'the MSIX is not installed after provisioning; the MSI was left in place' }
"MSIX provisioned: $($prov.Version)"

# 3. Only now, the old install.
$why = Remove-PwshOld
if ($why) { Done $false ('the MSIX is installed, but ' + $why) }
Done $true ''
`
}

// powershellOldInstallPS finds the PowerShell 7 installed the old way and
// defines Remove-PwshOld, which removes it: first what PowerShell's .exe
// installer registered (through its cached copy, which removes its MSI too),
// then any MSI still there. It writes what it removed to the host, so its only
// output is its answer: an empty string when all is gone, otherwise why not.
const powershellOldInstallPS = `$keys = 'HKLM:\SOFTWARE\Microsoft\Windows\CurrentVersion\Uninstall\*', 'HKLM:\SOFTWARE\WOW6432Node\Microsoft\Windows\CurrentVersion\Uninstall\*'
function Get-PwshExe { @(Get-ItemProperty -Path $keys -ErrorAction SilentlyContinue |
  Where-Object { $_.DisplayName -like 'PowerShell 7*' -and "$($_.QuietUninstallString)" -match '"([^"]*\\PowerShell-[0-9][^"\\]*\.exe)"' }) }
function Get-PwshMsi { @(Get-ItemProperty -Path $keys -ErrorAction SilentlyContinue |
  Where-Object { $_.DisplayName -like 'PowerShell 7*' -and $_.WindowsInstaller -eq 1 -and $_.PSChildName -match '^\{[0-9A-Fa-f-]{36}\}$' }) }
function Remove-PwshOld {
  foreach ($e in Get-PwshExe) {
    $null = "$($e.QuietUninstallString)" -match '"([^"]*\\PowerShell-[0-9][^"\\]*\.exe)"'
    $exe = $Matches[1]
    if (-not (Test-Path -LiteralPath $exe)) { return "removing $($e.DisplayName) failed: its installer is no longer at $exe" }
    $p = Start-Process -FilePath $exe -ArgumentList @('/uninstall', '/quiet', '/norestart') -Wait -PassThru
    if ($p.ExitCode -ne 0 -and $p.ExitCode -ne 3010) { return "removing $($e.DisplayName) failed: exit code $($p.ExitCode)" }
    Write-Host "Removed $($e.DisplayName)"
  }
  foreach ($m in Get-PwshMsi) {
    $p = Start-Process -FilePath msiexec.exe -ArgumentList @('/x', $m.PSChildName, '/qn', '/norestart') -Wait -PassThru
    if ($p.ExitCode -ne 0 -and $p.ExitCode -ne 3010) { return "removing $($m.DisplayName) $($m.DisplayVersion) failed: msiexec exit code $($p.ExitCode)" }
    Write-Host "Removed $($m.DisplayName) $($m.DisplayVersion)"
  }
  $left = @(Get-PwshExe) + @(Get-PwshMsi)
  if ($left.Count) { return 'still installed: ' + (($left | ForEach-Object { $_.DisplayName }) -join ', ') }
  ''
}
$old = @(Get-PwshExe) + @(Get-PwshMsi)
"Installed the old way: " + $(if ($old.Count) { ($old | ForEach-Object { "$($_.DisplayName) $($_.DisplayVersion)" }) -join ', ' } else { 'none' })
`
