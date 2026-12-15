package inventory

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestPGParametersAndOptions(t *testing.T) {
	for _, tc := range []struct {
		name, fields, code string
	}{
		{"empty", "pg_parameters: {}", ""},
		{"null", "pg_parameters: null", ""},
		{"scalars", `pg_parameters: {work_mem: 32MB, random_page_cost: 1.1, log_connections: false, max_connections: 10, a: null, b: '', cron.database_name: postgres}`, ""},
		{"list string", `pg_parameters: {shared_preload_libraries: 'citus, pg_stat_statements', search_path: '"$user", public'}`, ""},
		{"multiline string", `pg_parameters: {custom.test: "a\nb\rc\\d"}`, ""},
		{"extension listener", "pg_parameters: {mysql.listen_addresses: '*'}", ""},
		{"filtered listener", "pg_parameters: {LISTEN_ADDRESSES: '*'}", "PIG_PG_LISTEN_IGNORED"},
		{"list", "pg_parameters: [private_value]", "PIG_PG_PARAMETERS_TYPE"},
		{"string", "pg_parameters: private_value", "PIG_PG_PARAMETERS_TYPE"},
		{"nested map", "pg_parameters: {work_mem: {mb: 16}}", "PIG_PG_PARAMETERS_VALUE"},
		{"nested list", "pg_parameters: {work_mem: [private_value]}", "PIG_PG_PARAMETERS_VALUE"},
		{"NUL", `pg_parameters: {work_mem: "private_value\0"}`, "PIG_PG_PARAMETERS_VALUE"},
		{"non-string key", "pg_parameters: {true: 1}", "PIG_PG_PARAMETERS_KEY"},
		{"pasted key", `pg_parameters: {"private_value=a": 1}`, "PIG_PG_PARAMETERS_KEY"},
		{"dotted key", "pg_parameters: {app.settings.jwt_exp: 3600}", "PIG_PG_PARAMETERS_KEY"},
		{"empty component", "pg_parameters: {app.: 1}", "PIG_PG_PARAMETERS_KEY"},
		{"directive", "pg_parameters: {INCLUDE: null}", "PIG_PG_PARAMETERS_KEY"},
		{"optional directive", "pg_parameters: {include_if_exists: private_value}", "PIG_PG_PARAMETERS_KEY"},
		{"quoted merge", "pg_parameters: {'<<': 1}", "PIG_PG_PARAMETERS_KEY"},
		{"merge", "base: &m {x: 1}, pg_parameters: {<<: *m}", "UNVERIFIABLE"},
		{"alias", "base: &m {x: 1}, pg_parameters: *m", "UNVERIFIABLE"},
		{"vault", "pg_parameters: !vault private_value", "UNVERIFIABLE"},
		{"tagged collection", "pg_parameters: !opaque {work_mem: [private_value]}", "UNVERIFIABLE"},
		{"vault setting", "pg_parameters: {work_mem: !vault private_value}", "UNVERIFIABLE"},
		{"dynamic map", "pg_parameters: '{{ private_value }}'", "UNVERIFIABLE"},
		{"dynamic key", "pg_parameters: {'{{ private_value }}': 1}", "UNVERIFIABLE"},
		{"dynamic setting", "pg_parameters: {work_mem: '{{ private_value }}'}", "UNVERIFIABLE"},
		{"SQL names", "pg_databases: [{name: app, parameters: {app.settings.jwt_exp: 3600, work_mem: DEFAULT}}]", ""},
		{"user setting", "pg_users: [{name: u, password: x, parameters: {search_path: [private_value]}}]", "PIG_PG_PARAMETERS_VALUE"},
		{"default role", "pg_default_roles: [{name: reader, parameters: {work_mem: [private_value]}}]", "PIG_PG_PARAMETERS_VALUE"},
		{"no login", "pg_users: [{name: reader, login: false}]", ""},
		{"login", "pg_users: [{name: reader, login: true}]", "PIG_USER_PASSWORD_MISSING"},
		{"removed user", "pg_users: [{name: reader, state: absent}]", ""},
		{"user state", "pg_users: [{name: reader, state: recreate}]", "PIG_USER_FIELD_TYPE"},
		{"user name", "pg_users: [{name: _u-1.team@example.org, state: create, login: false}]", ""},
		{"invalid user", "pg_users: [{name: BadUser, state: absent}]", "PIG_USER_FIELD_TYPE"},
		{"long user", "pg_users: [{name: " + strings.Repeat("a", 64) + ", state: absent}]", "PIG_USER_FIELD_TYPE"},
		{"templated user", "pg_users: [{name: '{{ private_value }}', login: false}]", "UNVERIFIABLE"},
		{"templated password", "pg_users: [{name: app, password: '{{ private_value }}'}]", "UNVERIFIABLE"},
		{"templated login", "pg_users: [{name: app, login: '{{ private_value }}'}]", "UNVERIFIABLE"},
		{"templated state", "pg_users: [{name: app, state: '{{ private_value }}'}]", "UNVERIFIABLE"},
		{"db states", "pg_databases: [{name: old, state: absent}, {name: new, state: recreate, is_template: true, strategy: wal_log}]", ""},
		{"db locale", "pg_databases: [{name: app, template: template0, locale_provider: icu, icu_locale: zh-Hans, icu_rules: ''}]", ""},
		{"db builtin", "pg_databases: [{name: app, template: template0, locale_provider: builtin, builtin_locale: C.UTF-8, strategy: FILE_COPY}]", ""},
		{"bad db name", "pg_databases: [{name: ''}]", "PIG_DATABASE_FIELD_TYPE"},
		{"bad db state", "pg_databases: [{name: old, state: drop}]", "PIG_DATABASE_FIELD_TYPE"},
		{"bad db provider", "pg_databases: [{name: app, locale_provider: xyz}]", "PIG_DATABASE_FIELD_TYPE"},
		{"bad db strategy", "pg_databases: [{name: app, strategy: xyz}]", "PIG_DATABASE_FIELD_TYPE"},
		{"extensions", "pg_databases: [{name: app, extensions: [postgis, {name: vector, schema: public, version: '0.5.1'}, {name: old, state: absent}]}]", ""},
		{"missing extension name", "pg_databases: [{name: app, extensions: [{schema: public}]}]", "PIG_DATABASE_FIELD_TYPE"},
		{"bad extension", "pg_databases: [{name: app, extensions: [42]}]", "PIG_DATABASE_FIELD_TYPE"},
		{"bad extension state", "pg_databases: [{name: app, extensions: [{name: vector, state: drop}]}]", "PIG_DATABASE_FIELD_TYPE"},
		{"db setting", "pg_databases: [{name: app, parameters: {work_mem: {a: 1}}}]", "PIG_PG_PARAMETERS_VALUE"},
		{"db type", "pg_databases: [{name: app, parameters: [private_value]}]", "PIG_DATABASE_FIELD_TYPE"},
		{"other mapping", "other: {pg_parameters: [private_value]}", ""},
		{"other list", "other: [{parameters: [private_value]}]", ""},
		{"tls conflict", "pg_parameters: {ssl_groups: a, SSL_ECDH_CURVE: b}", "PIG_PG_SSL_GROUPS_CONFLICT"},
		{"tls null", "pg_parameters: {ssl_groups: a, ssl_ecdh_curve: null}", ""},
		{"tls dynamic", "pg_parameters: {ssl_groups: a, ssl_ecdh_curve: '{{ private_value }}'}", "UNVERIFIABLE"},
		{"tls explicit", "pg_ssl_groups: '?X25519MLKEM768/?X25519:prime256v1:secp384r1'", ""},
		{"tls type", "pg_ssl_groups: [private_value]", "PIG_PG_SSL_GROUPS_TYPE"},
		{"shard", "pg_shard: pg-app, pg_group: 0", ""},
		{"shard root", "pg_shard: root", "PIG_PG_SHARD"},
		{"shard number", "pg_group: false", "PIG_PG_GROUP"},
		{"shard negative", "pg_group: -1", "PIG_PG_GROUP"},
		{"shard expression", "pg_group: '{{ private_value }}'", "UNVERIFIABLE"},
		{"default etcd", "pg_etcd_password: ''", ""},
		{"null etcd", "pg_etcd_password: null", "PIG_PG_ETCD_PASSWORD"},
		{"etcd whitespace", "pg_etcd_password: 'private_value other'", "PIG_PG_ETCD_PASSWORD"},
		{"etcd vault", "pg_etcd_password: !vault private_value", "UNVERIFIABLE"},
		{"service port zero", "pg_services: [{name: app, port: 0}]", "PIG_SERVICE_PORT"},
		{"service port bounds", "pg_services: [{name: a, port: 1}, {name: b, port: 65535}]", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := "all:\n  vars: {admin_ip: 10.0.0.1, " + tc.fields + "}\n"
			doc, err := Parse("parameters.yml", []byte(source))
			if err != nil {
				t.Fatal(err)
			}
			got := doc.Validate(PigstyRules)
			if string(doc.Bytes()) != source {
				t.Fatal("validation rewrote the document")
			}
			if tc.code == "" && len(got) == 0 {
				return
			}
			if len(got) != 1 || got[0].Code != tc.code {
				t.Fatalf("want %q, got %+v", tc.code, got)
			}
			want := SeverityError
			switch tc.code {
			case "UNVERIFIABLE":
				want = SeverityInfo
			case "PIG_PG_LISTEN_IGNORED", "PIG_USER_PASSWORD_MISSING":
				want = SeverityWarning
			}
			if got[0].Severity != want || got[0].Range.Start.Line != 2 || len(got[0].Path) == 0 {
				t.Fatalf("expected located %s, got %+v", want, got)
			}
			if encoded, err := json.Marshal(got); err != nil || strings.Contains(string(encoded), "private_value") {
				t.Fatal("unsafe diagnostic")
			}
		})
	}
}

func TestPGInvalidKeysKeepDistinctLocations(t *testing.T) {
	const source = `all:
  vars:
    admin_ip: 10.0.0.1
    pg_parameters:
      private_value=a: 1
      private_value=b: 2
`
	doc, err := Parse("keys.yml", []byte(source))
	if err != nil {
		t.Fatal(err)
	}
	got := doc.Validate(PigstyRules, PigstyRules)
	if len(got) != 2 {
		t.Fatalf("want one diagnostic per key, got %+v", got)
	}
	for i, d := range got {
		if d.Code != "PIG_PG_PARAMETERS_KEY" || d.Path.String() != "/all/vars/pg_parameters" || d.Range.Start.Line != 5+i {
			t.Fatalf("invalid key location: %+v", d)
		}
	}
}

func TestPGParameterDeclarationScopes(t *testing.T) {
	const source = `all:
  vars: {admin_ip: 10.0.0.1}
  hosts: {10.0.0.1: {pg_parameters: {work_mem: [1]}}}
  children:
    region:
      vars: {pg_parameters: {cron.database_name: {db: app}}}
      children:
        pg-test:
          vars: {pg_cluster: pg-test}
          hosts:
            10.0.0.2: {pg_seq: 1, pg_role: primary, pg_parameters: {shared_buffers: [1]}}
additional:
  vars: {pg_parameters: [work_mem]}
  hosts: {10.0.0.3: {pg_parameters: {work_mem: [1]}}}
opaque: !hidden {vars: {pg_parameters: [private_value]}}
`
	doc, err := Parse("scopes.yml", []byte(source))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"/all/hosts/10.0.0.1/pg_parameters/work_mem",
		"/all/children/region/vars/pg_parameters/cron.database_name",
		"/all/children/region/children/pg-test/hosts/10.0.0.2/pg_parameters/shared_buffers",
		"/additional/vars/pg_parameters",
		"/additional/hosts/10.0.0.3/pg_parameters/work_mem",
	}
	got := doc.Validate(PigstyRules)
	if len(got) != len(want)+1 || got[len(want)].Code != "UNVERIFIABLE" || got[len(want)].Path.String() != "/opaque" {
		t.Fatalf("unexpected diagnostics: %+v", got)
	}
	for i, path := range want {
		d := got[i]
		start, end := d.Range.Start.Offset, d.Range.End.Offset
		if d.Severity != SeverityError || d.Path.String() != path || end <= start || !strings.HasPrefix(source[start:end], "[") && !strings.HasPrefix(source[start:end], "{") {
			t.Errorf("expected a collection error at %s, got %+v", path, d)
		}
	}
}

func TestPGSettingsWithHostOverrides(t *testing.T) {
	const source = `all:
  vars: {admin_ip: 10.0.0.1, pg_ssl_groups: nist, pg_version: 18}
  children:
    pg-a:
      vars: {pg_cluster: pg-a, pg_parameters: {SSL_GROUPS: private_value}}
      hosts: {10.0.0.1: {pg_seq: 1, pg_role: primary}}
`
	for _, tc := range []struct{ name, from, to, code string }{
		{"inherited conflict", "", "", "PIG_PG_SSL_GROUPS_CONFLICT"},
		{"host replaces whole map", "pg_seq: 1", "pg_seq: 1, pg_parameters: {}", ""},
		{"host override", "pg_seq: 1", "pg_seq: 1, pg_parameters: {ssl_ecdh_curve: private_value}", "PIG_PG_SSL_GROUPS_CONFLICT"},
		{"host setting", "pg_seq: 1", "pg_seq: 1, pg_ssl_groups: default", "PIG_PG_SSL_GROUPS_SCOPE"},
		{"auto", "nist", "auto", ""},
		{"default", "nist", "default", ""},
		{"null", "nist", "null", ""},
		{"opaque", "nist", "!vault private_value", "UNVERIFIABLE"},
		{"older PG", "pg_version: 18", "pg_version: 17", ""},
		{"gpsql", "pg_version: 18", "pg_mode: gpsql", ""},
		{"reserved cluster", "pg_cluster: pg-a, pg_parameters: {SSL_GROUPS: private_value}", "pg_cluster: root", "PIG_PG_CLUSTER"},
		{"templated seq", "pg_seq: 1", "pg_seq: '{{ private_value }}', pg_parameters: null", "UNVERIFIABLE"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			doc, err := Parse("ssl.yml", []byte(strings.Replace(source, tc.from, tc.to, 1)))
			if err != nil {
				t.Fatal(err)
			}
			got := doc.Validate(PigstyRules)
			if tc.code == "" && len(got) == 0 {
				return
			}
			if len(got) != 1 || got[0].Code != tc.code || HasErrors(got) == (tc.code == "UNVERIFIABLE") {
				t.Errorf("want %q, got %+v", tc.code, got)
			}
		})
	}
}

func TestPGSequenceRequiresKnownClusterForUniqueness(t *testing.T) {
	const source = `all:
  vars: {admin_ip: 10.0.0.1}
  children:
    db:
      hosts:
        10.0.0.1: {pg_cluster: "private-cluster", pg_seq: 6789, pg_role: primary}
        10.0.0.2: {pg_cluster: "private-cluster", pg_seq: 6789, pg_role: replica}
`
	for _, cluster := range []string{"private-cluster", "{{ private_value }}"} {
		doc, err := Parse("sequence.yml", []byte(strings.ReplaceAll(source, "private-cluster", cluster)))
		if err != nil {
			t.Fatal(err)
		}
		got := doc.Validate(PigstyRules)
		if hasDiagnostic(got, "PIG_SEQ_DUPLICATE") != (cluster == "private-cluster") || hasDiagnostic(got, "UNVERIFIABLE") != (cluster != "private-cluster") {
			t.Fatalf("unexpected diagnostics: %+v", got)
		}
		if data, err := json.Marshal(got); err != nil || strings.Contains(string(data), "private") || strings.Contains(string(data), "6789") {
			t.Fatal("cluster or sequence leaked in diagnostics")
		}
	}
}
