package ops

import (
	"bytes"
	"reflect"
	"strings"
	"testing"

	"pig/cli/sty"
)

func TestModulePlayTags(t *testing.T) {
	if len(moduleTags) != 12 {
		t.Fatal("unexpected playbook count")
	}
	for play := range moduleTags {
		seen := map[string]bool{}
		for _, phase := range (&step{play: play}).phases() {
			for _, tag := range append([]string{phase.Tag}, phase.Children...) {
				if seen[tag] {
					t.Fatalf("%s repeated %s", play, tag)
				}
				seen[tag] = true
			}
		}
	}
	s := step{play: "pgsql.yml", tags: "pg_service"}
	want := []sty.ModulePhase{{Tag: "id", Children: []string{"node-id", "pg-id"}}, {Tag: "pg_service", Children: []string{"pg_service_config", "pg_service_reload"}}}
	if !reflect.DeepEqual(s.phases(), want) {
		t.Fatal(s.phases())
	}
	for _, tc := range []struct {
		play, tags, skip, mode, want string
		port                         int
	}{
		{"etcd-rm.yml", "", "etcd_leave", "", "id etcd_pause etcd_deregister etcd_stop etcd_data etcd_pkg", 0},
		{"etcd.yml", "etcd_cert,etcd_launch", "", "", "id etcd_cert etcd_launch", 0},
		{"pgsql.yml", "pg_conf,patroni_reload", "pg_etcd", "", "id pg_bootstrap", 0},
		{"pgsql.yml", "pg_hba,pg_reload,pgbouncer_hba,pgbouncer_reload", "", "", "id pg_bootstrap pgbouncer", 0},
		{"pgsql.yml", "pgbouncer_hba,pgbouncer_reload", "", "", "id pgbouncer", 0},
		{"pgsql.yml", "pg_hba,pg_reload", "", "", "id pg_bootstrap", 0},
		{"infra.yml", "nginx_config,nginx_reload", "", "", "id nginx", 0},
		{"node.yml", "node_repo", "", "", "id node_repo", 0},
		{"infra.yml", "env_etcd", "", "", "id env_etcd", 0},
		{"redis-rm.yml", "", "", "replica", "id redis_deregister redis redis_data", 6380},
		{"redis.yml", "redis_config,redis_launch", "", "replica", "id redis_instance", 6380},
		{"redis.yml", "", "", "replica", "id redis_instance redis_register", 6379},
		{"redis.yml", "", "", "sentinel", "id redis_node redis_exporter redis_instance redis_register redis-ha", 0},
		{"redis.yml", "", "redis-ha", "sentinel", "id redis_node redis_exporter redis_instance redis_register", 0},
		{"redis.yml", "", "", "cluster", "id redis_node redis_exporter redis_instance redis_register redis-join", 0},
	} {
		s := step{play: tc.play, tags: tc.tags, skip: tc.skip, direct: targets{&target{Item: Item{Mode: tc.mode, Host: "192.0.2.1", Port: tc.port}}}}
		if tc.port != 0 {
			s.vars = map[string]any{"redis_port": tc.port}
			if !strings.Contains(s.scope(), "192.0.2.1:63") {
				t.Fatal(s.scope())
			}
		}
		var got []string
		for _, p := range s.phases() {
			got = append(got, p.Tag)
		}
		if strings.Join(got, " ") != tc.want {
			t.Fatal(tc, got)
		}
	}
}

func TestModuleEventStream(t *testing.T) {
	var out bytes.Buffer
	view := sty.NewModuleView(&out, "node add", "node.yml", "Direct   192.0.2.1", "plain", 4, []sty.ModulePhase{{Tag: "node", Children: []string{"node_repo"}}}, map[string]string{"192.0.2.1": "node-1"})
	w := eventWriter{view: view}
	receipt := "PIG_RECEIPT {\"hosts\":{\"192.0.2.1\":1}}"
	lines := []string{
		"noise-canary", "PIG_EVENT {bad-canary}",
		`PIG_EVENT {"kind":"task","task":1,"seq":1,"action":"command-canary","tags":["node","node_repo","tag-canary"],"name":"task-canary","args":"arg-canary"}`,
		`PIG_EVENT {"kind":"run","task":1,"seq":2,"host":"192.0.2.1"}`,
		`PIG_EVENT {"kind":"item","task":1,"seq":3,"host":"192.0.2.1","item":"item-canary"}`,
		`PIG_EVENT {"kind":"changed","task":1,"seq":4,"host":"192.0.2.1","output":"body-canary"}`,
		strings.Repeat("x", 1024*1024+1) + "PIG_RECEIPT malformed-canary", receipt,
	}
	data := []byte(strings.Join(lines, "\n"))
	for len(data) > 0 {
		chunk := data[:min(13, len(data))]
		n, err := w.Write(chunk)
		if err != nil || n != len(chunk) {
			t.Fatal(n, err)
		}
		data = data[n:]
	}
	view.Verify("verify packages")
	view.Finish(true)
	if string(w.finish()) != receipt || strings.Contains(out.String(), "canary") {
		t.Fatal(string(w.receipt), out.String())
	}
	for _, want := range []string{"node_repo", "event 4", "item 1", "CHANGED", "pending 0", "✓ verified"} {
		if !strings.Contains(out.String(), want) {
			t.Fatal(want, out.String())
		}
	}
}

func TestModuleQueryTables(t *testing.T) {
	row := Item{Cluster: "pg-test", Instance: "pg-test-1", Node: "pg-test-1", Host: "192.0.2.1", IP: "192.0.2.1", Role: "replica"}
	d := queryData{Module: "pgsql", Action: "list", Items: []Item{row}}
	text := d.Text()
	if strings.Count(text, "pg-test-1") != 1 || strings.Count(text, "192.0.2.1") != 1 || strings.Contains(text, "Port") || strings.Contains(text, "map[") {
		t.Fatal(text)
	}
	row.Observation = &Observation{Source: "ansible/pgsql", Time: "2026-12-13T02:10:10Z", Status: "healthy", Role: "primary", Components: map[string]string{"writable": "yes", "replication": "streaming"}}
	d.Action = "status"
	d.Items = []Item{row, row}
	text = d.Text()
	if strings.Count(text, row.Observation.Time) != 1 || strings.Index(text, "writable") < strings.Index(text, "replication") {
		t.Fatal(text)
	}
	d.Items[1].Observation = &Observation{Source: "ansible/pgsql", Time: "2026-12-13T02:10:11Z", Status: "unknown", Reason: "unreachable"}
	text = d.Text()
	for _, s := range []string{"Declared", "Live", "replica", "primary", "unreachable", "Observed via ansible/pgsql", row.Observation.Time, d.Items[1].Observation.Time} {
		if !strings.Contains(text, s) {
			t.Fatal(s, text)
		}
	}
	x := fixture(t, lab)
	for as, want := range map[string]string{"cls": "Processes", "node": "Redis node", "ins": "Port"} {
		data := queryData{"redis", "list", x.objects["redis"].display(as)}
		text = data.Text()
		if !strings.Contains(text, want) || as != "ins" && strings.Contains(text, "6379") || as == "cls" && strings.Contains(text, "10.10.") {
			t.Fatal(as, text)
		}
	}
}

func TestModulePortScopeAndWarning(t *testing.T) {
	x := fixture(t, lab)
	r := Request{Module: "redis", Action: "del-node", File: x.doc.Name(), Selector: "redis-test-1", Uninstall: true}
	o, f := r.build(x)
	if f != nil {
		t.Fatal(f)
	}
	text := o.warning()
	for _, s := range []string{"10.10.10.12:6379", "10.10.10.12:6380", "10.10.10.12:6381", "Delegate", "Remove packages", "remove Redis data", r.File} {
		if !strings.Contains(text, s) {
			t.Fatal(s, text)
		}
	}
	if strings.Contains(text, " -l ") || strings.Contains(text, " -e ") {
		t.Fatal(text)
	}
	r.Action, r.Selector, r.Uninstall = "add-ins", "redis-test-1-6379", false
	o, f = r.build(x)
	if f != nil {
		t.Fatal(f)
	}
	if text = o.describe(o.steps[0]); strings.Contains(text, "add_logs") || !strings.Contains(text, "add_metrics") {
		t.Fatal(text)
	}
}
