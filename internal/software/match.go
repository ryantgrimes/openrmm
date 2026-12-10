package software

import "strings"

// InventoryEntry is one application in a device's software inventory.
type InventoryEntry struct {
	Name    string
	Version string
}

// MatchInventory gives each package the name the device's software inventory
// lists it under, so that the catalog can say how that entry is updated. A
// package matches an entry of the same name, or of one of its aliases, case
// ignored. A name winget cut short matches the entries it begins, and when
// several do, the one at the package's version; a name still not narrowed to
// one entry is left unmatched rather than guessed. An unmatched package keeps
// the manager's own name.
func MatchInventory(pkgs []Package, inv []InventoryEntry) []Package {
	byName := map[string][]InventoryEntry{}
	for _, e := range inv {
		k := strings.ToLower(strings.TrimSpace(e.Name))
		byName[k] = append(byName[k], e)
	}
	out := make([]Package, len(pkgs))
	for i, p := range pkgs {
		out[i] = p
		if name, ok := matchOne(p, inv, byName); ok {
			out[i].Name = name
		}
	}
	return out
}

func matchOne(p Package, inv []InventoryEntry, byName map[string][]InventoryEntry) (string, bool) {
	for _, n := range append([]string{p.Name}, p.Aliases...) {
		if es := byName[strings.ToLower(strings.TrimSpace(n))]; len(es) > 0 {
			return es[0].Name, true
		}
	}
	prefix, cut := truncatedName(p.Name)
	if !cut || strings.TrimSpace(prefix) == "" {
		return "", false
	}
	prefix = strings.ToLower(prefix)
	var candidates []InventoryEntry
	seen := map[string]bool{}
	for _, e := range inv {
		k := strings.ToLower(e.Name)
		if strings.HasPrefix(k, prefix) && !seen[k] {
			seen[k] = true
			candidates = append(candidates, e)
		}
	}
	if len(candidates) == 1 {
		return candidates[0].Name, true
	}
	var atVersion []InventoryEntry
	for _, e := range candidates {
		if p.Version != "" && e.Version == p.Version {
			atVersion = append(atVersion, e)
		}
	}
	if len(atVersion) == 1 {
		return atVersion[0].Name, true
	}
	return "", false
}
