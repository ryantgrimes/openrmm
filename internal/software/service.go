package software

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sort"
	"strings"
	"time"

	"github.com/p1ngu/rmm/internal/jobs"
	"github.com/p1ngu/rmm/internal/models"
	"github.com/p1ngu/rmm/internal/protocol"
	"github.com/p1ngu/rmm/internal/store"
)

// How often a device's package managers are asked again, and how many scans
// one scheduler pass may start, so that a fleet coming online at once is read
// over several passes rather than in one burst.
const (
	ScanInterval   = 24 * time.Hour
	maxScansPerRun = 50
	scanTimeoutSec = 900
	jobTimeoutSec  = 3600
)

// Kinds of software job.
const (
	KindScan    = "scan"
	KindUpdate  = "update"
	KindInstall = "install"
)

// ErrNoPackage is returned when the library has no package for an application
// on any of the targeted devices' operating systems.
var ErrNoPackage = errors.New("the package library has no package for this application on these devices")

// Service runs package scans, application updates and installs as jobs.
type Service struct {
	store  *store.Store
	jobs   *jobs.Service
	online func(agentID string) bool
}

// New builds the service. online reports whether an agent is connected; a scan
// is only started for one that is, so that offline devices do not collect a
// queue of scans to run when they return.
func New(st *store.Store, js *jobs.Service, online func(string) bool) *Service {
	return &Service{store: st, jobs: js, online: online}
}

// Tick starts the package scans that are due. The scheduler calls it.
func (s *Service) Tick(ctx context.Context) {
	due, err := s.store.PackageScanDue(ctx, ScanInterval)
	if err != nil {
		log.Printf("software: package scans due: %v", err)
		return
	}
	started := 0
	for _, id := range due {
		if started >= maxScansPerRun {
			return
		}
		if s.online != nil && !s.online(id) {
			continue
		}
		if _, err := s.Scan(ctx, id); err != nil {
			log.Printf("software: package scan %s: %v", id, err)
			continue
		}
		started++
	}
}

// Scan starts a package scan on one device. The scan is a fixed, read-only
// script the server wrote, so it runs without approval, as the operating-system
// patch scan does.
func (s *Service) Scan(ctx context.Context, agentID string) (*models.Job, error) {
	a, err := s.store.GetAgent(ctx, agentID)
	if err != nil {
		return nil, err
	}
	shell, script, err := ScanScript(a.OS)
	if err != nil {
		return nil, err
	}
	j, err := s.jobs.RunAutomatedWithTimeout(ctx, agentID, shell, script, "Software package scan", nil, scanTimeoutSec)
	if err != nil {
		return nil, err
	}
	if err := s.store.RecordSoftwareJob(ctx, j.ID, agentID, KindScan, nil); err != nil {
		return nil, err
	}
	return j, nil
}

// OnJobResult reads back the result of a software job. Any other job is left
// alone. The jobs service calls it once a result is stored.
func (s *Service) OnJobResult(ctx context.Context, j *models.Job, stdout string, success bool) {
	kind, idents, found, err := s.store.SoftwareJob(ctx, j.ID)
	if err != nil {
		log.Printf("software: job %s: %v", j.ID, err)
		return
	}
	if !found {
		return
	}
	switch kind {
	case KindScan:
		err = s.readScan(ctx, j.AgentID, stdout, success)
	case KindUpdate:
		err = s.readUpdate(ctx, j.AgentID, idents, stdout, true)
	case KindFix:
		// A fix reports like an update, and is never itself fixed again.
		err = s.readUpdate(ctx, j.AgentID, idents, stdout, false)
	case KindInstall:
		// What the managers say has changed; ask them again soon. Whether the
		// application is installed is read from the inventory, which the agent
		// sends on its own schedule.
		err = s.store.ForgetPackageScan(ctx, j.AgentID)
	}
	if err != nil {
		log.Printf("software: %s result %s: %v", kind, j.ID, err)
	}
}

func (s *Service) readScan(ctx context.Context, agentID, stdout string, success bool) error {
	if !success {
		return s.store.RecordPackageScanUnavailable(ctx, agentID, "the package scan did not complete")
	}
	a, err := s.store.GetAgent(ctx, agentID)
	if err != nil {
		return err
	}
	res := ParseScan(a.OS, stdout)
	if res.Unavailable != "" {
		return s.store.RecordPackageScanUnavailable(ctx, agentID, res.Unavailable)
	}
	names, versions, err := s.store.DeviceInventoryEntries(ctx, agentID)
	if err != nil {
		return err
	}
	inv := make([]InventoryEntry, len(names))
	for i := range names {
		inv[i] = InventoryEntry{Name: names[i], Version: versions[i]}
	}
	pkgs := MatchInventory(res.Packages, inv)
	rows := make([]store.DevicePackage, 0, len(pkgs))
	for _, p := range pkgs {
		available := p.Available
		if available == p.Version {
			available = ""
		}
		rows = append(rows, store.DevicePackage{Manager: p.Manager, PackageID: p.ID, Name: p.Name,
			InstalledVersion: p.Version, AvailableVersion: available, SelfUpdating: p.SelfUpdating})
	}
	return s.store.ReplaceDevicePackages(ctx, agentID, a.OS, rows)
}

func (s *Service) readUpdate(ctx context.Context, agentID string, idents []string, stdout string, fix bool) error {
	got := map[string]Result{}
	for _, r := range ParseResults(stdout) {
		got[r.Identifier] = r
	}
	msg := &protocol.PatchResultMsg{}
	for _, id := range idents {
		r, ok := got[id]
		if !ok {
			r = Result{Identifier: id, Detail: "the update job did not report this package"}
		}
		msg.Results = append(msg.Results, protocol.PatchResultItem{Identifier: id, Success: r.OK, Error: r.Detail})
	}
	if err := s.store.ApplyPatchResult(ctx, agentID, msg); err != nil {
		return err
	}
	if fix {
		for _, r := range msg.Results {
			if !r.Success {
				s.fixInstallType(ctx, agentID, r.Identifier, r.Error)
			}
		}
	}
	return s.store.ForgetPackageScan(ctx, agentID)
}

// fixFor is how long a device that had an install technology fix for a
// package gets no other for it: a fix that failed is not run over and over.
const fixFor = 30 * 24 * time.Hour

// fixInstallType runs the fix for an application update that failed on its
// install technology, when the server knows one (InstallTypeFix). It runs
// without approval: the update it applies was approved. Once per device and
// package in fixFor.
func (s *Service) fixInstallType(ctx context.Context, agentID, identifier, detail string) {
	shell, script, ok := InstallTypeFix(identifier, detail)
	if !ok {
		return
	}
	recent, err := s.store.SoftwareJobSince(ctx, agentID, KindFix, identifier, time.Now().Add(-fixFor))
	if err != nil || recent {
		if err != nil {
			log.Printf("software: install type fix %s on %s: %v", identifier, agentID, err)
		}
		return
	}
	_, pid, _ := ParseAppPatchIdentifier(identifier)
	j, err := s.jobs.RunAutomated(ctx, agentID, shell, script, "Fix install type: "+pid+" (MSI to MSIX)", nil)
	if err != nil {
		log.Printf("software: install type fix %s on %s: %v", identifier, agentID, err)
		return
	}
	if err := s.store.RecordSoftwareJob(ctx, j.ID, agentID, KindFix, []string{identifier}); err != nil {
		log.Printf("software: install type fix %s on %s: %v", identifier, agentID, err)
		return
	}
	if err := s.store.SetAppPatchStatus(ctx, agentID, identifier, models.PatchStatusInstalling, FixingInstallType); err != nil {
		log.Printf("software: install type fix %s on %s: %v", identifier, agentID, err)
	}
}

// DispatchAppUpdates applies approved application updates to one device: the
// patch service hands over the identifiers it claimed that are application
// updates, and they run as one job. The approval was given to the patch, so
// the job itself asks for none.
func (s *Service) DispatchAppUpdates(ctx context.Context, agentID string, identifiers []string) error {
	a, err := s.store.GetAgent(ctx, agentID)
	if err != nil {
		return err
	}
	var pkgs []Pkg
	var ids []string
	for _, id := range identifiers {
		m, pid, ok := ParseAppPatchIdentifier(id)
		if !ok || ManagerOS(m) != a.OS || !Updatable(m) || !ValidPackageID(m, pid) {
			continue
		}
		pkgs = append(pkgs, Pkg{Manager: m, ID: pid})
		ids = append(ids, id)
	}
	if len(pkgs) == 0 {
		return fmt.Errorf("no application updates this device can apply")
	}
	shell, script, err := UpdateScript(a.OS, pkgs)
	if err != nil {
		return err
	}
	names := make([]string, len(pkgs))
	for i, p := range pkgs {
		names[i] = p.ID
	}
	j, err := s.jobs.RunAutomatedWithTimeout(ctx, agentID, shell, script, "Update applications: "+strings.Join(names, ", "), nil, jobTimeoutSec)
	if err != nil {
		return err
	}
	return s.store.RecordSoftwareJob(ctx, j.ID, agentID, KindUpdate, ids)
}

// InstallPlan is how an install of one application would reach a set of
// devices: which of them the library has a package for, and which not.
type InstallPlan struct {
	Batches     []jobs.BatchInfo `json:"batches"`
	Jobs        int              `json:"jobs"`
	Unsupported []string         `json:"unsupported,omitempty"` // device ids whose OS has no package
}

// ProposeInstall proposes installing a catalog entry on the given devices, with
// the package the library holds for each device's OS. The jobs wait for
// approval like any proposed job, one batch per company and OS.
func (s *Service) ProposeInstall(ctx context.Context, name, publisher string, agentIDs []string, actor string) (InstallPlan, error) {
	var plan InstallPlan
	lib, err := s.store.LibraryFor(ctx, name, publisher)
	if err != nil {
		return plan, err
	}
	byOS := map[string]store.LibraryPackage{}
	for _, p := range lib {
		byOS[p.OS] = p
	}
	groups := map[string][]string{}
	for _, id := range agentIDs {
		a, err := s.store.GetAgent(ctx, id)
		if err != nil {
			return plan, err
		}
		if _, ok := byOS[a.OS]; !ok {
			plan.Unsupported = append(plan.Unsupported, id)
			continue
		}
		groups[a.OS] = append(groups[a.OS], id)
	}
	if len(groups) == 0 {
		return plan, ErrNoPackage
	}
	oses := make([]string, 0, len(groups))
	for o := range groups {
		oses = append(oses, o)
	}
	sort.Strings(oses)
	for _, goos := range oses {
		p := byOS[goos]
		shell, script, err := InstallScript(goos, []Pkg{{Manager: p.Manager, ID: p.PackageID}})
		if err != nil {
			return plan, err
		}
		batches, err := s.jobs.ProposeBulk(ctx, groups[goos], shell, script, "Install "+name+" ("+p.Manager+" "+p.PackageID+")", actor, jobTimeoutSec)
		if err != nil {
			return plan, err
		}
		for _, b := range batches {
			for _, jobID := range b.JobIDs {
				j, err := s.store.GetJob(ctx, jobID)
				if err != nil {
					return plan, err
				}
				if err := s.store.RecordSoftwareJob(ctx, jobID, j.AgentID, KindInstall, []string{AppPatchIdentifier(p.Manager, p.PackageID)}); err != nil {
					return plan, err
				}
				plan.Jobs++
			}
		}
		plan.Batches = append(plan.Batches, batches...)
	}
	return plan, nil
}

// ErrNotForDevice: the package manager does not install on this device's system.
var ErrNotForDevice = errors.New("this package manager does not install on this device's operating system")

// InstallOnDevice creates a job that installs one package on one device. It
// waits for approval unless requireApproval is false, which the API passes only
// for a person it lets skip approval, as for any job. name is what the job is
// called; the package id is used when it is empty.
func (s *Service) InstallOnDevice(ctx context.Context, agentID, manager, packageID, name, actor string, requireApproval bool) (*models.Job, error) {
	a, err := s.store.GetAgent(ctx, agentID)
	if err != nil {
		return nil, err
	}
	if manager == ManagerMSStore || ManagerOS(manager) != a.OS {
		return nil, ErrNotForDevice
	}
	shell, script, err := InstallScript(a.OS, []Pkg{{Manager: manager, ID: packageID}})
	if err != nil {
		return nil, err
	}
	if name == "" {
		name = packageID
	}
	j, err := s.jobs.Propose(ctx, agentID, shell, script, "Install "+name+" ("+manager+" "+packageID+")", actor, requireApproval, jobTimeoutSec)
	if err != nil {
		return nil, err
	}
	if err := s.store.RecordSoftwareJob(ctx, j.ID, agentID, KindInstall, []string{AppPatchIdentifier(manager, packageID)}); err != nil {
		return nil, err
	}
	return j, nil
}
