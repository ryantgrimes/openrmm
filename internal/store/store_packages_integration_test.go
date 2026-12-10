package store

import (
	"testing"

	"github.com/p1ngu/rmm/internal/models"
	"github.com/p1ngu/rmm/internal/protocol"
)

// A package scan is stored against the catalog the software fixture builds:
// its Mac and Windows machine both have Google Chrome, which a package manager
// manages on each, and an update is offered on Windows.
func TestDevicePackagesIntegration(t *testing.T) {
	f := newSoftwareFixture(t)
	ctx := f.ctx
	if err := f.st.ReplaceDevicePackages(ctx, f.win, "windows", []DevicePackage{
		{Manager: "winget", PackageID: "Google.Chrome", Name: "Google Chrome", InstalledVersion: "159.0.8154.58", AvailableVersion: "160.0.1"},
		{Manager: "msstore", PackageID: "9N0DX20HK701", Name: "Windows Terminal", InstalledVersion: "1.18"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.st.ReplaceDevicePackages(ctx, f.mac, "darwin", []DevicePackage{
		{Manager: "brew-cask", PackageID: "google-chrome", Name: "Google Chrome", InstalledVersion: "158.0.8127.108"},
	}); err != nil {
		t.Fatal(err)
	}

	// The catalog says how Chrome is kept current, and on how many devices an
	// update waits.
	cat, err := f.st.SoftwareCatalog(ctx, ReportFilter{})
	if err != nil {
		t.Fatal(err)
	}
	chrome := findSoftware(cat.Apps, "Google Chrome", "Google LLC")
	if chrome == nil || len(chrome.Channels) != 2 || chrome.Outdated != 1 {
		t.Fatalf("chrome = %+v", chrome)
	}
	for _, c := range chrome.Channels {
		switch c.Manager {
		case "winget":
			if c.PackageID != "Google.Chrome" || c.Devices != 1 || c.Outdated != 1 || c.Latest != "160.0.1" {
				t.Fatalf("winget channel = %+v", c)
			}
		case "brew-cask":
			if c.Devices != 1 || c.Outdated != 0 {
				t.Fatalf("brew channel = %+v", c)
			}
		default:
			t.Fatalf("unexpected channel %+v", c)
		}
	}
	// The scan taught the library how Chrome is installed on both systems.
	if got := chrome.InstallableOn; len(got) != 2 || got[0] != "darwin" || got[1] != "windows" {
		t.Fatalf("installable on %v", got)
	}
	// The installs list names each device's package and the version waiting.
	installs, err := f.st.SoftwareInstalls(ctx, ReportFilter{}, SoftwareRef{Name: "Google Chrome"})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range installs {
		if r.DeviceID == f.win && (r.Manager != "winget" || r.PackageID != "Google.Chrome" || r.Available != "160.0.1") {
			t.Fatalf("windows install = %+v", r)
		}
		if r.DeviceID == f.mac && (r.Manager != "brew-cask" || r.Available != "") {
			t.Fatalf("mac install = %+v", r)
		}
	}

	// The update is a patch of its own class, waiting for approval like any.
	patches, err := f.st.ListAgentPatches(ctx, f.win)
	if err != nil {
		t.Fatal(err)
	}
	if len(patches) != 1 || patches[0].Identifier != "app:winget:Google.Chrome" || patches[0].Classification != models.PatchClassApplication ||
		patches[0].Status != models.PatchStatusMissing || patches[0].AvailableVer != "160.0.1" {
		t.Fatalf("patches = %+v", patches)
	}
	// The agent's operating-system patch report does not withdraw it: it is
	// not the agent's to report.
	if err := f.st.UpsertPatchReport(ctx, f.win, &protocol.PatchReportMsg{OS: "windows", Patches: []protocol.PatchItem{
		{Identifier: "KB5034441", Title: "Security update", Classification: "security"}}}); err != nil {
		t.Fatal(err)
	}
	if patches, _ = f.st.ListAgentPatches(ctx, f.win); len(patches) != 2 {
		t.Fatalf("after an OS report: %+v", patches)
	}
	if err := f.st.UpsertPatchReport(ctx, f.win, &protocol.PatchReportMsg{OS: "windows"}); err != nil {
		t.Fatal(err)
	}
	if patches, _ = f.st.ListAgentPatches(ctx, f.win); len(patches) != 1 || patches[0].Identifier != "app:winget:Google.Chrome" {
		t.Fatalf("an empty OS report removed the application update: %+v", patches)
	}
	// A later scan that offers nothing withdraws it: it was applied.
	if err := f.st.ReplaceDevicePackages(ctx, f.win, "windows", []DevicePackage{
		{Manager: "winget", PackageID: "Google.Chrome", Name: "Google Chrome", InstalledVersion: "160.0.1"},
	}); err != nil {
		t.Fatal(err)
	}
	if patches, _ = f.st.ListAgentPatches(ctx, f.win); len(patches) != 0 {
		t.Fatalf("an applied update is still listed: %+v", patches)
	}

	// A package chosen by hand is not replaced by what a scan learns.
	if err := f.st.SetLibraryPackage(ctx, LibraryPackage{Name: "Google Chrome", Publisher: "Google LLC", OS: "windows",
		Manager: "winget", PackageID: "Google.Chrome.EXE"}, "tester"); err != nil {
		t.Fatal(err)
	}
	if err := f.st.ReplaceDevicePackages(ctx, f.win, "windows", []DevicePackage{
		{Manager: "winget", PackageID: "Google.Chrome", Name: "Google Chrome", InstalledVersion: "160.0.1"},
	}); err != nil {
		t.Fatal(err)
	}
	lib, err := f.st.LibraryFor(ctx, "Google Chrome", "Google LLC")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range lib {
		if p.OS == "windows" && (p.PackageID != "Google.Chrome.EXE" || p.Source != "manual" || p.UpdatedBy != "tester") {
			t.Fatalf("a scan replaced a manual choice: %+v", p)
		}
	}
	// The Microsoft Store's packages are not learned: a job cannot install them.
	if lib, _ := f.st.LibraryFor(ctx, "Windows Terminal", ""); len(lib) != 0 {
		t.Fatalf("learned a store package: %+v", lib)
	}
	// Nor are a Linux machine's apt packages: they are parts of the system.
	if err := f.st.ReplaceDevicePackages(ctx, f.mineAgentID, "linux", []DevicePackage{
		{Manager: "apt", PackageID: "nginx", Name: "nginx", InstalledVersion: "1.25.0"},
	}); err != nil {
		t.Fatal(err)
	}
	if lib, _ := f.st.LibraryFor(ctx, "nginx", "nginx"); len(lib) != 0 {
		t.Fatalf("learned an apt package: %+v", lib)
	}
}

func TestSoftwareMissingIntegration(t *testing.T) {
	f := newSoftwareFixture(t)
	ctx := f.ctx
	if err := f.st.SetLibraryPackage(ctx, LibraryPackage{Name: "nginx", Publisher: "nginx", OS: "linux", Manager: "apt", PackageID: "nginx"}, "tester"); err != nil {
		t.Fatal(err)
	}
	if err := f.st.SetLibraryPackage(ctx, LibraryPackage{Name: "Google Chrome", Publisher: "Google LLC", OS: "linux", Manager: "apt", PackageID: "google-chrome-stable"}, "tester"); err != nil {
		t.Fatal(err)
	}
	// Chrome is missing from the scoped tenant's Linux machine, which reports
	// an inventory. The bare machine reports none, so it may have it already
	// and is not offered; the Windows machine has no package in the library.
	missing, err := f.st.SoftwareMissing(ctx, ReportFilter{ScopeUserID: f.scopedUser}, "Google Chrome", "Google LLC")
	if err != nil {
		t.Fatal(err)
	}
	if len(missing) != 1 || missing[0].DeviceID != f.mineAgentID {
		t.Fatalf("missing = %+v", missing)
	}
	// nginx is on every Linux machine that reports: nothing is missing, and
	// the other tenant's machine is never seen.
	if missing, err = f.st.SoftwareMissing(ctx, ReportFilter{ScopeUserID: f.scopedUser}, "nginx", "nginx"); err != nil || len(missing) != 0 {
		t.Fatalf("nginx missing = %+v, %v", missing, err)
	}
	if missing, err = f.st.SoftwareMissing(ctx, ReportFilter{}, "Google Chrome", "Google LLC"); err != nil || len(missing) != 2 {
		t.Fatalf("unscoped: %+v, %v", missing, err)
	}
}

func TestPackageScanDueIntegration(t *testing.T) {
	f := newSoftwareFixture(t)
	ctx := f.ctx
	due, err := f.st.PackageScanDue(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !containsStr(due, f.mac) || !containsStr(due, f.win) {
		t.Fatalf("never-scanned devices are due: %v", due)
	}
	if err := f.st.RecordPackageScanUnavailable(ctx, f.mac, "Homebrew is not installed"); err != nil {
		t.Fatal(err)
	}
	due, _ = f.st.PackageScanDue(ctx, 3600e9)
	if containsStr(due, f.mac) {
		t.Fatal("a device scanned just now is due again")
	}
	if err := f.st.ForgetPackageScan(ctx, f.mac); err != nil {
		t.Fatal(err)
	}
	if due, _ = f.st.PackageScanDue(ctx, 3600e9); !containsStr(due, f.mac) {
		t.Fatal("a forgotten scan is not due")
	}
}

// One device's Software tab: its packages with the state of each update, and
// the library's packages for its system that it does not have.
func TestDeviceSoftwareIntegration(t *testing.T) {
	f := newSoftwareFixture(t)
	ctx := f.ctx
	got, err := f.st.DeviceSoftware(ctx, f.win)
	if err != nil {
		t.Fatal(err)
	}
	if got.OS != "windows" || got.ScannedAt != nil || len(got.Packages) != 0 {
		t.Fatalf("before a scan: %+v", got)
	}
	if err := f.st.ReplaceDevicePackages(ctx, f.win, "windows", []DevicePackage{
		{Manager: "winget", PackageID: "Google.Chrome", Name: "Google Chrome", InstalledVersion: "159.0", AvailableVersion: "160.0"},
		{Manager: "winget", PackageID: "7zip.7zip", Name: "7-Zip", InstalledVersion: "23.01"},
	}); err != nil {
		t.Fatal(err)
	}
	for _, p := range []LibraryPackage{
		{Name: "Mozilla Firefox", Publisher: "Mozilla", OS: "windows", Manager: "winget", PackageID: "Mozilla.Firefox"},
		{Name: "Firefox", Publisher: "Mozilla", OS: "darwin", Manager: "brew-cask", PackageID: "firefox"},
		// The device has this package under the name 7-Zip.
		{Name: "7-Zip 23.01 (x64)", Publisher: "Igor Pavlov", OS: "windows", Manager: "winget", PackageID: "7zip.7zip"},
	} {
		if err := f.st.SetLibraryPackage(ctx, p, "tester"); err != nil {
			t.Fatal(err)
		}
	}
	got, err = f.st.DeviceSoftware(ctx, f.win)
	if err != nil {
		t.Fatal(err)
	}
	if got.ScannedAt == nil || len(got.Packages) != 2 || got.Packages[0].Name != "7-Zip" {
		t.Fatalf("after a scan: %+v", got)
	}
	chrome := got.Packages[1]
	if chrome.Identifier != "app:winget:Google.Chrome" || chrome.UpdateStatus != "missing" || chrome.AvailableVersion != "160.0" {
		t.Fatalf("chrome = %+v", chrome)
	}
	if got.Packages[0].UpdateStatus != "" {
		t.Fatalf("an up-to-date package has an update status: %+v", got.Packages[0])
	}
	// Chrome came from the scan into the library, and the device has it; the
	// Mac's Firefox is for another system. Only Windows Firefox is offered.
	if len(got.Installable) != 1 || got.Installable[0].PackageID != "Mozilla.Firefox" {
		t.Fatalf("installable = %+v", got.Installable)
	}

	// Approving the update for this device shows on its row.
	ids, err := f.st.AppPatchesFor(ctx, f.win, []string{"app:winget:Google.Chrome", "app:winget:7zip.7zip", "KB1"})
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 1 || ids["app:winget:Google.Chrome"] == "" {
		t.Fatalf("app patches = %v", ids)
	}
	if _, err := f.st.SetApproval(ctx, ids["app:winget:Google.Chrome"], models.ScopeAgent, f.win, "approve", "manual", "tester"); err != nil {
		t.Fatal(err)
	}
	if got, _ = f.st.DeviceSoftware(ctx, f.win); got.Packages[1].UpdateStatus != models.PatchStatusApproved {
		t.Fatalf("after approval: %+v", got.Packages[1])
	}
	// Another device's update is not this device's.
	if ids, _ := f.st.AppPatchesFor(ctx, f.mac, []string{"app:winget:Google.Chrome"}); len(ids) != 0 {
		t.Fatalf("mac got %v", ids)
	}
}
