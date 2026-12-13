package ops

import (
	"bytes"
	"context"
	"maps"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"time"

	"golang.org/x/sys/unix"
	"pig/cli/do"
	editor "pig/cli/inventory"
	"pig/internal/utils"
	inv "pig/inventory"
)

type declaration struct {
	key, change string
	path        inv.Path
	fields      map[string]any
	scope       inv.Path
}

func value(v *inv.Value) any {
	if v == nil {
		return nil
	}
	switch v.Kind {
	case inv.MappingValue:
		out := map[string]any{}
		for i := range v.Mapping {
			e := &v.Mapping[i]
			out[e.Path[len(e.Path)-1].Key] = value(&e.Value)
		}
		return out
	case inv.SequenceValue:
		out := []any{}
		for i := range v.Sequence {
			out = append(out, value(&v.Sequence[i]))
		}
		return out
	}
	if v.Scalar != nil {
		return v.Scalar.Value
	}
	return nil
}

func opaque(v *inv.Value) bool {
	if v == nil {
		return false
	}
	if v.Anchor != "" || v.Alias != "" || strings.Contains(scalar(v), "{{") || strings.Contains(scalar(v), "{%") {
		return true
	}
	for i := range v.Mapping {
		if opaque(&v.Mapping[i].Value) || v.Mapping[i].Key.Value == "<<" {
			return true
		}
	}
	for i := range v.Sequence {
		if opaque(&v.Sequence[i]) {
			return true
		}
	}
	return false
}

func destructive(a any) bool {
	switch o := a.(type) {
	case []any:
		for _, el := range o {
			if destructive(el) {
				return true
			}
		}
	case map[string]any:
		if roles, ok := o["roles"].([]any); ok {
			for _, role := range roles {
				if grant, ok := role.(map[string]any); ok && (grant["admin"] == false || grant["set"] == false || grant["inherit"] == false) {
					return true
				}
			}
		}
		for k, v := range o {
			if k == "state" && v != "create" && v != "present" && v != "grant" || k == "revokeconn" && v == true || destructive(v) {
				return true
			}
		}
	}
	return false
}

var sqlOption = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_@.\-]*$`)

func (r Request) validateFields() *failure {
	if !do.ValidBusinessName(r.Name, r.listKey() == "pg_users") || strings.HasPrefix(r.Name, "pg_") || slices.Contains([]string{"template0", "template1", "postgres", "replicator", "dbuser_dba", "dbuser_monitor"}, r.Name) {
		return param("invalid or protected PostgreSQL object name")
	}
	if r.Fields["expire_at"] != nil && r.Fields["expire_in"] != nil {
		return param("choose --expire-at or --expire-in")
	}
	for k, v := range r.Fields {
		switch v := v.(type) {
		case int:
			if (k == "connlimit" && v < -1) || (k == "expire_in" && v <= 0) || v > 2147483647 {
				return param("connection limit must be -1 or greater and expiry days must be positive")
			}
		case string:

			if f := literalField(k, v); f != nil {
				return f
			}
		case []string:
			seen := map[string]bool{}
			for _, s := range v {
				if seen[s] || !sqlOption.MatchString(s) || k == "roles" && !do.ValidBusinessName(s, true) || len(s) > 63 {
					return param("expected unique literal names in " + k)
				}
				seen[s] = true
			}
		}
	}
	return r.Password.validate()
}

func literalField(k, v string) *failure {
	if v == "" || strings.ContainsAny(v, "\r\n\x00") || strings.Contains(v, "{{") || strings.Contains(v, "{%") || strings.Contains(v, "{#") {
		return param("invalid literal for " + k)
	}
	switch k {
	case "comment":
	case "expire_at":
		if _, err := time.Parse("2006-01-02", v); err != nil {
			return param("use YYYY-MM-DD for --expire-at")
		}
	case "owner", "template":
		if !do.ValidBusinessName(v, k == "owner") {
			return param("invalid " + k + " identifier")
		}
	default:
		if !sqlOption.MatchString(v) {
			return param("invalid " + k + " value")
		}
	}

	return nil
}

func protected(m *machine, name string) bool {
	for _, k := range []string{"pg_dbsu", "pg_admin_username", "pg_replication_username", "pg_monitor_username", "pg_default_roles"} {
		if m.conflicts[k] || opaque(m.fields[k]) || m.str(k, "") == name {
			return true
		}
	}
	if v := m.fields["pg_default_roles"]; v != nil {
		for _, o := range v.Sequence {
			n, _ := o.LookupKey("name")
			if scalar(n) == name {
				return true
			}
		}
	} else if slices.Contains([]string{"dbrole_readonly", "dbrole_offline", "dbrole_readwrite", "dbrole_admin"}, name) {
		// The pgsql role supplies these even when the inventory omits the list.
		return true
	}
	return false
}

func (r Request) declaration(x *index, ts targets) (*declaration, *failure) {
	if f := r.validateFields(); f != nil {
		return nil, f
	}
	d := &declaration{key: r.listKey(), change: "none"}
	var list *inv.Value
	var mixed bool
	for i, t := range ts {
		m := t.machine
		if !m.businessPolicyKnown() {
			return nil, badConfig("unresolved PostgreSQL mode or PgBouncer policy")
		}
		if protected(m, r.Name) {
			return nil, conflict("protected management identity or unresolved protection setting")
		}
		v := m.fields[d.key]
		if m.conflicts[d.key] || v != nil && (v.Kind != inv.SequenceValue || v.Anchor != "" || v.Alias != "") {
			return nil, badConfig("resolve inherited or protected object lists manually")
		}
		if i == 0 {
			list = v
		} else if !reflect.DeepEqual(value(v), value(list)) {
			return nil, badConfig("members have different effective declarations")
		} else if v != nil && v.Path.String() != list.Path.String() {
			mixed = true
		}
	}

	if f := r.findObject(d, list); f != nil {
		return nil, f
	}
	for _, t := range ts {
		if (r.Password.Source != "" || d.fields["password"] != nil) && t.machine.str("pg_mode", "pgsql") == "citus" && d.fields["state"] != "absent" {
			return nil, badConfig("Citus password propagation requires a separate reviewed credential workflow")
		}
	}

	if d.change != "none" {
		if mixed {
			return nil, badConfig("choose a unique cluster-local declaration owner")
		}
		if f := d.owner(x, ts, list); f != nil {
			return nil, f
		}
	}
	return d, nil
}

func (r Request) findObject(d *declaration, list *inv.Value) *failure {
	var existing *inv.Value
	if list != nil {
		d.path = list.Path
		for i := range list.Sequence {
			obj := &list.Sequence[i]
			n, ok := obj.LookupKey("name")
			if !ok || opaque(n) || scalar(n) == "" {
				return badConfig("every declaration must have a literal name")
			}
			if scalar(n) != r.Name {
				continue
			}
			if existing != nil {
				return badConfig("duplicate declarations, resolve manually")
			}
			if opaque(obj) {
				return badConfig("cannot manage anchored or computed declarations")
			}
			existing = obj
		}
	}
	state := "create"
	if existing != nil {
		d.fields, _ = value(existing).(map[string]any)
		if v, ok := existing.LookupKey("state"); ok {
			state = scalar(v)
		}
		if state != "create" && state != "absent" {
			return badConfig("recreate or unknown state, review the declaration manually")
		}
	}

	return r.decide(d, existing, state)
}

func (r Request) decide(d *declaration, existing *inv.Value, state string) *failure {
	switch {
	case strings.HasPrefix(r.Action, "add-"):
		if existing != nil {
			if state == "absent" {
				return conflict("absent declaration still owns this name, review it before restoring")
			}
			return conflict("already declared, use set-user or set-db")
		}
		d.change = "insert"
		d.fields = map[string]any{"name": r.Name}
		maps.Copy(d.fields, r.Fields)
	case existing == nil:
		return missing("object is not declared, add it to the inventory first")
	case strings.HasPrefix(r.Action, "del-"):
		if state != "absent" {
			d.change = "mark_absent"
			d.path = existing.Path
			d.fields["state"] = "absent"
		}
	default:
		if state == "absent" {
			return conflict("absent declaration requires del, not set")
		}
		if _, ok := d.fields["baseline"]; ok {
			return badConfig("baseline SQL cannot be replayed safely")
		}
		if destructive(d.fields) {
			return badConfig("nested deletion or revocation is not a safe upsert")
		}
	}

	return nil
}
func (d *declaration) owner(x *index, ts targets, list *inv.Value) *failure {
	for name, g := range ts[0].machine.groups {
		if name == "all" || !sameHosts(x.groups[name], ts.hosts()) {
			continue
		}
		path := g.Path.ChildKey("vars")
		if list != nil && list.Path.String() != path.ChildKey(d.key).String() {
			continue
		}
		if list == nil && g.Vars != nil && g.Vars.Kind == inv.MappingValue {
			if _, ok := g.Vars.LookupKey("pg_cluster"); !ok && name != ts[0].Cluster {
				continue
			}
		}
		if len(d.scope) > 0 {
			return badConfig("multiple possible list owners, create the list manually")
		}
		d.scope = path
	}
	if d.scope == nil {
		return badConfig("move the list to vars of one dedicated cluster group before writing")
	}
	if list == nil {
		d.path = d.scope.ChildKey(d.key)
	}
	for p := d.scope; len(p) > 0; p = p[:len(p)-1] {
		if v, ok := x.doc.Lookup(p); ok && (v.Anchor != "" || v.Alias != "") {
			return badConfig("protected owner, edit the declaration manually")
		}
	}

	return nil
}

func sameHosts(a, b []string) bool {
	a = slices.Clone(a)
	b = slices.Clone(b)
	slices.Sort(a)
	slices.Sort(b)
	return slices.Equal(a, b)
}

func (d *declaration) candidate(x *index, password string) (*inv.Document, *failure) {
	doc := x.doc
	if _, ok := doc.Lookup(d.scope); !ok {
		m := doc.Mutate()
		if err := m.Mapping(d.scope).Ensure(); err != nil {
			return nil, badConfig("cannot create local vars")
		}
		doc = m.Document()
	}
	e := doc.Edit()
	var err error
	if d.change == "insert" {
		fields := maps.Clone(d.fields)
		if password != "" {
			fields["password"] = password
		}
		err = e.AppendObject(d.path, fields)
	} else {
		err = e.Upsert(d.path.ChildKey("state"), "absent")
	}
	if err != nil {
		return nil, badConfig("cannot patch protected declaration")
	}
	next, _, err := e.CommitCandidate()
	if err != nil || !editor.CheckCandidate(x.doc, next, d.scope) {
		return nil, badConfig("candidate fails scoped validation, check pig inv validate")
	}
	return next, nil
}

func (x *index) unchanged() bool {
	file := x.doc.Name()
	st, err := os.Lstat(file)
	if err != nil || !utils.SameFileRevision(x.info, st) {
		return false
	}
	body, err := os.ReadFile(file)
	return err == nil && bytes.Equal(body, x.doc.Bytes())
}

// Lock the original inode. Waiters re-check its identity after the rename.
func (x *index) save(ctx context.Context, candidate *inv.Document) *failure {
	file := x.doc.Name()
	fd, err := unix.Open(file, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return conflict("inventory replaced before save")
	}
	defer unix.Close(fd)
	if unix.Flock(fd, unix.LOCK_EX) != nil || !x.unchanged() {
		return conflict("inventory changed, review the current revision")
	}
	// Confirmation or waiting for the lock may outlive the request.
	if ctx.Err() != nil {
		return conflict("operation interrupted before saving inventory")
	}
	if err := utils.AtomicWriteFile(file, candidate.Bytes(), x.info.Mode().Perm()&0600); err != nil {
		return failed("atomic inventory replacement failed")
	}
	return nil
}

func (m *machine) businessPolicyKnown() bool {
	if m.conflicts["pg_mode"] || opaque(m.fields["pg_mode"]) || m.conflicts["pgbouncer_enabled"] {
		return false
	}
	return m.fields["pgbouncer_enabled"] == nil || slices.Contains([]string{"true", "false"}, m.str("pgbouncer_enabled", ""))
}
