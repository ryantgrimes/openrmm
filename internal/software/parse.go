package software

import (
	"encoding/json"
	"strings"
	"unicode/utf8"
)

// Package is one installed application as a package manager reports it.
type Package struct {
	Manager   string
	ID        string
	Name      string   // the manager's display name; winget may cut it short with "…"
	Aliases   []string // other names it may be listed under (a cask's application bundles)
	Version   string
	Available string // a newer version the manager offers; empty when current or unknown
	// SelfUpdating is set for a Homebrew cask whose application updates itself:
	// Homebrew does not offer updates for it, and none are needed.
	SelfUpdating bool
}

// ScanResult is a package scan read back from a job's output.
type ScanResult struct {
	Packages []Package
	// Unavailable says why no package manager could be read on the device, for
	// example that winget or Homebrew is not installed. Empty when one was read.
	Unavailable string
}

// splitSections cuts script output at the section markers.
func splitSections(out string) map[string]string {
	out = strings.ReplaceAll(out, "\r\n", "\n")
	sections := map[string]string{}
	name := ""
	var b strings.Builder
	flush := func() {
		if name != "" {
			sections[name] = b.String()
		}
		b.Reset()
	}
	for _, line := range strings.Split(out, "\n") {
		// A console progress spinner redraws its line with carriage returns;
		// what is left on screen is the text after the last one.
		if i := strings.LastIndexByte(line, '\r'); i >= 0 {
			line = line[i+1:]
		}
		if rest, ok := strings.CutPrefix(line, sectionMarker); ok {
			flush()
			name = strings.TrimSpace(rest)
			continue
		}
		b.WriteString(line)
		b.WriteByte('\n')
	}
	flush()
	return sections
}

// ParseScan reads the output of ScanScript.
func ParseScan(goos, out string) ScanResult {
	sec := splitSections(out)
	if u, ok := sec["unavailable"]; ok {
		return ScanResult{Unavailable: strings.TrimSpace(u)}
	}
	var pkgs []Package
	switch goos {
	case "windows":
		pkgs = parseWinget(sec["winget-export"], sec["winget-list"])
	case "darwin":
		pkgs = parseBrewCasks(sec["brew-casks"], sec["brew-outdated"])
	case "linux":
		if d, ok := sec["dpkg"]; ok {
			pkgs = parseTabbed(ManagerApt, d, parseAptUpgradable(sec["apt-upgradable"]))
		} else if r, ok := sec["rpm"]; ok {
			pkgs = parseTabbed(ManagerDnf, r, parseDnfUpdates(sec["dnf-updates"]))
		}
	}
	return ScanResult{Packages: pkgs}
}

// ---- Windows ----

type wingetRow struct{ name, id, version, available, source string }

// parseWingetList reads the table `winget list` prints. Its columns are placed
// by the header, and are found from where each header word starts. A value too
// wide for its column ends in "…".
func parseWingetList(text string) []wingetRow {
	lines := strings.Split(text, "\n")
	sep := -1
	for i, l := range lines {
		t := strings.TrimSpace(l)
		if len(t) >= 10 && strings.Trim(t, "-") == "" && i > 0 {
			sep = i
			break
		}
	}
	if sep < 0 {
		return nil
	}
	header := []rune(lines[sep-1])
	var starts []int
	for i, r := range header {
		if r != ' ' && (i == 0 || header[i-1] == ' ') {
			starts = append(starts, i)
		}
	}
	if len(starts) < 3 {
		return nil
	}
	names := make([]string, len(starts))
	for i, s := range starts {
		end := len(header)
		if i+1 < len(starts) {
			end = starts[i+1]
		}
		names[i] = strings.ToLower(strings.TrimSpace(string(header[s:end])))
	}
	// English headers name their columns; any other language is read by
	// position: name, id, version, then available (when any update is offered)
	// and source.
	col := map[string]int{"name": 0, "id": 1, "version": 2, "available": -1, "source": -1}
	english := false
	for _, n := range names {
		english = english || n == "source"
	}
	if english {
		for i, n := range names {
			if _, ok := col[n]; ok {
				col[n] = i
			}
		}
	} else {
		switch len(starts) {
		case 4:
			col["source"] = 3
		case 5:
			col["available"], col["source"] = 3, 4
		}
	}
	field := func(row []rune, c int) string {
		if c < 0 || c >= len(starts) || starts[c] >= len(row) {
			return ""
		}
		end := len(row)
		if c+1 < len(starts) && starts[c+1] < end {
			end = starts[c+1]
		}
		return strings.TrimSpace(string(row[starts[c]:end]))
	}
	var rows []wingetRow
	for _, l := range lines[sep+1:] {
		row := []rune(strings.TrimRight(l, " "))
		if len(row) == 0 {
			continue
		}
		r := wingetRow{
			name: field(row, col["name"]), id: field(row, col["id"]), version: field(row, col["version"]),
			available: field(row, col["available"]), source: strings.ToLower(field(row, col["source"])),
		}
		if r.id == "" || r.source == "" {
			continue // not from a source: winget knows it is installed, not how to update it
		}
		rows = append(rows, r)
	}
	return rows
}

type wingetExport struct {
	Sources []struct {
		Packages []struct {
			PackageIdentifier string
			Version           string
		}
		SourceDetails struct{ Name string }
	}
}

// parseWinget joins `winget list`, which names packages, to `winget export`,
// which gives their ids in full: an id the table cut short is completed from
// the export.
func parseWinget(exportJSON, list string) []Package {
	full := map[string][]string{} // source -> ids
	exportJSON = strings.TrimPrefix(strings.TrimSpace(exportJSON), "\uFEFF")
	var ex wingetExport
	if exportJSON != "" && json.Unmarshal([]byte(exportJSON), &ex) == nil {
		for _, s := range ex.Sources {
			src := strings.ToLower(s.SourceDetails.Name)
			for _, p := range s.Packages {
				full[src] = append(full[src], p.PackageIdentifier)
			}
		}
	}
	var out []Package
	seen := map[string]bool{}
	for _, r := range parseWingetList(list) {
		manager := ""
		switch r.source {
		case "winget":
			manager = ManagerWinget
		case "msstore":
			manager = ManagerMSStore
		default:
			continue
		}
		id := r.id
		if prefix, cut := strings.CutSuffix(id, "…"); cut {
			id = ""
			for _, f := range full[r.source] {
				if strings.HasPrefix(f, prefix) {
					if id != "" {
						id = "" // two candidates: not one we can name
						break
					}
					id = f
				}
			}
			if id == "" {
				continue
			}
		}
		if seen[manager+"\x00"+id] {
			continue
		}
		seen[manager+"\x00"+id] = true
		out = append(out, Package{Manager: manager, ID: id, Name: r.name, Version: r.version, Available: r.available})
	}
	return out
}

// ---- macOS ----

type brewCaskInfo struct {
	Casks []struct {
		Token       string            `json:"token"`
		Name        []string          `json:"name"`
		Version     string            `json:"version"`
		Installed   string            `json:"installed"`
		AutoUpdates bool              `json:"auto_updates"`
		Artifacts   []json.RawMessage `json:"artifacts"`
	} `json:"casks"`
}

type brewOutdated struct {
	Casks []struct {
		Name           string `json:"name"`
		CurrentVersion string `json:"current_version"`
	} `json:"casks"`
}

func parseBrewCasks(infoJSON, outdatedJSON string) []Package {
	var info brewCaskInfo
	if json.Unmarshal([]byte(strings.TrimSpace(infoJSON)), &info) != nil {
		return nil
	}
	latest := map[string]string{}
	var od brewOutdated
	if json.Unmarshal([]byte(strings.TrimSpace(outdatedJSON)), &od) == nil {
		for _, c := range od.Casks {
			latest[c.Name] = c.CurrentVersion
		}
	}
	var out []Package
	for _, c := range info.Casks {
		if c.Token == "" {
			continue
		}
		apps := caskApps(c.Artifacts)
		p := Package{Manager: ManagerBrewCask, ID: c.Token, Version: c.Installed, Available: latest[c.Token], SelfUpdating: c.AutoUpdates}
		switch {
		case len(apps) > 0:
			p.Name, p.Aliases = apps[0], apps[1:]
		case len(c.Name) > 0:
			p.Name = c.Name[0]
		default:
			p.Name = c.Token
		}
		if len(c.Name) > 0 && c.Name[0] != p.Name {
			p.Aliases = append(p.Aliases, c.Name[0])
		}
		out = append(out, p)
	}
	return out
}

// caskApps lists the application bundles a cask installs, by the name macOS
// shows them under: "Google Chrome.app" is "Google Chrome". A bundle installed
// under another name gives it as a target.
func caskApps(artifacts []json.RawMessage) []string {
	var names []string
	for _, raw := range artifacts {
		var a map[string][]json.RawMessage
		if json.Unmarshal(raw, &a) != nil {
			continue
		}
		for _, v := range a["app"] {
			var s string
			if json.Unmarshal(v, &s) == nil {
				names = append(names, strings.TrimSuffix(lastPathPart(s), ".app"))
				continue
			}
			var t struct {
				Target string `json:"target"`
			}
			if json.Unmarshal(v, &t) == nil && t.Target != "" {
				// The target replaces the source name given before it.
				if len(names) > 0 {
					names = names[:len(names)-1]
				}
				names = append(names, strings.TrimSuffix(lastPathPart(t.Target), ".app"))
			}
		}
	}
	return names
}

func lastPathPart(p string) string {
	if i := strings.LastIndexByte(p, '/'); i >= 0 {
		return p[i+1:]
	}
	return p
}

// ---- Linux ----

func parseTabbed(manager, text string, available map[string]string) []Package {
	var out []Package
	for _, l := range strings.Split(text, "\n") {
		name, version, ok := strings.Cut(strings.TrimSpace(l), "\t")
		if !ok || name == "" {
			continue
		}
		out = append(out, Package{Manager: manager, ID: name, Name: name, Version: version, Available: available[name]})
	}
	return out
}

// parseAptUpgradable reads `apt list --upgradable`:
// "curl/jammy-updates 7.81.0-1ubuntu1.16 amd64 [upgradable from: 7.81.0-1ubuntu1.15]".
func parseAptUpgradable(text string) map[string]string {
	out := map[string]string{}
	for _, l := range strings.Split(text, "\n") {
		f := strings.Fields(l)
		if len(f) < 2 || !strings.Contains(f[0], "/") {
			continue
		}
		name, _, _ := strings.Cut(f[0], "/")
		out[name] = f[1]
	}
	return out
}

// parseDnfUpdates reads `dnf check-update`: "curl.x86_64  7.76.1-29.el9  baseos".
// The architecture suffix is removed: rpm names the package without it.
func parseDnfUpdates(text string) map[string]string {
	out := map[string]string{}
	for _, l := range strings.Split(text, "\n") {
		f := strings.Fields(l)
		if len(f) != 3 || strings.HasPrefix(l, " ") {
			continue
		}
		name := f[0]
		if i := strings.LastIndexByte(name, '.'); i > 0 {
			name = name[:i]
		}
		out[name] = f[1]
	}
	return out
}

// ---- Results ----

// Result is the outcome of installing or updating one package.
type Result struct {
	Identifier string // AppPatchIdentifier(manager, id)
	OK         bool
	Detail     string
}

// ParseResults reads the result lines of UpdateScript and InstallScript. A
// package the output does not mention is missing from the result, and so is
// reported by the caller as failed: a job that stopped part way has not done
// what it did not report.
func ParseResults(out string) []Result {
	var res []Result
	for _, l := range strings.Split(strings.ReplaceAll(out, "\r\n", "\n"), "\n") {
		rest, ok := strings.CutPrefix(l, resultMarker)
		if !ok {
			continue
		}
		parts := strings.SplitN(rest, "\t", 3)
		if len(parts) < 2 {
			continue
		}
		r := Result{Identifier: parts[0], OK: parts[1] == "ok"}
		if len(parts) == 3 {
			r.Detail = strings.TrimSpace(parts[2])
		}
		res = append(res, r)
	}
	return res
}

// truncatedName reports whether a winget name was cut short, and the part kept.
func truncatedName(name string) (string, bool) {
	prefix, cut := strings.CutSuffix(name, "…")
	if !cut && strings.HasSuffix(name, "...") && utf8.RuneCountInString(name) > 3 {
		return strings.TrimSuffix(name, "..."), true
	}
	return prefix, cut
}
