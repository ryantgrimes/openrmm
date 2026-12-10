package store

import (
	"context"
	"sort"
	"strings"
	"time"
)

// ===================== Software catalog =====================
//
// The fleet seen from the software side: one row per application, with the
// devices and the versions it is installed on. The software report answers
// "what is on these machines"; this answers "where is this application, and
// on which versions", which is the question behind keeping a fleet current —
// one application on several versions is one that some machines stopped
// updating.
//
// Like the reports it is computed from the latest inventory snapshot and
// constrained to the caller's access scope by the same ReportFilter, so the
// console screen, the REST endpoints and the AI tool cannot disagree about
// what a principal may see.

// softwarePublisherExpr is the publisher of one software entry as the catalog
// groups and shows it.
//
// A macOS agent reports the code-signing identity — "Developer ID Application:
// Google LLC (EQHXZ8M8AV)" — where a Windows agent reports "Google LLC". Left
// alone, one application installed on both is two rows, each undercounting it.
// The identity's role prefix and team id are removed here, in the database, so
// that devices are counted per application after the two have been made equal:
// counting first and merging afterwards would count a device twice whenever it
// reported the same application under both spellings.
//
// For a bundle that is not signed the same agent has no identity to report and
// passes on what system_profiler says of where the bundle came from: the word
// "unknown". That is the absence of a publisher, not the name of one, and it is
// read as such. Kept, it would be a vendor called "unknown" owning every
// unsigned bundle in the fleet, and an application whose Windows installer
// named no publisher would be a different row from its unsigned build on a Mac.
const softwarePublisherExpr = `COALESCE(NULLIF(btrim(regexp_replace(regexp_replace(
		COALESCE(sw->>'manufacturer', sw->>'publisher', sw->>'vendor', ''),
		'^(Developer ID Application|Apple Development|Apple Distribution|3rd Party Mac Developer Application|Mac Developer): ', ''),
		'\s+\([A-Z0-9]{10}\)$', '')), 'unknown'), '')`

const softwareNameExpr = `btrim(COALESCE(sw->>'name',''))`

// softwareInstallsFrom is every software entry of every in-scope device. It
// exposes sw (the entry) beside the aliases ReportFilter.where expects.
const softwareInstallsFrom = `
	FROM inventory inv
	JOIN agents a ON a.id = inv.agent_id` + reportJoins + `
	CROSS JOIN LATERAL jsonb_array_elements(
		CASE WHEN jsonb_typeof(inv.data->'software')='array'
		     THEN inv.data->'software' ELSE '[]'::jsonb END) AS sw`

// SoftwareVersion is one version of an application and how many devices run it.
type SoftwareVersion struct {
	Version string `json:"version"`
	Devices int    `json:"devices"`
}

// SoftwareApp is one application across the in-scope fleet.
type SoftwareApp struct {
	Name      string `json:"name"`
	Publisher string `json:"publisher"`
	// Kind is SoftwareApplication or SoftwareComponent (see softwareKind).
	Kind string `json:"kind"`
	// Devices is how many distinct devices have it, whatever the version. It is
	// not the sum of Versions: a device holding two versions counts once here.
	Devices int `json:"devices"`
	// OS lists the agent OS values (windows, darwin, linux) it was found on.
	OS []string `json:"os"`
	// Versions is ordered highest first (see compareVersions).
	Versions []SoftwareVersion `json:"versions"`
	// Channels says how it is kept current: the package managers that manage it
	// on the devices that have it, from their last package scans (see
	// store_packages.go). Empty when no package manager knows it.
	Channels []SoftwareChannel `json:"channels,omitempty"`
	// Outdated is how many devices a package manager offers a newer version to.
	Outdated int `json:"outdated,omitempty"`
	// InstallableOn lists the OSes the package library can install it on.
	InstallableOn []string `json:"installable_on,omitempty"`
}

// SoftwareCoverage says how much of the fleet a catalog was built from. A
// device that has not sent an inventory contributes no rows, and a catalog that
// did not say so would read as "nothing is installed there".
type SoftwareCoverage struct {
	Devices   int `json:"devices"`   // devices in scope
	Reporting int `json:"reporting"` // of those, the ones whose inventory lists software
}

// SoftwareCatalogResult is the catalog of one scope.
type SoftwareCatalogResult struct {
	Apps     []SoftwareApp
	Coverage SoftwareCoverage
}

// softwareGroup is one row of the catalog query: the devices that have an
// entry on one OS, either at one version or (Total) at any version.
type softwareGroup struct {
	OS, Name, Publisher, Version string
	Total                        bool
	Devices                      int
}

// SoftwareCatalog returns every application and component of the in-scope
// fleet, most widely installed first.
func (s *Store) SoftwareCatalog(ctx context.Context, f ReportFilter) (SoftwareCatalogResult, error) {
	var out SoftwareCatalogResult
	where, args := f.where()

	// Two groupings in one pass: per version, and per entry across versions.
	// The second cannot be derived from the first, because a device with two
	// versions of one application would be added twice.
	q := `
		WITH installs AS (
			SELECT a.id AS agent_id, a.os AS os,
			       ` + softwareNameExpr + ` AS name,
			       btrim(COALESCE(sw->>'version','')) AS version,
			       ` + softwarePublisherExpr + ` AS publisher` +
		softwareInstallsFrom + where + `
		)
		SELECT os, name, publisher, COALESCE(version,''), GROUPING(version) = 1, count(DISTINCT agent_id)
		FROM installs
		WHERE name <> ''
		GROUP BY GROUPING SETS ((os, name, publisher, version), (os, name, publisher))`
	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	var groups []softwareGroup
	for rows.Next() {
		var g softwareGroup
		if err := rows.Scan(&g.OS, &g.Name, &g.Publisher, &g.Version, &g.Total, &g.Devices); err != nil {
			return out, err
		}
		groups = append(groups, g)
	}
	if err := rows.Err(); err != nil {
		return out, err
	}
	out.Apps = buildSoftwareCatalog(groups)

	// Counted from the agent list, not from inventory: the devices that have
	// reported nothing are exactly the ones this number exists to reveal.
	coverage := `
		SELECT count(*),
		       count(*) FILTER (WHERE CASE WHEN jsonb_typeof(inv.data->'software')='array'
		                                   THEN jsonb_array_length(inv.data->'software') > 0
		                                   ELSE false END)
		FROM agents a` + reportJoins + `
		LEFT JOIN inventory inv ON inv.agent_id = a.id` + where
	if err := s.pool.QueryRow(ctx, coverage, args...).Scan(&out.Coverage.Devices, &out.Coverage.Reporting); err != nil {
		return out, err
	}
	if err := s.attachLifecycle(ctx, f, out.Apps); err != nil {
		return out, err
	}
	return out, nil
}

// buildSoftwareCatalog turns the query's groups into catalog rows: it
// classifies each entry and joins what one application reported from several
// operating systems.
//
// Adding the per-OS device counts is exact, because a device has one OS and so
// appears in one of them. An entry that is an application on one OS and a
// component on another stays two rows; the alternative is to let one platform's
// plumbing ride into the application list on another's name.
func buildSoftwareCatalog(groups []softwareGroup) []SoftwareApp {
	type key struct{ name, publisher, kind string }
	type acc struct {
		devices  int
		os       map[string]bool
		versions map[string]int
	}
	apps := map[key]*acc{}
	for _, g := range groups {
		k := key{g.Name, g.Publisher, softwareKind(g.OS, g.Name, g.Publisher)}
		a := apps[k]
		if a == nil {
			a = &acc{os: map[string]bool{}, versions: map[string]int{}}
			apps[k] = a
		}
		if g.Total {
			a.devices += g.Devices
			a.os[g.OS] = true
		} else {
			a.versions[g.Version] += g.Devices
		}
	}

	out := make([]SoftwareApp, 0, len(apps))
	for k, a := range apps {
		app := SoftwareApp{Name: k.name, Publisher: k.publisher, Kind: k.kind, Devices: a.devices,
			OS: make([]string, 0, len(a.os)), Versions: make([]SoftwareVersion, 0, len(a.versions))}
		for os := range a.os {
			app.OS = append(app.OS, os)
		}
		sort.Strings(app.OS)
		for version, devices := range a.versions {
			app.Versions = append(app.Versions, SoftwareVersion{Version: version, Devices: devices})
		}
		sort.Slice(app.Versions, func(i, j int) bool {
			return compareVersions(app.Versions[i].Version, app.Versions[j].Version) > 0
		})
		out = append(out, app)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Devices != b.Devices {
			return a.Devices > b.Devices
		}
		if la, lb := strings.ToLower(a.Name), strings.ToLower(b.Name); la != lb {
			return la < lb
		}
		if a.Name != b.Name {
			return a.Name < b.Name
		}
		if a.Publisher != b.Publisher {
			return a.Publisher < b.Publisher
		}
		return a.Kind < b.Kind
	})
	return out
}

// KnownVersions is how many distinct versions the entry is installed at, not
// counting installs that reported none. Two or more means the fleet has drifted
// apart on it; an entry some machines report without a version has not.
func (a SoftwareApp) KnownVersions() int {
	n := 0
	for _, v := range a.Versions {
		if v.Version != "" {
			n++
		}
	}
	return n
}

// SoftwareQuery narrows a catalog that has already been built. Its zero value
// keeps everything.
//
// It runs in Go, after the database has counted. Every count belongs to one
// entry, so leaving entries out cannot change one — and the REST endpoint and
// the AI tool then share a single rule for what "the applications" are instead
// of each keeping its own.
type SoftwareQuery struct {
	// Kind keeps SoftwareApplication or SoftwareComponent; "" keeps both.
	Kind string
	// Match keeps entries whose name or publisher contains it, whatever the case.
	Match string
	// MultipleVersions keeps only what is installed at two or more versions.
	MultipleVersions bool
}

// Filter returns the entries the query keeps, in the order they came.
func (q SoftwareQuery) Filter(apps []SoftwareApp) []SoftwareApp {
	match := strings.ToLower(strings.TrimSpace(q.Match))
	out := make([]SoftwareApp, 0, len(apps))
	for _, app := range apps {
		switch {
		case q.Kind != "" && app.Kind != q.Kind:
		case q.MultipleVersions && app.KnownVersions() < 2:
		case match != "" && !strings.Contains(strings.ToLower(app.Name), match) &&
			!strings.Contains(strings.ToLower(app.Publisher), match):
		default:
			out = append(out, app)
		}
	}
	return out
}

// SoftwareKindCounts counts a catalog's entries by kind. Both kinds are always
// present, so a reader can tell "there are none" from "nobody counted".
func SoftwareKindCounts(apps []SoftwareApp) map[string]int {
	counts := map[string]int{SoftwareApplication: 0, SoftwareComponent: 0}
	for _, app := range apps {
		counts[app.Kind]++
	}
	return counts
}

// SoftwareInstall is one device that has an application, at one version. A
// device holding two versions of it appears twice.
type SoftwareInstall struct {
	DeviceID    string `json:"device_id"`
	Hostname    string `json:"hostname"`
	Description string `json:"description"`
	OS          string `json:"os"`
	Status      string `json:"status"`
	Publisher   string `json:"publisher"`
	Version     string `json:"version"`
	Client      string `json:"client"`
	Site        string `json:"site"`
	Department  string `json:"department"`
	// CollectedAt is when the device last sent the inventory this row is read
	// from. An offline device keeps its last snapshot, so an old time here means
	// the row describes the machine as it was then.
	CollectedAt *time.Time `json:"collected_at"`
	// Manager and PackageID name the package manager that manages it on this
	// device, and Available the newer version it offers; empty when none does.
	Manager   string `json:"manager,omitempty"`
	PackageID string `json:"package_id,omitempty"`
	Available string `json:"available,omitempty"`
}

// SoftwareRef names what SoftwareInstalls looks up.
type SoftwareRef struct {
	// Name is the entry's name exactly as the catalog returned it. The catalog
	// keeps "Claude" and "claude" apart, so the lookup does too.
	Name string
	// Publisher is the entry's publisher as the catalog returned it, which is
	// already normalized. nil accepts any publisher: a caller that knows only a
	// name can still ask, and each row says which publisher it came from.
	Publisher *string
	// Kind keeps the devices on which the entry is of this kind; "" keeps all.
	// A catalog row is one kind, so passing the row's kind is what makes the
	// list here add up to the count shown there when the same name is an
	// application on one operating system and a component on another.
	Kind string
}

// SoftwareInstalls returns the in-scope devices that have a catalog entry.
func (s *Store) SoftwareInstalls(ctx context.Context, f ReportFilter, ref SoftwareRef) ([]SoftwareInstall, error) {
	where, args := f.where()
	args = append(args, ref.Name)
	match := softwareNameExpr + ` = $` + itoa(len(args))
	if ref.Publisher != nil {
		args = append(args, *ref.Publisher)
		match += ` AND ` + softwarePublisherExpr + ` = $` + itoa(len(args))
	}
	if where == "" {
		where = " WHERE " + match
	} else {
		where += " AND " + match
	}
	// DISTINCT: an agent may list one entry twice (the 32- and 64-bit registry
	// views of Windows both name it), which is one install to a reader.
	q := `
		SELECT DISTINCT a.id, a.hostname, a.description, a.os, a.status,
		       ` + softwarePublisherExpr + ` AS publisher,
		       btrim(COALESCE(sw->>'version','')) AS version,
		       COALESCE(cl.name,''), COALESCE(s.name,''), COALESCE(g.name,''), inv.collected_at` +
		softwareInstallsFrom + where + `
		ORDER BY a.hostname, publisher, version, a.id`
	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SoftwareInstall{}
	for rows.Next() {
		var r SoftwareInstall
		if err := rows.Scan(&r.DeviceID, &r.Hostname, &r.Description, &r.OS, &r.Status, &r.Publisher, &r.Version,
			&r.Client, &r.Site, &r.Department, &r.CollectedAt); err != nil {
			return nil, err
		}
		// The kind is a function of the device's OS, which only Go knows how to
		// read (softwareKind), so it is applied to the rows rather than in SQL.
		if ref.Kind != "" && softwareKind(r.OS, ref.Name, r.Publisher) != ref.Kind {
			continue
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, s.attachInstallPackages(ctx, ref.Name, out)
}
