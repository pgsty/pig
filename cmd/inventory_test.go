package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	inventorycli "pig/cli/inventory"
	"pig/internal/config"
	"pig/internal/output"

	"github.com/spf13/cobra"
)

func TestInventoryDescModulesCLI(t *testing.T) {
	dir := t.TempDir()
	projectFile(t, dir, "pigsty.yml", `all:
  vars:
    juice_instances:
      home: {path: /home, port: 9567, meta: 'postgres://PRIVATE_SENTINEL'}
  children:
    infra: {hosts: {192.0.2.1: {infra_seq: 1, repo_enabled: false}}}
    db:
      vars: {pg_cluster: pg-sales, pg_role: replica}
      hosts:
        192.0.2.1: {pg_seq: 1, pg_role: primary, pg_admin_password: PRIVATE_SENTINEL}
        192.0.2.2: {pg_seq: 2, pg_weight: 20, pg_offline_query: true, note: PRIVATE_SENTINEL}
    other:
      hosts: {192.0.2.3: {pg_cluster: pg-sales, pg_seq: 3, pg_role: standby}}
    cache:
      vars: {redis_cluster: redis-ms}
      hosts:
        192.0.2.2:
          redis_node: 4
          redis_instances: {6379: {}, 6380: {replica_of: '192.0.2.2 6379', password: PRIVATE_SENTINEL}}
    platform:
      hosts:
        192.0.2.1: {vault_seq: 1, kafka_cluster: kf_main, kafka_seq: 2, kafka_role: broker}
        192.0.2.2: {mysql_cluster: my-data, mysql_seq: 3, node_cluster: storage}
        192.0.2.3: {juice_instances: {archive: {path: /archive, meta: PRIVATE_SENTINEL}}}
`, 0600)
	for _, pair := range [][2]string{{"i", "info"}, {"d", "desc"}, {"de", "desc"}, {"ls", "list"}} {
		short := projectCLI(t, dir, 0, "inv", pair[0], "-i", "pigsty.yml")
		long := projectCLI(t, dir, 0, "inventory", pair[1], "-i", "pigsty.yml")
		if short != long {
			t.Fatalf("alias %s differs from %s", pair[0], pair[1])
		}
	}
	table := strings.Join(strings.Fields(projectCLI(t, dir, 0, "inv", "d", "-i", "pigsty.yml")), " ")
	for _, row := range []string{
		"│ NODE PGSQL INFRA ETCD MINIO VAULT REDIS KAFKA MYSQL JUICE │",
		"│ 192.0.2.1 pg-sales-1 (primary) infra-1 - - vault-1 - kf_main-2 - home │",
		"│ 192.0.2.2 pg-sales-2 (replica) - - - - redis-ms-4 - my-data-3 home │",
		"│ 192.0.2.3 pg-sales-3 (standby) - - - - - - - archive │",
	} {
		if !strings.Contains(table, row) {
			t.Errorf("missing %q in %s", row, table)
		}
	}
	for _, tc := range []struct{ module, count, field string }{
		{"Node", "2 clusters · 3 instances", "storage · 1 instance"},
		{"pGsQl", "1 cluster · 3 instances", "pg_offline_query=true"},
		{"INFRA", "1 cluster · 1 instance", "repo_enabled=false"},
		{"etcd", "0 clusters · 0 instances", "ETCD"},
		{"MinIO", "0 clusters · 0 instances", "MINIO"},
		{"Vault", "1 cluster · 1 instance", "vault-1"},
		{"REDIS", "1 cluster · 2 instances", "redis-ms-4-6380"},
		{"Kafka", "1 cluster · 1 instance", "kafka_role=broker"},
		{"mySQL", "1 cluster · 1 instance", "my-data-3"},
		{"JUICE", "2 clusters · 3 instances", "path=/archive"},
	} {
		s := projectCLI(t, dir, 0, "inv", "d", tc.module, "-i", "pigsty.yml")
		if !strings.Contains(s, tc.count) || !strings.Contains(s, tc.field) || strings.Contains(s, "\x1b") {
			t.Errorf("module %s: %s", tc.module, s)
		}
	}
	for _, args := range [][]string{{""}, {"PRIVATE_SENTINEL/"}, {"node", "invalid/name"}} {
		out := projectCLI(t, dir, 2, append([]string{"-o", "json", "inv", "d", "-i", "missing.yml"}, args...)...)
		if !strings.Contains(out, "desc [MODULE|CLUSTER]...") || len(args) > 1 && !strings.Contains(out, "argument 2") {
			t.Fatal(out)
		}
	}
}

func TestInventoryDescAndDiffAliases(t *testing.T) {
	dir := t.TempDir()
	projectFile(t, dir, "current.yml", "all: {vars: {pg_version: 17}}\n", 0600)
	projectFile(t, dir, "other.yml", "all: {vars: {pg_version: 18}}\n", 0600)
	run := func(name string, exit int, args ...string) string {
		return projectCLI(t, dir, exit, append([]string{"-o", "json", "-i", "current.yml", "inv", name}, args...)...)
	}
	diff := run("diff", 0, "other.yml")
	if short := run("df", 0, "other.yml"); short != diff || !strings.Contains(short, "pig.inventory.diff/v1") || !strings.Contains(short, "/pg_version") {
		t.Fatal(short)
	}
	for _, name := range []string{"d", "de"} {
		// An existing filename must not change which command the alias selects.
		if out := run(name, 2, "other.yml"); !strings.Contains(out, "pig inventory desc") {
			t.Fatal(out)
		}
	}
}

func TestInventoryDescSelectorsCLI(t *testing.T) {
	dir := t.TempDir()
	projectFile(t, dir, "db.yml", `all:
  vars:
    pg_users: [{name: global_reader, password: PRIVATE_SENTINEL}]
    pg_databases: [{name: inherited}]
    pg_hba_rules: []
  children:
    main:
      vars:
        pg_cluster: pgsql
        pg_users: [{name: writer, password: PRIVATE_SENTINEL}, {name: report@example.org}]
      hosts:
        192.0.2.1: {pg_seq: 1, pg_role: primary, etcd_seq: 1}
        192.0.2.2: {pg_seq: 2, pg_role: replica, pg_users: [{name: local_reader}]}
    second:
      vars: {pg_cluster: etcd, pg_databases: [{name: orders}, {name: history}]}
      hosts: {192.0.2.3: {pg_seq: 1}}
    empty: {vars: {pg_cluster: pg-spare, pg_users: []}}
    upper: {hosts: {192.0.2.4: {pg_seq: 1, pg_cluster: ETCD}}}
    cache: {vars: {redis_cluster: cache-db}, hosts: {192.0.2.5: {redis_node: 1}}}
`, 0600)
	run := func(selectors ...string) string {
		return projectCLI(t, dir, 0, append([]string{"inv", "d", "-i", "db.yml"}, selectors...)...)
	}
	one := run("pgsql")
	for _, want := range []string{"pgsql · 2 instances", "pg_users=[writer, report@example.org]  pg_databases=[inherited]\n   pg_hba_rules=", "pg_users=[local_reader]"} {
		if !strings.Contains(one, want) {
			t.Fatalf("missing %q in %s", want, one)
		}
	}
	if strings.Contains(one, "global_reader") || strings.Contains(one, "192.0.2.3") ||
		strings.Index(one, "pg_users=[local_reader]") > strings.Index(one, "pg_cluster=pgsql") {
		t.Fatal(one)
	}
	module := run("PGSQL")
	if module != run("PgSQL") || !strings.Contains(module, "4 clusters · 4 instances") ||
		!strings.Contains(module, "pg_users=[2 items]") || strings.Contains(module, "writer") || strings.Contains(module, "local_reader") {
		t.Fatal(module)
	}
	mixed := run("etcd", "ETCD", "pg-spare", "MinIO", "pgsql", "PGSQL", "etcd")
	if strings.Count(mixed, "db.yml") != 1 || strings.Count(mixed, "pg_databases=[orders, history]") != 2 {
		t.Fatal(mixed)
	}
	rest := mixed
	for _, part := range []string{
		"PGSQL · etcd · 1 instance", "pg_users=[global_reader]", "pg_databases=[orders, history]",
		"ETCD · 1 cluster · 1 instance", "etcd-1  192.0.2.1", "pg-spare · 0 instances", "pg_users=[]",
		"MINIO · 0 clusters · 0 instances", "pgsql · 2 instances", "pg_users=[writer, report@example.org]",
		"PGSQL · 4 clusters · 4 instances", "pg_users=[2 items]", "PGSQL · etcd · 1 instance",
	} {
		var ok bool
		if _, rest, ok = strings.Cut(rest, part); !ok {
			t.Fatalf("expected %q in order:\n%s", part, mixed)
		}
	}
	if cache := run("cache-db"); !strings.Contains(cache, "cache-db-1") {
		t.Fatal(cache)
	}
	for _, bad := range []string{"main", "PRIVATE_SENTINEL", "PG-SPARE", "no-such-cluster"} {
		got := projectCLI(t, dir, 2, "-o", "json", "inv", "d", "pgsql", bad, "-i", "db.yml")
		if !strings.Contains(got, "argument 2") || strings.Contains(got, bad) || strings.Contains(got, `"data"`) {
			t.Fatal(got)
		}
	}
}

func TestInventoryDescNamedModulesCLI(t *testing.T) {
	dir := t.TempDir()
	projectFile(t, dir, "db.yml", `all:
  vars:
    infra_portal:
      home: {domain: home.example.org, endpoint: 'https://PRIVATE_SENTINEL'}
      metrics: {domain: !vault PRIVATE_SENTINEL}
    infra_services: [{name: Monitor Targets, url: PRIVATE_SENTINEL}]
    minio_buckets: [{name: inherited}]
    minio_users: [{access_key: PRIVATE_SENTINEL, secret_key: PRIVATE_SENTINEL, policy: readonly}]
  children:
    core:
      hosts:
        192.0.2.1: {infra_seq: 1, etcd_seq: 1, vault_seq: 1}
        192.0.2.2: {etcd_seq: 2, vault_seq: 2}
        192.0.2.3: {etcd_seq: 3, etcd_learner: true, vault_seq: 3}
      vars: {node_cluster: vault, vault_cluster: vault, etcd_root_password: PRIVATE_SENTINEL}
    storage:
      vars:
        node_cluster: minio
        minio_cluster: minio
        minio_buckets: [{name: photos}, {name: logs, versioning: true}]
        minio_data: '/data{1...4}'
      hosts: {192.0.2.4: {minio_seq: 1}}
    events:
      vars:
        kafka_cluster: kf_main
        kafka_topics: [{name: orders.v1, partitions: 6, replication_factor: 3, config: {token: PRIVATE_SENTINEL}}]
        kafka_users: [{name: publisher, password: PRIVATE_SENTINEL}]
      hosts: {192.0.2.5: {kafka_seq: 1, kafka_role: broker}}
    other:
      vars: {kafka_cluster: kf-empty}
      hosts: {}
    db:
      vars:
        mysql_cluster: my-db
        node_cluster: my-db
        mysql_users: [{name: mysql_reader, password: PRIVATE_SENTINEL}]
        mysql_databases: [{name: orders}]
      hosts: {192.0.2.6: {mysql_seq: 1}}
    fs:
      vars:
        node_cluster: mounts
        haproxy_services: [{name: backend, servers: [PRIVATE_SENTINEL]}]
        juice_instances:
          jfs: {path: /fs, owner: bob, group: staff, mode: '0750', port: 9567, meta: 'redis://PRIVATE_SENTINEL', data: PRIVATE_SENTINEL}
          logs: {path: /logs, unit: logfs}
        apps: {dashboard: {conf: {password: PRIVATE_SENTINEL}}}
      hosts: {192.0.2.7: {}}
    sentinel:
      vars:
        redis_cluster: redis-ha
        redis_sentinel_monitor: [{name: redis-ms, password: PRIVATE_SENTINEL}]
      hosts: {192.0.2.8: {redis_node: 1, redis_instances: {26379: {}, 26380: {}}}}
    documents:
      hosts: {192.0.2.9: {mongo_seq: 1, mongo_cluster: docs, mongo_pgurl: PRIVATE_SENTINEL}}
`, 0600)
	run := func(args ...string) string {
		return projectCLI(t, dir, 0, append([]string{"inv", "d", "-i", "db.yml"}, args...)...)
	}
	for _, tc := range []struct{ module, fallback string }{
		{"KAFKA", "kafka"}, {"JUICE", "juicefs"}, {"JUICE", "JUICEFS"}, {"MINIO", "MinIO"}, {"REDIS", "redis"},
	} {
		if run(tc.module) != run(tc.fallback) {
			t.Errorf("%s did not fall back to %s", tc.fallback, tc.module)
		}
	}
	compact := run("INFRA", "ETCD", "MINIO", "KAFKA", "VAULT", "JUICE")
	for _, want := range []string{"infra_portal={2 keys}", "minio_buckets=[2 items]", "KAFKA · 2 clusters", "kafka_users=[1 item]"} {
		if !strings.Contains(compact, want) {
			t.Fatalf("missing %q in %s", want, compact)
		}
	}
	if strings.Contains(compact, "quorum") || strings.Contains(compact, "photos") || strings.Contains(compact, "orders.v1") {
		t.Fatal(compact)
	}
	args := []string{"infra", "etcd", "minio", "vault", "kf_main", "kf-empty", "my-db", "jfs", "logs", "redis-ha", "mounts", "dashboard", "docs"}
	text := strings.Join(strings.Fields(run(args...)), " ")
	for _, want := range []string{
		"INFRA · infra · 1 instance", "infra_portal=[home (home.example.org), metrics]", "infra_services=[Monitor Targets]",
		"ETCD · etcd · 3 instances · quorum 2/2 · 1 learner", "etcd_learner=true",
		"MINIO · minio · 1 instance", "minio_buckets=[photos, logs]", "minio_users=[policy=readonly]", "minio_data=/data{1...4}",
		"VAULT · vault · 3 instances · quorum 2/3", "KAFKA · kf_main · 1 instance", "kafka_users=[publisher]",
		"kafka_topics=[orders.v1 (partitions=6 replication_factor=3)]", "KAFKA · kf-empty · 0 instances",
		"MYSQL · my-db · 1 instance", "mysql_databases=[orders]", "mysql_users=[mysql_reader]",
		"JUICE · jfs · 1 instance", "juicefs-jfs 192.0.2.7 path=/fs owner=bob group=staff mode=0750 port=9567", "unit=logfs",
		"REDIS · redis-ha · 2 instances", "redis_sentinel_monitor=[redis-ms]", "NODE · mounts · 1 instance",
		"haproxy_services=[backend]", "APP · dashboard · 1 instance", "MONGO · docs · 1 instance",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in %s", want, text)
		}
	}
	if strings.Contains(text, "inherited") || strings.Contains(run("jfs"), "/logs") ||
		strings.Contains(text, "juice_instances=") || strings.Contains(text, "apps=") {
		t.Fatal(text)
	}
	for _, format := range []string{"json", "yaml"} {
		result := run(append([]string{"-o", format}, args...)...)
		if strings.Count(result, "pig.inventory.cluster/v1") != len(args) {
			t.Fatal(result)
		}
		for _, hidden := range []string{"photos", "readonly", "orders.v1", "publisher", "mysql_reader", "/fs", "home.example.org", "quorum", "redis-ms"} {
			if strings.Contains(result, hidden) {
				t.Fatalf("%s exposed %q", format, hidden)
			}
		}
	}
}

func TestInventoryDescAmbiguousCluster(t *testing.T) {
	dir := t.TempDir()
	projectFile(t, dir, "db.yml", `all:
  hosts:
    192.0.2.1: {mysql_cluster: same-name, mysql_seq: 1, kafka_cluster: same-name, kafka_seq: 1}
`, 0600)
	out := projectCLI(t, dir, 2, "-o", "json", "inv", "d", "-i", "db.yml", "MYSQL", "same-name")
	if !strings.Contains(out, "pig inventory desc argument 2 matches multiple clusters") || !strings.Contains(out, "KAFKA, MYSQL") ||
		strings.Contains(out, "same-name") || strings.Contains(out, "192.0.2.1") {
		t.Fatal(out)
	}
}

func TestInventoryDescSelectionOutput(t *testing.T) {
	dir := t.TempDir()
	projectFile(t, dir, "db.yml", `all:
  children:
    first:
      vars:
        pg_cluster: pg-example
        pg_databases: [{name: sales_db, comment: PRIVATE_SENTINEL}]
      hosts: {192.0.2.1: {pg_seq: 1, pg_users: [{name: db_reader, password: PRIVATE_SENTINEL}]}}
    other: {vars: {pg_cluster: pg-other}, hosts: {}}
`, 0600)
	for _, format := range []string{"json", "json-pretty", "yaml"} {
		args := []string{"-o", format, "inventory", "desc", "-i", "db.yml", "pg-example"}
		one := projectCLI(t, dir, 0, args...)
		many := projectCLI(t, dir, 0, append(args, "PGSQL", "ETCD", "pg-example")...)
		if !strings.Contains(one, "pig.inventory.cluster/v1") || strings.Contains(one, "other") ||
			!strings.Contains(many, "pig.inventory.selection/v1") || strings.Count(many, "pig.inventory.cluster/v1") != 2 ||
			strings.Count(many, "pig.inventory.module/v1") != 2 || strings.Count(many, "db.yml") != 1 {
			t.Fatal(one, many)
		}
		for _, hidden := range []string{"pg-example", "pg-other", "sales_db", "db_reader", "password", "\x1b"} {
			if strings.Contains(one+many, hidden) {
				t.Fatalf("exposed %q in %s output", hidden, format)
			}
		}
		if format == "yaml" {
			continue
		}
		var result struct {
			Data struct {
				Results []struct {
					Module       string
					ClusterCount int `json:"cluster_count"`
				}
			}
		}
		if err := json.Unmarshal([]byte(many), &result); err != nil {
			t.Fatal(err)
		}
		views := result.Data.Results
		if len(views) != 4 || views[0].ClusterCount != 1 || views[1].ClusterCount != 2 ||
			views[2].Module != "etcd" || views[2].ClusterCount != 0 || views[3] != views[0] {
			t.Fatal(many)
		}
	}
}

func TestInventoryDescModuleOutput(t *testing.T) {
	dir := t.TempDir()
	projectFile(t, dir, "db.yml", `all:
  children:
    db:
      vars: {pg_cluster: pg-internal}
      hosts: {192.0.2.1: {pg_seq: 6, pg_role: primary, pg_weight: 87, custom: PRIVATE_SENTINEL}}
    empty: {vars: {pg_cluster: pg-unused}, hosts: {}}
`, 0600)
	for _, format := range []string{"json", "json-pretty", "yaml"} {
		out := projectCLI(t, dir, 0, "-o", format, "inv", "d", "PGSQL", "-i", "db.yml")
		if !strings.Contains(out, "pig.inventory.module/v1") || !strings.Contains(out, "pg_weight") ||
			strings.Contains(out, "pg-internal") || strings.Contains(out, "pg-unused") || strings.Contains(out, "pg_weight=") || strings.Contains(out, "\x1b") {
			t.Fatal(out)
		}
		if format == "yaml" {
			continue
		}
		var r struct {
			Data struct {
				Module   string
				Clusters []struct {
					Instances []json.RawMessage
				}
				ClusterCount  int `json:"cluster_count"`
				InstanceCount int `json:"instance_count"`
			}
		}
		if err := json.Unmarshal([]byte(out), &r); err != nil || r.Data.Module != "pgsql" || r.Data.ClusterCount != 2 || r.Data.InstanceCount != 1 ||
			len(r.Data.Clusters) != 2 || len(r.Data.Clusters[0].Instances) != 1 || len(r.Data.Clusters[1].Instances) != 0 {
			t.Fatal(out)
		}
	}
}

func TestInventoryRootCommandTree(t *testing.T) {
	for _, test := range []struct {
		args []string
		want *cobra.Command
	}{
		{[]string{"inventory"}, inventoryCmd},
		{[]string{"inv"}, inventoryCmd},
		{[]string{"inventory", "info"}, inventoryInfoCmd},
		{[]string{"inv", "i"}, inventoryInfoCmd},
		{[]string{"inventory", "desc"}, inventoryDescCmd},
		{[]string{"inv", "d"}, inventoryDescCmd},
		{[]string{"inv", "de"}, inventoryDescCmd},
		{[]string{"inventory", "list"}, inventoryListCmd},
		{[]string{"inv", "ls"}, inventoryListCmd},
		{[]string{"inventory", "show"}, inventoryShowCmd},
		{[]string{"inv", "s"}, inventoryShowCmd},
		{[]string{"inventory", "edit"}, inventoryEditCmd},
		{[]string{"inv", "e"}, inventoryEditCmd},
		{[]string{"inventory", "validate"}, inventoryValidateCmd},
		{[]string{"inv", "v"}, inventoryValidateCmd},
		{[]string{"inventory", "diff"}, inventoryDiffCmd},
		{[]string{"inv", "df"}, inventoryDiffCmd},
		{[]string{"inventory", "cmdb"}, inventoryCMDBCmd},
		{[]string{"inv", "c"}, inventoryCMDBCmd},
		{[]string{"inv", "c", "check"}, inventoryCMDBCheckCmd},
		{[]string{"inv", "c", "ck"}, inventoryCMDBCheckCmd},
		{[]string{"inv", "cmdb", "check"}, inventoryCMDBCheckCmd},
		{[]string{"inv", "cmdb", "init"}, inventoryCMDBInitCmd},
		{[]string{"inv", "cmdb", "load"}, inventoryCMDBLoadCmd},
		{[]string{"inv", "cmdb", "dump"}, inventoryCMDBDumpCmd},
		{[]string{"inv", "cmdb", "enable"}, inventoryCMDBEnableCmd},
		{[]string{"inv", "cmdb", "disable"}, inventoryCMDBDisableCmd},
		{[]string{"i"}, installCmd},
	} {
		found, _, err := rootCmd.Find(test.args)
		if err != nil || found != test.want {
			t.Fatalf("Find(%v) = %v, %v; want %v", test.args, found, err, test.want)
		}
	}
	if inventoryCmd.GroupID != "pigsty" {
		t.Fatalf("inventory GroupID = %q, want pigsty", inventoryCmd.GroupID)
	}
	if got := strings.Join(inventoryDescCmd.Aliases, ","); got != "d,de" {
		t.Fatalf("desc aliases = %s, want d,de", got)
	}
	if got := strings.Join(inventoryDiffCmd.Aliases, ","); got != "df" {
		t.Fatalf("diff aliases = %s, want df", got)
	}
	if inventoryCmd.Run != nil || inventoryCmd.RunE == nil {
		t.Fatal("bare inventory must use the help-only handler")
	}
	if err := inventoryCmd.ValidateArgs([]string{"unknown"}); err == nil {
		t.Fatal("inventory accepted an unknown positional command")
	}
	for _, flag := range []string{"strict", "ansible", "timeout"} {
		if inventoryValidateCmd.Flags().Lookup(flag) == nil {
			t.Fatalf("inventory validate missing --%s", flag)
		}
	}
	if inventoryListCmd.Flags().Lookup("depth") == nil || inventoryEditCmd.Flags().Lookup("from") == nil {
		t.Fatal("inventory list/edit usability flags are missing")
	}
}

func TestInventoryInfoAndStyCheckCLI(t *testing.T) {
	dir := t.TempDir()
	projectFile(t, dir, "project/ansible.cfg", "[defaults]\ninventory=pigsty.yml\n", 0600)
	projectFile(t, dir, "project/deploy.yml", "[]\n", 0600)
	projectFile(t, dir, "project/roles/.keep", "", 0600)
	projectFile(t, dir, "project/pigsty.yml", `all:
  vars: {admin_ip: 192.0.2.1, region: default}
  children:
    infra: {hosts: {192.0.2.1: {infra_seq: 1}}}
`, 0600)
	projectFile(t, dir, "ansible-playbook", "#!/bin/sh\necho 'ansible-playbook [core 2.18.0]'\n", 0700)
	projectFile(t, dir, "ssh", "#!/bin/sh\n[ \"$*\" = -V ] || exit 1\necho OpenSSH_9.9\n", 0700)
	run := func(path string, exit int, flags ...string) string {
		args := append([]string{"-o", "json", "-H", "project"}, strings.Fields(path)...)
		return projectCLI(t, dir, exit, append(args, flags...)...)
	}
	info := run("inv info", 0)
	if !strings.Contains(info, `"kind":"pig.inventory.status/v1"`) || !strings.Contains(info, `"desc"`) || strings.Contains(info, `"check"`) {
		t.Fatal(info)
	}
	for _, path := range []string{"inv i", "inventory status", "inv st"} {
		if out := run(path, 0); out != info {
			t.Fatalf("%s differs from inv info: %s", path, out)
		}
	}
	check := run("sty check", 0)
	if !strings.Contains(check, `"kind":"pig.inventory.check/v1"`) || !strings.Contains(check, `"ready":true`) || !strings.Contains(check, `"profiles":["local"]`) {
		t.Fatal(check)
	}
	for _, path := range []string{"sty ck", "inventory check", "inv ck"} {
		if out := run(path, 0); out != check {
			t.Fatalf("%s differs from sty check: %s", path, out)
		}
		if out := run(path, 4, "-p", "ansible"); !strings.Contains(out, "CHECK_ANSIBLE_INVENTORY_MISSING") {
			t.Fatal(out)
		}
		run(path, 2, "--sudo")
	}
}

func TestInventoryCompatibilityCommandsHidden(t *testing.T) {
	for _, name := range []string{"status", "st", "check", "ck"} {
		got, rest, err := rootCmd.Find([]string{"inv", name})
		if err != nil || len(rest) != 0 || got == nil || !got.Hidden {
			t.Fatalf("inv %s should resolve to a hidden command", name)
		}
	}
	for _, tc := range []struct{ group, want string }{{"inv", "info"}, {"sty", "check"}} {
		out := projectCLI(t, t.TempDir(), 0, "-o", "json", "help", tc.group)
		var help struct {
			Commands []struct{ Name string } `json:"sub_commands"`
		}
		if err := json.Unmarshal([]byte(out), &help); err != nil {
			t.Fatal(err)
		}
		found := false
		for _, cmd := range help.Commands {
			found = found || cmd.Name == tc.want
			if tc.group == "inv" && (cmd.Name == "status" || cmd.Name == "check") {
				t.Errorf("legacy command %s visible in Inventory help", cmd.Name)
			}
		}
		if !found {
			t.Fatalf("%s missing from %s help", tc.want, tc.group)
		}
	}
}

func TestV160InventoryCompatibilityFixture(t *testing.T) {
	body, err := os.ReadFile(filepath.Join("testdata", "v1.6.0-inventory-surface.txt"))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{}
	for _, line := range strings.Split(string(body), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		state, command, ok := strings.Cut(line, " ")
		if !ok || state != "present" && state != "absent" {
			t.Fatalf("invalid compatibility fixture line %q", line)
		}
		want[command] = state == "present"
	}
	for command, present := range want {
		if command == "pig sty edit" || command == "pig sty validate" {
			present = false
		}
		args := strings.Fields(strings.TrimPrefix(command, "pig "))
		found, remaining, findErr := rootCmd.Find(args)
		registered := findErr == nil && found != nil && len(remaining) == 0 && found.CommandPath() == command
		if !present && command == "pig inventory" {
			if !registered {
				t.Fatalf("canonical root Inventory introduced after v1.6.0 is not registered: found=%v remaining=%v err=%v", found, remaining, findErr)
			}
			continue
		}
		if registered != present {
			t.Fatalf("v1.6.0 compatibility %q registered=%v, want %v (found=%v remaining=%v err=%v)", command, registered, present, found, remaining, findErr)
		}
	}
}

func TestInventoryCMDBCommandOptions(t *testing.T) {
	for _, command := range []*cobra.Command{inventoryCMDBCheckCmd, inventoryCMDBInitCmd, inventoryCMDBLoadCmd, inventoryCMDBDumpCmd, inventoryCMDBEnableCmd} {
		if command.Flags().Lookup("database") == nil {
			t.Fatalf("%s missing --database", command.CommandPath())
		}
		if command.Flags().Lookup("data") != nil {
			t.Fatalf("%s retains unreleased --data", command.CommandPath())
		}
	}
	if inventoryCMDBInitCmd.Flags().Lookup("database").Shorthand != "d" {
		t.Fatal("inventory cmdb --database must use -d")
	}
	if inventoryCMDBDisableCmd.Flags().Lookup("database") != nil {
		t.Fatal("inventory cmdb disable must not expose an unused database flag")
	}
	if inventoryCMDBInitCmd.Flags().Lookup("yes") == nil {
		t.Fatal("inventory cmdb init missing --yes")
	}
	for _, item := range []struct {
		command *cobra.Command
		flags   []string
	}{
		{inventoryCMDBInitCmd, []string{"plan", "yes"}},
		{inventoryCMDBLoadCmd, []string{"plan", "yes", "strict"}},
		{inventoryCMDBDumpCmd, []string{"force"}},
		{inventoryCMDBEnableCmd, []string{"plan"}},
		{inventoryCMDBDisableCmd, []string{"plan"}},
	} {
		for _, name := range item.flags {
			if item.command.Flags().Lookup(name) == nil {
				t.Fatalf("%s missing --%s", item.command.CommandPath(), name)
			}
		}
	}
	if inventoryCMDBInitCmd.Flags().Lookup("yes").Shorthand != "y" || inventoryCMDBLoadCmd.Flags().Lookup("yes").Shorthand != "y" ||
		inventoryCMDBDumpCmd.Flags().Lookup("force").Shorthand != "f" {
		t.Fatal("CMDB confirmation/overwrite shorthands differ from the contract")
	}
	if inventoryCMDBCmd.Commands()[0].Parent() != inventoryCMDBCmd {
		t.Fatal("CMDB subcommands are not attached")
	}
}

func TestInventoryCMDBHelpExposesExperimentalSafetyBoundary(t *testing.T) {
	help := strings.Join(strings.Fields(strings.ToLower(inventoryCMDBCmd.Short+"\n"+inventoryCMDBCmd.Long)), " ")
	for _, want := range []string{"experimental", "may replace", "does not take a backup"} {
		if !strings.Contains(help, want) {
			t.Fatalf("inventory cmdb help does not disclose %q", want)
		}
	}
	if inventoryCMDBCmd.Annotations["maturity"] != "experimental" {
		t.Fatalf("inventory cmdb maturity = %q, want experimental", inventoryCMDBCmd.Annotations["maturity"])
	}
}

func TestInventoryCMDBCommandsDelegate(t *testing.T) {
	originalCheck := inventoryCMDBCheckExec
	originalInit, originalLoad := inventoryCMDBInitExec, inventoryCMDBLoadExec
	originalDump := inventoryCMDBDumpExec
	originalEnable, originalDisable := inventoryCMDBEnableExec, inventoryCMDBDisableExec
	originalHome, originalConfig, originalSource := config.PigstyHome, config.PigstyConfig, config.PigstyInventorySource
	originalOSCode, originalOSArch := config.OSCode, config.OSArch
	originalDatabase, originalYes := inventoryCMDBDatabase, inventoryCMDBInitYes
	defer func() {
		inventoryCMDBCheckExec = originalCheck
		inventoryCMDBInitExec, inventoryCMDBLoadExec = originalInit, originalLoad
		inventoryCMDBDumpExec = originalDump
		inventoryCMDBEnableExec, inventoryCMDBDisableExec = originalEnable, originalDisable
		config.PigstyHome, config.PigstyConfig, config.PigstyInventorySource = originalHome, originalConfig, originalSource
		config.OSCode, config.OSArch = originalOSCode, originalOSArch
		inventoryCMDBDatabase, inventoryCMDBInitYes = originalDatabase, originalYes
		inventoryCMDBDumpCmd.SetOut(nil)
	}()
	config.PigstyHome, config.PigstyConfig = "/tmp/pigsty", "/tmp/pigsty/pigsty.yml"
	config.PigstyInventorySource = config.InventorySourceDescriptor{Type: config.InventorySourceStaticYAML, Path: config.PigstyConfig}
	config.OSCode, config.OSArch = "el9", "amd64"
	inventoryCMDBDatabase, inventoryCMDBInitYes = "meta-test", true

	var checked inventorycli.InventoryCMDBOptions
	inventoryCMDBCheckExec = func(_ context.Context, options inventorycli.InventoryCMDBOptions) *output.Result {
		checked = options
		return output.OK("checked", nil)
	}
	_ = captureStdout(t, func() {
		if err := inventoryCMDBCheckCmd.RunE(inventoryCMDBCheckCmd, []string{"/tmp/check.yml"}); err != nil {
			t.Fatal(err)
		}
	})
	if !checked.ExplicitPath || checked.Path != "/tmp/check.yml" || checked.Database != "meta-test" {
		t.Fatalf("check options = %+v", checked)
	}

	var initialized inventorycli.InventoryCMDBOptions
	inventoryCMDBInitExec = func(_ context.Context, options inventorycli.InventoryCMDBOptions) *output.Result {
		initialized = options
		return output.OK("initialized", nil)
	}
	_ = captureStdout(t, func() {
		if err := inventoryCMDBInitCmd.RunE(inventoryCMDBInitCmd, nil); err != nil {
			t.Fatal(err)
		}
	})
	if initialized.Home != config.PigstyHome || initialized.Database != "meta-test" || !initialized.Yes {
		t.Fatalf("init options = %+v", initialized)
	}

	var loaded inventorycli.InventoryCMDBOptions
	inventoryCMDBLoadExec = func(_ context.Context, options inventorycli.InventoryCMDBOptions) *output.Result {
		loaded = options
		return output.OK("loaded", nil)
	}
	_ = captureStdout(t, func() {
		if err := inventoryCMDBLoadCmd.RunE(inventoryCMDBLoadCmd, []string{"/tmp/explicit.yml"}); err != nil {
			t.Fatal(err)
		}
	})
	if loaded.Path != "/tmp/explicit.yml" || !loaded.ExplicitPath || loaded.OSCode != "el9" || loaded.OSArch != "amd64" ||
		loaded.Source.Type != config.InventorySourceStaticYAML {
		t.Fatalf("load options = %+v", loaded)
	}

	inventoryCMDBDumpExec = func(_ context.Context, options inventorycli.InventoryCMDBOptions) ([]byte, *output.Result) {
		if options.Path != "" || options.Database != "meta-test" {
			t.Fatalf("dump options = %+v", options)
		}
		return []byte("all: {}\n"), output.OK("dumped", nil)
	}
	var dump bytes.Buffer
	inventoryCMDBDumpCmd.SetOut(&dump)
	if err := inventoryCMDBDumpCmd.RunE(inventoryCMDBDumpCmd, nil); err != nil {
		t.Fatal(err)
	}
	if dump.String() != "all: {}\n" {
		t.Fatalf("dump stdout = %q", dump.String())
	}

	var enabled, disabled inventorycli.InventoryCMDBOptions
	inventoryCMDBEnableExec = func(_ context.Context, options inventorycli.InventoryCMDBOptions) *output.Result {
		enabled = options
		return output.OK("enabled", nil)
	}
	inventoryCMDBDisableExec = func(options inventorycli.InventoryCMDBOptions) *output.Result {
		disabled = options
		return output.OK("disabled", nil)
	}
	_ = captureStdout(t, func() {
		if err := inventoryCMDBEnableCmd.RunE(inventoryCMDBEnableCmd, nil); err != nil {
			t.Fatal(err)
		}
		if err := inventoryCMDBDisableCmd.RunE(inventoryCMDBDisableCmd, nil); err != nil {
			t.Fatal(err)
		}
	})
	if enabled.Home != config.PigstyHome || disabled.Home != config.PigstyHome {
		t.Fatalf("source options: enabled=%+v disabled=%+v", enabled, disabled)
	}
}

func TestInventoryCMDBLoadConfirmationIsTTYOnlyAndRechecksPlan(t *testing.T) {
	originalExec := inventoryCMDBLoadExec
	originalTerminal := inventoryCMDBTextInputIsTerminal
	originalConfirm := highRiskTextConfirm
	originalFormat := config.OutputFormat
	defer func() {
		inventoryCMDBLoadExec = originalExec
		inventoryCMDBTextInputIsTerminal = originalTerminal
		highRiskTextConfirm = originalConfirm
		config.OutputFormat = originalFormat
	}()
	config.OutputFormat = config.OUTPUT_TEXT
	inventoryCMDBTextInputIsTerminal = func() bool { return true }
	confirmed := 0
	highRiskTextConfirm = func(warning, action string) error {
		confirmed++
		if !strings.Contains(warning, "five") || action != "pig inventory cmdb load --yes" {
			t.Fatalf("confirmation = %q / %q", warning, action)
		}
		return nil
	}
	calls := 0
	plan := &inventorycli.InventoryCMDBData{
		Operation: "load", SourceRevision: "sha256:source", TargetDigest: "sha256:target", DatabaseTargetDigest: "sha256:database",
	}
	expectedDigest := plan.ConfirmationDigest()
	inventoryCMDBLoadExec = func(_ context.Context, options inventorycli.InventoryCMDBOptions) *output.Result {
		calls++
		if !options.Yes {
			return output.Fail(output.CodeInventoryCMDBConfirmationRequired, "confirmation required").WithData(plan)
		}
		if options.ExpectedPlanDigest != expectedDigest {
			t.Fatalf("confirmation did not pin the displayed load plan: %+v", options)
		}
		return output.OK("loaded", nil)
	}
	_ = captureStdout(t, func() {
		if err := runInventoryCMDBConfirmed(inventoryCMDBLoadCmd, inventorycli.InventoryCMDBOptions{}, inventoryCMDBLoadExec,
			"This replaces all five Pigsty CMDB declaration tables.", "pig inventory cmdb load --yes"); err != nil {
			t.Fatal(err)
		}
	})
	if calls != 2 || confirmed != 1 {
		t.Fatalf("interactive calls=%d confirmations=%d", calls, confirmed)
	}

	config.OutputFormat = config.OUTPUT_JSON
	calls, confirmed = 0, 0
	_ = captureStdout(t, func() {
		if err := runInventoryCMDBConfirmed(inventoryCMDBLoadCmd, inventorycli.InventoryCMDBOptions{}, inventoryCMDBLoadExec,
			"This replaces all five Pigsty CMDB declaration tables.", "pig inventory cmdb load --yes"); err == nil {
			t.Fatal("structured changed load executed without --yes")
		}
	})
	if calls != 1 || confirmed != 0 {
		t.Fatalf("structured calls=%d confirmations=%d", calls, confirmed)
	}

	config.OutputFormat = config.OUTPUT_TEXT
	calls, confirmed = 0, 0
	_ = captureStdout(t, func() {
		if err := runInventoryCMDBConfirmed(inventoryCMDBLoadCmd, inventorycli.InventoryCMDBOptions{Plan: true}, inventoryCMDBLoadExec,
			"This replaces all five Pigsty CMDB declaration tables.", "pig inventory cmdb load --yes"); err == nil {
			t.Fatal("synthetic confirmation failure in plan mode should remain a failure")
		}
	})
	if calls != 1 || confirmed != 0 {
		t.Fatalf("plan calls=%d confirmations=%d", calls, confirmed)
	}
}

func TestPinInventoryCMDBInitConfirmation(t *testing.T) {
	options := inventorycli.InventoryCMDBOptions{}
	result := output.Fail(output.CodeInventoryCMDBConfirmationRequired, "confirmation required").WithData(&inventorycli.InventoryCMDBData{
		Operation: "init", SourceRevision: "sha256:baseline", DatabaseTargetDigest: "sha256:database", ExistingSchemas: 2,
	})
	if !pinInventoryCMDBConfirmation(result, &options) {
		t.Fatal("init confirmation plan was not pinnable")
	}
	data := result.Data.(*inventorycli.InventoryCMDBData)
	if options.ExpectedPlanDigest == "" || options.ExpectedPlanDigest != data.ConfirmationDigest() {
		t.Fatalf("pinned init options = %+v", options)
	}
}

func TestInventoryRootDelegatesToExistingUseCases(t *testing.T) {
	originalInfo := inventoryInfoExec
	originalDiff := inventoryDiffExec
	originalList, originalShow := inventoryListExec, inventoryShowExec
	originalEdit, originalValidate := inventoryEditExec, inventoryValidateExec
	originalPath, originalFormat := config.PigstyConfig, config.OutputFormat
	originalSource := config.PigstyInventorySource
	originalStrict, originalAnsible := inventoryValidateStrict, inventoryValidateAnsible
	defer func() {
		inventoryInfoExec = originalInfo
		inventoryDiffExec = originalDiff
		inventoryListExec, inventoryShowExec = originalList, originalShow
		inventoryEditExec, inventoryValidateExec = originalEdit, originalValidate
		config.PigstyConfig, config.OutputFormat = originalPath, originalFormat
		config.PigstyInventorySource = originalSource
		inventoryValidateStrict, inventoryValidateAnsible = originalStrict, originalAnsible
		inventoryShowCmd.SetOut(nil)
	}()

	config.PigstyConfig, config.OutputFormat = "/tmp/active.yml", config.OUTPUT_TEXT
	config.PigstyInventorySource = config.InventorySourceDescriptor{
		Tier: config.InventorySourceFlag, Type: config.InventorySourceStaticYAML,
		Path: config.PigstyConfig, Exists: true, Readable: true,
	}

	var inspected config.InventorySourceDescriptor
	inventoryInfoExec = func(source config.InventorySourceDescriptor) *output.Result {
		inspected = source
		return output.OK("inspected", nil)
	}
	_ = captureStdout(t, func() {
		if err := inventoryInfoCmd.RunE(inventoryInfoCmd, nil); err != nil {
			t.Fatal(err)
		}
	})
	if inspected.Path != config.PigstyConfig || inspected.Type != config.InventorySourceStaticYAML {
		t.Fatalf("info source = %+v", inspected)
	}

	var listed inventorycli.InventoryOptions
	inventoryListExec = func(options inventorycli.InventoryOptions) *output.Result {
		listed = options
		return output.OK("listed", nil)
	}
	_ = captureStdout(t, func() {
		if err := inventoryListCmd.RunE(inventoryListCmd, []string{"pg-meta"}); err != nil {
			t.Fatal(err)
		}
	})
	if listed.Path != config.PigstyConfig || listed.Selector != "pg-meta" {
		t.Fatalf("list options = %+v", listed)
	}

	var compared inventorycli.DiffOptions
	inventoryDiffExec = func(options inventorycli.DiffOptions) *output.Result {
		compared = options
		return output.OK("compared", nil)
	}
	_ = captureStdout(t, func() {
		if err := inventoryDiffCmd.RunE(inventoryDiffCmd, []string{"/tmp/other.yml"}); err != nil {
			t.Fatal(err)
		}
	})
	if compared.Path != config.PigstyConfig || compared.OtherPath != "/tmp/other.yml" {
		t.Fatalf("diff options = %+v", compared)
	}

	inventoryShowExec = func(options inventorycli.InventoryOptions) ([]byte, *output.Result) {
		if options.Path != config.PigstyConfig || options.Selector != "vars" {
			t.Fatalf("show options = %+v", options)
		}
		return []byte("secret: exact\n"), nil
	}
	var shown bytes.Buffer
	inventoryShowCmd.SetOut(&shown)
	if err := inventoryShowCmd.RunE(inventoryShowCmd, []string{"vars"}); err != nil {
		t.Fatal(err)
	}
	if shown.String() != "secret: exact\n" {
		t.Fatalf("show output = %q", shown.String())
	}

	var edited inventorycli.EditOptions
	inventoryEditExec = func(options inventorycli.EditOptions) *output.Result {
		edited = options
		return output.OK("edited", nil)
	}
	_ = captureStdout(t, func() {
		if err := inventoryEditCmd.RunE(inventoryEditCmd, []string{"vars"}); err != nil {
			t.Fatal(err)
		}
	})
	if edited.Path != config.PigstyConfig || edited.Selector != "vars" {
		t.Fatalf("edit options = %+v", edited)
	}

	inventoryValidateStrict, inventoryValidateAnsible = true, true
	var validated inventorycli.ValidateOptions
	inventoryValidateExec = func(options inventorycli.ValidateOptions) *output.Result {
		validated = options
		return output.OK("validated", nil)
	}
	_ = captureStdout(t, func() {
		if err := inventoryValidateCmd.RunE(inventoryValidateCmd, []string{"/tmp/explicit.yml"}); err != nil {
			t.Fatal(err)
		}
	})
	if validated.Path != "/tmp/explicit.yml" || !validated.Strict || !validated.Ansible || validated.Timeout <= 0 {
		t.Fatalf("validate options = %+v", validated)
	}
}

func TestInventoryDescClusterSettingsCLI(t *testing.T) {
	dir := t.TempDir()
	projectFile(t, dir, "settings.yml", `all:
  vars:
    pg_version: 17
    pg_port: 5432
    pg_conf: tiny.yml
    pgbackrest_method: local
    pg_admin_password: PRIVATE_SENTINEL
    pg_secret_key: PRIVATE_SENTINEL
    patroni_password: !vault PRIVATE_SENTINEL
    pg_exporter_url: 'postgres://PRIVATE_SENTINEL'
    pg_users: [{name: admin, password: PRIVATE_SENTINEL}]
    pg_dbsu_password: "{{ PRIVATE_SENTINEL }}"
    pg_parameters: {secret: PRIVATE_SENTINEL}
    redis_password: PRIVATE_SENTINEL
    pg_unknown: PRIVATE_SENTINEL
    random_key: PRIVATE_SENTINEL
    node_tune: olap
  children:
    sales:
      vars: {pg_cluster: pg-sales, pg_version: 18, pgbackrest_method: minio, pgbouncer_port: 6433, patroni_enabled: false}
      hosts:
        192.0.2.1: {pg_seq: 1, pg_role: primary}
        192.0.2.2: {pg_seq: 2, pg_role: replica, pg_port: 5500}
    test:
      vars: {pg_cluster: pg-test, pg_conf: oltp.yml}
      hosts: {192.0.2.3: {pg_seq: 1, pg_role: primary}}
`, 0600)
	args := []string{"inv", "de", "pGsQl", "-i", "settings.yml"}
	out := projectCLI(t, dir, 0, args...)
	sales, test, ok := strings.Cut(out, "pg-test ·")
	if !ok || !strings.Contains(sales, "pg-sales · 2 instances") || !strings.Contains(test, "1 instance") {
		t.Fatal(out)
	}
	lastMember := strings.Index(sales, "pg-sales-2")
	if lastMember < 0 || !strings.Contains(test, "pg-test-1") || strings.Index(test, "pg-test-1") > strings.Index(test, "pg_cluster=pg-test") {
		t.Fatal(out)
	}
	for _, key := range []string{"pg_version=18", "pg_conf=tiny.yml", "pgbackrest_method=minio", "pg_port=5432", "pgbouncer_port=6433", "patroni_enabled=false", "pg_admin_password=<hidden>", "pg_secret_key=<hidden>", "pg_exporter_url=<hidden>", "pg_users=[1 item]", "pg_parameters={1 key}"} {
		if strings.Count(sales, key) != 1 || strings.Index(sales, key) < lastMember {
			t.Errorf("expected %s once after members:\n%s", key, sales)
		}
	}
	if strings.Contains(sales, "pg_version=17") || !strings.Contains(test, "pg_version=17") ||
		!strings.Contains(test, "pgbackrest_method=local") || strings.Contains(test, "pg_conf=tiny.yml") ||
		!strings.Contains(test, "pg_conf=oltp.yml") || strings.Index(sales, "pg_port=5500") < lastMember {
		t.Fatal(out)
	}
	for _, key := range []string{"redis_password", "node_tune", "pg_unknown", "random_key", "pg_rm_data", "pg_default_roles"} {
		if strings.Contains(out, key) {
			t.Fatalf("unexpected setting %q in %s", key, out)
		}
	}
	for _, format := range []string{"yaml", "json", "json-pretty"} {
		s := projectCLI(t, dir, 0, append(args, "-o", format)...)
		if !strings.Contains(s, "pig.inventory.module/v1") || strings.Contains(s, "tiny.yml") || strings.Contains(s, "pg_version") || strings.Contains(s, "<hidden>") || strings.Contains(s, "pg_admin_password") {
			t.Fatal(s)
		}
	}
}
