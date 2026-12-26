package sty

import (
	"slices"
	"strings"

	"pig/inventory"
)

type pgScope struct {
	vars    *inventory.Value
	kernel  string
	major   int
	rewrite *inventory.Value
}

func (s pgScope) withVars(vars *inventory.Value, kernel string, major int) pgScope {
	s.vars, s.rewrite = vars, nil
	if mode, ok := vars.LookupKey("pg_mode"); ok {
		s.kernel = literalString(mode)
	}
	if pin, ok := vars.LookupKey("pg_version"); ok {
		s.major = inventoryPGMajor(pin)
		// A dedicated kernel template may pin its major again in cluster vars.
		if kernel != "" && s.kernel == kernel && s.major != major {
			s.major, s.rewrite = major, pin
		}
	}
	return s
}

// Project the requested global major onto declarations without editing the template.
func templatePGScopes(doc *inventory.Document, kernel string, major int) []pgScope {
	inv := doc.Inventory()
	root := pgScope{major: major}
	inherited := make(map[*inventory.Group]pgScope)
	var scopes []pgScope
	for _, group := range append([]*inventory.Group{inv.All}, inv.Groups...) {
		if group == nil {
			continue
		}
		parent, ok := inherited[group]
		if !ok {
			parent = root
		}
		scope := parent.withVars(group.Vars, kernel, major)
		if group == inv.All {
			scope.major, scope.rewrite = major, nil // all.vars is set separately
			root = scope
		}
		scopes = append(scopes, scope)
		for _, child := range group.Children {
			inherited[child] = scope
		}
		for _, host := range group.Hosts {
			scopes = append(scopes, scope.withVars(&host.Vars, kernel, major))
		}
	}
	return scopes
}

func applyKernelPins(m *inventory.Mutation, scopes []pgScope) error {
	for _, scope := range scopes {
		if scope.rewrite != nil {
			if err := m.Set(scope.rewrite.Path, scope.major); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s pgScope) declaresPG() bool {
	for _, key := range []string{"pg_cluster", "pg_version", "pg_conf", "pg_packages", "pg_extensions"} {
		if _, ok := s.vars.LookupKey(key); ok {
			return true
		}
	}
	return false
}

func citusUnsupported(mode string, scopes []pgScope) bool {
	dedicated := mode == "citus" || mode == "ha/citus" || mode == "fork/citus"
	return slices.ContainsFunc(scopes, func(s pgScope) bool {
		return (dedicated || s.kernel == "citus") && s.major == 20
	})
}

func literalString(value *inventory.Value) string {
	if value == nil || value.Scalar == nil || value.Scalar.Kind != inventory.StringScalar {
		return ""
	}
	text, _ := value.Scalar.Value.(string)
	if strings.Contains(text, "{{") || strings.Contains(text, "{%") || strings.Contains(text, "{#") {
		return ""
	}
	return text
}
