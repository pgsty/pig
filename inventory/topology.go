package inventory

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Topology is a projection of *declarations*. A node can occur in several
// groups but only once in Hosts. It deliberately carries no variables, cluster
// labels from values, or information about the live state of a service.
type Topology struct {
	Hosts  []string        `json:"hosts" yaml:"hosts"`
	Groups []DeclaredGroup `json:"groups" yaml:"groups"`
	Review Review          `json:"review" yaml:"review"`
}

type DeclaredGroup struct {
	Name    string           `json:"name" yaml:"name"`
	Modules []string         `json:"modules" yaml:"modules"`
	Members []DeclaredMember `json:"members" yaml:"members"`
}

type DeclaredMember struct {
	Host   string `json:"host" yaml:"host"`
	PGRole string `json:"pg_role,omitempty" yaml:"pg_role,omitempty"`
}

// Review records reasons to check an inventory before deploying it. It does
// not assert that an address is unreachable or that a password is strong.
type Review struct {
	ExampleHosts       int  `json:"example_hosts" yaml:"example_hosts"`
	ExampleAdmin       bool `json:"example_admin" yaml:"example_admin"`
	ExampleCredentials bool `json:"example_credentials" yaml:"example_credentials"`
	UnresolvedHosts    int  `json:"unresolved_hosts" yaml:"unresolved_hosts"`
}

func (t Topology) Draft() bool { return len(t.Hosts) == 0 || t.Review != (Review{}) }

// HostsResolved reports whether the static inventory declares at least one
// host and all host membership can be read without evaluating Ansible.
func (t Topology) HostsResolved() bool {
	return len(t.Hosts) > 0 && t.Review.UnresolvedHosts == 0
}

func (t Topology) ReviewReason() string {
	var reasons []string
	r := t.Review
	if len(t.Hosts) == 0 {
		reasons = append(reasons, "no declared IPv4 hosts")
	}
	if r.UnresolvedHosts > 0 {
		reasons = append(reasons, "unresolved host declarations")
	}
	if r.ExampleHosts == 1 {
		reasons = append(reasons, "1 example host address")
	} else if r.ExampleHosts > 1 {
		reasons = append(reasons, fmt.Sprintf("%d example host addresses", r.ExampleHosts))
	} else if r.ExampleAdmin {
		reasons = append(reasons, "example admin address")
	}
	if r.ExampleCredentials {
		reasons = append(reasons, "sample credentials")
	}
	return strings.Join(reasons, ", ")
}

var groupLabel = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,127}$`)

// HasGroupChildren reports whether direct membership alone can omit hosts
// selected through a named group's children, including split declarations.
func (d *Document) HasGroupChildren(name string) bool {
	if d == nil || d.inventory == nil {
		return false
	}
	for _, g := range d.inventory.Groups {
		if g.Name == name && len(g.Children) > 0 {
			return true
		}
	}
	return false
}

// Topology summarizes direct membership in declaration order, including
// nested groups and all.hosts. Only a known PostgreSQL role may be surfaced
// from a value. Opaque or malformed declarations never become targets.
func (d *Document) Topology() Topology {
	t := Topology{Groups: []DeclaredGroup{}, Hosts: []string{}}
	if d == nil || d.inventory == nil || d.inventory.All == nil {
		return t
	}
	seen := make(map[string]bool)
	t.visit(d, d.inventory.TraversalRoot(), "", seen)
	t.Hosts = slices.Sorted(maps.Keys(seen))
	if t.Hosts == nil {
		t.Hosts = []string{}
	}
	for _, host := range t.Hosts {
		if sampleAddress(host) {
			t.Review.ExampleHosts++
		}
	}
	for _, path := range d.PathsByKey("admin_ip") {
		if address, ok := stringValue(d.values[pathKey(path)]); ok && sampleAddress(address) {
			t.Review.ExampleAdmin = true
		}
	}
	t.Review.ExampleCredentials = d.sampleCredentials()
	return t
}

// buildGroup deliberately leaves aliases and merge keys unexpanded. An
// opaque membership declaration can add hosts, unlike opaque host vars.
func unresolvedMembership(group *Value) bool {
	if isOpaqueValue(group) {
		return true
	}
	if _, merged := group.LookupKey("<<"); merged {
		return true
	}
	for _, key := range []string{"hosts", "children"} {
		if v, ok := group.LookupKey(key); ok && (isOpaqueValue(v) || v.Kind != MappingValue && v.Kind != NullValue) {
			return true
		}
	}
	return false
}

func (t *Topology) visit(doc *Document, group *Group, inheritedRole string, seen map[string]bool) {
	if unresolvedMembership(doc.values[pathKey(group.Path)]) {
		t.Review.UnresolvedHosts++
	}
	name := group.Name
	if !groupLabel.MatchString(name) {
		name = "<group>"
	}
	g := DeclaredGroup{Name: name, Modules: []string{}, Members: []DeclaredMember{}}
	role := declaredRole(group.Vars, inheritedRole)
	modules := make(map[string]bool)
	collectModules(group.Vars, modules)
	for _, host := range group.Hosts {
		if !validIPv4(host.Name) {
			t.Review.UnresolvedHosts++
			continue
		}
		seen[host.Name] = true
		collectModules(&host.Vars, modules)
		g.Members = append(g.Members, DeclaredMember{Host: host.Name, PGRole: declaredRole(&host.Vars, role)})
	}
	if len(g.Members) > 0 {
		for _, module := range []string{"infra", "etcd", "pgsql", "minio", "redis", "vault", "mysql", "kafka", "mongo", "app"} {
			if modules[module] || (module == group.Name && (module == "infra" || module == "etcd" || module == "vault")) {
				g.Modules = append(g.Modules, module)
			}
		}
		t.Groups = append(t.Groups, g)
	}
	for _, child := range group.Children {
		t.visit(doc, child, role, seen)
	}
}

func declaredRole(vars *Value, fallback string) string {
	if isOpaqueValue(vars) {
		return ""
	}
	v, ok := vars.LookupKey("pg_role")
	if !ok {
		return fallback
	}
	return declaredRoleValue(v)
}

func declaredRoleValue(v *Value) string {
	if role, ok := stringValue(v); ok && validPGRole(role) && !isOpaqueValue(v) {
		return role
	}
	return ""
}

func collectModules(vars *Value, modules map[string]bool) {
	for _, spec := range pigstyModuleSpecs {
		if _, ok := vars.LookupKey(spec.seq); ok {
			modules[spec.module] = true
		}
		if _, ok := vars.LookupKey(spec.cluster); spec.cluster != "" && ok {
			modules[spec.module] = true
		}
	}
	for _, spec := range scopedModuleSpecs {
		_, cluster := vars.LookupKey(spec.cluster)
		_, sequence := vars.LookupKey(spec.sequence)
		if cluster || sequence {
			modules[spec.module] = true
		}
	}
	for _, key := range []string{"pg_cluster", "pg_role", "pg_seq"} {
		if _, ok := vars.LookupKey(key); ok {
			modules["pgsql"] = true
		}
	}
	_, mysqlCluster := vars.LookupKey("mysql_cluster")
	_, mysqlSeq := vars.LookupKey("mysql_seq")
	if mysqlCluster || mysqlSeq {
		modules["mysql"] = true
	}
	if _, ok := vars.LookupKey("apps"); ok {
		modules["app"] = true
	}
}

// These slots include the non-contiguous addresses used by the Citus,
// simulation and build templates. Other addresses on the /24 are not slots.
func sampleAddress(host string) bool {
	s, ok := strings.CutPrefix(host, "10.10.10.")
	if !ok {
		return false
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return false
	}
	return n >= 9 && n <= 19 || n >= 21 && n <= 29 || n >= 31 && n <= 33 ||
		n >= 41 && n <= 43 || n == 51 || n == 52 || n == 61 || n == 62 || n == 71 || n == 72
}

var templatePasswordKeys = []string{
	"grafana_admin_password",
	"pg_admin_password",
	"pg_monitor_password",
	"pg_replication_password",
	"patroni_password",
	"haproxy_admin_password",
	"minio_secret_key",
	"etcd_root_password",
	"mysql_root_password",
	"mysql_monitor_password",
	"mysql_cluster_password",
}

var templatePasswordTokens = []string{
	"DBUser.Meta",
	"DBUser.Viewer",
	"CHANGE_ME_GRAFANA_VIEW",
	"S3User.Backup",
	"S3User.Meta",
	"S3User.Data",
	"DBUser.Supa",
	"Vibe.Coding",
}

// HasCustomTemplatePassword detects a non-sample value that automatic
// password generation would replace.
func (doc *Document) HasCustomTemplatePassword() bool {
	for _, key := range templatePasswordKeys {
		for _, path := range doc.PathsByKey(key) {
			value, ok := doc.Lookup(path)
			if !ok || value.Scalar == nil || !samplePassword(fmt.Sprint(value.Scalar.Value)) {
				return true
			}
		}
	}
	return false
}

func samplePassword(value string) bool {
	switch value {
	case "pigsty", "DBUser.DBA", "DBUser.Monitor", "DBUser_Monitor", "DBUser.Replicator", "Patroni.API", "S3User.MinIO", "Etcd.Root":
		return true
	}
	return strings.HasPrefix(value, "CHANGE_ME_")
}

// TemplatePasswordKeys and TemplatePasswordTokens are copies of the exact
// generation rules shared by template rendering and review.
func TemplatePasswordKeys() []string   { return slices.Clone(templatePasswordKeys) }
func TemplatePasswordTokens() []string { return slices.Clone(templatePasswordTokens) }

func (d *Document) sampleCredentials() bool {
	for _, key := range templatePasswordKeys {
		for _, path := range d.PathsByKey(key) {
			if s, ok := stringValue(d.values[pathKey(path)]); ok && samplePassword(s) {
				return true
			}
		}
	}
	// Search scalar values only. Comments are often credential examples.
	for _, v := range d.values {
		if s, ok := stringValue(v); ok {
			for _, token := range templatePasswordTokens {
				if strings.Contains(s, token) {
					return true
				}
			}
		}
	}
	return false
}
