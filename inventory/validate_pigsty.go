package inventory

import (
	"cmp"
	"fmt"
	"net/netip"
	"regexp"
	"strings"
)

var (
	pigstyClusterName      = regexp.MustCompile(`^[A-Za-z0-9-]+$`)
	pigstyKafkaClusterName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*$`)
	pigstyDate             = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)
)

type pigstyValidator struct {
	doc           *Document
	diagnostics   []Diagnostic
	seenSeq       map[string]map[uint64]string
	memberships   map[string]map[string]string
	modulePresent map[string]bool
}

type moduleSpec struct {
	module  string
	seq     string
	cluster string
}

var pigstyModuleSpecs = []moduleSpec{
	{module: "infra", seq: "infra_seq"},
	{module: "etcd", seq: "etcd_seq", cluster: "etcd_cluster"},
	{module: "minio", seq: "minio_seq", cluster: "minio_cluster"},
	{module: "redis", seq: "redis_node", cluster: "redis_cluster"},
}

func validatePigsty(doc *Document) []Diagnostic {
	if doc.inventory == nil || doc.inventory.All == nil {
		return nil
	}
	v := &pigstyValidator{
		doc: doc, seenSeq: make(map[string]map[uint64]string),
		memberships: make(map[string]map[string]string), modulePresent: make(map[string]bool),
	}
	if allValue, exists := doc.Lookup(Keys("all")); exists && v.unverifiable(allValue, "all group") {
		return v.diagnostics
	}
	v.validateGlobal(doc.inventory.All)
	v.visitGroup(doc.inventory.All, pgHostDefaults{})
	v.validateScopedModuleIdentities(doc.inventory.All)
	return v.diagnostics
}

func validatePigstyCompleteness(doc *Document) []Diagnostic {
	if doc == nil || doc.inventory == nil || doc.inventory.All == nil {
		return nil
	}
	v := &pigstyValidator{
		doc: doc, seenSeq: make(map[string]map[uint64]string),
		memberships: make(map[string]map[string]string), modulePresent: make(map[string]bool),
	}
	all := doc.inventory.All
	if !isOpaqueValue(all.Vars) {
		vars := mappingValues(all.Vars)
		if _, exists := vars["version"]; !exists {
			v.add("PIG_VERSION_MISSING", SeverityWarning, AllVars("version"), nil, all.Range, "all.vars.version is not declared")
		}
		if _, exists := vars["region"]; !exists {
			v.add("PIG_REGION_MISSING", SeverityWarning, AllVars("region"), nil, all.Range, "all.vars.region is not declared")
		}
	}
	v.collectModulePresence(all)
	v.validateRequiredModules(all)
	return v.diagnostics
}

func (v *pigstyValidator) add(code string, severity Severity, path Path, source *Value, fallback SourceRange, message string) {
	rangeValue := fallback
	if source != nil {
		path = source.Path
		rangeValue = source.Range
	}
	v.diagnostics = append(v.diagnostics, Diagnostic{
		Code: code, Severity: severity, Path: clonePath(path), Range: rangeValue, Message: message,
	})
}

func (v *pigstyValidator) unverifiable(value *Value, subject string) bool {
	if !isOpaqueValue(value) {
		return false
	}
	v.add("UNVERIFIABLE", SeverityInfo, value.Path, value, SourceRange{}, "plaintext value is unavailable for "+subject+" validation")
	return true
}

func isOpaqueValue(value *Value) bool {
	return value != nil && (value.Alias != "" || isCustomYAMLTag(value.Tag))
}

func (v *pigstyValidator) validateGlobal(all *Group) {
	if all == nil {
		return
	}
	if v.unverifiable(all.Vars, "global declaration") {
		return
	}
	vars := mappingValues(all.Vars)
	admin, hasAdmin := vars["admin_ip"]
	if !hasAdmin {
		v.add("PIG_ADMIN_IP_REQUIRED", SeverityError, AllVars("admin_ip"), nil, all.Range, "all.vars.admin_ip is required")
	} else if !v.unverifiable(admin, "admin_ip") {
		address, ok := stringValue(admin)
		if !ok || !validIPv4(address) {
			v.add("PIG_ADMIN_IP", SeverityError, admin.Path, admin, SourceRange{}, "admin_ip must be a valid IPv4 address")
		}
	}
	if region, exists := vars["region"]; exists && !v.unverifiable(region, "region") {
		name, ok := stringValue(region)
		if !ok || name != "default" && name != "china" && name != "europe" {
			v.add("PIG_REGION", SeverityWarning, region.Path, region, SourceRange{}, "region should be default, china, or europe")
		}
	}
	v.validateDeclaredObjects(vars)
	v.validateVIP(vars, true)
}

func (v *pigstyValidator) collectModulePresence(group *Group) {
	if group == nil {
		return
	}
	if groupValue, exists := v.doc.Lookup(group.Path); exists && isOpaqueValue(groupValue) {
		v.markNamedModule(group.Name)
		return
	}
	if group.Name != "all" {
		v.collectGroupModulePresence(group)
		for _, host := range group.Hosts {
			v.collectHostModulePresence(host)
		}
	}
	for _, child := range group.Children {
		v.collectModulePresence(child)
	}
}

func (v *pigstyValidator) markNamedModule(groupName string) {
	for _, spec := range pigstyModuleSpecs {
		if groupName == spec.module {
			v.modulePresent[spec.module] = true
		}
	}
}

func (v *pigstyValidator) collectGroupModulePresence(group *Group) {
	vars := mappingValues(group.Vars)
	if hasAnyValue(vars, "pg_cluster") {
		v.modulePresent["pgsql"] = true
	}
	for _, spec := range pigstyModuleSpecs {
		if group.Name == spec.module || spec.cluster != "" && hasAnyValue(vars, spec.cluster) {
			v.modulePresent[spec.module] = true
		}
	}
}

func (v *pigstyValidator) collectHostModulePresence(host *Host) {
	if host == nil {
		return
	}
	vars := mappingValues(&host.Vars)
	if hasAnyValue(vars, "pg_cluster", "pg_seq", "pg_role") {
		v.modulePresent["pgsql"] = true
	}
	for _, spec := range pigstyModuleSpecs {
		if hasAnyValue(vars, spec.seq) || spec.cluster != "" && hasAnyValue(vars, spec.cluster) {
			v.modulePresent[spec.module] = true
		}
	}
}

func hasAnyValue(values map[string]*Value, keys ...string) bool {
	for _, key := range keys {
		if _, exists := values[key]; exists {
			return true
		}
	}
	return false
}

func (v *pigstyValidator) validateRequiredModules(all *Group) {
	if !v.modulePresent["infra"] {
		v.add("PIG_INFRA_GROUP_MISSING", SeverityWarning, Keys("all", "children", "infra"), nil, all.Range, "infra group is not declared")
	}
	if v.modulePresent["pgsql"] && !v.modulePresent["etcd"] {
		v.add("PIG_ETCD_GROUP_MISSING", SeverityWarning, Keys("all", "children", "etcd"), nil, all.Range, "etcd group is not declared for PostgreSQL")
	}
	globalVars := mappingValues(all.Vars)
	method, declared := globalVars["pgbackrest_method"]
	if !declared || v.modulePresent["minio"] {
		return
	}
	if v.unverifiable(method, "pgbackrest_method") {
		return
	}
	name, ok := stringValue(method)
	if ok && name == "minio" {
		v.add("PIG_MINIO_GROUP_MISSING", SeverityWarning, Keys("all", "children", "minio"), nil, all.Range, "minio group is not declared for the selected pgBackRest method")
	}
}

type pgHostDefaults struct {
	sequence *Value
	role     *Value
}

func (v *pigstyValidator) visitGroup(group *Group, defaults pgHostDefaults) {
	if group == nil {
		return
	}
	if groupValue, exists := v.doc.Lookup(group.Path); exists && v.unverifiable(groupValue, "group declaration") {
		return
	}
	if group.Name != "all" {
		v.validateGroupHostsShape(group)
	}

	varsReadable := !v.unverifiable(group.Vars, "group vars")
	groupVars := mappingValues(group.Vars)
	if varsReadable && group.Name != "all" {
		v.validateDeclaredObjects(groupVars)
	}
	if varsReadable {
		defaults.sequence = cmp.Or(groupVars["pg_seq"], defaults.sequence)
		defaults.role = cmp.Or(groupVars["pg_role"], defaults.role)
	} else {
		// An opaque mapping may override either inherited field.
		defaults = pgHostDefaults{sequence: group.Vars, role: group.Vars}
	}
	if group.Name != "all" {
		state := v.prepareGroupValidation(group, groupVars, varsReadable)
		state.pgDefaults = defaults
		for _, host := range group.Hosts {
			v.visitGroupHost(group, host, &state)
		}
		v.finishGroupValidation(state)
	}
	for _, child := range group.Children {
		v.visitGroup(child, defaults)
	}
}

type groupValidationState struct {
	pgDefaults      pgHostDefaults
	vars            map[string]*Value
	varsReadable    bool
	pgDeclared      bool
	pgIdentity      string
	vipNeedsAddress bool
	vipKnownMissing bool
	modules         map[string]bool
	identities      map[string]string
}

func (v *pigstyValidator) prepareGroupValidation(group *Group, groupVars map[string]*Value, varsReadable bool) groupValidationState {
	state := groupValidationState{
		vars: groupVars, varsReadable: varsReadable,
		vipKnownMissing: len(group.Hosts) == 0,
		modules:         make(map[string]bool), identities: make(map[string]string),
	}
	pgCluster, pgDeclared := groupVars["pg_cluster"]
	state.pgDeclared = pgDeclared
	if pgDeclared {
		v.modulePresent["pgsql"] = true
		state.pgIdentity = v.validateCluster(pgCluster, group.Name, true)
	}
	state.vipNeedsAddress = v.validateVIP(groupVars, false)
	for _, spec := range pigstyModuleSpecs {
		clusterValue, clusterDeclared := groupVars[spec.cluster]
		state.modules[spec.module] = group.Name == spec.module || clusterDeclared
		if !state.modules[spec.module] {
			continue
		}
		v.modulePresent[spec.module] = true
		state.identities[spec.module] = group.Name
		if spec.cluster != "" && clusterDeclared {
			state.identities[spec.module] = v.validateModuleIdentity(clusterValue, spec.cluster, group.Name)
		}
	}
	return state
}

func (v *pigstyValidator) visitGroupHost(group *Group, host *Host, state *groupValidationState) {
	if host == nil {
		return
	}
	if !validIPv4(host.Name) {
		v.add("PIG_HOST_IP", SeverityError, host.Path, nil, host.Range, fmt.Sprintf("host %q must be a valid IPv4 address", host.Name))
	}
	hostReadable := !v.unverifiable(&host.Vars, "host vars")
	hostVars := mappingValues(&host.Vars)
	if hostReadable {
		v.validateDeclaredObjects(hostVars)
		v.validateVIP(hostVars, true)
	}
	if state.vipNeedsAddress && hostReadable {
		if _, exists := hostVars["pg_vip_address"]; !exists {
			state.vipKnownMissing = true
		}
	}
	v.validatePGMembership(group, host, hostVars, hostReadable, state)
	for _, spec := range pigstyModuleSpecs {
		v.validateModuleMembership(spec, group, host, hostVars, hostReadable, state)
	}
}

func (v *pigstyValidator) validatePGMembership(group *Group, host *Host, hostVars map[string]*Value, hostReadable bool, state *groupValidationState) {
	hostCluster, hostDeclared := hostVars["pg_cluster"]
	_, hasSeq := hostVars["pg_seq"]
	_, hasRole := hostVars["pg_role"]
	if !state.pgDeclared && !hostDeclared && !hasSeq && !hasRole {
		return
	}
	v.modulePresent["pgsql"] = true
	v.registerMember("pgsql", group, host)
	identity := state.pgIdentity
	identityDeclared := state.pgDeclared || !state.varsReadable
	if hostDeclared {
		identity = v.validateCluster(hostCluster, group.Name, false)
		identityDeclared = true
	}
	if identity == "" {
		identity = group.Name
	}
	if !identityDeclared {
		v.add("PIG_IDENTITY_MISSING", SeverityError, host.Path, nil, host.Range, fmt.Sprintf("host %q has no pg_cluster identity", host.Name))
	}
	if hostReadable {
		v.validatePGHost(host, hostVars, identity, state.pgDefaults)
	}
}

func (v *pigstyValidator) validateModuleMembership(spec moduleSpec, group *Group, host *Host, hostVars map[string]*Value, hostReadable bool, state *groupValidationState) {
	hostCluster, clusterDeclared := hostVars[spec.cluster]
	seqValue, hasSeq := hostVars[spec.seq]
	if !state.modules[spec.module] && !clusterDeclared && !hasSeq {
		return
	}
	v.modulePresent[spec.module] = true
	v.registerMember(spec.module, group, host)
	identity := state.identities[spec.module]
	identityDeclared := state.modules[spec.module] || !state.varsReadable
	if identity == "" {
		identity = group.Name
	}
	if clusterDeclared {
		identity = v.validateModuleIdentity(hostCluster, spec.cluster, group.Name)
		identityDeclared = true
	}
	if spec.cluster != "" && !identityDeclared {
		v.add("PIG_IDENTITY_MISSING", SeverityError, host.Path, nil, host.Range, fmt.Sprintf("host %q has no %s identity", host.Name, spec.cluster))
	}
	if !hostReadable {
		return
	}
	if !hasSeq {
		v.add("PIG_SEQ_REQUIRED", SeverityError, host.Path.ChildKey(spec.seq), nil, host.Range, fmt.Sprintf("host %q requires %s", host.Name, spec.seq))
	} else {
		v.validateSequence(host, seqValue, spec.seq, identity)
	}
}

func (v *pigstyValidator) finishGroupValidation(state groupValidationState) {
	if state.vipNeedsAddress && state.vipKnownMissing {
		enabled := state.vars["pg_vip_enabled"]
		parent, _ := enabled.Path.Parent()
		v.add("PIG_VIP_ADDRESS_REQUIRED", SeverityError, parent.ChildKey("pg_vip_address"), nil, enabled.Range, "pg_vip_address is required at group scope or for every declared host when pg_vip_enabled is true")
	}
}

func (v *pigstyValidator) validateGroupHostsShape(group *Group) {
	hostsPath := group.Path.ChildKey("hosts")
	hosts, declared := v.doc.Lookup(hostsPath)
	if !declared {
		if len(group.Children) == 0 {
			v.add("PIG_GROUP_HOSTS_REQUIRED", SeverityError, hostsPath, nil, group.Range, fmt.Sprintf("group %q must declare hosts", group.Name))
		}
		return
	}
	if v.unverifiable(hosts, "group hosts") {
		return
	}
	if (hosts.Kind == NullValue || hosts.Kind == MappingValue && len(hosts.Mapping) == 0) && len(group.Children) == 0 {
		v.add("PIG_GROUP_HOSTS_EMPTY", SeverityError, hostsPath, hosts, group.Range, fmt.Sprintf("group %q has no hosts", group.Name))
	}
}

func (v *pigstyValidator) validateCluster(value *Value, groupName string, compareGroup bool) string {
	if v.unverifiable(value, "pg_cluster") {
		return groupName
	}
	name, ok := stringValue(value)
	if !ok {
		v.add("PIG_PG_CLUSTER_TYPE", SeverityError, value.Path, value, SourceRange{}, "pg_cluster must be a string")
		return groupName
	}
	if compareGroup && name != groupName {
		v.add("PIG_PG_CLUSTER_GROUP", SeverityWarning, value.Path, value, SourceRange{}, "pg_cluster differs from its declaring group name")
	}
	if !pigstyClusterName.MatchString(name) {
		v.add("PIG_PG_CLUSTER", SeverityError, value.Path, value, SourceRange{}, "pg_cluster must contain only letters, digits, and hyphens")
		return groupName
	}
	return name
}

func (v *pigstyValidator) validateModuleIdentity(value *Value, field, fallback string) string {
	if v.unverifiable(value, field) {
		return fallback
	}
	identity, ok := stringValue(value)
	if !ok || identity == "" || strings.TrimSpace(identity) != identity {
		v.add("PIG_IDENTITY_TYPE", SeverityError, value.Path, value, SourceRange{}, field+" must be a non-empty string")
		return fallback
	}
	return identity
}

func (v *pigstyValidator) validatePGHost(host *Host, vars map[string]*Value, identity string, defaults pgHostDefaults) {
	if seq := cmp.Or(vars["pg_seq"], defaults.sequence); seq == nil {
		v.add("PIG_PG_SEQ_REQUIRED", SeverityError, host.Path.ChildKey("pg_seq"), nil, host.Range, fmt.Sprintf("host %q requires pg_seq", host.Name))
	} else {
		v.validateSequence(host, seq, "pg_seq", identity)
	}
	if role := cmp.Or(vars["pg_role"], defaults.role); role == nil {
		v.add("PIG_PG_ROLE_REQUIRED", SeverityError, host.Path.ChildKey("pg_role"), nil, host.Range, fmt.Sprintf("host %q requires pg_role", host.Name))
	} else if !v.unverifiable(role, "pg_role") {
		name, ok := stringValue(role)
		if !ok || !validPGRole(name) {
			v.add("PIG_PG_ROLE", SeverityError, role.Path, role, SourceRange{}, fmt.Sprintf("pg_role for host %q must be primary, replica, standby, offline, or delayed", host.Name))
		}
	}
	if upstream, exists := vars["pg_upstream"]; exists && !v.unverifiable(upstream, "pg_upstream") {
		address, ok := stringValue(upstream)
		if !ok || !validIPv4(address) {
			v.add("PIG_PG_UPSTREAM", SeverityError, upstream.Path, upstream, SourceRange{}, "pg_upstream must be a valid IPv4 address")
		}
	}
}

func (v *pigstyValidator) registerMember(module string, group *Group, host *Host) {
	if v.memberships[module] == nil {
		v.memberships[module] = make(map[string]string)
	}
	previous, exists := v.memberships[module][host.Name]
	if exists && previous != group.Path.String() {
		v.add("PIG_HOST_MULTI_GROUP", SeverityError, host.Path, nil, host.Range, fmt.Sprintf("host %q belongs to multiple %s groups: %s and %s", host.Name, module, previous, group.Path.String()))
		return
	}
	v.memberships[module][host.Name] = group.Path.String()
}

func (v *pigstyValidator) validateSequence(host *Host, value *Value, name, identity string) {
	if v.unverifiable(value, name) {
		return
	}
	sequence, ok := nonNegativeInteger(value)
	if !ok {
		v.add("PIG_SEQ_TYPE", SeverityError, value.Path, value, SourceRange{}, fmt.Sprintf("%s for host %q must be a non-negative integer", name, host.Name))
		return
	}
	scope := name + "\x00" + identity
	if v.seenSeq[scope] == nil {
		v.seenSeq[scope] = make(map[uint64]string)
	}
	if previous, exists := v.seenSeq[scope][sequence]; exists {
		v.add("PIG_SEQ_DUPLICATE", SeverityError, value.Path, value, SourceRange{}, fmt.Sprintf("%s %d is duplicated by hosts %q and %q for identity %q", name, sequence, previous, host.Name, identity))
		return
	}
	v.seenSeq[scope][sequence] = host.Name
}

// validateVIP validates explicit declarations and reports whether a true
// enablement still needs an address supplied by its enclosing group hosts.
func (v *pigstyValidator) validateVIP(vars map[string]*Value, enforceAddress bool) bool {
	enabled, hasEnabled := vars["pg_vip_enabled"]
	address, hasAddress := vars["pg_vip_address"]
	addressNeeded := false
	if hasEnabled && !v.unverifiable(enabled, "pg_vip_enabled") {
		if enabled.Kind != ScalarValue || enabled.Scalar == nil || enabled.Scalar.Kind != BoolScalar {
			v.add("PIG_VIP_ENABLED_TYPE", SeverityError, enabled.Path, enabled, SourceRange{}, "pg_vip_enabled must be a boolean")
		} else {
			addressNeeded, _ = enabled.Scalar.Value.(bool)
		}
	}
	if addressNeeded && !hasAddress && enforceAddress {
		parent, _ := enabled.Path.Parent()
		v.add("PIG_VIP_ADDRESS_REQUIRED", SeverityError, parent.ChildKey("pg_vip_address"), nil, enabled.Range, "pg_vip_address is required when pg_vip_enabled is true")
	}
	if hasAddress && !v.unverifiable(address, "pg_vip_address") {
		text, ok := stringValue(address)
		if !ok || !validIPv4CIDR(text) {
			v.add("PIG_VIP_ADDRESS", SeverityError, address.Path, address, SourceRange{}, "pg_vip_address must be a valid IPv4 CIDR")
		}
	}
	return addressNeeded && !hasAddress
}

func validPGRole(role string) bool {
	return role == "primary" || role == "replica" || role == "standby" || role == "offline" || role == "delayed"
}

func validIPv4(value string) bool {
	address, err := netip.ParseAddr(value)
	return err == nil && address.Is4()
}

func validIPv4CIDR(value string) bool {
	prefix, err := netip.ParsePrefix(value)
	return err == nil && prefix.Addr().Is4()
}

func stringValue(value *Value) (string, bool) {
	if value == nil || value.Kind != ScalarValue || value.Scalar == nil || value.Scalar.Kind != StringScalar {
		return "", false
	}
	text, ok := value.Scalar.Value.(string)
	if !ok {
		return "", false
	}
	return text, true
}

func nonNegativeInteger(value *Value) (uint64, bool) {
	if value == nil || value.Kind != ScalarValue || value.Scalar == nil || value.Scalar.Kind != IntegerScalar {
		return 0, false
	}
	switch number := value.Scalar.Value.(type) {
	case int:
		return uint64(number), number >= 0
	case int64:
		return uint64(number), number >= 0
	case uint64:
		return number, true
	case uint:
		return uint64(number), true
	default:
		return 0, false
	}
}
