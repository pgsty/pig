package inventory

import (
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"pig/internal/pigstyparam"
)

var (
	quantity      = regexp.MustCompile(`^[0-9]{1,15}([.][0-9]+)?(ms|s|min|h|d|[kKMGT]i?[bB]?)?$`)
	versionNumber = regexp.MustCompile(`^[0-9]{1,2}$`)
	instanceKey   = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]{0,63}$`)
	mountPath     = regexp.MustCompile(`^/[a-zA-Z0-9_./-]{0,95}$`)
	mountMode     = regexp.MustCompile(`^0?[0-7]{3}$`)
	mountUnit     = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.@-]{0,127}$`)
	minioLayout   = regexp.MustCompile(`^/[a-zA-Z0-9_./-]{1,80}\{[0-9]{1,4}\.\.\.[0-9]{1,4}\}[a-zA-Z0-9_./-]{0,32}$`)
	serviceName   = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_. -]{0,95}$`)
)

// Include the instance's own declarations, not an expansion of all.vars or
// the entire group. Identity defaults are added separately by the caller.
func (m *Instance) addSettings(vars *Value, view instanceView) {
	if vars == nil || isOpaqueValue(vars) {
		return
	}
	module := view.module
	for i := range vars.Mapping {
		entry := &vars.Mapping[i]
		key := declarationKey(entry)
		if !instanceKey.MatchString(key) || isCustomYAMLTag(entry.Key.Tag) {
			continue
		}
		if key == "redis_instances" || key == "juice_instances" || key == "apps" {
			continue
		}
		if module != "" && module != "node" && otherModuleKey(key, module) {
			continue
		}
		if module == "juice" {
			if text := mountSetting(key, &entry.Value, view.byName); text != "" {
				m.addSetting(key, text)
				continue
			}
		}
		m.addSetting(key, settingText(key, &entry.Value, view.byName && parameterModule(key) == module))
	}
}

func mountSetting(key string, value *Value, byName bool) string {
	text, ok := stringValue(value)
	if !ok || isOpaqueValue(value) {
		return ""
	}
	if key == "path" && mountPath.MatchString(text) {
		return text
	}
	if byName {
		switch key {
		case "owner", "group":
			return identifier(value)
		case "unit":
			if mountUnit.MatchString(text) {
				return text
			}
		case "mode":
			if mountMode.MatchString(text) {
				return text
			}
		}
	}
	return ""
}

func otherModuleKey(key, module string) bool {
	prefix, _, ok := strings.Cut(key, "_")
	if !ok {
		return false
	}
	if prefix == "pg" {
		prefix = "pgsql"
	}
	for _, spec := range summaryModules {
		if spec.module == prefix {
			return prefix != module
		}
	}
	return false
}

func (m *Instance) addField(key string, v *Value) {
	if v != nil {
		m.addSetting(key, settingText(key, v, false))
	}
}

func (m *Instance) addSetting(key, value string) {
	if !slices.Contains(m.Keys, key) {
		m.Keys = append(m.Keys, key)
		m.Settings = append(m.Settings, key+"="+value)
	}
}

// MergeSettings combines duplicate declarations of the same instance. Mark
// conflicts instead of choosing a role or setting based on group order.
func (m *Instance) MergeSettings(other Instance) {
	if m.EtcdRole != other.EtcdRole {
		m.EtcdRole = "?"
	}
	for i, key := range other.Keys {
		j := slices.Index(m.Keys, key)
		if j < 0 {
			m.Keys = append(m.Keys, key)
			m.Settings = append(m.Settings, other.Settings[i])
			if key == "pg_role" {
				m.PGRole = other.PGRole
			}
		} else if m.Settings[j] != other.Settings[i] {
			m.Settings[j] = key + "=?"
			if key == "pg_role" {
				m.PGRole = ""
			}
		}
	}
}

// Only show values with a known shape. Custom keys may carry secrets even
// when their names look innocuous. Never copy a raw YAML fragment or URL.
func settingText(key string, v *Value, expand bool) string {
	if isOpaqueValue(v) {
		return "<hidden>"
	}
	switch v.Kind {
	case MappingValue:
		if expand && key == "infra_portal" {
			return portalNames(v)
		}
		return "{" + settingCount(len(v.Mapping), "key") + "}"
	case SequenceValue:
		if expand && namedObjects(key) {
			names := make([]string, len(v.Sequence))
			for i := range v.Sequence {
				names[i] = objectLabel(key, &v.Sequence[i])
			}
			return "[" + strings.Join(names, ", ") + "]"
		}
		return "[" + settingCount(len(v.Sequence), "item") + "]"
	case NullValue:
		return "null"
	}
	if expand && key == "minio_data" {
		if layout, ok := stringValue(v); ok && minioLayout.MatchString(layout) {
			return layout
		}
	}
	return scalarSetting(key, v)
}

func namedObjects(key string) bool {
	switch key {
	case "pg_users", "pg_databases", "mysql_users", "mysql_databases",
		"infra_services", "infra_extra_services", "haproxy_services",
		"minio_buckets", "minio_users", "kafka_topics", "kafka_users", "redis_sentinel_monitor":
		return true
	}
	return false
}

// Read a single literal field, ignoring aliases and custom YAML tags on
// either the object or the field. Never serialize an arbitrary object.
func objectField(item *Value, key string) *Value {
	if !isOpaqueValue(item) {
		for i := range item.Mapping {
			e := &item.Mapping[i]
			if declarationKey(e) == key && !isCustomYAMLTag(e.Key.Tag) && !isOpaqueValue(&e.Value) {
				return &e.Value
			}
		}
	}
	return nil
}

func objectLabel(key string, item *Value) string {
	if key == "minio_users" {
		// MinIO uses an access key as the account identifier. Show only its policy.
		if policy := identifier(objectField(item, "policy")); policy != "" {
			return "policy=" + policy
		}
		return "<hidden>"
	}
	name, _ := stringValue(objectField(item, "name"))
	switch key {
	case "pg_users":
		if pgUserName.MatchString(name) {
			return name
		}
	case "infra_services", "infra_extra_services", "haproxy_services":
		if serviceName.MatchString(name) {
			return strings.TrimSpace(name)
		}
	default:
		if groupLabel.MatchString(name) {
			if key == "kafka_topics" {
				return name + topicSize(item)
			}
			return name
		}
	}
	return "<hidden>"
}

func topicSize(item *Value) string {
	var fields []string
	for _, key := range []string{"partitions", "replication_factor"} {
		if n, ok := nonNegativeInteger(objectField(item, key)); ok && n > 0 {
			fields = append(fields, key+"="+strconv.FormatUint(n, 10))
		}
	}
	if len(fields) == 0 {
		return ""
	}
	return " (" + strings.Join(fields, " ") + ")"
}

// Portal keys identify services. Never copy their endpoints or proxy options.
func portalNames(v *Value) string {
	names := make([]string, len(v.Mapping))
	for i := range v.Mapping {
		e := &v.Mapping[i]
		name := declarationKey(e)
		if isCustomYAMLTag(e.Key.Tag) || !groupLabel.MatchString(name) {
			name = "<hidden>"
		} else if domain := identifier(objectField(&e.Value, "domain")); domain != "" {
			name += " (" + domain + ")"
		}
		names[i] = name
	}
	return "[" + strings.Join(names, ", ") + "]"
}

func settingCount(n int, unit string) string {
	if n != 1 {
		unit += "s"
	}
	return strconv.Itoa(n) + " " + unit
}

func scalarSetting(key string, v *Value) string {
	text, _ := stringValue(v)
	kind := pigstyparam.Lookup(key).Type
	switch key {
	case "pg_role":
		if validPGRole(text) {
			return text
		}
		return "<hidden>"
	case "pg_version":
		if versionNumber.MatchString(text) {
			return text
		}
		kind = "int"
	case "pg_cluster", "pg_shard", "node_cluster", "etcd_cluster", "minio_cluster", "vault_cluster",
		"redis_cluster", "mysql_cluster", "kafka_cluster", "mongo_cluster":
		if name := clusterLabel(key, v); name != "" {
			return name
		}
	case "nodename", "kafka_rack", "version", "pg_primary_db", "pg_service_provider", "pg_vip_interface",
		"vip_interface", "vault_domain", "minio_domain", "minio_alias", "minio_node", "pg_dbsu", "app",
		"pg_ssl_groups", "pg_init", "pg_exporter_config", "repo_name", "acme_curve", "redis_conf":
		kind = "identifier"
	case "pg_libs", "repo_modules", "node_repo_modules":
		return identifierList(text)
	case "node_timezone":
		if mountPath.MatchString("/" + text) {
			return text
		}
	case "mysql_role", "state":
		switch text {
		case "primary", "replica", "master", "backup", "create", "absent":
			return text
		}
	case "mongo_seq", "port", "ansible_port":
		kind = "int"
	case "pg_pgbouncer_enabled":
		kind = "bool"
	case "ansible_host", "replica_of":
		return addressSetting(key, text)
	}
	return typedSetting(kind, text, v)
}

func identifierList(text string) string {
	parts := strings.Split(text, ",")
	for i, part := range parts {
		parts[i] = strings.TrimSpace(part)
		if !groupLabel.MatchString(parts[i]) {
			return "<hidden>"
		}
	}
	return strings.Join(parts, ",")
}

// A catalog entry grants module membership, not permission to print an
// arbitrary string. In particular, pg_secret_key has CMDB type "string".
func typedSetting(kind, text string, v *Value) string {
	switch kind {
	case "int", "port", "int|string":
		if n, ok := nonNegativeInteger(v); ok {
			return strconv.FormatUint(n, 10)
		}
		if kind == "int|string" && text == "auto" {
			return text
		}
	case "bool":
		if v.Scalar != nil && v.Scalar.Kind == BoolScalar {
			return strconv.FormatBool(v.Scalar.Value == true)
		}
	case "float":
		if n, ok := nonNegativeInteger(v); ok {
			return strconv.FormatUint(n, 10)
		}
		if v.Scalar != nil {
			if n, ok := v.Scalar.Value.(float64); ok && !math.IsNaN(n) && !math.IsInf(n, 0) {
				return strconv.FormatFloat(n, 'g', -1, 64)
			}
		}
	case "enum", "identifier":
		if name := identifier(v); name != "" {
			return name
		}
	case "ip", "cidr4", "ip(s)":
		if kind == "ip(s)" && text == "*" {
			return text
		}
		return addressSetting("", text)
	case "path":
		if mountPath.MatchString(text) {
			return text
		}
	case "size", "interval":
		if n, ok := nonNegativeInteger(v); ok {
			return strconv.FormatUint(n, 10)
		}
		if quantity.MatchString(text) {
			return text
		}
	}
	return "<hidden>"
}

func addressSetting(key, text string) string {
	if validIPv4(text) || validIPv4CIDR(text) {
		return text
	}
	if key == "replica_of" {
		addr, port, _ := strings.Cut(text, " ")
		if p, err := strconv.ParseUint(port, 10, 16); err == nil && p > 0 && validIPv4(addr) {
			return addr + ":" + port
		}
	}
	return "<hidden>"
}
