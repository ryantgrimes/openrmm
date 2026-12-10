package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// ===================== Software lifecycle =====================
//
// What each device's package managers report (device_packages), the package
// that installs an application on each OS (software_packages, "the library"),
// and the jobs the server ran to read or change them (software_jobs). See
// internal/software and docs/27-software-lifecycle.md.

// Patch identifiers of application updates start with this; see
// software.AppPatchPrefix, which cannot be imported here.
const appPatchPrefix = "app:"

// Managers whose updates are applied as application patches.
var appPatchManagers = []string{"winget", "brew-cask"}

// DevicePackage is one package a device's package manager reported.
type DevicePackage struct {
	Manager          string `json:"manager"`
	PackageID        string `json:"package_id"`
	Name             string `json:"name"`
	InstalledVersion string `json:"installed_version"`
	AvailableVersion string `json:"available_version"`
	SelfUpdating     bool   `json:"self_updating,omitempty"`
}

// RecordSoftwareJob remembers that a job was started to scan, update or install
// packages, so that its result can be read when it arrives.
func (s *Store) RecordSoftwareJob(ctx context.Context, jobID, agentID, kind string, identifiers []string) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO software_jobs (job_id, agent_id, kind, identifiers) VALUES ($1,$2,$3,$4)
		ON CONFLICT (job_id) DO NOTHING`, jobID, agentID, kind, emptyToArr(identifiers))
	return err
}

// SoftwareJob returns what a software job was started for; found is false for
// any other job.
func (s *Store) SoftwareJob(ctx context.Context, jobID string) (kind string, identifiers []string, found bool, err error) {
	err = s.pool.QueryRow(ctx, `SELECT kind, identifiers FROM software_jobs WHERE job_id=$1`, jobID).Scan(&kind, &identifiers)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil, false, nil
	}
	return kind, identifiers, err == nil, err
}

// SoftwareJobSince reports whether the device had a software job of this kind
// for this identifier since the given time.
func (s *Store) SoftwareJobSince(ctx context.Context, agentID, kind, identifier string, since time.Time) (bool, error) {
	var found bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM software_jobs
		WHERE agent_id=$1 AND kind=$2 AND $3 = ANY(identifiers) AND created_at >= $4)`,
		agentID, kind, identifier, since).Scan(&found)
	return found, err
}

// SetAppPatchStatus sets the state of one application update on one device,
// with the text that goes with it.
func (s *Store) SetAppPatchStatus(ctx context.Context, agentID, identifier, status, detail string) error {
	_, err := s.pool.Exec(ctx, `UPDATE agent_patches ap SET status=$3, error=$4
		FROM patches p WHERE p.id=ap.patch_id AND ap.agent_id=$1 AND p.identifier=$2`,
		agentID, identifier, status, detail)
	return err
}

// DeviceInventoryEntries is the device's software inventory as name/version pairs.
func (s *Store) DeviceInventoryEntries(ctx context.Context, agentID string) (names, versions []string, err error) {
	rows, err := s.pool.Query(ctx, `
		SELECT `+softwareNameExpr+`, btrim(COALESCE(sw->>'version',''))
		FROM inventory inv
		CROSS JOIN LATERAL jsonb_array_elements(
			CASE WHEN jsonb_typeof(inv.data->'software')='array' THEN inv.data->'software' ELSE '[]'::jsonb END) AS sw
		WHERE inv.agent_id=$1`, agentID)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var n, v string
		if err := rows.Scan(&n, &v); err != nil {
			return nil, nil, err
		}
		if n != "" {
			names, versions = append(names, n), append(versions, v)
		}
	}
	return names, versions, rows.Err()
}

// RecordPackageScanUnavailable notes that a scan could not read any package
// manager on the device, keeping what earlier scans found.
func (s *Store) RecordPackageScanUnavailable(ctx context.Context, agentID, reason string) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO device_package_scans (agent_id, scanned_at, unavailable) VALUES ($1, now(), $2)
		ON CONFLICT (agent_id) DO UPDATE SET scanned_at=now(), unavailable=EXCLUDED.unavailable`, agentID, reason)
	return err
}

// ReplaceDevicePackages stores a device's package scan. In one transaction it
// replaces the device's packages, records the application updates offered as
// patches (classification "application"), so that patch approval, policies and
// maintenance windows apply to them as to any patch, withdraws the application
// patches the device no longer needs, and learns the library entries the scan
// revealed: which package installs an application the catalog lists.
func (s *Store) ReplaceDevicePackages(ctx context.Context, agentID, goos string, pkgs []DevicePackage) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `DELETE FROM device_packages WHERE agent_id=$1`, agentID); err != nil {
		return err
	}
	seenPatch := []string{}
	for _, p := range pkgs {
		if _, err := tx.Exec(ctx, `INSERT INTO device_packages (agent_id, manager, package_id, name, installed_version, available_version)
			VALUES ($1,$2,$3,$4,$5,$6) ON CONFLICT (agent_id, manager, package_id) DO NOTHING`,
			agentID, p.Manager, p.PackageID, p.Name, p.InstalledVersion, p.AvailableVersion); err != nil {
			return err
		}
		if p.AvailableVersion == "" || !containsStr(appPatchManagers, p.Manager) {
			continue
		}
		// One patch row is shared by every device the update is offered to, and
		// each is on its own version: the title names the application, and the
		// versions stay with each device's row.
		title := p.Name
		var patchID string
		if err := tx.QueryRow(ctx, `
			INSERT INTO patches (id, os, identifier, title, classification, first_seen, last_seen)
			VALUES ($1,$2,$3,$4,'application', now(), now())
			ON CONFLICT (os, identifier) DO UPDATE SET title=EXCLUDED.title, classification='application', last_seen=now()
			RETURNING id`, newID(), goos, appPatchPrefix+p.Manager+":"+p.PackageID, title).Scan(&patchID); err != nil {
			return err
		}
		seenPatch = append(seenPatch, patchID)
		if _, err := tx.Exec(ctx, `
			INSERT INTO agent_patches (agent_id, patch_id, status, available_version, detected_at)
			VALUES ($1,$2,`+decisionStatusSQL+`,$3, now())
			ON CONFLICT (agent_id, patch_id) DO UPDATE SET
			    available_version=EXCLUDED.available_version,
			    status = CASE WHEN agent_patches.status IN ('missing','installed','installing') THEN EXCLUDED.status
			                  ELSE agent_patches.status END,
			    detected_at = now(), error=''`, agentID, patchID, p.AvailableVersion); err != nil {
			return err
		}
	}
	// An application update the device no longer needs was applied, here or by
	// the application itself.
	if _, err := tx.Exec(ctx, `DELETE FROM agent_patches ap USING patches p
		WHERE ap.agent_id=$1 AND p.id=ap.patch_id AND p.identifier LIKE 'app:%' AND ap.patch_id <> ALL($2)`,
		agentID, seenPatch); err != nil {
		return err
	}
	// Learn the library from what is installed: the package that put each
	// catalog entry on this device installs it on others of the same OS. A
	// package chosen by hand is never replaced by one learned here. Only
	// winget and Homebrew packages are learned: those are applications. An apt
	// or dnf package is usually a part of the system (a library, a tool), and
	// learning them filled the install list of a Linux device with hundreds of
	// them; one can still be chosen by hand. The Microsoft Store's are not
	// learned because a job cannot install them.
	if _, err := tx.Exec(ctx, `
		INSERT INTO software_packages (id, name, publisher, os, manager, package_id, source)
		SELECT DISTINCT ON (dp.name, e.publisher) gen_random_uuid(), dp.name, e.publisher, $2, dp.manager, dp.package_id, 'scan'
		FROM device_packages dp
		JOIN (
			SELECT `+softwareNameExpr+` AS name, `+softwarePublisherExpr+` AS publisher
			FROM inventory inv
			CROSS JOIN LATERAL jsonb_array_elements(
				CASE WHEN jsonb_typeof(inv.data->'software')='array' THEN inv.data->'software' ELSE '[]'::jsonb END) AS sw
			WHERE inv.agent_id=$1
		) e ON e.name = dp.name
		WHERE dp.agent_id=$1 AND dp.manager IN ('winget','brew-cask')
		ORDER BY dp.name, e.publisher, dp.manager, dp.package_id
		ON CONFLICT (name, publisher, os) DO UPDATE SET manager=EXCLUDED.manager, package_id=EXCLUDED.package_id, updated_at=now()
		WHERE software_packages.source='scan'`, agentID, goos); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO device_package_scans (agent_id, scanned_at, unavailable) VALUES ($1, now(), '')
		ON CONFLICT (agent_id) DO UPDATE SET scanned_at=now(), unavailable=''`, agentID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func containsStr(xs []string, v string) bool {
	for _, x := range xs {
		if x == v {
			return true
		}
	}
	return false
}

// ForgetPackageScan makes a device due for a package scan at the next
// opportunity: after an update or an install, what its managers say has changed.
func (s *Store) ForgetPackageScan(ctx context.Context, agentID string) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM device_package_scans WHERE agent_id=$1`, agentID)
	return err
}

// PackageScanDue lists the devices whose last package scan is older than
// interval, or which have none, and that have no scan already under way.
func (s *Store) PackageScanDue(ctx context.Context, interval time.Duration) ([]string, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT a.id FROM agents a
		LEFT JOIN device_package_scans ps ON ps.agent_id = a.id
		WHERE a.status <> 'revoked' AND a.os IN ('windows','darwin','linux')
		  AND (ps.scanned_at IS NULL OR ps.scanned_at < now() - make_interval(secs => $1))
		  AND NOT EXISTS (
			SELECT 1 FROM software_jobs sj JOIN jobs j ON j.id = sj.job_id
			WHERE sj.agent_id = a.id AND sj.kind = 'scan' AND j.status IN ('pending','sent','running')
			  AND sj.created_at > now() - interval '1 day')`, interval.Seconds())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// ===================== Library =====================

// LibraryPackage is the package that installs a catalog entry on one OS.
type LibraryPackage struct {
	Name      string    `json:"name"`
	Publisher string    `json:"publisher"`
	OS        string    `json:"os"`
	Manager   string    `json:"manager"`
	PackageID string    `json:"package_id"`
	Source    string    `json:"source"` // scan | manual
	UpdatedBy string    `json:"updated_by,omitempty"`
	UpdatedAt time.Time `json:"updated_at"`
}

// LibraryFor returns the packages that install one catalog entry, by OS.
func (s *Store) LibraryFor(ctx context.Context, name, publisher string) ([]LibraryPackage, error) {
	rows, err := s.pool.Query(ctx, `SELECT name, publisher, os, manager, package_id, source, updated_by, updated_at
		FROM software_packages WHERE name=$1 AND publisher=$2 ORDER BY os`, name, publisher)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []LibraryPackage{}
	for rows.Next() {
		var p LibraryPackage
		if err := rows.Scan(&p.Name, &p.Publisher, &p.OS, &p.Manager, &p.PackageID, &p.Source, &p.UpdatedBy, &p.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// SetLibraryPackage chooses by hand the package that installs a catalog entry
// on one OS; a package scan never replaces it.
func (s *Store) SetLibraryPackage(ctx context.Context, p LibraryPackage, actor string) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO software_packages (id, name, publisher, os, manager, package_id, source, updated_by)
		VALUES ($1,$2,$3,$4,$5,$6,'manual',$7)
		ON CONFLICT (name, publisher, os) DO UPDATE SET manager=EXCLUDED.manager, package_id=EXCLUDED.package_id,
		    source='manual', updated_by=EXCLUDED.updated_by, updated_at=now()`,
		newID(), p.Name, p.Publisher, p.OS, p.Manager, p.PackageID, actor)
	return err
}

// DeleteLibraryPackage forgets how a catalog entry is installed on one OS. A
// later scan may learn it again.
func (s *Store) DeleteLibraryPackage(ctx context.Context, name, publisher, goos string) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM software_packages WHERE name=$1 AND publisher=$2 AND os=$3`, name, publisher, goos)
	return err
}

// ===================== Catalog views =====================

// SoftwareChannel is one way an application is kept current across the
// devices that have it: a package manager and the package it manages.
type SoftwareChannel struct {
	Manager   string `json:"manager"`
	PackageID string `json:"package_id"`
	Devices   int    `json:"devices"`  // devices on which this manager manages the application
	Outdated  int    `json:"outdated"` // of those, the ones it offers a newer version to
	Latest    string `json:"latest,omitempty"`
	// SelfUpdating is never set from the database; reserved for managers that report it.
}

type channelKey struct{ name, publisher string }

// softwareChannels returns the package managers behind each catalog entry in
// scope, from the devices' last package scans.
func (s *Store) softwareChannels(ctx context.Context, f ReportFilter) (map[channelKey][]SoftwareChannel, error) {
	where, args := f.where()
	q := `
		WITH installs AS (
			SELECT DISTINCT a.id AS agent_id, ` + softwareNameExpr + ` AS name, ` + softwarePublisherExpr + ` AS publisher` +
		softwareInstallsFrom + where + `
		)
		SELECT i.name, i.publisher, dp.manager, dp.package_id, count(DISTINCT i.agent_id),
		       count(DISTINCT i.agent_id) FILTER (WHERE dp.available_version <> ''),
		       COALESCE(max(dp.available_version) FILTER (WHERE dp.available_version <> ''), '')
		FROM installs i
		JOIN device_packages dp ON dp.agent_id = i.agent_id AND dp.name = i.name
		GROUP BY 1, 2, 3, 4
		ORDER BY 5 DESC`
	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[channelKey][]SoftwareChannel{}
	for rows.Next() {
		var k channelKey
		var c SoftwareChannel
		if err := rows.Scan(&k.name, &k.publisher, &c.Manager, &c.PackageID, &c.Devices, &c.Outdated, &c.Latest); err != nil {
			return nil, err
		}
		out[k] = append(out[k], c)
	}
	return out, rows.Err()
}

// libraryKeys returns the catalog entries the library can install, and on which OSes.
func (s *Store) libraryKeys(ctx context.Context) (map[channelKey][]string, error) {
	rows, err := s.pool.Query(ctx, `SELECT name, publisher, os FROM software_packages ORDER BY os`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[channelKey][]string{}
	for rows.Next() {
		var k channelKey
		var goos string
		if err := rows.Scan(&k.name, &k.publisher, &goos); err != nil {
			return nil, err
		}
		out[k] = append(out[k], goos)
	}
	return out, rows.Err()
}

// attachLifecycle adds to each catalog row how it is kept current and where it
// can be installed.
func (s *Store) attachLifecycle(ctx context.Context, f ReportFilter, apps []SoftwareApp) error {
	channels, err := s.softwareChannels(ctx, f)
	if err != nil {
		return err
	}
	lib, err := s.libraryKeys(ctx)
	if err != nil {
		return err
	}
	for i := range apps {
		k := channelKey{apps[i].Name, apps[i].Publisher}
		apps[i].Channels = channels[k]
		for _, c := range apps[i].Channels {
			apps[i].Outdated += c.Outdated
		}
		apps[i].InstallableOn = lib[k]
	}
	return nil
}

// PackageScanState is what is known about a device's package scans.
type PackageScanState struct {
	ScannedAt   *time.Time `json:"scanned_at,omitempty"`
	Unavailable string     `json:"unavailable,omitempty"`
}

// SoftwareMissing returns the in-scope devices that do not have a catalog
// entry and could be given it: their OS has a package in the library for it,
// and they have reported an inventory (a device that has reported none may
// well have the application already).
func (s *Store) SoftwareMissing(ctx context.Context, f ReportFilter, name, publisher string) ([]SoftwareInstall, error) {
	where, args := f.where()
	args = append(args, name, publisher)
	n, p := itoa(len(args)-1), itoa(len(args))
	// SQL does not promise to stop at the first false condition, so the array
	// is read through CASE: an inventory whose software is not a list must not
	// reach the array functions.
	cond := `CASE WHEN jsonb_typeof(inv.data->'software')='array' THEN jsonb_array_length(inv.data->'software') > 0 ELSE false END
		AND a.status <> 'revoked'
		AND a.os IN (SELECT os FROM software_packages WHERE name=$` + n + ` AND publisher=$` + p + `)
		AND NOT EXISTS (
			SELECT 1 FROM jsonb_array_elements(CASE WHEN jsonb_typeof(inv.data->'software')='array'
				THEN inv.data->'software' ELSE '[]'::jsonb END) AS sw
			WHERE ` + softwareNameExpr + ` = $` + n + ` AND ` + softwarePublisherExpr + ` = $` + p + `)`
	if where == "" {
		where = " WHERE " + cond
	} else {
		where += " AND " + cond
	}
	q := `
		SELECT a.id, a.hostname, a.description, a.os, a.status, COALESCE(cl.name,''), COALESCE(s.name,''), COALESCE(g.name,''), inv.collected_at
		FROM inventory inv
		JOIN agents a ON a.id = inv.agent_id` + reportJoins + where + `
		ORDER BY a.hostname, a.id`
	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SoftwareInstall{}
	for rows.Next() {
		var r SoftwareInstall
		if err := rows.Scan(&r.DeviceID, &r.Hostname, &r.Description, &r.OS, &r.Status, &r.Client, &r.Site, &r.Department, &r.CollectedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// installPackageJoin attaches the device's package for the entry, if any.
func (s *Store) attachInstallPackages(ctx context.Context, name string, installs []SoftwareInstall) error {
	if len(installs) == 0 {
		return nil
	}
	ids := make([]string, len(installs))
	for i, r := range installs {
		ids[i] = r.DeviceID
	}
	rows, err := s.pool.Query(ctx, `
		SELECT dp.agent_id, dp.manager, dp.package_id, dp.available_version, COALESCE(ps.unavailable,''), ps.scanned_at
		FROM device_packages dp LEFT JOIN device_package_scans ps ON ps.agent_id = dp.agent_id
		WHERE dp.agent_id = ANY($1) AND dp.name = $2`, ids, name)
	if err != nil {
		return err
	}
	defer rows.Close()
	type pk struct{ manager, id, available string }
	by := map[string]pk{}
	for rows.Next() {
		var agent, unavailable string
		var p pk
		var at *time.Time
		if err := rows.Scan(&agent, &p.manager, &p.id, &p.available, &unavailable, &at); err != nil {
			return err
		}
		by[agent] = p
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for i := range installs {
		if p, ok := by[installs[i].DeviceID]; ok {
			installs[i].Manager, installs[i].PackageID, installs[i].Available = p.manager, p.id, p.available
		}
	}
	return nil
}
