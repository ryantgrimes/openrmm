package software

import (
	"fmt"
	"strings"
	"testing"
)

// What winget prints when its output is not a console: a progress spinner
// redrawn with carriage returns, then a table sized to a default width, in
// which long names and ids are cut short with "…". Rows that come from no
// source (installed outside winget's catalogs) have an ARP id and no source.
// wingetRow lays out one row as winget does: each column padded to the width
// its header gives it, a value that does not fit cut short with "…".
func listRow(name, id, version, available, source string) string {
	return fmt.Sprintf("%-39s%-39s%-17s%-17s%s", name, id, version, available, source)
}

// What winget prints when its output is not a console: a progress spinner
// redrawn with carriage returns, then a table sized to a default width, in
// which long names and ids are cut short with "…". Rows that come from no
// source (installed outside winget's catalogs) have an ARP id and no source.
var wingetListOut = "   - \r   \\ \r   | \r" + strings.Join([]string{
	listRow("Name", "Id", "Version", "Available", "Source"),
	strings.Repeat("-", 120),
	listRow("Google Chrome", "Google.Chrome", "120.0.6099.130", "121.0.6167.85", "winget"),
	listRow("Microsoft Edge", "Microsoft.Edge", "120.0.2210.91", "", "winget"),
	listRow("7-Zip 23.01 (x64)", "7zip.7zip", "23.01", "", "winget"),
	listRow("Microsoft Visual C++ 2015-2022 Redistr…", "Microsoft.VCRedist.2015+.x64", "14.38.33130.0", "", "winget"),
	listRow("Splashtop Streamer", "Splashtop.SplashtopStreamer", "3.6.2.0", "3.7.0.0", "winget"),
	listRow("Windows Terminal", "9N0DX20HK701", "1.18.3181.0", "", "msstore"),
	listRow("Contoso Line of Business", "ARP\\Machine\\X64\\{8F3C2A1B-0000-4D4D-…", "4.2", "", ""),
	listRow("Zoom Workplace", "Zoom.Zoom.EXE.Long.Identifier.For.Tes…", "6.0.2", "6.1.0", "winget"),
}, "\n") + "\n"

const wingetExportOut = "\uFEFF" + `{"$schema":"https://aka.ms/winget-packages.schema.2.0.json","CreationDate":"2026-12-09T10:00:00.000-00:00",
"Sources":[{"Packages":[{"PackageIdentifier":"Google.Chrome","Version":"120.0.6099.130"},
{"PackageIdentifier":"Microsoft.VCRedist.2015+.x64","Version":"14.38.33130.0"},
{"PackageIdentifier":"Zoom.Zoom.EXE.Long.Identifier.For.Tests","Version":"6.0.2"}],
"SourceDetails":{"Argument":"https://cdn.winget.microsoft.com/cache","Identifier":"Microsoft.Winget.Source_8wekyb3d8bbwe","Name":"winget","Type":"Microsoft.PreIndexed.Package"}}],
"WinGetVersion":"1.9.25200"}`

func windowsScanOutput() string {
	return sectionMarker + "winget-export\r\n" + wingetExportOut + "\r\n" + sectionMarker + "winget-list\r\n" +
		strings.ReplaceAll(wingetListOut, "\n", "\r\n")
}

func findPkg(pkgs []Package, manager, id string) *Package {
	for i := range pkgs {
		if pkgs[i].Manager == manager && pkgs[i].ID == id {
			return &pkgs[i]
		}
	}
	return nil
}

func TestParseWindowsScan(t *testing.T) {
	res := ParseScan("windows", windowsScanOutput())
	if res.Unavailable != "" {
		t.Fatalf("unavailable %q", res.Unavailable)
	}
	chrome := findPkg(res.Packages, ManagerWinget, "Google.Chrome")
	if chrome == nil || chrome.Name != "Google Chrome" || chrome.Version != "120.0.6099.130" || chrome.Available != "121.0.6167.85" {
		t.Fatalf("Google Chrome = %+v", chrome)
	}
	if edge := findPkg(res.Packages, ManagerWinget, "Microsoft.Edge"); edge == nil || edge.Available != "" {
		t.Fatalf("an application at the newest version has no update: %+v", edge)
	}
	// An id the table cut short is completed from the export.
	if z := findPkg(res.Packages, ManagerWinget, "Zoom.Zoom.EXE.Long.Identifier.For.Tests"); z == nil || z.Available != "6.1.0" {
		t.Fatalf("truncated id not completed: %+v", res.Packages)
	}
	if vc := findPkg(res.Packages, ManagerWinget, "Microsoft.VCRedist.2015+.x64"); vc == nil || vc.Name != "Microsoft Visual C++ 2015-2022 Redistr…" {
		t.Fatalf("VC++ = %+v", vc)
	}
	if st := findPkg(res.Packages, ManagerMSStore, "9N0DX20HK701"); st == nil {
		t.Fatalf("a Microsoft Store package is reported under msstore: %+v", res.Packages)
	}
	for _, p := range res.Packages {
		if strings.Contains(p.ID, `ARP\`) || strings.Contains(p.Name, "Contoso") {
			t.Fatalf("an entry from no source is not a package: %+v", p)
		}
		if strings.ContainsAny(p.Name, "\r|\\") && p.Manager != ManagerMSStore {
			t.Fatalf("spinner residue in a name: %q", p.Name)
		}
	}
	if len(res.Packages) != 7 {
		t.Fatalf("%d packages, want 7: %+v", len(res.Packages), res.Packages)
	}
}

func TestParseWindowsScanWithoutExport(t *testing.T) {
	// No export (it failed): the table alone still names every package whose
	// id it printed in full; a cut-short id has nothing to complete it.
	res := ParseScan("windows", sectionMarker+"winget-list\n"+wingetListOut)
	if findPkg(res.Packages, ManagerWinget, "Google.Chrome") == nil {
		t.Fatal("Chrome lost without the export")
	}
	for _, p := range res.Packages {
		if strings.HasSuffix(p.ID, "…") {
			t.Fatalf("a truncated id was kept: %+v", p)
		}
	}
}

func TestParseWingetListOtherLanguage(t *testing.T) {
	// A German header: columns are read by position.
	out := `Name             ID                 Version   Verfügbar  Quelle
-----------------------------------------------------------------
Google Chrome    Google.Chrome      120.0     121.0      winget
`
	rows := parseWingetList(out)
	if len(rows) != 1 || rows[0].id != "Google.Chrome" || rows[0].available != "121.0" || rows[0].source != "winget" {
		t.Fatalf("rows = %+v", rows)
	}
}

func TestParseUnavailable(t *testing.T) {
	res := ParseScan("darwin", sectionMarker+"unavailable\nHomebrew is not installed\n")
	if res.Unavailable != "Homebrew is not installed" || len(res.Packages) != 0 {
		t.Fatalf("res = %+v", res)
	}
}

const brewInfoOut = `{"formulae":[],"casks":[
 {"token":"google-chrome","full_token":"google-chrome","name":["Google Chrome"],"version":"121.0.6167.85","installed":"120.0.6099.129","outdated":false,"auto_updates":true,
  "artifacts":[{"app":["Google Chrome.app"]},{"zap":[{"trash":["~/Library/Caches/Google"]}]}]},
 {"token":"firefox","name":["Mozilla Firefox"],"version":"121.0","installed":"120.0","auto_updates":true,
  "artifacts":[{"uninstall":[{"quit":"org.mozilla.firefox"}]},{"app":["Firefox.app"]}]},
 {"token":"visual-studio-code","name":["Microsoft Visual Studio Code","VS Code"],"version":"1.85.1","installed":"1.84.0","auto_updates":false,
  "artifacts":[{"app":["Visual Studio Code.app"]},{"binary":["{{appdir}}/Visual Studio Code.app/Contents/Resources/app/bin/code"]}]},
 {"token":"renamed-app","name":["Renamed"],"version":"2.0","installed":"1.0",
  "artifacts":[{"app":["Source Name.app",{"target":"Shown Name.app"}]}]}
]}`

const brewOutdatedOut = `{"formulae":[],"casks":[{"name":"visual-studio-code","installed_versions":["1.84.0"],"current_version":"1.85.1"},
{"name":"renamed-app","installed_versions":["1.0"],"current_version":"2.0"}]}`

func TestParseMacScan(t *testing.T) {
	out := sectionMarker + "brew-casks\n" + brewInfoOut + "\n" + sectionMarker + "brew-outdated\n" + brewOutdatedOut + "\n"
	res := ParseScan("darwin", out)
	if len(res.Packages) != 4 {
		t.Fatalf("%d casks, want 4: %+v", len(res.Packages), res.Packages)
	}
	chrome := findPkg(res.Packages, ManagerBrewCask, "google-chrome")
	// Chrome updates itself: Homebrew does not offer its updates (it is not in
	// `brew outdated` without --greedy) and none are needed.
	if chrome == nil || chrome.Name != "Google Chrome" || !chrome.SelfUpdating || chrome.Available != "" {
		t.Fatalf("chrome = %+v", chrome)
	}
	code := findPkg(res.Packages, ManagerBrewCask, "visual-studio-code")
	if code == nil || code.Name != "Visual Studio Code" || code.Version != "1.84.0" || code.Available != "1.85.1" {
		t.Fatalf("vs code = %+v", code)
	}
	if code.Aliases[0] != "Microsoft Visual Studio Code" {
		t.Fatalf("the cask's own name is an alias: %+v", code.Aliases)
	}
	if r := findPkg(res.Packages, ManagerBrewCask, "renamed-app"); r == nil || r.Name != "Shown Name" {
		t.Fatalf("an app installed under a target name is listed under it: %+v", r)
	}
}

func TestParseLinuxScan(t *testing.T) {
	deb := sectionMarker + "dpkg\ncurl\t7.81.0-1ubuntu1.15\ngoogle-chrome-stable\t120.0.6099.129-1\n" +
		sectionMarker + "apt-upgradable\nListing...\ncurl/jammy-updates 7.81.0-1ubuntu1.16 amd64 [upgradable from: 7.81.0-1ubuntu1.15]\n"
	res := ParseScan("linux", deb)
	if c := findPkg(res.Packages, ManagerApt, "curl"); c == nil || c.Available != "7.81.0-1ubuntu1.16" || c.Name != "curl" {
		t.Fatalf("curl = %+v", c)
	}
	if g := findPkg(res.Packages, ManagerApt, "google-chrome-stable"); g == nil || g.Available != "" {
		t.Fatalf("chrome = %+v", g)
	}
	rpm := sectionMarker + "rpm\ncurl\t7.76.1-26.el9\n" + sectionMarker + "dnf-updates\n\ncurl.x86_64    7.76.1-29.el9    baseos\n"
	res = ParseScan("linux", rpm)
	if c := findPkg(res.Packages, ManagerDnf, "curl"); c == nil || c.Available != "7.76.1-29.el9" {
		t.Fatalf("rpm curl = %+v", res.Packages)
	}
}

func TestMatchInventory(t *testing.T) {
	inv := []InventoryEntry{
		{"Google Chrome", "120.0.6099.130"},
		{"Microsoft Visual C++ 2015-2022 Redistributable (x64) - 14.38.33130", "14.38.33130.0"},
		{"Microsoft Visual C++ 2015-2022 Redistributable (x86) - 14.38.33130", "14.38.33130.0"},
		{"Visual Studio Code", "1.84.0"},
		{"Zoom Workplace", "6.0.2"},
	}
	pkgs := MatchInventory([]Package{
		{Manager: ManagerWinget, ID: "Google.Chrome", Name: "google chrome"},
		// Cut short and matching two entries at the same version: left alone.
		{Manager: ManagerWinget, ID: "Microsoft.VCRedist.2015+.x64", Name: "Microsoft Visual C++ 2015-2022 Redistr…", Version: "14.38.33130.0"},
		{Manager: ManagerBrewCask, ID: "visual-studio-code", Name: "VS Code", Aliases: []string{"Visual Studio Code"}},
		{Manager: ManagerWinget, ID: "Zoom.Zoom", Name: "Zoom Work…", Version: "6.0.2"},
		{Manager: ManagerWinget, ID: "Not.Here", Name: "Something Else"},
	}, inv)
	want := []string{"Google Chrome", "Microsoft Visual C++ 2015-2022 Redistr…", "Visual Studio Code", "Zoom Workplace", "Something Else"}
	for i, w := range want {
		if pkgs[i].Name != w {
			t.Errorf("package %d matched %q, want %q", i, pkgs[i].Name, w)
		}
	}
}

func TestScriptsRefuseUnsafePackageIDs(t *testing.T) {
	for _, bad := range []Pkg{
		{ManagerWinget, "Google.Chrome'; Remove-Item C:\\ -Recurse"},
		{ManagerWinget, "a b"},
		{ManagerBrewCask, "firefox && rm -rf /"},
		{ManagerApt, "curl$(id)"},
		{ManagerWinget, ""},
	} {
		if _, _, err := InstallScript(ManagerOS(bad.Manager), []Pkg{bad}); err == nil {
			t.Errorf("install of %q was built", bad.ID)
		}
	}
	if _, _, err := InstallScript("darwin", []Pkg{{ManagerWinget, "Google.Chrome"}}); err == nil {
		t.Error("a winget package was built for a Mac")
	}
	if _, _, err := UpdateScript("linux", []Pkg{{ManagerApt, "curl"}}); err == nil {
		t.Error("an apt update was built as a software job; apt updates are patches")
	}
}

func TestScriptsReportEachPackage(t *testing.T) {
	for _, c := range []struct {
		goos string
		pkgs []Pkg
	}{
		{"windows", []Pkg{{ManagerWinget, "Google.Chrome"}, {ManagerWinget, "7zip.7zip"}}},
		{"darwin", []Pkg{{ManagerBrewCask, "visual-studio-code"}}},
		{"linux", []Pkg{{ManagerApt, "curl"}}},
	} {
		_, script, err := InstallScript(c.goos, c.pkgs)
		if err != nil {
			t.Fatalf("%s: %v", c.goos, err)
		}
		for _, p := range c.pkgs {
			if !strings.Contains(script, AppPatchIdentifier(p.Manager, p.ID)) {
				t.Errorf("%s: the script does not report %s", c.goos, p.ID)
			}
		}
	}
	_, script, _ := UpdateScript("windows", []Pkg{{ManagerWinget, "Google.Chrome"}})
	// SYSTEM has no winget on its PATH; the script must look for it.
	if !strings.Contains(script, "WindowsApps") || !strings.Contains(script, "upgrade --id 'Google.Chrome' --exact") {
		t.Errorf("windows update script:\n%s", script)
	}
	// A failure says why, in winget's words.
	if !strings.Contains(script, "function Reason(") || !strings.Contains(script, "(Reason $out $code)") {
		t.Errorf("windows update script does not explain failures:\n%s", script)
	}
	_, script, _ = UpdateScript("darwin", []Pkg{{ManagerBrewCask, "firefox"}})
	// Homebrew refuses to run as root; the script runs it as its owner.
	if !strings.Contains(script, `sudo -u "$owner"`) {
		t.Errorf("mac update script does not run brew as the owner:\n%s", script)
	}
}

func TestParseResults(t *testing.T) {
	out := "noise\r\n" + resultMarker + "app:winget:Google.Chrome\tok\t\r\n" + resultMarker + "app:winget:7zip.7zip\tfail\twinget exit code 5\n"
	res := ParseResults(out)
	if len(res) != 2 || !res[0].OK || res[1].OK || res[1].Detail != "winget exit code 5" || res[0].Identifier != "app:winget:Google.Chrome" {
		t.Fatalf("results = %+v", res)
	}
}

func TestAppPatchIdentifier(t *testing.T) {
	id := AppPatchIdentifier(ManagerWinget, "Microsoft.VCRedist.2015+.x64")
	m, p, ok := ParseAppPatchIdentifier(id)
	if !ok || m != ManagerWinget || p != "Microsoft.VCRedist.2015+.x64" {
		t.Fatalf("round trip %q -> %q %q %v", id, m, p, ok)
	}
	if _, _, ok := ParseAppPatchIdentifier("KB5034441"); ok {
		t.Fatal("an OS patch read as an application update")
	}
}

func TestInstallTypeFix(t *testing.T) {
	pwsh := AppPatchIdentifier(ManagerWinget, "Microsoft.PowerShell")
	mismatch := "winget exit code -1978335090: A newer version was found, but the install technology is different from the current version installed."
	if _, _, ok := InstallTypeFix(pwsh, "winget exit code 5"); ok {
		t.Error("another failure is fixed")
	}
	if _, _, ok := InstallTypeFix(AppPatchIdentifier(ManagerWinget, "Google.Chrome"), mismatch); ok {
		t.Error("a package with no known fix is fixed")
	}
	shell, script, ok := InstallTypeFix(pwsh, mismatch)
	if !ok || shell != "powershell" {
		t.Fatalf("PowerShell's mismatch is not fixed: %v %q", ok, shell)
	}
	// The MSIX is installed and checked before the MSI is removed.
	download := strings.Index(script, "download --id 'Microsoft.PowerShell'")
	provision := strings.Index(script, "Add-AppxProvisionedPackage")
	check := strings.Index(script, "Get-AppxProvisionedPackage")
	uninstall := strings.Index(script, "$why = Remove-PwshOld")
	if download < 0 || !(download < provision && provision < check && check < uninstall) {
		t.Errorf("fix steps out of order (download %d, provision %d, check %d, uninstall %d)", download, provision, check, uninstall)
	}
	// The .exe installer's own entry is removed through its cached copy, not
	// only its MSI, which would leave winget seeing the old version.
	if !strings.Contains(script, "'/uninstall', '/quiet', '/norestart'") || !strings.Contains(script, "msiexec.exe") {
		t.Error("the fix does not remove both kinds of old install")
	}
	if !strings.Contains(script, "function Report(") || !strings.Contains(script, "Report $ident $ok $detail") {
		t.Error("the fix does not report its result")
	}
}
