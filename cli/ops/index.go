// Package ops manages operations against one immutable Pigsty inventory revision.
// Only the public projections below may be serialized. Host variables stay private.
package ops

import (
	"cmp"
	"fmt"
	"maps"
	"net/netip"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"pig/internal/output"
	inv "pig/inventory"
)

type Item struct {
	Host        string       `json:"host,omitempty" yaml:"host,omitempty"`
	IP          string       `json:"ip,omitempty" yaml:"ip,omitempty"`
	Node        string       `json:"node,omitempty" yaml:"node,omitempty"`
	Cluster     string       `json:"cluster,omitempty" yaml:"cluster,omitempty"`
	Instance    string       `json:"instance,omitempty" yaml:"instance,omitempty"`
	RedisNode   string       `json:"redis_node,omitempty" yaml:"redis_node,omitempty"`
	Role        string       `json:"role,omitempty" yaml:"role,omitempty"`
	Mode        string       `json:"mode,omitempty" yaml:"mode,omitempty"`
	Port        int          `json:"port,omitempty" yaml:"port,omitempty"`
	Count       int          `json:"count,omitempty" yaml:"count,omitempty"`
	Modules     []string     `json:"modules,omitempty" yaml:"modules,omitempty"`
	Explain     []string     `json:"explain,omitempty" yaml:"explain,omitempty"`
	Conflict    bool         `json:"conflict,omitempty" yaml:"conflict,omitempty"`
	Observation *Observation `json:"observation,omitempty" yaml:"observation,omitempty"`
}
type target struct {
	Item
	machine *machine
	module  string
	seq     int
}
type targets []*target
type machine struct {
	key       string
	groups    map[string]*inv.Group
	fields    map[string]*inv.Value
	conflicts map[string]bool
	objects   map[string]targets
}
type index struct {
	doc      *inv.Document
	info     os.FileInfo
	machines map[string]*machine
	groups   map[string][]string
	objects  map[string]targets
}

func readIndex(file string) (*index, *failure) {
	info, err := os.Lstat(file)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0111 != 0 {
		return nil, badConfig("select one regular, non-executable static YAML inventory with -i")
	}
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, badConfig("cannot read inventory")
	}
	doc, err := inv.Parse(file, b)
	if err != nil || doc.Inventory().All == nil || inv.HasErrors(doc.Validate(inv.YAMLRules, inv.AnsibleRules)) {
		return nil, badConfig("invalid static inventory, check with pig inv validate")
	}
	x := newIndex(doc)
	x.info = info
	return x, nil
}

func scalar(v *inv.Value) string {
	if v == nil || v.Scalar == nil || v.Alias != "" || v.Scalar.Value == nil {
		return ""
	}
	return fmt.Sprint(v.Scalar.Value)
}

func label(v *inv.Value) string {
	s := scalar(v)
	if inv.ValidSummarySelector(s) {
		return s
	}
	return ""
}

func (m *machine) str(key, fallback string) string {
	if v := m.fields[key]; v != nil {
		return scalar(v)
	}
	return fallback
}

func (m *machine) enabled(key string, fallback bool) bool {
	if m.fields[key] == nil {
		return fallback
	}
	return m.str(key, "") == "true"
}

func (m *machine) number(key string, fallback int) int {
	if m.fields[key] == nil {
		return fallback
	}
	n, e := strconv.Atoi(m.str(key, ""))
	if e != nil || n < 0 {
		return -1
	}
	return n
}

func (m *machine) add(t *target) { t.machine = m; m.objects[t.module] = append(m.objects[t.module], t) }

func (m *machine) inherit(chain []*inv.Group, host *inv.Host) {
	fields := map[string]*inv.Value{}
	collect := func(v *inv.Value) {
		if v == nil {
			return
		}
		if v.Anchor != "" || v.Alias != "" {
			m.conflicts["source"] = true
		}
		for i := range v.Mapping {
			e := &v.Mapping[i]
			fields[fmt.Sprint(e.Key.Value)] = &e.Value
		}
	}
	for _, g := range chain {
		m.groups[g.Name] = g
		collect(g.Vars)
	}
	collect(&host.Vars)
	for k, v := range fields {
		prev := m.fields[k]
		if prev != nil && prev.Path.String() != v.Path.String() {
			if !reflect.DeepEqual(value(prev), value(v)) || opaque(prev) || opaque(v) {
				m.conflicts[k] = true
			}
			if len(prev.Path) > len(v.Path) {
				continue
			}
		}
		m.fields[k] = v
	}
	// A sequence from a different declaration must never complete a cluster.
	for _, keys := range [][]string{{"pg_cluster", "pg_seq"}, {"redis_cluster", "redis_node"}, {"redis_cluster", "redis_instances"}} {
		if (fields[keys[0]] == nil) != (fields[keys[1]] == nil) {
			m.conflicts[keys[0]] = true
		}
	}
}

func newIndex(doc *inv.Document) *index {
	x := &index{doc: doc, machines: map[string]*machine{}, groups: map[string][]string{}, objects: map[string]targets{}}
	var walk func(*inv.Group, []*inv.Group)
	walk = func(g *inv.Group, ancestors []*inv.Group) {
		chain := append(slices.Clip(ancestors), g)
		for _, h := range g.Hosts {
			m := x.machines[h.Name]
			if m == nil {
				m = &machine{h.Name, map[string]*inv.Group{}, map[string]*inv.Value{}, map[string]bool{}, map[string]targets{}}
				x.machines[h.Name] = m
			}
			m.inherit(chain, h)
			for _, group := range chain {
				// groups[name][0] is an actual delegate in the etcd tasks.
				if !slices.Contains(x.groups[group.Name], h.Name) {
					x.groups[group.Name] = append(x.groups[group.Name], h.Name)
				}
			}
		}
		for _, child := range g.Children {
			walk(child, chain)
		}
	}
	walk(doc.Inventory().TraversalRoot(), nil)
	// Cross-check numbered declarations with the lossless inventory traversal.
	declared := doc.Instances("")
	names := map[string]map[string]string{}
	for mod, rows := range declared {
		names[mod] = map[string]string{}
		for _, row := range rows {
			if row.Host != "" {
				names[mod][row.Host] = row.Name
			}
		}
	}
	seen := map[string]*target{}
	for _, key := range slices.Sorted(maps.Keys(x.machines)) {
		m := x.machines[key]
		m.identify()

		x.collect(m, names, seen)
	}
	for _, rows := range x.objects {
		slices.SortFunc(rows, func(a, b *target) int {
			return cmp.Or(strings.Compare(a.Cluster, b.Cluster), cmp.Compare(a.seq, b.seq), strings.Compare(a.Host, b.Host), cmp.Compare(a.Port, b.Port))
		})
	}
	return x
}

func (x *index) collect(m *machine, names map[string]map[string]string, seen map[string]*target) {
	key := m.key
	for mod, rows := range m.objects {
		for _, t := range rows {
			if mod != "node" && t.IP == key {
				n := t.Instance
				if mod == "redis" {
					n = t.RedisNode
				}
				if names[mod][key] != n {
					t.Conflict = true
				}
			}
			t.checkNodeIdentity(seen)
			if t.Instance != "" {
				id := mod + "/" + t.Instance
				if old := seen[id]; old != nil {
					old.Conflict = true
					t.Conflict = true
				}
				seen[id] = t
			}
			x.objects[mod] = append(x.objects[mod], t)
		}
	}

}

func (m *machine) identify() {
	base := Item{}
	if inv.ValidSummarySelector(m.key) {
		base.Host = m.key
	}
	if a, e := netip.ParseAddr(m.str("ansible_host", m.key)); e == nil {
		base.IP = a.String()
	}
	base.Conflict = m.conflicts["source"] || m.conflicts["ansible_host"] || m.conflicts["node_id_from_pg"] || m.conflicts["nodename"] || base.Host == ""
	base.Conflict = base.Conflict || m.conflicts["node_cluster"] || m.fields["node_id_from_pg"] != nil && !slices.Contains([]string{"true", "false"}, m.str("node_id_from_pg", ""))
	base.Node = label(m.fields["nodename"])
	nodeCluster := label(m.fields["node_cluster"])
	if nodeCluster == "" {
		nodeCluster = "nodes"
	}
	pg := label(m.fields["pg_cluster"])
	if m.enabled("node_id_from_pg", true) && pg != "" {
		base.Conflict = base.Conflict || m.conflicts["pg_cluster"] || m.conflicts["pg_seq"]
		if nodeCluster == "nodes" {
			nodeCluster = pg
		}
		if n := m.number("pg_seq", -1); n >= 0 {
			base.Node = pg + "-" + strconv.Itoa(n)
		}
	}
	for _, spec := range []struct{ module, cluster, seq string }{{"pgsql", "pg_cluster", "pg_seq"}, {"infra", "", "infra_seq"}, {"etcd", "etcd_cluster", "etcd_seq"}, {"redis", "redis_cluster", "redis_node"}} {

		m.identifyModule(base, spec.module, spec.cluster, spec.seq)
	}
	base.Modules = slices.Sorted(maps.Keys(m.objects))
	base.Cluster = nodeCluster
	m.add(&target{Item: base, module: "node"})
}

func (m *machine) identifyModule(base Item, mod, key, seq string) {
	if mod == "infra" && m.groups["infra"] == nil {
		return
	}
	if m.fields[seq] == nil && m.fields[key] == nil && m.groups[mod] == nil {
		return
	}
	t := target{Item: base, module: mod, seq: m.number(seq, -1)}
	t.Cluster = label(m.fields[key])
	if mod == "infra" || mod == "etcd" && m.fields[key] == nil {
		t.Cluster = mod
	}
	t.Conflict = t.Conflict || m.conflicts[key] || m.conflicts[seq] || t.Cluster == "" || t.seq < 0
	if t.Cluster != "" && t.seq >= 0 {
		t.Instance = t.Cluster + "-" + strconv.Itoa(t.seq)
	}
	switch mod {
	case "pgsql":
		t.Role = label(m.fields["pg_role"])
		if !slices.Contains([]string{"primary", "replica", "standby", "offline", "delayed"}, t.Role) || m.conflicts["pg_role"] {
			t.Role = ""
			t.Conflict = true
		}
	case "etcd":
		t.Role = "voter"
		if m.enabled("etcd_learner", false) {
			t.Role = "learner"
		}
		t.Conflict = t.Conflict || m.conflicts["etcd_learner"]
	case "redis":

		m.redisPorts(t)
		return
	}
	m.add(&t)

}
func (m *machine) redisPorts(t target) {
	t.Mode = m.str("redis_mode", "standalone")
	if !slices.Contains([]string{"standalone", "sentinel", "cluster"}, t.Mode) {
		t.Mode = ""
		t.Conflict = true
	}
	t.RedisNode = t.Instance
	t.Instance = ""
	ports := m.fields["redis_instances"]
	if ports != nil && len(ports.Mapping) > 0 {
		for _, e := range ports.Mapping {
			p := t
			p.Port, _ = strconv.Atoi(fmt.Sprint(e.Key.Value))
			if p.Port < 1 || p.Port > 65535 || m.conflicts["redis_instances"] || m.conflicts["redis_mode"] {
				p.Conflict = true
			}
			if p.RedisNode != "" {
				p.Instance = p.RedisNode + "-" + strconv.Itoa(p.Port)
			}
			m.add(&p)
		}
		return
	}
	t.Conflict = true

	m.add(&t)
}

func (ts targets) hosts() []string {
	var out []string
	for _, t := range ts {
		if !slices.Contains(out, t.Host) {
			out = append(out, t.Host)
		}
	}
	return out
}

func (x *index) cluster(mod, cls string) targets {
	var ts targets
	for _, t := range x.objects[mod] {
		if t.Cluster == cls {
			ts = append(ts, t)
		}
	}
	return ts
}

type failure struct {
	unobserved bool
	category   int
	message    string
}

func param(s string) *failure { return &failure{category: output.CAT_PARAM, message: s} }

func badConfig(s string) *failure { return &failure{category: output.CAT_CONFIG, message: s} }

func conflict(s string) *failure { return &failure{category: output.CAT_STATE, message: s} }

func missing(s string) *failure { return &failure{category: output.CAT_RESOURCE, message: s} }

func failed(s string) *failure { return &failure{category: output.CAT_OPERATION, message: s} }

func (t *target) checkNodeIdentity(seen map[string]*target) {
	if t.RedisNode == "" {
		return
	}
	id := "redis.node/" + t.RedisNode
	old := seen[id]
	if old == nil || old.Host == t.Host {
		seen[id] = t
		return
	}
	for _, sibling := range old.machine.objects["redis"] {
		sibling.Conflict = true
	}
	t.Conflict = true
}
