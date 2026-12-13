package inventory

import (
	"regexp"
	"strings"
	"unicode"
)

// Pigsty writes one PostgreSQL name or extension.name to postgresql.auto.conf.
// SQL-level settings allow longer names such as Supabase's app.settings.jwt_exp.
var pgParameterName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*(\.[A-Za-z_][A-Za-z0-9_]*)*$`)

func (v *pigstyValidator) validatePGParameters(params *Value, field, typeCode string) {
	if params == nil || v.unverifiablePGField(params, field) || params.Kind == NullValue {
		return
	}
	if params.Kind != MappingValue {
		v.add(typeCode, SeverityError, params.Path, params, SourceRange{}, field+" must be a mapping")
		return
	}
	var sslSetting string
	for i := range params.Mapping {
		entry := &params.Mapping[i]
		name, ok := v.pgParameterKey(params, entry, field)
		if !ok || !v.validatePGParameterValue(&entry.Value, field) || field != "pg_parameters" {
			continue
		}
		switch name {
		case "listen_addresses":
			v.add("PIG_PG_LISTEN_IGNORED", SeverityWarning, entry.Path, &entry.Value, SourceRange{},
				"Pigsty ignores listen_addresses in pg_parameters. Use pg_listen instead")
		case "ssl_groups", "ssl_ecdh_curve":
			if sslSetting != "" && sslSetting != name {
				v.add("PIG_PG_SSL_GROUPS_CONFLICT", SeverityError, entry.Path, &entry.Value, SourceRange{},
					"set only one of ssl_groups and ssl_ecdh_curve in pg_parameters")
			}
			sslSetting = name
		}
	}
}

func (v *pigstyValidator) pgParameterKey(params *Value, entry *Entry, field string) (string, bool) {
	key := entry.Key
	text, _ := key.Value.(string)
	// Use the parent path and the precise key range for untrusted names.
	// An invalid key can itself contain a template or a pasted credential.
	if isCustomYAMLTag(key.Tag) || key.Tag == "!!merge" || hasJinjaExpression(text) {
		v.add("UNVERIFIABLE", SeverityInfo, params.Path, nil, key.Range, "cannot statically evaluate "+field+" keys")
		return "", false
	}
	name := strings.ToLower(text)
	if key.Kind != StringScalar || !pgParameterName.MatchString(text) ||
		field == "pg_parameters" && strings.Count(text, ".") > 1 {
		v.add("PIG_PG_PARAMETERS_KEY", SeverityError, params.Path, nil, key.Range, field+" requires a valid PostgreSQL parameter name")
		return "", false
	}
	switch name {
	case "include", "include_dir", "include_if_exists":
		v.add("PIG_PG_PARAMETERS_KEY", SeverityError, entry.Path, nil, key.Range, "file inclusion directives are not PostgreSQL parameters")
		return "", false
	}
	return name, true
}

// A null value is omitted by the templates. Only a statically known, non-null
// scalar can establish a conflict with another setting.
func (v *pigstyValidator) validatePGParameterValue(value *Value, field string) bool {
	if value.Kind == NullValue || v.unverifiablePGField(value, field+" value") {
		return false
	}
	if value.Kind != ScalarValue {
		v.add("PIG_PG_PARAMETERS_VALUE", SeverityError, value.Path, value, SourceRange{},
			field+" values must be scalars. Use a comma-separated string for list settings")
		return false
	}
	if text, _ := stringValue(value); strings.ContainsRune(text, '\x00') {
		v.add("PIG_PG_PARAMETERS_VALUE", SeverityError, value.Path, value, SourceRange{}, field+" values cannot contain NUL bytes")
		return false
	}
	return true
}

func (v *pigstyValidator) validatePGOptions(vars map[string]*Value, host bool) {
	if shard := vars["pg_shard"]; shard != nil && !v.unverifiablePGField(shard, "pg_shard") {
		if name, ok := stringValue(shard); !ok || name == "root" || !pigstyClusterName.MatchString(name) {
			v.add("PIG_PG_SHARD", SeverityError, shard.Path, shard, SourceRange{},
				"pg_shard must contain only letters, digits, and hyphens and cannot be root")
		}
	}
	if group := vars["pg_group"]; group != nil && !v.unverifiablePGField(group, "pg_group") {
		if _, ok := nonNegativeInteger(group); !ok {
			v.add("PIG_PG_GROUP", SeverityError, group.Path, group, SourceRange{}, "pg_group must be a non-negative integer")
		}
	}
	if password := vars["pg_etcd_password"]; password != nil && !v.unverifiablePGField(password, "pg_etcd_password") {
		if text, ok := stringValue(password); !ok || strings.ContainsFunc(text, unicode.IsSpace) {
			v.add("PIG_PG_ETCD_PASSWORD", SeverityError, password.Path, password, SourceRange{},
				"pg_etcd_password must be a string without whitespace. Use an empty string for the default")
		}
	}
	if groups := vars["pg_ssl_groups"]; groups != nil {
		if host {
			v.add("PIG_PG_SSL_GROUPS_SCOPE", SeverityError, groups.Path, groups, SourceRange{},
				"declare pg_ssl_groups in global or group vars")
		} else if !v.unverifiablePGField(groups, "pg_ssl_groups") && groups.Kind != NullValue {
			if text, ok := stringValue(groups); !ok || strings.ContainsAny(text, "\r\n\x00") {
				v.add("PIG_PG_SSL_GROUPS_TYPE", SeverityError, groups.Path, groups, SourceRange{},
					"pg_ssl_groups must be a single-line string or null")
			}
		}
	}
}

// The Patroni templates use pg_ssl_groups only for PG 18+ outside gpsql.
// An explicit list and an instance override are mutually exclusive. Check
// the nearest whole map, since a host can replace its group's pg_parameters.
func (v *pigstyValidator) validateHostSSLGroups(fields pgHostDefaults) {
	groups, ok := stringValue(fields.sslGroups)
	if !ok || isOpaqueValue(fields.sslGroups) || hasJinjaExpression(groups) {
		return
	}
	switch strings.TrimSpace(groups) {
	case "", "auto", "default":
		return
	}
	if version, known := nonNegativeInteger(fields.version); fields.version != nil && (!known || version < 18) {
		return
	}
	if mode, known := stringValue(fields.mode); fields.mode != nil && (!known || hasJinjaExpression(mode) || mode == "gpsql") {
		return
	}
	params := fields.parameters
	if params == nil || isOpaqueValue(params) {
		return
	}
	for i := range params.Mapping {
		entry := &params.Mapping[i]
		name, _ := entry.Key.Value.(string)
		if !strings.EqualFold(name, "ssl_groups") && !strings.EqualFold(name, "ssl_ecdh_curve") {
			continue
		}
		if entry.Value.Kind == ScalarValue && !v.unverifiablePGField(&entry.Value, "pg_parameters value") {
			v.add("PIG_PG_SSL_GROUPS_CONFLICT", SeverityError, entry.Path, &entry.Value, SourceRange{},
				"choose either explicit pg_ssl_groups or an instance TLS group setting in pg_parameters")
			return
		}
	}
}
