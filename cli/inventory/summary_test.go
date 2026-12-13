package inventorycli

import (
	"regexp"
	"strings"
	"testing"
	"unicode/utf8"

	"pig/internal/utils"
	"pig/inventory"
)

func TestSummaryTableRolesAndAlignment(t *testing.T) {
	doc, err := inventory.Parse("test", []byte(`all:
  vars: {pg_cluster: pg-meta}
  hosts:
    192.0.2.1: {pg_seq: 1, pg_role: primary, infra_seq: 1, etcd_seq: 1, minio_seq: 1}
    192.0.2.2: {pg_seq: 2, pg_role: replica}
    192.0.2.3: {pg_seq: 3, pg_role: offline}
    192.0.2.4: {pg_cluster: pg-unknown, pg_seq: 4}
`))
	if err != nil {
		t.Fatal(err)
	}
	d := SummaryData{Topology: doc.Topology(), instances: doc.Instances("")}
	colored := d.table(true, 80)
	if !strings.Contains(colored, utils.ColorOrange+"pg-meta-1"+utils.ColorReset) ||
		!strings.Contains(colored, utils.ColorGreen+"pg-meta-2"+utils.ColorReset) ||
		!strings.Contains(colored, utils.ColorGreen+"pg-meta-3 (offline)"+utils.ColorReset) ||
		!strings.Contains(colored, " pg-unknown-4 ") {
		t.Fatal(colored)
	}
	t.Setenv("NO_COLOR", "1")
	plain := d.Text()
	if strings.Contains(plain, "\x1b") || !strings.Contains(plain, "pg-meta-1 (primary)") || !strings.Contains(plain, "pg-meta-2 (replica)") {
		t.Fatal(plain)
	}
	ansi := regexp.MustCompile(`\x1b\[[0-9;]*m`)
	for _, table := range []string{colored, strings.TrimSpace(plain)} {
		lines := strings.Split(ansi.ReplaceAllString(table, ""), "\n")
		for _, line := range lines {
			if utf8.RuneCountInString(line) != utf8.RuneCountInString(lines[0]) {
				t.Errorf("misaligned table:\n%s", table)
				break
			}
		}
	}
}

func TestSummaryTableNarrowAndConflicting(t *testing.T) {
	doc, err := inventory.Parse("test", []byte(`all:
  children:
    first:
      hosts:
        192.0.2.1: {pg_cluster: pg-test, pg_seq: 1, pg_role: primary, infra_seq: 1}
        192.0.2.2: {pg_cluster: pg-test, pg_seq: 2, pg_role: replica, mysql_cluster_password: hidden}
    second:
      hosts:
        192.0.2.1: {pg_cluster: pg-test, pg_seq: 1, pg_role: replica, infra_seq: 2}
        192.0.2.2: {pg_cluster: pg-alt, pg_seq: 1, pg_role: primary, apps: {grafana: {}, loki: {}}}
`))
	if err != nil {
		t.Fatal(err)
	}
	d := SummaryData{Topology: doc.Topology(), instances: doc.Instances("")}
	full := strings.Join(strings.Fields(d.table(false, 0)), " ")
	if !strings.Contains(full, "│ NODE PGSQL INFRA ETCD MINIO APP │") ||
		!strings.Contains(full, "│ 192.0.2.1 pg-test-1 (?) ? - - - │") ||
		!strings.Contains(full, "│ 192.0.2.2 ? - - - grafana,loki │") {
		t.Fatal(full)
	}
	details := moduleSummary("pgsql", doc.Instances("pgsql")["pgsql"])
	if details.InstanceCount != 3 || details.Clusters[0].Instances[0].PGRole != "" ||
		!strings.Contains(details.detail(false, 80), "pg_role=?") {
		t.Fatal(details.detail(false, 80))
	}
	narrow := d.table(false, 48)
	if strings.Count(narrow, "NODE") < 2 || strings.Count(narrow, "192.0.2.2") != strings.Count(narrow, "NODE") ||
		strings.Count(narrow, "PGSQL") != 1 || strings.Count(narrow, "APP") != 1 {
		t.Fatal(narrow)
	}
	for _, line := range strings.Split(narrow, "\n") {
		if utf8.RuneCountInString(line) > 48 {
			t.Fatal(line)
		}
	}
}

func TestSummaryModuleEmptyClusters(t *testing.T) {
	doc, err := inventory.Parse("test", []byte(`all:
  children:
    empty:
      vars: {node_cluster: storage, mysql_cluster: my-db, juice_instances: {logs: {}}}
      hosts: {}
`))
	if err != nil {
		t.Fatal(err)
	}
	d := SummaryData{Topology: doc.Topology(), instances: doc.Instances("")}
	if table := strings.Join(strings.Fields(d.Text()), " "); !strings.Contains(table, "│ NODE PGSQL INFRA ETCD MINIO MYSQL JUICE │") {
		t.Fatal(table)
	}
	for module, cluster := range map[string]string{"node": "storage", "mysql": "my-db", "juice": "logs"} {
		md := moduleSummary(module, doc.Instances(module)[module])
		if md.ClusterCount != 1 || md.InstanceCount != 0 || !strings.Contains(md.detail(false, 80), cluster+" · 0 instances") {
			t.Fatal(md.detail(false, 80))
		}
	}
}

func TestSummaryModuleWrap(t *testing.T) {
	d := moduleData{Inventory: "test.yml", Clusters: []moduleCluster{{
		name: "pg-test", InstanceCount: 1,
		Instances: []inventory.Instance{{
			Host: "192.0.2.1", Name: "pg-test-1", PGRole: "primary",
			Settings: []string{"pg_seq=1", "pg_role=primary", "pg_offline_query=false"},
		}},
	}}}
	for _, width := range []int{30, 43, 80} {
		out := d.detail(false, width)
		for _, line := range strings.Split(out, "\n") {
			if utf8.RuneCountInString(line) > width || strings.HasSuffix(line, " ") {
				t.Fatalf("width %d: %q\n%s", width, line, out)
			}
		}
		if !strings.Contains(strings.Join(strings.Fields(out), " "), "╰─ pg-test-1 192.0.2.1 pg_seq=1 pg_role=primary pg_offline_query=false") {
			t.Fatal(out)
		}
	}
	if !strings.Contains(d.detail(true, 80), utils.ColorOrange+"pg-test-1"+utils.ColorReset) {
		t.Fatal("missing primary color in detail view")
	}
}

func TestSummaryRaftMembership(t *testing.T) {
	doc, err := inventory.Parse("test", []byte(`all:
  children:
    a:
      vars: {etcd_cluster: dcs, etcd_learner: true}
      hosts:
        192.0.2.1: {etcd_seq: 1, etcd_learner: false}
        192.0.2.2: {etcd_seq: 2}
    b:
      vars: {etcd_cluster: opaque}
      hosts: {192.0.2.3: {etcd_seq: 1, etcd_learner: !vault secret}}
    c:
      vars: {vault_cluster: duplicate}
      hosts: {192.0.2.4: {vault_seq: 1}, 192.0.2.5: {vault_seq: 1}}
    d:
      vars: {etcd_cluster: missing}
      hosts: {192.0.2.6: {etcd_seq: 1}, 192.0.2.7: {}}
`))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ module, name, quorum string }{
		{"etcd", "dcs", "quorum 1/1 · 1 learner"},
		{"etcd", "opaque", "quorum ?"},
		{"vault", "duplicate", "quorum ?"},
		{"etcd", "missing", "quorum ?"},
	} {
		cache := map[summaryTarget]*moduleData{}
		moduleSummary(tc.module, doc.ClusterInstances(tc.module)).indexClusters(cache)
		c := cache[summaryTarget{tc.module, tc.name}].Clusters[0]
		var out strings.Builder
		c.writeDetail(&out, false, 42, strings.ToUpper(tc.module)+" · ")
		if !strings.Contains(out.String(), tc.quorum) || strings.Contains(out.String(), "secret") {
			t.Fatal(out.String())
		}
		for _, line := range strings.Split(out.String(), "\n") {
			if utf8.RuneCountInString(line) > 42 {
				t.Fatal(line)
			}
		}
	}
}

func TestSummaryPGClusterLists(t *testing.T) {
	doc, err := inventory.Parse("test", []byte(`all:
  vars:
    pg_cluster: pg-app
    pg_databases: [{name: sales_data}, {name: events}, {name: reports}, {name: analytics}]
  children:
    east:
      vars: {pg_users: [{name: east_user}]}
      hosts:
        192.0.2.1: {pg_seq: 1, pg_users: [{name: reporting}, {name: readonly}, {name: analytics_admin}]}
    west:
      vars: {pg_users: [{name: west_user}]}
      hosts: {192.0.2.2: {pg_seq: 2}}
`))
	if err != nil {
		t.Fatal(err)
	}
	d := selectedSummary("test", doc, []string{"pg-app"}).Data.(*moduleData)
	ansi := regexp.MustCompile(`\x1b\[[0-9;]*m`)
	for _, width := range []int{30, 40, 80} {
		text := d.detail(false, width)
		if !strings.Contains(text, "pg_users=?") || strings.Contains(text, "_user]") || ansi.ReplaceAllString(d.detail(true, width), "") != text {
			t.Fatal(text)
		}
		for _, line := range strings.Split(text, "\n") {
			if utf8.RuneCountInString(line) > width || strings.HasSuffix(line, " ") {
				t.Fatalf("width %d: %q\n%s", width, line, text)
			}
		}
		for _, name := range []string{"reporting", "readonly", "analytics_admin", "sales_data", "events", "reports", "analytics]"} {
			if !strings.Contains(text, name) {
				t.Fatalf("missing or split %q:\n%s", name, text)
			}
		}
	}
}

func TestSummaryInstancesBeforeGroupedSettings(t *testing.T) {
	doc, err := inventory.Parse("test", []byte(`all:
  vars: {pg_version: 16, pg_port: 5432, pg_conf: tiny.yml, pg_admin_password: SECRET, pgbackrest_method: local}
  children:
    a:
      vars:
        pg_cluster: pg-app
        pg_version: 18
        pg_libs: pg_stat_statements, auto_explain, pg_cron, pg_net, pgaudit, timescaledb, plpgsql_check
      hosts: {192.0.2.1: {pg_seq: 1}}
    b:
      vars: {pg_cluster: pg-app, pg_version: 17, pgbouncer_enabled: false}
      hosts: {192.0.2.2: {pg_seq: 2}}
`))
	if err != nil {
		t.Fatal(err)
	}
	d := moduleSummary("pgsql", doc.Instances("pgsql")["pgsql"])
	d.Inventory = "test"
	ansi := regexp.MustCompile(`\x1b\[[0-9;]*m`)
	const first = `test

pg-app · 2 instances
├─ pg-app-1  192.0.2.1  pg_seq=1
╰─ pg-app-2  192.0.2.2  pg_seq=2
   pg_cluster=pg-app
   pg_admin_password=<hidden>
   pg_version=?
   pg_port=5432  pg_conf=tiny.yml
   pg_libs=`
	const last = `
   pgbackrest_method=local
   pgbouncer_enabled=false`
	for _, width := range []int{40, 60, 80, 100} {
		text := d.detail(false, width)
		if !strings.HasPrefix(text, first) || !strings.HasSuffix(text, last) ||
			ansi.ReplaceAllString(d.detail(true, width), "") != text {
			t.Fatalf("width %d:\n%s", width, text)
		}
		for _, line := range strings.Split(text, "\n") {
			if utf8.RuneCountInString(line) > width || strings.HasSuffix(line, " ") {
				t.Fatalf("width %d: %q\n%s", width, line, text)
			}
		}
		libs := strings.TrimSuffix(strings.TrimPrefix(text, first), last)
		if strings.ReplaceAll(libs, "\n   ", "") != "pg_stat_statements,auto_explain,pg_cron,pg_net,pgaudit,timescaledb,plpgsql_check" {
			t.Fatal(text)
		}
	}
}
