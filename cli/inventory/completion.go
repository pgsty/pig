package inventorycli

import (
	"slices"
	"strings"

	"pig/internal/config"
	"pig/internal/output"
	"pig/inventory"
)

// Complete exposes only literal cluster labels and unambiguous selector keys.
// No scalar values or dynamic inventory output are used for edit suggestions.
func Complete(source config.InventorySourceDescriptor, summary bool, prefix string) []string {
	var names []string
	if summary {
		names = SummaryModuleNames()
	}
	if source.Type == config.InventorySourceStaticYAML && !source.Symlink {
		if doc, fail := loadStaticInventory(source.Path, output.CodeInventoryListInvalidArgs); fail == nil {
			if summary {
				for name, modules := range clusterModules(doc) {
					if inventory.ValidSummarySelector(name) && clusterOwner(modules) != "" {
						names = append(names, name)
					}
				}
			} else {
				names = selectorNames(doc, prefix)
			}
		}
	}
	names = slices.DeleteFunc(names, func(n string) bool { return !strings.HasPrefix(n, prefix) })
	slices.Sort(names)
	return slices.Compact(names)
}

func selectorNames(doc *inventory.Document, prefix string) []string {
	var names []string
	parent := ""
	paths := []inventory.Path{nil, inventory.Keys("all", "children")}
	if i := strings.LastIndexByte(prefix, '.'); i >= 0 {
		parent = prefix[:i+1]
		path, err := inventory.ParseSelector(doc, prefix[:i])
		if err != nil || len(path) == 0 || !inventory.ValidSummarySelector(prefix[:i]) {
			return nil
		}
		paths = []inventory.Path{path}
	} else if _, ok := doc.Lookup(inventory.Keys("all", "vars")); ok {
		names = append(names, "vars")
	}
	for _, path := range paths {
		v, ok := doc.Lookup(path)
		if !ok {
			continue
		}
		for _, entry := range v.Mapping {
			key, ok := entry.Key.Value.(string)
			if !ok || !inventory.ValidSummarySelector(key) || strings.Contains(key, ".") {
				continue
			}
			name := parent + key
			if resolved, err := inventory.ParseSelector(doc, name); err == nil && slices.Equal(resolved, entry.Path) {
				names = append(names, name)
			}
		}
	}
	return names
}

// Only suggest a unique spelling one edit away. Never select it implicitly.
func suggestSummaryName(arg string, index map[string][]string) string {
	names := SummaryModuleNames()
	for name, modules := range index {
		if inventory.ValidSummarySelector(name) && clusterOwner(modules) != "" {
			names = append(names, name)
		}
	}
	var match string
	for _, name := range names {
		if !oneLabelEdit(strings.ToLower(arg), strings.ToLower(name)) {
			continue
		}
		if match != "" && match != name {
			return ""
		}
		match = name
	}
	return match
}

// Summary labels are ASCII. Accept a missing, extra, changed or swapped letter.
func oneLabelEdit(a, b string) bool {
	if len(a) > len(b) {
		a, b = b, a
	}
	if len(b)-len(a) > 1 {
		return false
	}
	for len(a) > 0 && a[0] == b[0] {
		a, b = a[1:], b[1:]
	}
	if len(a) == 0 {
		return true
	}
	if len(a) != len(b) {
		return a == b[1:]
	}
	return a[1:] == b[1:] || len(a) > 1 && a[0] == b[1] && a[1] == b[0] && a[2:] == b[2:]
}
