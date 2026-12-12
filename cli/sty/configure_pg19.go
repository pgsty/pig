package sty

import (
	"fmt"
	"slices"
	"strings"
	"unicode"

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

func (s pgScope) apply(m *inventory.Mutation) error {
	if s.rewrite != nil {
		if err := m.Set(s.rewrite.Path, s.major); err != nil {
			return err
		}
	}
	if s.vars != nil && s.major == 19 {
		// Read the current declarations after the versioned package aliases were updated.
		vars, ok := m.Document().Lookup(s.vars.Path)
		if !ok {
			return fmt.Errorf("%s: %w", s.vars.Path, inventory.ErrPathNotFound)
		}
		return prunePG19Vars(m, vars)
	}
	return nil
}

func prunePG19Vars(m *inventory.Mutation, vars *inventory.Value) error {
	for _, entry := range vars.Mapping {
		value := &entry.Value
		var err error
		switch entry.Key.Value {
		case "repo_packages", "repo_extra_packages", "pg_packages", "pg_extensions", "node_packages", "node_default_packages":
			err = prunePG19Items(m, value, true)
		case "pg_libs":
			err = prunePG19Libraries(m, value)
		case "pg_parameters":
			libs, _ := value.LookupKey("shared_preload_libraries")
			err = prunePG19Libraries(m, libs)
		case "pg_default_extensions":
			err = prunePG19Items(m, value, false)
		case "pg_databases":
			for _, db := range value.Sequence {
				if exts, ok := db.LookupKey("extensions"); ok {
					if err := prunePG19Items(m, exts, false); err != nil {
						return err
					}
				}
			}
		}
		if err != nil {
			return err
		}
	}
	return nil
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

func unavailablePG19Extension(name string) bool { return name == "timescaledb" }

func prunePG19Libraries(m *inventory.Mutation, value *inventory.Value) error {
	text := literalString(value)
	quote := ""
	if len(text) >= 2 && text[0] == '\'' && text[len(text)-1] == '\'' {
		text, quote = text[1:len(text)-1], "'"
	}
	parts := strings.Split(text, ",")
	kept := slices.DeleteFunc(parts, func(part string) bool {
		name := strings.Trim(strings.TrimSpace(part), `"`)
		return unavailablePG19Extension(strings.TrimPrefix(name, "$libdir/"))
	})
	if len(kept) == len(parts) {
		return nil
	}
	return m.Set(value.Path, quote+strings.TrimSpace(strings.Join(kept, ","))+quote)
}

func prunePG19Items(m *inventory.Mutation, list *inventory.Value, packages bool) error {
	// Delete backwards so the remaining items keep their original indices.
	for _, item := range slices.Backward(list.Sequence) {
		name := &item
		if field, ok := item.LookupKey("name"); ok && !packages {
			name = field
		}
		before := literalString(name)
		after := before
		if packages {
			after = pg19Packages(before)
		} else if unavailablePG19Extension(before) {
			after = ""
		}
		var err error
		switch {
		case after == before:
			continue
		case after == "":
			err = m.Delete(item.Path)
		default:
			err = m.Set(item.Path, after)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

var pg19PackageVersion = strings.NewReplacer("${pg_version}", "19", "$v", "19")

func pg19Packages(text string) string {
	// Pigsty accepts comma- or whitespace-separated packages in each YAML item.
	words := strings.FieldsFunc(text, func(r rune) bool { return r == ',' || unicode.IsSpace(r) })
	kept := words[:0]
	changed := false
	for _, word := range words {
		name := strings.TrimPrefix(pg19PackageVersion.Replace(word), "postgresql-19-")
		name = strings.TrimSuffix(name, "_19")
		switch {
		case unavailablePG19Extension(name) || name == "timescaledb-tsl":
			changed = true
			continue
		case word == "pgsql-time" || word == "pgsql-olap":
			// Pigsty's per-major groups contain only packages built for PG 19.
			word, changed = "pg19-"+strings.TrimPrefix(word, "pgsql-"), true
		}
		kept = append(kept, word)
	}
	if !changed {
		return text
	}
	return strings.Join(kept, " ")
}
