package inventory

import "pig/internal/pigstyparam"

// ClusterSettings contains only display-safe settings from all.vars and
// group.vars. Host overrides stay on the corresponding instance.
type ClusterSettings map[string]clusterSetting

type clusterSetting struct {
	depth    int
	Text     string
	Expanded bool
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
func groupSettings(view instanceView, scopes []map[string]*Value) ClusterSettings {
	if view.module == "" {
		return nil
	}
	settings := make(ClusterSettings)
	for depth, scope := range scopes {
		if scope == nil {
			clear(settings)
			continue
		}
		for key, value := range scope {
			if parameterModule(key) != view.module {
				continue
			}
			// A single app or mount has already been selected from this map.
			// Its sibling count describes the whole module.
			if view.byName && (key == "juice_instances" || key == "apps") {
				continue
			}
			settings[key] = clusterSetting{
				depth:    depth,
				Text:     settingText(key, value, view.byName),
				Expanded: view.byName && (namedObjects(key) || key == "infra_portal"),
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
			current.Text = "?"
			s[key] = current
		}
	}
}
