package inventory

import "pig/internal/pigstyparam"

// ClusterSettings contains only display-safe settings from all.vars and
// group.vars. Host overrides stay on the corresponding instance.
type ClusterSettings map[string]clusterSetting

type clusterSetting struct {
	depth int
	Text  string
}

// The CMDB does not enumerate the APP and MONGO declarations supported by
// the static Inventory reader. Accept only their known keys.
func parameterModule(key string) string {
	switch key {
	case "apps", "app":
		return "app"
	case "mongo_cluster", "mongo_seq", "mongo_pgurl":
		return "mongo"
	}
	return pigstyparam.Lookup(key).Module
}

// Each key replaces the complete earlier value, including lists, mappings
// and explicit nulls. Never expand defaults or cross an opaque vars block.
func groupSettings(module string, scopes []map[string]*Value) ClusterSettings {
	if module == "" {
		return nil
	}
	settings := make(ClusterSettings)
	for depth, scope := range scopes {
		if scope == nil {
			clear(settings)
			continue
		}
		for key, value := range scope {
			if parameterModule(key) == module {
				settings[key] = clusterSetting{depth, settingText(key, value)}
			}
		}
	}
	return settings
}

// Merge combines declarations for the same logical cluster. A more specific
// declaration wins over an inherited one. Peers have no implicit precedence.
func (s ClusterSettings) Merge(other ClusterSettings) {
	for key, next := range other {
		current, ok := s[key]
		switch {
		case !ok || next.depth > current.depth:
			s[key] = next
		case next.depth == current.depth && next.Text != current.Text:
			s[key] = clusterSetting{current.depth, "?"}
		}
	}
}
