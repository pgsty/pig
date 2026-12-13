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
	details := moduleSummary("test", "pgsql", doc.Instances("pgsql")["pgsql"]).Data.(*moduleData)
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
		md := moduleSummary("test", module, doc.Instances(module)[module]).Data.(*moduleData)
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

func TestSummaryClusterSections(t *testing.T) {
	doc, err := inventory.Parse("test", []byte(`all:
  vars: {pg_version: 16, pg_conf: tiny.yml, pg_admin_password: SECRET}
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
	d := moduleSummary("test", "pgsql", doc.Instances("pgsql")["pgsql"]).Data.(*moduleData)
	w := d.detail(true, 90)
	if !strings.Contains(w, utils.ColorCyan+"INSTALL"+utils.ColorReset) || strings.Contains(w, "SECRET") {
		t.Fatal(w)
	}
	for _, width := range []int{40, 60, 80, 100} {
		text := d.detail(false, width)
		if strings.Count(text, "pg_version=?") != 1 || !strings.Contains(text, "pgbouncer_enabled=false") ||
			strings.Contains(text, "SECRET") || strings.Contains(text, "\x1b") {
			t.Fatal(text)
		}
		if width >= 60 {
			last := -1
			for _, label := range []string{"ID ", "BUSINESS", "INSTALL", "BOOTSTRAP", "ACCESS", "pg-app-1"} {
				n := strings.Index(text, label)
				if n <= last {
					t.Fatalf("section %s out of order:\n%s", label, text)
				}
				last = n
			}
		}
		for _, line := range strings.Split(text, "\n") {
			if utf8.RuneCountInString(line) > width || strings.HasSuffix(line, " ") {
				t.Fatalf("width %d: %q\n%s", width, line, text)
			}
		}
		if !strings.Contains(regexp.MustCompile("\n│ +").ReplaceAllString(text, ""), "pg_libs=pg_stat_statements,auto_explain,pg_cron,pg_net,pgaudit,timescaledb,plpgsql_check") {
			t.Fatal(text)
		}
	}
}
