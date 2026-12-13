package ops

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestModuleScriptRemovalReceipt(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 unavailable")
	}
	// Exercise the embedded callback without invoking Ansible. Script input
	// must stay private, and a different script cannot prove a role drop.
	const stub = `
import sys, types
for name in ("ansible", "ansible.plugins", "ansible.plugins.callback"):
    sys.modules[name] = types.ModuleType(name)
sys.modules["ansible.plugins.callback"].CallbackBase = object
`
	const check = `
for program in ["postgres/pg-drop-role", "postgres/pg-drop-role-other", "postgres/pgb-user"]:
    cb = CallbackModule()
    cb.progress = True
    task = types.SimpleNamespace(name="drop", get_name=lambda:"drop", no_log=True,
        action="ansible.builtin.script", tags=["pg_user_drop", "pg_user_create"],
        args={"_raw_params":program+" PRIVATE_FIXTURE"})
    host = types.SimpleNamespace(get_name=lambda:"192.0.2.1")
    cb.v2_playbook_on_task_start(task)
    cb.v2_runner_on_ok(types.SimpleNamespace(_task=task, _host=host, is_changed=lambda:False))
    assert cb.completed.get(host.get_name(), set()) == ({"pg_user_drop"} if program=="postgres/pg-drop-role" else set())
for args,expected in [({"argv":["pg-pass-add", "PRIVATE_FIXTURE"]}, set()),
                      ({"argv":["psql"],"stdin":"PRIVATE_FIXTURE"}, {"pg_user_create"})]:
    cb = CallbackModule()
    cb.progress = False
    task.action = "ansible.builtin.command"
    task.args = args
    cb.v2_runner_on_ok(types.SimpleNamespace(_task=task, _host=host, is_changed=lambda:True))
    assert cb.completed.get(host.get_name(), set()) == expected
`
	cmd := exec.CommandContext(t.Context(), python, "-I", "-c", stub+string(callback)+check)
	data, err := cmd.CombinedOutput()
	if err != nil || strings.Contains(string(data), "PRIVATE_FIXTURE") || strings.Count(string(data), "PIG_EVENT ") != 6 {
		t.Fatalf("invalid script callback or unexpected output: %v", err)
	}
}

func TestModuleRemovalTaskLayouts(t *testing.T) {
	home := t.TempDir()
	write := func(name, body string) {
		t.Helper()
		path := filepath.Join(home, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	o := &operation{Request: Request{Home: home, Module: "infra", Action: "del"}}
	const shared = "roles/infra/tasks/deregister_grafana.yml"
	const removal = "- no_log: true\n  uri:\n    method: DELETE\n    url_password: '{{ fixture }}'\n"
	infra := func(body string) {
		write("infra-rm.yml", "- name: INFRA REMOVE\n  tasks:\n    "+strings.ReplaceAll(body, "\n", "\n    "))
	}
	infra(removal)
	if f := o.checkTasks(&step{}); f != nil {
		t.Fatal(f)
	}
	infra("- import_tasks: " + shared)
	if o.checkTasks(&step{}) == nil {
		t.Fatal("missing shared task accepted")
	}
	write(shared, removal)
	if f := o.checkTasks(&step{}); f != nil {
		t.Fatal(f)
	}
	o.Module, o.Action, o.x = "pgsql", "del-cls", fixture(t, lab)
	s := &step{play: "pgsql-rm.yml"}
	const pgRemove = "roles/pg_remove/tasks/grafana.yml"
	write("roles/pg_monitor/tasks/register_grafana.yml", "url_password: '{{ fixture }}'\n")
	for _, body := range []string{removal, "- import_tasks: ../../infra/tasks/deregister_grafana.yml\n"} {
		write(pgRemove, body)
		if f := o.checkTasks(s); f != nil {
			t.Fatal(f)
		}
	}
	write(pgRemove, "- import_tasks: other.yml\n")
	if o.checkTasks(s) == nil {
		t.Fatal("unrelated shared task accepted")
	}
	pool := func(items ...any) bool {
		return o.supportsPoolRemoval([]any{task{"name": "refresh pgbouncer users", "block": items}})
	}
	if !pool(task{"name": "remove absent business user from pgbouncer", "lineinfile": task{"path": "/etc/pgbouncer/userlist.txt", "state": "absent"}},
		task{"name": "add business users to pgbouncer", "when": "user_def.state|default('create') != 'absent'"}) {
		t.Fatal("inline user removal not recognized")
	}
	script := task{"script": "postgres/pgb-user --remove example"}
	if pool(script) {
		t.Fatal("missing helper accepted")
	}
	write("files/postgres/pgb-user", "case $1 in --remove) exit 0;; esac")
	if !pool(script) {
		t.Fatal("project userlist helper not recognized")
	}
	if pool(task{"script": "postgres/pgb-user example AUTO"}) {
		t.Fatal("add-only helper call accepted")
	}
}

func TestModuleReceiptBoundaries(t *testing.T) {
	const empty = "PIG_RECEIPT {\"hosts\":{}}"
	for _, body := range []string{"", "PIG_RECEIPT null", "PIG_RECEIPT {}", empty + "\n" + empty, "PIG_RECEIPT invalid\n" + empty} {
		for _, stream := range []bool{false, true} {
			data := []byte(body)
			if stream {
				var w eventWriter
				_, _ = w.Write(data)
				data = w.finish()
			}
			if _, f := parseReceipt(data); f == nil {
				t.Fatal("accepted invalid receipt", stream, body)
			}
		}
	}
	result, f := parseReceipt([]byte("unrelated\n" + empty + "\n"))
	if f != nil {
		t.Fatal(f)
	}
	x := fixture(t, lab)
	o, f := request(x, "set-svc", "").build(x)
	if f != nil {
		t.Fatal(f)
	}
	if f = o.checkReceipt(o.steps[0], result); f == nil || !strings.Contains(f.message, "no successful operational task") {
		t.Fatal(f)
	}
	result.Hosts["unknown-canary"] = 1
	if f = o.checkReceipt(o.steps[0], result); f == nil || strings.Contains(f.message, "canary") {
		t.Fatal(f)
	}
}

func TestModuleMilestones(t *testing.T) {
	x := fixture(t, lab)
	for _, tc := range []struct{ module, action, sel, tags string }{
		{"pgsql", "set-hba", "pg-test-1", "pg_hba pg_reload pgbouncer_hba pgbouncer_reload"},
		{"pgsql", "set-svc", "pg-test-1", "pg_service_config pg_service_reload"},
		{"pgsql", "set-conf", "pg-test-1", "pg_conf patroni_reload"},
		{"node", "set-ntp", "pg-test-1", "node_ntp_config node_ntp_launch"},
		{"node", "add-pkg", "pg-test-1", "node_pkg_extra"},
		{"infra", "set-nginx", "infra-1", "nginx_config nginx_reload"},
		{"etcd", "set-conf", "etcd-2", "etcd_conf etcd_launch"},
		{"etcd", "set-cert", "etcd-2", "etcd_cert_copy etcd_launch"},
		{"redis", "set-conf", "redis-test-1-6379", "redis_config redis_launch"},
	} {
		t.Run(tc.module+"/"+tc.action, func(t *testing.T) {
			o, f := (Request{Module: tc.module, Action: tc.action, Selector: tc.sel}).build(x)
			if f != nil {
				t.Fatal(f)
			}
			s := o.steps[0]
			h := s.direct[0].Host
			want := strings.Fields(tc.tags)
			r := recap{Hosts: map[string]int{h: 100}, Completed: map[string][]string{h: want}}
			if f = o.checkReceipt(s, r); f != nil {
				t.Fatal(f)
			}
			for i, tag := range want {
				r.Completed[h] = slices.Delete(slices.Clone(want), i, i+1)
				if f = o.checkReceipt(s, r); f == nil || !strings.Contains(f.message, tag+" task on "+h) {
					t.Fatal("accepted skipped task", tag, f)
				}
			}
			r.Ignored = 1
			if f = o.checkReceipt(s, r); f == nil || !strings.Contains(f.message, "ignored") {
				t.Fatal(f)
			}
		})
	}
}

func TestModuleConditionalReceipts(t *testing.T) {
	x := fixture(t, strings.Replace(lab, "pg_users: []", "pg_reload: false\n        pgbouncer_enabled: false", 1))
	for action, tag := range map[string]string{"set-hba": "pg_hba", "set-svc": "pg_service_config", "set-conf": "pg_conf", "set-cert": ""} {
		o, f := request(x, action, "").build(x)
		if f != nil {
			t.Fatal(f)
		}
		if got := o.requiredTasks(o.steps[0], "10.10.10.11"); !slices.Equal(got, strings.Fields(tag)) {
			t.Fatal(action, got)
		}
		if strings.Contains(strings.Join(o.risks, " "), "distribution only") != (action != "set-cert") {
			t.Fatal(action, o.risks)
		}
	}
	x = fixture(t, strings.Replace(lab, "pg_users: []", "pg_service_provider: infra", 1))
	o, f := request(x, "set-svc", "").build(x)
	if f != nil {
		t.Fatal(f)
	}
	if f = o.checkReceipt(o.steps[0], recap{Hosts: map[string]int{"10.10.10.11": 2}, Completed: map[string][]string{"10.10.10.11": {"pg_service_config", "pg_service_reload"}}}); f != nil {
		t.Fatal(f)
	}
}

func TestModuleBusinessReceipts(t *testing.T) {
	data := strings.Replace(lab, "pg_users: []", "pg_users: [{name: alice, pgbouncer: true}]", 1)
	x := fixture(t, strings.Replace(data, "pg_databases: []", "pg_databases: [{name: alice}]", 1))
	for _, kind := range []string{"user", "db"} {
		for _, verb := range []string{"set", "del"} {
			o, f := request(x, verb+"-"+kind, "alice").build(x)
			if f != nil {
				t.Fatal(f)
			}
			s := o.steps[0]
			required, absent := "pg_"+kind+"_create", "pg_"+kind+"_drop"
			if verb == "del" {
				required, absent = absent, required
			}
			if display := o.describe(s); !strings.Contains(display, required) || strings.Contains(display, absent) {
				t.Fatal(display)
			}
			r := recap{Hosts: map[string]int{}, Completed: map[string][]string{}}
			for _, h := range s.direct.hosts() {
				r.Hosts[h] = 1
				r.Completed[h] = []string{"pgbouncer"}
			}
			if f = o.checkReceipt(s, r); f == nil || !strings.Contains(f.message, required) {
				t.Fatal(f)
			}
			r.Completed["10.10.10.11"] = []string{required, "pgbouncer"}
			if f = o.checkReceipt(s, r); f != nil {
				t.Fatal(f)
			}
			delete(r.Completed, "10.10.10.13")
			if f = o.checkReceipt(s, r); f == nil || !strings.Contains(f.message, "pgbouncer") {
				t.Fatal(f)
			}
		}
	}
}

func TestModuleDelegatePostconditions(t *testing.T) {
	data := strings.Replace(lab, "pg_users: []", "pg_service_provider: infra", 1)
	x := fixture(t, data)
	for _, tc := range []struct{ module, action, selector, owner string }{
		{"node", "add", "pg-test-2", "node"},
		{"infra", "add", "infra-2", "infra"},
		{"pgsql", "add-ins", "pg-test-2", "node"},
		{"pgsql", "add-cls", "pg-test", "pgsql"},
	} {
		r := Request{Module: tc.module, Action: tc.action, Selector: tc.selector, WithNode: tc.action == "add-ins"}
		o, f := r.build(x)
		if f != nil {
			t.Fatal(f)
		}
		s := o.steps[0]
		var seen []string
		o.probeTarget = func(_ context.Context, tgt *target, p map[string]any) (evidence, *failure) {
			ev := healthy(tgt)
			if action, ok := p["delegate"].(string); ok {
				if p["owner"] != tc.owner {
					t.Fatal(tc, p["owner"])
				}
				seen = append(seen, action)
			} else if tgt.module != tc.owner {
				t.Fatal(tc, tgt.module)
			}
			return ev, nil
		}
		if f = o.post(t.Context(), s); f != nil {
			t.Fatal(f)
		}
		want := []string{"register", "register"}
		if tc.action == "add-cls" {
			want = append([]string{"set-svc", "set-svc"}, want...)
		}
		if !slices.Equal(seen, want) {
			t.Fatal(tc, seen)
		}
		o.probeTarget = func(_ context.Context, tgt *target, p map[string]any) (evidence, *failure) {
			ev := healthy(tgt)
			ev.Verified = p["delegate"] == nil
			return ev, nil
		}
		if f = o.post(t.Context(), s); f == nil || !strings.Contains(f.message, "delegated verification") {
			t.Fatal(tc, f)
		}
	}
}

func TestModuleRetirementRechecksLaterReplicas(t *testing.T) {
	x := fixture(t, lab)
	r := request(x, "del-ins", "")
	r.Selector = "pg-test-2,pg-test-3"
	o, f := r.build(x)
	if f != nil {
		t.Fatal(f)
	}
	var visited []string
	o.probeTarget = func(_ context.Context, tgt *target, _ map[string]any) (evidence, *failure) {
		visited = append(visited, tgt.Host)
		ev := healthy(tgt)
		if tgt == o.steps[1].direct[0] {
			ev.Role = "primary"
		}
		return ev, nil
	}
	for i, s := range o.steps {
		visited = nil
		if f = o.guardPG(t.Context(), s); f == nil || len(visited) != 3-i {
			t.Fatal(i, visited, f)
		}
	}
}
