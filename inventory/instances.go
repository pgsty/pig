package inventory

import (
	"cmp"
	"maps"
	"net/netip"
	"slices"
	"strconv"
)

// The first five modules are always present in the overview.
const CoreModuleCount = 5

// The order here is also the column order. Redis has a node identifier and
// a map of ports. JuiceFS and applications are named maps, not numbered nodes.
var summaryModules = []moduleSpec{
	{module: "node", cluster: "node_cluster"},
	{module: "pgsql", cluster: "pg_cluster", seq: "pg_seq"},
	{module: "infra", seq: "infra_seq"},
	{module: "etcd", cluster: "etcd_cluster", seq: "etcd_seq"},
	{module: "minio", cluster: "minio_cluster", seq: "minio_seq"},
	{module: "vault", cluster: "vault_cluster", seq: "vault_seq"},
	{module: "redis", cluster: "redis_cluster", seq: "redis_node"},
	{module: "kafka", cluster: "kafka_cluster", seq: "kafka_seq"},
	{module: "mysql", cluster: "mysql_cluster", seq: "mysql_seq"},
	{module: "juice"},
	{module: "mongo", cluster: "mongo_cluster", seq: "mongo_seq"},
	{module: "app"},
}

// SummaryModules lists the supported module selectors in display order.
func SummaryModules() []string {
	names := make([]string, len(summaryModules))
	for i, spec := range summaryModules {
		names[i] = spec.module
	}
	return names
}

// Instance describes one declaration. Labels and formatted settings belong
// only to the terminal. The wire projection contains membership and key names.
type Instance struct {
	Host            string          `json:"host" yaml:"host"`
	Group           string          `json:"group,omitempty" yaml:"group,omitempty"`
	PGRole          string          `json:"pg_role,omitempty" yaml:"pg_role,omitempty"`
	Keys            []string        `json:"keys,omitempty" yaml:"keys,omitempty"`
	Cluster         string          `json:"-" yaml:"-"`
	Name            string          `json:"-" yaml:"-"`
	Settings        []string        `json:"-" yaml:"-"`
	ClusterSettings ClusterSettings `json:"-" yaml:"-"`
}

type instanceSource struct {
	group    string
	host     *Value
	scopes   []map[string]*Value
	settings ClusterSettings
}

// A nil scope is opaque and blocks inherited values.
func instanceFields(vars *Value) map[string]*Value {
	if isOpaqueValue(vars) {
		return nil
	}
	return mappingValues(vars)
}

func (s instanceSource) field(key string) *Value {
	v, _ := s.lookup(key)
	return v
}

func (s instanceSource) lookup(key string) (*Value, int) {
	for i, scope := range slices.Backward(s.scopes) {
		if scope == nil {
			break
		}
		if v := scope[key]; v != nil {
			return v, i
		}
	}
	return nil, -1
}

// Keep the host declarations separate. A sequence in one group must not
// complete an unrelated group's cluster declaration.
func (d *Document) instanceSources(module string) (map[netip.Addr][]instanceSource, []instanceSource) {
	sources := make(map[netip.Addr][]instanceSource)
	var empty []instanceSource
	var visit func(*Group, []map[string]*Value)
	visit = func(group *Group, parents []map[string]*Value) {
		if group == nil || isOpaqueValue(d.values[pathKey(group.Path)]) {
			return
		}
		name := group.Name
		if !groupLabel.MatchString(name) {
			name = "<group>"
		}
		scope := append(parents, instanceFields(group.Vars))
		settings := groupSettings(module, scope)
		if len(group.Hosts) == 0 && len(group.Children) == 0 {
			empty = append(empty, instanceSource{group: name, scopes: slices.Clone(scope), settings: settings})
		}
		for _, host := range group.Hosts {
			ip, err := netip.ParseAddr(host.Name)
			if err != nil || !ip.Is4() {
				continue
			}
			fields := append(slices.Clip(scope), instanceFields(&host.Vars))
			sources[ip] = append(sources[ip], instanceSource{group: name, host: &host.Vars, scopes: fields, settings: settings})
		}
		for _, child := range group.Children {
			visit(child, scope)
		}
	}
	if d != nil && d.inventory != nil {
		visit(d.inventory.All, nil)
	}
	return sources, empty
}

// Instances returns display labels for the node table, or the detailed
// declarations of a single module. Never expand templates or read live state.
func (d *Document) Instances(module string) map[string][]Instance {
	result := make(map[string][]Instance)
	sources, empty := d.instanceSources(module)
	ips := slices.SortedFunc(maps.Keys(sources), netip.Addr.Compare)
	for _, ip := range ips {
		host, declarations := ip.String(), sources[ip]
		for _, spec := range summaryModules {
			if module != "" && module != spec.module {
				continue
			}
			var members []Instance
			switch spec.module {
			case "node":
				members = []Instance{nodeInstance(host, declarations, module != "")}
			case "juice", "app":
				members = namedInstances(host, declarations, spec.module, module != "")
			default:
				members = numberedInstances(host, declarations, spec, module != "")
			}
			if len(members) > 0 {
				result[spec.module] = append(result[spec.module], members...)
			}
		}
	}
	// A declared cluster with no hosts still has a zero-instance detail.
	for _, spec := range summaryModules {
		if module != "" && module != spec.module {
			continue
		}
		for _, s := range empty {
			result[spec.module] = append(result[spec.module], s.emptyClusters(spec)...)
		}
	}
	return result
}

func (s instanceSource) emptyClusters(spec moduleSpec) []Instance {
	switch spec.module {
	case "node":
		if name := identifier(s.field(spec.cluster)); name != "" {
			return []Instance{{Group: s.group, Cluster: name, ClusterSettings: s.settings}}
		}
	case "juice", "app":
		return namedInstances("", []instanceSource{s}, spec.module, s.settings != nil)
	default:
		if m, ok := s.numbered("", spec); ok && m.Cluster != "" {
			return []Instance{m}
		}
	}
	return nil
}

func identifier(v *Value) string {
	name, ok := stringValue(v)
	if !ok || isOpaqueValue(v) || !groupLabel.MatchString(name) {
		return ""
	}
	return name
}

func clusterLabel(key string, v *Value) string {
	name := identifier(v)
	switch key {
	case "kafka_cluster":
		if !pigstyKafkaClusterName.MatchString(name) {
			return ""
		}
	case "mysql_cluster":
		if len(name) > 63 {
			return ""
		}
	case "pg_cluster", "pg_shard":
		if name == "root" || !pigstyClusterName.MatchString(name) {
			return ""
		}
	}
	return name
}

func (s instanceSource) numbered(host string, spec moduleSpec) (Instance, bool) {
	seq := s.field(spec.seq)
	var cluster *Value
	if spec.cluster != "" {
		cluster = s.field(spec.cluster)
	}
	if seq == nil && cluster == nil && !(spec.module == "redis" && s.field("redis_instances") != nil) {
		return Instance{}, false
	}
	m := Instance{Host: host, Group: s.group, Cluster: clusterLabel(spec.cluster, cluster), ClusterSettings: s.settings}
	if cluster == nil && (spec.module == "infra" || spec.module == "etcd" || spec.module == "minio" || spec.module == "vault") {
		m.Cluster = spec.module
	}
	if spec.module == "pgsql" {
		m.PGRole = declaredRoleValue(s.field("pg_role"))
	}
	if n, ok := nonNegativeInteger(seq); ok && !isOpaqueValue(seq) && m.Cluster != "" && host != "" {
		m.Name = m.Cluster + "-" + strconv.FormatUint(n, 10)
	}
	return m, true
}

func numberedInstances(host string, declarations []instanceSource, spec moduleSpec, detail bool) []Instance {
	var members []Instance
	for _, s := range declarations {
		m, ok := s.numbered(host, spec)
		if !ok {
			continue
		}
		if detail {
			m.addField(spec.seq, s.field(spec.seq))
			if spec.module == "pgsql" {
				m.addField("pg_role", s.field("pg_role"))
			}
			if spec.module == "redis" {
				members = append(members, s.redisInstances(m)...)
				continue
			}
			m.addSettings(s.host, spec.module)
		}
		members = append(members, m)
	}
	return members
}

// Named maps and node identity apply to the host as a whole. Prefer an
// explicit host override, then the closest group, then all.vars.
func hostField(sources []instanceSource, key string) (*Value, string) {
	var chosen *Value
	var group string
	rank := -1
	for _, s := range sources {
		v, i := s.lookup(key)
		if i == len(s.scopes)-1 {
			return v, s.group
		}
		if i > rank {
			chosen, group, rank = v, s.group, i
			if i == 0 {
				group = "all"
			}
		}
	}
	return chosen, group
}

func nodeInstance(host string, sources []instanceSource, detail bool) Instance {
	m := Instance{Host: host}
	if !detail {
		return m
	}
	cluster, group := hostField(sources, "node_cluster")
	name, _ := hostField(sources, "nodename")
	m.Group = group
	m.Cluster = cmp.Or(identifier(cluster), "nodes")
	m.Name = cmp.Or(identifier(name), host)
	m.ClusterSettings = make(ClusterSettings)
	for _, s := range sources {
		m.ClusterSettings.Merge(s.settings)
		var declaration Instance
		declaration.addSettings(s.host, "node")
		m.MergeSettings(declaration)
	}
	return m
}

func namedInstances(host string, sources []instanceSource, module string, detail bool) []Instance {
	key := "juice_instances"
	if module == "app" {
		key = "apps"
	}
	v, group := hostField(sources, key)
	var members []Instance
	if v != nil && !isOpaqueValue(v) {
		for i := range v.Mapping {
			entry := &v.Mapping[i]
			name := declarationKey(entry)
			if !groupLabel.MatchString(name) || isCustomYAMLTag(entry.Key.Tag) {
				continue
			}
			m := Instance{Host: host, Group: group, Name: name, Cluster: name}
			if detail {
				m.addSettings(&entry.Value, module)
			}
			members = append(members, m)
		}
	}
	if module == "app" && len(members) == 0 {
		app, source := hostField(sources, "app")
		if name := identifier(app); name != "" {
			members = append(members, Instance{Host: host, Group: source, Name: name, Cluster: name})
		}
	}
	if detail && len(members) > 0 {
		settings := make(ClusterSettings)
		for _, s := range sources {
			settings.Merge(s.settings)
		}
		for i := range members {
			members[i].ClusterSettings = settings
		}
	}
	return members
}

func (s instanceSource) redisInstances(node Instance) []Instance {
	ports := s.field("redis_instances")
	if ports == nil {
		node.addSettings(s.host, "redis")
		return []Instance{node}
	}
	// Preserve the cluster without inventing a process for an empty or
	// unreadable port map.
	empty := node
	empty.Name = ""
	if isOpaqueValue(ports) {
		return []Instance{empty}
	}
	var members []Instance
	for i := range ports.Mapping {
		entry := &ports.Mapping[i]
		port, err := strconv.ParseUint(declarationKey(entry), 10, 16)
		if err != nil || port == 0 || isCustomYAMLTag(entry.Key.Tag) {
			continue
		}
		m := node
		m.Keys, m.Settings = slices.Clip(node.Keys), slices.Clip(node.Settings)
		if m.Name != "" {
			m.Name += "-" + strconv.FormatUint(port, 10)
		}
		m.addSetting("port", strconv.FormatUint(port, 10))
		m.addSettings(&entry.Value, "")
		m.addSettings(s.host, "redis")
		members = append(members, m)
	}
	if len(members) == 0 {
		return []Instance{empty}
	}
	return members
}
