package inventory

import (
	"maps"
	"slices"
	"testing"
)

func TestClusterSettingsLayers(t *testing.T) {
	doc, err := Parse("test", []byte(`all:
  vars:
    pg_version: 16
    pg_port: 5416
    pg_conf: tiny.yml
    pg_users: [{name: one}, {name: two}]
    pg_parameters: {work_mem: 64MB, statement_timeout: 5000}
    pg_safeguard: true
    pgbackrest_method: local
    patroni_port: 8010
    pgb_hba_rules: []
    redis_password: SECRET
    pg_not_in_catalog: SECRET
    pg_monitor_password: SECRET
    pg_exporter_url: 'postgres://SECRET'
    pg_secret_key: SECRET
  children:
    east:
      vars: {pg_version: 17, pg_port: 5417, pg_conf: oltp.yml, pgbackrest_method: minio}
      children:
        sales:
          vars:
            pg_cluster: pg-sales
            pg_port: 5433
            pg_conf: !vault SECRET
            pg_safeguard: false
            pg_users: []
            pg_parameters: {work_mem: 128MB}
            pg_shared_buffer_ratio: 0.25
            pgbouncer_enabled: false
            pg_delay: 0
            pg_weight: null
            node_tune: olap
          hosts:
            192.0.2.1: {pg_seq: 1, pg_role: primary, pg_port: 5444}
            192.0.2.2: {pg_seq: 2, pg_role: replica}
        archive: {vars: {pg_cluster: pg-archive}, hosts: {}}
    west:
      vars: {pg_cluster: pg-west}
      hosts: {192.0.2.3: {pg_seq: 1, pg_role: primary}}
`))
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range doc.Instances("")["pgsql"] {
		if m.ClusterSettings != nil {
			t.Error("overview unexpectedly collected cluster settings")
		}
	}
	members := doc.Instances("pgsql")["pgsql"]
	if len(members) != 4 {
		t.Fatal(len(members))
	}
	for _, m := range members {
		got := map[string]string{}
		for k, v := range m.ClusterSettings {
			got[k] = v.Text
		}
		switch m.Cluster {
		case "pg-sales":
			want := map[string]string{
				"pg_cluster": "pg-sales", "pg_version": "17", "pg_port": "5433", "pg_conf": "<hidden>",
				"pg_users": "[0 items]", "pg_parameters": "{1 key}", "pg_safeguard": "false",
				"pgbackrest_method": "minio", "patroni_port": "8010", "pgb_hba_rules": "[0 items]",
				"pg_monitor_password": "<hidden>", "pg_exporter_url": "<hidden>", "pg_secret_key": "<hidden>",
				"pg_shared_buffer_ratio": "0.25", "pgbouncer_enabled": "false", "pg_delay": "0", "pg_weight": "null",
			}
			if !maps.Equal(got, want) {
				t.Errorf("unexpected cluster settings: %v", got)
			}
		case "pg-archive":
			if got["pg_conf"] != "oltp.yml" || got["pg_port"] != "5417" || got["pg_users"] != "[2 items]" || m.Host != "" {
				t.Error(got)
			}
		case "pg-west":
			if got["pg_conf"] != "tiny.yml" || got["pg_port"] != "5416" || got["pg_version"] != "16" || got["pgbackrest_method"] != "local" {
				t.Error(got)
			}
		default:
			t.Fatalf("unexpected cluster %q", m.Cluster)
		}
	}
}

func TestClusterSettingsPGObjectNames(t *testing.T) {
	doc, err := Parse("test", []byte(`all:
  vars:
    pg_users: [{name: replaced}]
    pg_databases: [{name: Sales-1, owner: secret}, {name: 'postgres://secret'}, {name: events}]
  children:
    parent:
      vars:
        pg_users:
          - &role {name: reader, password: secret, comment: secret}
          - *role
          - {name: !vault secret}
          - !vault {name: secret}
          - {name: "{{ secret }}"}
          - {password: secret}
          - secret
          - {name: writer}
      children:
        db:
          vars: {pg_cluster: pg-sales}
          hosts: {192.0.2.1: {pg_seq: 1, pg_databases: [{name: archive}], pg_users: !vault secret}}
        spare:
          vars: {pg_cluster: pg-spare, pg_databases: [], pg_users: null}
`))
	if err != nil {
		t.Fatal(err)
	}
	members := doc.ClusterInstances("pgsql")
	if len(members) != 2 {
		t.Fatal(len(members))
	}
	sales, spare := members[0], members[1]
	if sales.ClusterSettings["pg_users"].Text != "[reader, <hidden>, <hidden>, <hidden>, <hidden>, <hidden>, <hidden>, writer]" ||
		sales.ClusterSettings["pg_databases"].Text != "[Sales-1, <hidden>, events]" ||
		!slices.Equal(sales.Settings, []string{"pg_seq=1", "pg_databases=[archive]", "pg_users=<hidden>"}) {
		t.Fatal(sales)
	}
	if spare.ClusterSettings["pg_databases"].Text != "[]" || spare.ClusterSettings["pg_users"].Text != "null" {
		t.Fatal(spare)
	}
}

func TestClusterSettingsModuleOwnership(t *testing.T) {
	doc, err := Parse("test", []byte(`all:
  vars:
    node_tune: olap
    haproxy_enabled: true
    repo_enabled: true
    grafana_port: 3000
    pg_conf: tiny.yml
    patroni_enabled: true
    redis_max_memory: 64MB
    redis_cluster: cache
    etcd_port: 2380
    minio_secret_key: secret
    vault_domain: vault.example
    kafka_cluster: events
    kafka_port: 9092
    mysql_cluster: my-data
    mysql_backup_enabled: false
    juice_cache: /mnt/cache
    juice_instances: {logs: {path: /logs, meta: SECRET}}
  hosts:
    192.0.2.1: {infra_seq: 1, redis_node: 2, redis_instances: {6379: {}, 6380: {}}, etcd_seq: 1, minio_seq: 1, vault_seq: 2, kafka_seq: 1, mysql_seq: 1, pg_cluster: pg-main, pg_seq: 1}
`))
	if err != nil {
		t.Fatal(err)
	}
	for module, want := range map[string]map[string]string{
		"pgsql": {"pg_conf": "tiny.yml", "patroni_enabled": "true"},
		"infra": {"repo_enabled": "true", "grafana_port": "3000"},
		"node":  {"node_tune": "olap", "haproxy_enabled": "true"},
		"redis": {"redis_max_memory": "64MB", "redis_cluster": "cache"},
		"etcd":  {"etcd_port": "2380"},
		"minio": {"minio_secret_key": "<hidden>"},
		"vault": {"vault_domain": "vault.example"},
		"kafka": {"kafka_cluster": "events", "kafka_port": "9092"},
		"mysql": {"mysql_cluster": "my-data", "mysql_backup_enabled": "false"},
		"juice": {"juice_cache": "/mnt/cache", "juice_instances": "{1 key}"},
	} {
		members := doc.Instances(module)[module]
		if len(members) == 0 {
			t.Fatalf("missing %s", module)
		}
		for _, m := range members {
			got := map[string]string{}
			for key, value := range m.ClusterSettings {
				got[key] = value.Text
			}
			if !maps.Equal(got, want) {
				t.Errorf("%s settings: got %v, want %v", module, got, want)
			}
		}
	}
}
