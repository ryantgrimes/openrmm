package store

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// The device view's Software tab (docs/27-software-lifecycle.md): one device's
// packages, where its updates stand, and what could be installed on it.

// DeviceSoftwarePackage is one package a scan found on a device, with the
// state of its update when one is offered.
type DeviceSoftwarePackage struct {
	DevicePackage
	// Identifier is the patch an update is tracked under (app:manager:id).
	Identifier string `json:"identifier"`
	// UpdateStatus is that patch's state on this device: missing, approved,
	// installing, installed, failed, declined; empty when no update is offered.
	UpdateStatus string `json:"update_status,omitempty"`
	UpdateError  string `json:"update_error,omitempty"`
}

// DeviceSoftware is what the Software tab of one device shows.
type DeviceSoftware struct {
	OS          string                  `json:"os"`
	ScannedAt   *time.Time              `json:"scanned_at,omitempty"`
	Unavailable string                  `json:"unavailable,omitempty"`
	Scanning    bool                    `json:"scanning"`
	Packages    []DeviceSoftwarePackage `json:"packages"`
	// Installable is the library's packages for this device's system that are
	// not in its inventory.
	Installable []LibraryPackage `json:"installable"`
}

// DeviceSoftware reads one device's package scan and what it lacks. The
// caller has already checked the device is in scope.
func (s *Store) DeviceSoftware(ctx context.Context, agentID string) (*DeviceSoftware, error) {
	out := &DeviceSoftware{Packages: []DeviceSoftwarePackage{}, Installable: []LibraryPackage{}}
	if err := s.pool.QueryRow(ctx, `SELECT os FROM agents WHERE id=$1`, agentID).Scan(&out.OS); err != nil {
		return nil, err
	}
	var scanned time.Time
	var unavailable string
	err := s.pool.QueryRow(ctx, `SELECT scanned_at, unavailable FROM device_package_scans WHERE agent_id=$1`, agentID).Scan(&scanned, &unavailable)
	if err == nil {
		out.ScannedAt, out.Unavailable = &scanned, unavailable
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	if err := s.pool.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM software_jobs sj JOIN jobs j ON j.id=sj.job_id
		               WHERE sj.agent_id=$1 AND sj.kind='scan' AND j.status IN ('pending','sent','running'))`,
		agentID).Scan(&out.Scanning); err != nil {
		return nil, err
	}

	rows, err := s.pool.Query(ctx, `
		SELECT dp.manager, dp.package_id, dp.name, dp.installed_version, dp.available_version,
		       COALESCE(ap.status,''), COALESCE(ap.error,'')
		FROM device_packages dp
		LEFT JOIN patches p ON p.identifier = 'app:' || dp.manager || ':' || dp.package_id
		LEFT JOIN agent_patches ap ON ap.patch_id = p.id AND ap.agent_id = dp.agent_id
		WHERE dp.agent_id=$1
		ORDER BY lower(dp.name), dp.manager, dp.package_id`, agentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var p DeviceSoftwarePackage
		if err := rows.Scan(&p.Manager, &p.PackageID, &p.Name, &p.InstalledVersion, &p.AvailableVersion, &p.UpdateStatus, &p.UpdateError); err != nil {
			return nil, err
		}
		p.Identifier = "app:" + p.Manager + ":" + p.PackageID
		out.Packages = append(out.Packages, p)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	names, _, err := s.DeviceInventoryEntries(ctx, agentID)
	if err != nil {
		return nil, err
	}
	// A device has an application when its inventory names it, or when its
	// package manager has the package under another name.
	have := make(map[string]bool, len(names)+len(out.Packages))
	for _, n := range names {
		have[strings.ToLower(n)] = true
	}
	for _, p := range out.Packages {
		have["\x00"+p.Manager+"\x00"+strings.ToLower(p.PackageID)] = true
	}
	lib, err := s.pool.Query(ctx, `
		SELECT name, publisher, os, manager, package_id, source, updated_by, updated_at
		FROM software_packages WHERE os=$1 ORDER BY lower(name), publisher`, out.OS)
	if err != nil {
		return nil, err
	}
	defer lib.Close()
	for lib.Next() {
		var p LibraryPackage
		if err := lib.Scan(&p.Name, &p.Publisher, &p.OS, &p.Manager, &p.PackageID, &p.Source, &p.UpdatedBy, &p.UpdatedAt); err != nil {
			return nil, err
		}
		if !have[strings.ToLower(p.Name)] && !have["\x00"+p.Manager+"\x00"+strings.ToLower(p.PackageID)] {
			out.Installable = append(out.Installable, p)
		}
	}
	return out, lib.Err()
}

// AppPatchesFor returns the device's application update patches among the
// given identifiers, by identifier, with the patch id an approval needs.
func (s *Store) AppPatchesFor(ctx context.Context, agentID string, identifiers []string) (map[string]string, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT p.identifier, p.id FROM agent_patches ap JOIN patches p ON p.id=ap.patch_id
		WHERE ap.agent_id=$1 AND p.identifier = ANY($2) AND p.identifier LIKE 'app:%'`, agentID, identifiers)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var ident, id string
		if err := rows.Scan(&ident, &id); err != nil {
			return nil, err
		}
		out[ident] = id
	}
	return out, rows.Err()
}
