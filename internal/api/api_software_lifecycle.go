package api

import (
	"errors"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/p1ngu/rmm/internal/models"
	"github.com/p1ngu/rmm/internal/patches"
	"github.com/p1ngu/rmm/internal/software"
	"github.com/p1ngu/rmm/internal/store"
)

// Software lifecycle endpoints (docs/27-software-lifecycle.md): how each
// application is kept current, the package library that says how it is
// installed, and installing it on the devices that lack it.

// SetSoftware wires the software service (cmd/server). Without it the
// lifecycle endpoints answer 503.
func (s *Server) SetSoftware(sw *software.Service) { s.software = sw }

func (s *Server) softwareRoutes(r chi.Router) {
	r.With(s.requirePermission(models.PermReportsView)).Get("/software/library", s.getSoftwareLibrary)
	r.With(s.requirePermission(models.PermReportsView)).Get("/software/missing", s.listSoftwareMissing)
	// The library decides what an install runs, so changing it takes the same
	// permission as deciding which patches are installed.
	r.With(s.requirePermission(models.PermPatchesManage)).Put("/software/library", s.putSoftwareLibrary)
	r.With(s.requirePermission(models.PermPatchesManage)).Delete("/software/library", s.deleteSoftwareLibrary)
	r.With(s.requirePermission(models.PermPatchesManage)).Post("/software/scan", s.scanSoftware)
	r.With(s.requirePermission(models.PermJobsCreate)).Post("/software/install", s.installSoftware)
	// One device's Software tab.
	r.With(s.requirePermission(models.PermDevicesView)).Get("/devices/{id}/software", s.getDeviceSoftware)
	// Updating from the device is approving its update there and installing it
	// now, which is what installing patches on a device already takes.
	r.With(s.requirePermission(models.PermPatchesManage)).Post("/devices/{id}/software/update", s.updateDeviceSoftware)
	r.With(s.requirePermission(models.PermJobsCreate)).Post("/devices/{id}/software/install", s.installDeviceSoftware)
}

func (s *Server) softwareReady(w http.ResponseWriter) bool {
	if s.software == nil {
		writeErr(w, http.StatusServiceUnavailable, "software lifecycle is not enabled on this server")
		return false
	}
	return true
}

func (s *Server) getSoftwareLibrary(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	name := strings.TrimSpace(q.Get("name"))
	if name == "" {
		writeErr(w, http.StatusBadRequest, "name is required")
		return
	}
	pkgs, err := s.store.LibraryFor(r.Context(), name, strings.TrimSpace(q.Get("publisher")))
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"packages": pkgs})
}

func (s *Server) listSoftwareMissing(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	name := strings.TrimSpace(q.Get("name"))
	if name == "" {
		writeErr(w, http.StatusBadRequest, "name is required")
		return
	}
	f, ok := s.checkedReportFilter(w, r)
	if !ok {
		return
	}
	rows, err := s.store.SoftwareMissing(r.Context(), f, name, strings.TrimSpace(q.Get("publisher")))
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"devices": rows})
}

func (s *Server) putSoftwareLibrary(w http.ResponseWriter, r *http.Request) {
	var in store.LibraryPackage
	if err := decode(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid body")
		return
	}
	in.Name, in.Publisher = strings.TrimSpace(in.Name), strings.TrimSpace(in.Publisher)
	in.Manager, in.PackageID = strings.TrimSpace(in.Manager), strings.TrimSpace(in.PackageID)
	if in.Name == "" {
		writeErr(w, http.StatusBadRequest, "name is required")
		return
	}
	if software.ManagerOS(in.Manager) == "" || in.Manager == software.ManagerMSStore {
		writeErr(w, http.StatusBadRequest, "manager must be winget, brew-cask, apt or dnf")
		return
	}
	in.OS = software.ManagerOS(in.Manager)
	if !software.ValidPackageID(in.Manager, in.PackageID) {
		writeErr(w, http.StatusBadRequest, "package_id is not a valid "+in.Manager+" package id")
		return
	}
	if err := s.store.SetLibraryPackage(r.Context(), in, actorOf(r)); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	_ = s.store.AddAudit(r.Context(), actorOf(r), "software.library.set", in.Name, alertAuditDetail(map[string]any{
		"publisher": in.Publisher, "os": in.OS, "manager": in.Manager, "package_id": in.PackageID}))
	pkgs, err := s.store.LibraryFor(r.Context(), in.Name, in.Publisher)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"packages": pkgs})
}

func (s *Server) deleteSoftwareLibrary(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	name, publisher, goos := strings.TrimSpace(q.Get("name")), strings.TrimSpace(q.Get("publisher")), q.Get("os")
	if name == "" || goos == "" {
		writeErr(w, http.StatusBadRequest, "name and os are required")
		return
	}
	if err := s.store.DeleteLibraryPackage(r.Context(), name, publisher, goos); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	_ = s.store.AddAudit(r.Context(), actorOf(r), "software.library.delete", name, alertAuditDetail(map[string]any{"publisher": publisher, "os": goos}))
	w.WriteHeader(http.StatusNoContent)
}

// inScopeDevices keeps the requested devices the caller may act on. An id the
// caller cannot see is refused as a whole rather than dropped, so a request
// never quietly does less than it asked.
func (s *Server) inScopeDevices(w http.ResponseWriter, r *http.Request, ids []string) ([]string, bool) {
	if len(ids) == 0 {
		writeErr(w, http.StatusBadRequest, "device_ids is required")
		return nil, false
	}
	if len(ids) > 500 {
		writeErr(w, http.StatusBadRequest, "at most 500 devices at once")
		return nil, false
	}
	set, scoped, err := s.scopedAgentSet(r)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return nil, false
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if seen[id] {
			continue
		}
		seen[id] = true
		if scoped && !set[id] {
			writeErr(w, http.StatusForbidden, "a device is outside your access scope")
			return nil, false
		}
		if _, err := s.store.GetAgent(r.Context(), id); err != nil {
			writeErr(w, http.StatusNotFound, "device not found: "+id)
			return nil, false
		}
		out = append(out, id)
	}
	return out, true
}

func (s *Server) scanSoftware(w http.ResponseWriter, r *http.Request) {
	if !s.softwareReady(w) {
		return
	}
	var in struct {
		DeviceIDs []string `json:"device_ids"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid body")
		return
	}
	ids, ok := s.inScopeDevices(w, r, in.DeviceIDs)
	if !ok {
		return
	}
	started, failed := 0, map[string]string{}
	for _, id := range ids {
		if _, err := s.software.Scan(r.Context(), id); err != nil {
			failed[id] = err.Error()
			continue
		}
		started++
	}
	_ = s.store.AddAudit(r.Context(), actorOf(r), "software.scan", "", alertAuditDetail(map[string]any{"devices": len(ids), "started": started}))
	writeJSON(w, http.StatusAccepted, map[string]any{"started": started, "failed": failed})
}

func (s *Server) installSoftware(w http.ResponseWriter, r *http.Request) {
	if !s.softwareReady(w) {
		return
	}
	var in struct {
		Name      string   `json:"name"`
		Publisher string   `json:"publisher"`
		DeviceIDs []string `json:"device_ids"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid body")
		return
	}
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" {
		writeErr(w, http.StatusBadRequest, "name is required")
		return
	}
	ids, ok := s.inScopeDevices(w, r, in.DeviceIDs)
	if !ok {
		return
	}
	plan, err := s.software.ProposeInstall(r.Context(), in.Name, strings.TrimSpace(in.Publisher), ids, actorOf(r))
	if err != nil {
		if errors.Is(err, software.ErrNoPackage) {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeErr(w, httpStatusFor(err), err.Error())
		return
	}
	_ = s.store.AddAudit(r.Context(), actorOf(r), "software.install.propose", in.Name, alertAuditDetail(map[string]any{
		"publisher": in.Publisher, "devices": len(ids), "jobs": plan.Jobs, "unsupported": len(plan.Unsupported)}))
	writeJSON(w, http.StatusCreated, plan)
}

func (s *Server) getDeviceSoftware(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if !s.requireAgent(w, r, id) {
		return
	}
	out, err := s.store.DeviceSoftware(r.Context(), id)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	// What can be installed is shown only to those who could install it.
	if !hasPermission(r, models.PermJobsCreate) {
		out.Installable = []store.LibraryPackage{}
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) updateDeviceSoftware(w http.ResponseWriter, r *http.Request) {
	if !s.softwareReady(w) {
		return
	}
	id := chi.URLParam(r, "id")
	if !s.requireAgent(w, r, id) {
		return
	}
	var in struct {
		Identifiers []string `json:"identifiers"`
	}
	if err := decode(r, &in); err != nil || len(in.Identifiers) == 0 || len(in.Identifiers) > 200 {
		writeErr(w, http.StatusBadRequest, "identifiers: between 1 and 200 application updates")
		return
	}
	for _, ident := range in.Identifiers {
		if _, _, ok := software.ParseAppPatchIdentifier(ident); !ok {
			writeErr(w, http.StatusBadRequest, "not an application update: "+ident)
			return
		}
	}
	patchIDs, err := s.store.AppPatchesFor(r.Context(), id, in.Identifiers)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	for _, ident := range in.Identifiers {
		if patchIDs[ident] == "" {
			writeErr(w, http.StatusNotFound, "no update is offered on this device for "+ident)
			return
		}
	}
	for _, ident := range in.Identifiers {
		if _, err := s.store.SetApproval(r.Context(), patchIDs[ident], models.ScopeAgent, id, "approve", "manual", actorOf(r)); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
	}
	err = s.patches.DispatchInstall(r.Context(), id, in.Identifiers)
	if errors.Is(err, patches.ErrNoApproved) {
		writeErr(w, http.StatusConflict, "these updates are already being installed")
		return
	}
	if err != nil {
		writeErr(w, httpStatusFor(err), err.Error())
		return
	}
	_ = s.store.AddAudit(r.Context(), actorOf(r), "software.update", id, alertAuditDetail(map[string]any{
		"hostname": s.deviceHostname(r, id), "identifiers": in.Identifiers}))
	writeJSON(w, http.StatusAccepted, map[string]any{"status": "updating", "identifiers": in.Identifiers})
}

func (s *Server) installDeviceSoftware(w http.ResponseWriter, r *http.Request) {
	if !s.softwareReady(w) {
		return
	}
	id := chi.URLParam(r, "id")
	if !s.requireAgent(w, r, id) {
		return
	}
	var in struct {
		Manager   string `json:"manager"`
		PackageID string `json:"package_id"`
		Name      string `json:"name"`
		RunNow    bool   `json:"run_now"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid body")
		return
	}
	in.Manager, in.PackageID, in.Name = strings.TrimSpace(in.Manager), strings.TrimSpace(in.PackageID), strings.TrimSpace(in.Name)
	if !software.ValidPackageID(in.Manager, in.PackageID) {
		writeErr(w, http.StatusBadRequest, "package_id is not a valid "+in.Manager+" package id")
		return
	}
	// As for any job: approval is skipped only where the instance allows it
	// and this person may.
	require := !(in.RunNow && s.mayRunUnapproved(r))
	job, err := s.software.InstallOnDevice(r.Context(), id, in.Manager, in.PackageID, in.Name, actorOf(r), require)
	if errors.Is(err, software.ErrNotForDevice) {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if err != nil {
		writeErr(w, httpStatusFor(err), err.Error())
		return
	}
	_ = s.store.AddAudit(r.Context(), actorOf(r), "software.install", id, alertAuditDetail(map[string]any{
		"hostname": s.deviceHostname(r, id), "manager": in.Manager, "package_id": in.PackageID, "job": job.ID, "requires_approval": require}))
	writeJSON(w, http.StatusCreated, job)
}

// deviceHostname names a device in an audit detail that carries more than the
// name (deviceAuditLabel is the detail itself).
func (s *Server) deviceHostname(r *http.Request, agentID string) string {
	if a, err := s.store.GetAgent(r.Context(), agentID); err == nil && a != nil {
		return a.Hostname
	}
	return ""
}
