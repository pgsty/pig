package inventory

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
)

// roles/pgsql/tasks/user.yml checks business users before either action.
const (
	pgUserNamePattern = `^[a-z_][a-z0-9_@.-]{0,62}$`
	pgUserNameType    = "a username matching " + pgUserNamePattern
	pgStrategyType    = "FILE_COPY or WAL_LOG"
)

var (
	pgUserName        = regexp.MustCompile(pgUserNamePattern)
	defaultRoleFields = map[string]string{
		"name": "nonempty_string", "password": "string", "login": "bool", "superuser": "bool",
		"createdb": "bool", "createrole": "bool", "inherit": "bool", "replication": "bool",
		"bypassrls": "bool", "pgbouncer": "bool", "connlimit": "integer", "expire_in": "integer",
		"expire_at": "date", "comment": "string", "roles": "user_role[]", "parameters": "mapping",
		"pool_mode": "enum:transaction,session,statement", "pool_connlimit": "integer",
	}
	userFields = func() map[string]string {
		fields := maps.Clone(defaultRoleFields)
		fields["name"] = pgUserNameType
		fields["state"] = "enum:create,absent"
		return fields
	}()
	userRoleFields = map[string]string{
		"name": "nonblank_string", "state": "enum:grant,revoke,absent",
		"admin": "nullable_bool", "set": "nullable_bool", "inherit": "nullable_bool",
	}
	databaseFields = map[string]string{
		"name": "nonempty_string", "baseline": "string", "pgbouncer": "bool", "schemas": "schema[]",
		"extensions": "extension[]", "comment": "string", "owner": "string", "template": "string",
		"encoding": "string", "locale": "string", "lc_collate": "string", "lc_ctype": "string",
		"locale_provider": "enum:libc,icu,builtin", "icu_locale": "string", "icu_rules": "string", "builtin_locale": "string",
		"state": "enum:create,absent,recreate", "is_template": "bool", "strategy": pgStrategyType,
		"tablespace": "string", "allowconn": "bool", "revokeconn": "bool",
		"register_datasource": "bool", "connlimit": "integer", "pool_auth_user": "string",
		"pool_mode": "enum:transaction,session,statement", "pool_size": "integer",
		"pool_size_min": "integer", "pool_reserve": "integer", "pool_connlimit": "integer",
		"parameters": "mapping",
	}
	databaseSchemaFields = map[string]string{
		"name": "nonempty_string", "owner": "nonempty_string", "state": "enum:create,absent",
	}
	databaseExtensionFields = map[string]string{
		"name": "nonempty_string", "schema": "nonempty_string", "version": "nonempty_string", "state": "enum:create,absent",
	}
	serviceFields = map[string]string{
		"name": "string", "port": "integer", "ip": "string", "selector": "string",
		"backup": "string", "dest": "enum:default,postgres,pgbouncer", "check": "string",
		"maxconn": "integer", "options": "string", "balance": "enum:roundrobin,leastconn",
	}
	hbaFields = map[string]struct{}{
		"title": {}, "rules": {}, "addr": {}, "auth": {}, "user": {}, "db": {}, "order": {},
	}
	hbaAddressAliases = map[string]struct{}{
		"world": {}, "intra": {}, "infra": {}, "admin": {}, "local": {}, "localhost": {}, "cluster": {},
	}
	hbaAuthAliases = map[string]struct{}{
		"deny": {}, "trust": {}, "pwd": {}, "sha": {}, "scram-sha-256": {}, "md5": {},
		"ssl": {}, "ssl-md5": {}, "ssl-sha": {}, "os": {}, "ident": {}, "peer": {}, "cert": {},
	}
	reservedServicePorts = map[uint64]struct{}{
		5432: {}, 6432: {}, 5433: {}, 5434: {}, 5436: {}, 5438: {},
		9100: {}, 9101: {}, 9630: {}, 9631: {}, 9080: {},
	}
)

// Object declarations can also appear in all.hosts or a top-level Ansible
// group outside all.children. Only descend through Inventory structure.
func (v *pigstyValidator) validateObjectScopes(group *Group) {
	node := v.doc.values[pathKey(group.Path)]
	if isOpaqueValue(node) {
		return
	}
	v.validateDeclaredObjects(mappingValues(group.Vars), false)
	if hosts, _ := node.LookupKey("hosts"); !isOpaqueValue(hosts) {
		for _, host := range group.Hosts {
			v.validateDeclaredObjects(mappingValues(&host.Vars), true)
		}
	}
	if children, _ := node.LookupKey("children"); !isOpaqueValue(children) {
		for _, child := range group.Children {
			v.validateObjectScopes(child)
		}
	}
}

func (v *pigstyValidator) validateDeclaredObjects(vars map[string]*Value, host bool) {
	v.validatePGParameters(vars["pg_parameters"], "pg_parameters", "PIG_PG_PARAMETERS_TYPE")
	v.validatePGOptions(vars, host)
	for _, name := range []string{"pg_users", "pg_default_roles"} {
		if value, exists := vars[name]; exists {
			v.validateUsers(name, value)
		}
	}
	if value, exists := vars["pg_databases"]; exists {
		v.validateDatabases(value)
	}
	if value, exists := vars["pg_services"]; exists {
		v.validateServices(value)
	}
	for _, name := range []string{"pg_hba_rules", "pgb_hba_rules", "pg_default_hba_rules", "pgb_default_hba_rules"} {
		if value, exists := vars[name]; exists {
			v.validateHBA(name, value)
		}
	}
}

func (v *pigstyValidator) validateUsers(name string, value *Value) {
	items, ok := v.declarationSequence("PIG_USERS_LIST", name, value)
	if !ok {
		return
	}
	known := userFields
	if name == "pg_default_roles" {
		known = defaultRoleFields
	}
	for index := range items {
		item := &items[index]
		if v.unverifiable(item, name+" item") {
			continue
		}
		if item.Kind != MappingValue {
			v.add("PIG_USER_ITEM", SeverityError, item.Path, item, SourceRange{}, name+" items must be mappings")
			continue
		}
		fields := mappingValues(item)
		if _, exists := fields["name"]; !exists {
			v.add("PIG_USER_NAME_REQUIRED", SeverityError, item.Path.ChildKey("name"), nil, item.Range, name+" item requires name")
		}
		if name == "pg_users" && fields["password"] == nil && createsLogin(fields) {
			v.add("PIG_USER_PASSWORD_MISSING", SeverityWarning, item.Path.ChildKey("password"), nil, item.Range, "pg_users item does not declare password")
		}
		v.validateFields("PIG_USER", item, known, nil)
	}
}

func createsLogin(fields map[string]*Value) bool {
	if state := fields["state"]; state != nil {
		action, _ := stringValue(state)
		if isOpaqueValue(state) || action != "create" {
			return false
		}
	}
	login := fields["login"]
	return login == nil || !isOpaqueValue(login) && isScalarKind(login, BoolScalar) && login.Scalar.Value == true
}

func (v *pigstyValidator) validateDatabases(value *Value) {
	items, ok := v.declarationSequence("PIG_DATABASES_LIST", "pg_databases", value)
	if !ok {
		return
	}
	for index := range items {
		item := &items[index]
		if v.unverifiable(item, "pg_databases item") {
			continue
		}
		if item.Kind != MappingValue {
			v.add("PIG_DATABASE_ITEM", SeverityError, item.Path, item, SourceRange{}, "pg_databases items must be mappings")
			continue
		}
		fields := mappingValues(item)
		if _, exists := fields["name"]; !exists {
			v.add("PIG_DATABASE_NAME_REQUIRED", SeverityError, item.Path.ChildKey("name"), nil, item.Range, "pg_databases item requires name")
		}
		v.validateFields("PIG_DATABASE", item, databaseFields, nil)
	}
}

func (v *pigstyValidator) validateServices(value *Value) {
	items, ok := v.declarationSequence("PIG_SERVICES_LIST", "pg_services", value)
	if !ok {
		return
	}
	ports := make(map[uint64]Path)
	for index := range items {
		item := &items[index]
		if v.unverifiable(item, "pg_services item") {
			continue
		}
		if item.Kind != MappingValue {
			v.add("PIG_SERVICE_ITEM", SeverityError, item.Path, item, SourceRange{}, "pg_services items must be mappings")
			continue
		}
		fields := mappingValues(item)
		if _, exists := fields["name"]; !exists {
			v.add("PIG_SERVICE_NAME_REQUIRED", SeverityError, item.Path.ChildKey("name"), nil, item.Range, "pg_services item requires name")
		}
		port, exists := fields["port"]
		if !exists {
			v.add("PIG_SERVICE_PORT_REQUIRED", SeverityError, item.Path.ChildKey("port"), nil, item.Range, "pg_services item requires port")
		} else if !v.unverifiablePGField(port, "pg_services port") {
			number, integer := nonNegativeInteger(port)
			if !integer || number == 0 || number > 65535 {
				v.add("PIG_SERVICE_PORT", SeverityError, port.Path, port, SourceRange{}, "pg_services port must be an integer between 1 and 65535")
			} else {
				if _, duplicate := ports[number]; duplicate {
					v.add("PIG_SERVICE_PORT_DUPLICATE", SeverityError, port.Path, port, SourceRange{}, "pg_services port is duplicated")
				} else {
					ports[number] = clonePath(port.Path)
				}
				if _, reserved := reservedServicePorts[number]; reserved {
					v.add("PIG_SERVICE_PORT_RESERVED", SeverityWarning, port.Path, port, SourceRange{}, "pg_services port may be reserved by a built-in service")
				}
			}
		}
		v.validateFields("PIG_SERVICE", item, serviceFields, map[string]struct{}{"port": {}})
	}
}

func (v *pigstyValidator) declarationSequence(code, subject string, value *Value) ([]Value, bool) {
	if v.unverifiablePGField(value, subject) {
		return nil, false
	}
	if value == nil || value.Kind != SequenceValue {
		path := Path(nil)
		if value != nil {
			path = value.Path
		}
		v.add(code, SeverityError, path, value, SourceRange{}, subject+" must be a sequence")
		return nil, false
	}
	return value.Sequence, true
}

func (v *pigstyValidator) validateFields(prefix string, item *Value, known map[string]string, skip map[string]struct{}) {
	for index := range item.Mapping {
		entry := &item.Mapping[index]
		name := fmt.Sprint(entry.Key.Value)
		expected, recognized := known[name]
		if !recognized {
			v.add(prefix+"_FIELD_UNKNOWN", SeverityWarning, entry.Path, &entry.Value, SourceRange{}, "declaration contains an unknown field "+name)
			continue
		}
		if _, skipped := skip[name]; skipped {
			continue
		}
		if name == "parameters" {
			v.validatePGParameters(&entry.Value, name, prefix+"_FIELD_TYPE")
			continue
		}
		if v.unverifiablePGField(&entry.Value, name) {
			continue
		}
		if !v.valueMatchesType(&entry.Value, expected) {
			v.add(prefix+"_FIELD_TYPE", SeverityError, entry.Path, &entry.Value, SourceRange{}, name+" must be "+expected)
		}
	}
}

func isScalarKind(value *Value, kind ScalarKind) bool {
	return value != nil && value.Kind == ScalarValue && value.Scalar != nil && value.Scalar.Kind == kind
}

func stringMatchesType(text, expected string) bool {
	switch expected {
	case pgUserNameType:
		return pgUserName.MatchString(text)
	case pgStrategyType:
		return strings.EqualFold(text, "FILE_COPY") || strings.EqualFold(text, "WAL_LOG")
	case "string":
		return true
	case "nonempty_string":
		return text != ""
	case "nonblank_string":
		return strings.TrimSpace(text) != ""
	case "date":
		return pigstyDate.MatchString(text)
	}
	choices, ok := strings.CutPrefix(expected, "enum:")
	return ok && slices.Contains(strings.Split(choices, ","), text)
}

func (v *pigstyValidator) valueMatchesType(value *Value, expected string) bool {
	if text, ok := stringValue(value); ok {
		return stringMatchesType(text, expected)
	}
	switch expected {
	case "integer":
		return isScalarKind(value, IntegerScalar)
	case "float":
		return isScalarKind(value, FloatScalar)
	case "bool":
		return isScalarKind(value, BoolScalar)
	case "nullable_bool":
		return (value != nil && value.Kind == NullValue) || isScalarKind(value, BoolScalar)
	case "sequence":
		return value != nil && value.Kind == SequenceValue
	case "mapping":
		return value != nil && value.Kind == MappingValue
	case "string[]":
		return v.sequenceMatchesType(value, "string")
	case "mapping[]":
		return v.sequenceMatchesType(value, "mapping")
	case "user_role[]":
		return v.namedItemsMatchType(value, userRoleFields)
	case "schema[]":
		return v.namedItemsMatchType(value, databaseSchemaFields)
	case "extension[]":
		return v.namedItemsMatchType(value, databaseExtensionFields)
	}
	return false
}

// Memberships, schemas and extensions accept a name or a mapping with a name field.
func (v *pigstyValidator) namedItemsMatchType(value *Value, fields map[string]string) bool {
	if value == nil || value.Kind != SequenceValue {
		return false
	}
	for index := range value.Sequence {
		item := &value.Sequence[index]
		if v.unverifiablePGField(item, "sequence item") {
			continue
		}
		if v.valueMatchesType(item, fields["name"]) {
			continue
		}
		if !v.namedMappingMatchesType(item, fields) {
			return false
		}
	}
	return true
}

func (v *pigstyValidator) namedMappingMatchesType(item *Value, fields map[string]string) bool {
	if item == nil || item.Kind != MappingValue {
		return false
	}
	hasName := false
	for index := range item.Mapping {
		entry := &item.Mapping[index]
		field := fmt.Sprint(entry.Key.Value)
		expected, recognized := fields[field]
		if !recognized {
			return false
		}
		if field == "name" {
			hasName = true
		}
		if v.unverifiablePGField(&entry.Value, field) {
			continue
		}
		if !v.valueMatchesType(&entry.Value, expected) {
			return false
		}
	}
	return hasName
}

func (v *pigstyValidator) sequenceMatchesType(value *Value, expected string) bool {
	if value == nil || value.Kind != SequenceValue {
		return false
	}
	valid := true
	for index := range value.Sequence {
		item := &value.Sequence[index]
		if v.unverifiable(item, "sequence item") {
			continue
		}
		if expected == "mapping" {
			valid = valid && item.Kind == MappingValue
		} else {
			_, ok := stringValue(item)
			valid = valid && ok
		}
	}
	return valid
}

func (v *pigstyValidator) validateHBA(name string, value *Value) {
	items, ok := v.declarationSequence("PIG_HBA_LIST", name, value)
	if !ok {
		return
	}
	for index := range items {
		v.validateHBAItem(name, &items[index])
	}
}

func (v *pigstyValidator) validateHBAItem(name string, item *Value) {
	if v.unverifiable(item, name+" item") {
		return
	}
	if item.Kind != MappingValue {
		v.add("PIG_HBA_ITEM", SeverityError, item.Path, item, SourceRange{}, name+" items must be mappings")
		return
	}
	fields := mappingValues(item)
	if _, exists := fields["title"]; !exists {
		v.add("PIG_HBA_TITLE_MISSING", SeverityWarning, item.Path.ChildKey("title"), nil, item.Range, name+" item does not declare title")
	}
	v.validateHBAFieldNames(name, item)
	if v.validateHBARules(name, fields) {
		return
	}
	v.validateHBARequiredFields(name, item, fields)
	v.validateHBAAddress(name, fields["addr"])
	v.validateHBAAuth(name, fields["auth"])
}

func (v *pigstyValidator) validateHBAFieldNames(name string, item *Value) {
	for index := range item.Mapping {
		entry := &item.Mapping[index]
		field := fmt.Sprint(entry.Key.Value)
		if _, known := hbaFields[field]; !known {
			v.add("PIG_HBA_FIELD_UNKNOWN", SeverityWarning, entry.Path, &entry.Value, SourceRange{}, name+" item contains an unknown field "+field)
		}
	}
}

func (v *pigstyValidator) validateHBARules(name string, fields map[string]*Value) bool {
	rules, exists := fields["rules"]
	if !exists {
		return false
	}
	if !v.unverifiable(rules, name+" rules") && !v.valueMatchesType(rules, "string[]") {
		v.add("PIG_HBA_RULES_TYPE", SeverityError, rules.Path, rules, SourceRange{}, name+" rules must be a sequence of strings")
	}
	return true
}

func (v *pigstyValidator) validateHBARequiredFields(name string, item *Value, fields map[string]*Value) {
	for _, required := range []string{"addr", "auth", "user", "db"} {
		if _, exists := fields[required]; !exists {
			v.add("PIG_HBA_FIELD_REQUIRED", SeverityError, item.Path.ChildKey(required), nil, item.Range, name+" item requires "+required)
		}
	}
}

func (v *pigstyValidator) validateHBAAddress(name string, address *Value) {
	if address == nil || v.unverifiable(address, name+" addr") {
		return
	}
	text, stringType := stringValue(address)
	_, alias := hbaAddressAliases[text]
	if !stringType || !alias && !validIPv4CIDR(text) {
		v.add("PIG_HBA_ADDR", SeverityError, address.Path, address, SourceRange{}, name+" addr must be a known alias or valid IPv4 CIDR")
	}
}

func (v *pigstyValidator) validateHBAAuth(name string, auth *Value) {
	if auth == nil || v.unverifiable(auth, name+" auth") {
		return
	}
	text, stringType := stringValue(auth)
	_, alias := hbaAuthAliases[text]
	if !stringType || !alias {
		v.add("PIG_HBA_AUTH", SeverityError, auth.Path, auth, SourceRange{}, name+" auth must be a supported alias")
	}
}
