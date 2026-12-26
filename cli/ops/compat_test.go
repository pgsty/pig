package ops

import (
	"bytes"
	"go.yaml.in/yaml/v4"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const oldUserRole = `
- name: drop user {{ user.name }}
  tags: [pg_user,pg_user_drop]
  ignore_errors: true
  when: ["pg_role == 'primary'", "user.state is defined and user.state == 'absent'"]
  shell: /pg/bin/pg-drop-role "{{ user.name }}" postgres --force
- name: create postgres user
  when: pg_role == 'primary' and (user.state is not defined or user.state == 'create')
  block:
    - name: prepare sql for user {{ user.name }}
      template: src="pg-user.sql" dest=/pg/tmp/pg-user-{{ user.name }}.sql
    - name: create postgres user {{ user.name }}
      tags: pg_user_create
      command: /usr/bin/psql -f /pg/tmp/pg-user-{{ user.name }}.sql
`
const oldUserPlay = `
- hosts: all
  tasks:
    - name: preflight
      block:
        - name: fetch user definition
          set_fact: user_def={{ pg_users | first }}
    - include_tasks: roles/pgsql/tasks/user.yml
    - name: refresh pgbouncer users
      tags: pgbouncer
      when: pgbouncer_enabled|default(true)|bool and user_def.pgbouncer is defined and user_def.pgbouncer|bool
      block:
        - name: prepare pgbouncer auth permissions
        - name: add business users to pgbouncer
          shell: /bin/bash /pg/bin/pgb-user '{{ username }}' AUTO
        - name: reload pgbouncer
`
const oldEtcdAuth = `
- name: enable etcd authentication
  tags: etcd_auth
  run_once: true
  delegate_to: "{{ groups[etcd_cluster][0] }}"
  environment: {ETCDCTL_CERT: /etc/etcd/server.crt}
  shell: |
    etcdctl user add root --new-user-password='{{ etcd_root_password }}'
    etcdctl auth enable
`
const oldDeregister = `
- name: remove grafana datasource {{ database.name | default(database) }}
  tags: [rm_ds]
  delegate_to: "{{ infra_host }}"
  loop: '{{ groups["infra"] | default([]) }}'
  when: database.register_datasource is not defined or database.register_datasource|bool
  shell: |
    curl -X DELETE "http://127.0.0.1:{{ gf_port }}/ui/api/datasources/name/{{ ds_name }}" -u "{{ gf_user }}:{{ gf_pass }}"
  vars: {gf_user: "{{ fixture_user }}", gf_pass: "{{ fixture_password }}", gf_port: 3000}
`

func writeProjectFile(t *testing.T, home, name, body string) {
	t.Helper()
	p := filepath.Join(home, name)
	if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestModuleCompatibilityView(t *testing.T) {
	home := t.TempDir()
	files := map[string]string{"pgsql-user.yml": oldUserPlay, userTasks: oldUserRole,
		"roles/pgsql/templates/pg-user.sql": "select 1;", "roles/pgsql/tasks/other.yml": "[]", "pigsty.yml": "private"}
	for name, body := range files {
		writeProjectFile(t, home, name, body)
	}
	o := compatOperation(t, home, "pgsql", "del-user", "pg-test", "app")
	s := o.steps[0]
	if f := o.checkTasks(s); f != nil {
		t.Fatal(f)
	}
	user, play := string(s.view[userTasks]), string(s.view[s.play])
	for _, required := range []string{"stdin:", "no_log: true", "pg-user.sql", "ON_ERROR_STOP=1", "not in [0, 2]", " -U "} {
		if !strings.Contains(user, required) {
			t.Fatal("missing role protection", required)
		}
	}
	if strings.Contains(user, "/pg/tmp/") || strings.Contains(user, "ignore_errors") ||
		!strings.Contains(play, "user_def.state|default('create') != 'absent'") ||
		!strings.Contains(play, "user_def.state|default('create') == 'absent'") ||
		!strings.Contains(play, "username | regex_escape") {
		t.Fatal("unsafe user or pool task")
	}
	for range 2 {
		b := runner{dir: t.TempDir(), home: home}
		args, f := b.playArgs(s, 2)
		if f != nil || args[0] == s.play || strings.Join(args[1:], " ") != strings.Join(s.args(2)[1:], " ") {
			t.Fatal(args, f)
		}
		dir := filepath.Dir(args[0])
		if _, err := os.Lstat(filepath.Join(dir, "pigsty.yml")); !os.IsNotExist(err) {
			t.Fatal("project inventory linked into private view")
		}
		for name, body := range files {
			src, err := os.ReadFile(filepath.Join(home, name))
			if err != nil || string(src) != body {
				t.Fatal("project changed", name)
			}
			if name == "pigsty.yml" {
				continue
			}
			want := []byte(body)
			if raw := s.view[name]; raw != nil {
				want = raw
			}
			rendered, err := os.ReadFile(filepath.Join(dir, name))
			if err != nil || !bytes.Equal(rendered, want) {
				t.Fatal("wrong execution input", name)
			}
		}
	}
}

func TestModuleCompatibilityLegacyTasks(t *testing.T) {
	for _, tc := range []struct {
		module, action, sel, path, src, forbidden string
		required                                  []string
	}{
		{"etcd", "add-cls", "etcd", etcdTasks, oldEtcdAuth, "--new-user-password", []string{"--interactive=false", "stdin:", "no_log: true", "etcdctl auth enable"}},
		{"pgsql", "del-ins", "pg-test-3", pgDeregister, oldDeregister, "curl ", []string{"no_log: true", "url_password:", "status_code:", "/infra/datasources/", "state: absent", "register_datasource"}},
	} {
		t.Run(tc.module, func(t *testing.T) {
			home := t.TempDir()
			o := compatOperation(t, home, tc.module, tc.action, tc.sel, "")
			s := o.steps[0]
			writeProjectFile(t, home, s.play, "[]")
			writeProjectFile(t, home, tc.path, tc.src)
			if tc.module == "pgsql" {
				writeProjectFile(t, home, pgRemoveDefaults, "pg_version: 18\n")
			}
			if f := o.checkTasks(s); f != nil {
				t.Fatal(f)
			}
			got := string(s.view[tc.path])
			if strings.Contains(got, tc.forbidden) {
				t.Fatal("legacy invocation survived")
			}
			for _, k := range tc.required {
				if !strings.Contains(got, k) {
					t.Fatal("missing", k)
				}
			}
			writeProjectFile(t, home, tc.path, got)
			if f := o.checkTasks(s); f != nil || s.view[tc.path] != nil {
				t.Fatal("native tasks should not be replaced", f)
			}
			writeProjectFile(t, home, tc.path, strings.Replace(tc.src, "delegate_to:", "unknown_delegate:", 1)+"\n# stdin: url_password: secret-canary")
			if f := o.checkTasks(s); f == nil || strings.Contains(f.message, "secret-canary") {
				t.Fatal("unsafe layout accepted or disclosed")
			}
		})
	}
}

func TestModuleCompatibilityUnknownUserTasks(t *testing.T) {
	for _, bad := range []string{"# stdin: example", strings.Replace(oldUserRole, "pg_role == 'primary'", "true", 1), oldUserRole + oldUserRole} {
		home := t.TempDir()
		writeProjectFile(t, home, userTasks, bad)
		writeProjectFile(t, home, "roles/pgsql/templates/pg-user.sql", "SELECT 1;")
		writeProjectFile(t, home, "pgsql-user.yml", oldUserPlay)
		o := compatOperation(t, home, "pgsql", "del-user", "pg-test", "app")
		if f := o.checkTasks(o.steps[0]); f == nil {
			t.Fatal("unknown layout accepted")
		}
		if !o.x.unchanged() {
			t.Fatal("inventory changed before compatibility check")
		}
	}
}

func TestModuleCompatibilityGrafanaReinstall(t *testing.T) {
	const dirs = `- name: make grafana directories
  tags: grafana_dir
  file: path={{ item }} state=directory owner=grafana group=grafana mode=755
  with_items: [/etc/grafana, /var/lib/grafana/plugins]
`
	home := t.TempDir()
	o := compatOperation(t, home, "infra", "add", "infra-2", "")
	s := o.steps[0]
	writeProjectFile(t, home, s.play, "- hosts: infra\n")
	writeProjectFile(t, home, grafanaTasksFile, dirs)
	writeProjectFile(t, home, infraRegister, "- no_log: true\n  uri:\n    url_password: '{{ fixture }}'\n")
	if f := o.checkTasks(s); f != nil {
		t.Fatal(f)
	}
	var tasks []task
	if err := yaml.Unmarshal(s.view[grafanaTasksFile], &tasks); err != nil || len(tasks) != 2 {
		t.Fatal("missing Grafana data directory task", err)
	}
	file, _ := tasks[0]["file"].(task)
	if tasks[0]["tags"] != "grafana_dir" || tasks[0]["when"] != "grafana_enabled|bool" ||
		file["owner"] != "grafana" || file["path"] != "/var/lib/grafana" || file["recurse"] != false || file["follow"] != false || file["mode"] != nil {
		t.Fatal("parent repair must be local and non-recursive")
	}
	o.Action = "set-dashboard"
	if f := o.checkTasks(s); f != nil || len(s.view) != 0 {
		t.Fatal("provisioning must leave data ownership alone", f)
	}
	o.Action = "add"
	writeProjectFile(t, home, grafanaTasksFile, strings.Replace(dirs, "/etc/grafana,", "/etc/grafana, /var/lib/grafana,", 1))
	if f := o.checkTasks(s); f != nil || len(s.view) != 0 {
		t.Fatal("native directory management should be retained", f)
	}
}

const redisRemovalPlayFixture = `
- name: REDIS REMOVE
  hosts: all
  pre_tasks: [{meta: end_host, when: redis_cluster is not defined}]
  roles:
    - {role: node_id, when: redis_cluster is defined}
    - {role: redis_remove, when: redis_cluster is defined}
`

const redisRemovalFixture = `
- name: assert redis remove identity
  assert: {that: redis_cluster is defined}
- name: abort due to redis_safeguard enabled
  when: redis_safeguard|bool
  fail: {msg: protected}
- name: remove redis register from victoria
  when: not redis_safeguard|bool
  tags: [redis_deregister, rm_metrics]
  block:
    - name: deregister redis node from victoria
      when: redis_port is not defined
      file: {state: absent}
    - name: deregister redis instance from victoria
      when: redis_port is defined
      delegate_to: '{{ item }}'
      loop: '{{ groups["infra"]|default([]) }}'
      copy:
        dest: "/infra/targets/redis/{{ redis_cluster }}-{{ redis_node }}.yml"
        content: |
          # {{ redis_cluster }}-{{ redis_node }} @ {{ inventory_hostname }}

          {% for port in redis_instances %}
          {% if port != redis_port|int %}
          - labels: { cls: {{ redis_cluster }}, ins: {{ redis_cluster }}-{{ redis_node }}-{{ port }}, instance: {{ inventory_hostname }}:{{ port }} }
            targets: [ redis://{{ inventory_hostname }}:{{ port }} ]
          {% endif %}
          {% endfor %}
- name: remove redis logs from vector
  when: redis_port is not defined and not redis_safeguard|bool and vector_enabled|default(true)|bool
- name: stop and disable redis exporter service
  when: not redis_safeguard|bool and redis_port is not defined
- name: stop redis systemd service
  block:
    - name: stop redis instance systemd service
      when: redis_port is defined
      systemd: name="{{ redis_cluster }}-{{ redis_node }}-{{ redis_port }}.service" state=stopped enabled=no
    - name: stop redis node systemd services
      when: not redis_port is defined
- name: remove redis data
  when: not redis_safeguard|bool and redis_rm_data|bool
  block:
    - name: remove redis instance data dir
      when: redis_port is defined
      file: path={{ '/data/redis' if redis_fs_main in ['/data', '/data/'] else redis_fs_main }}/{{ redis_cluster }}-{{ redis_node }}-{{ redis_port }} state=absent
    - name: remove redis data dir
      when: not redis_port is defined
- name: uninstall redis engine packages
  when: not redis_safeguard|bool and redis_rm_pkg|bool and not redis_port is defined
`

func TestRedisRemovalPortFilter(t *testing.T) {
	const path = "redis-rm.yml"
	for _, keys := range []string{"6379: {}, 6380: {}", "'6379': {}, '6380': {}"} {
		t.Run(keys, func(t *testing.T) {
			home := t.TempDir()
			writeProjectFile(t, home, path, redisRemovalPlayFixture)
			writeProjectFile(t, home, redisRemoveTasks, redisRemovalFixture)
			x := fixture(t, strings.ReplaceAll(lab, "6379: {}, 6380: {}", keys))
			o, f := (Request{Home: home, Module: "redis", Action: "del-ins", Selector: "redis-test-1-6379"}).build(x)
			if f != nil {
				t.Fatal(f)
			}
			s := o.steps[0]
			if f := o.checkTasks(s); f != nil {
				t.Fatal(f)
			}
			if s.vars["redis_port"] != 6379 || len(s.view) != 2 || s.view[path] == nil {
				t.Fatal("port or private play missing")
			}
			dir := t.TempDir()
			if err := s.view.stage(home, dir); err != nil {
				t.Fatal(err)
			}
			expected := strings.Replace(redisRemovalFixture, "port !=", "port|int !=", 1)
			writeProjectFile(t, home, "expected.yml", expected)
			got := readTasks(dir, redisRemoveTasks)
			if !reflect.DeepEqual(got, readTasks(home, "expected.yml")) {
				t.Fatal("expected only the instance port comparison to change")
			}
			if raw, err := os.ReadFile(filepath.Join(home, redisRemoveTasks)); err != nil || string(raw) != redisRemovalFixture {
				t.Fatal("modified the project role")
			}
			writeProjectFile(t, home, redisRemoveTasks, expected)
			if f := o.checkTasks(s); f != nil || len(s.view) != 0 {
				t.Fatal("current role should run directly", f)
			}
			for _, body := range []string{
				strings.Replace(expected, "port|int !=", "other !=", 1),
				strings.Replace(expected, "{% if", "{# {% if", 1),
				strings.Replace(expected, "not redis_safeguard", "redis_safeguard", 1),
				strings.Replace(expected, "redis://", "other://", 1),
				strings.Replace(expected, "delegate_to:", "custom_destination:", 1),
				strings.Replace(expected, "infra", "other", 1),
				expected + expected,
			} {
				writeProjectFile(t, home, redisRemoveTasks, body)
				if f := o.checkTasks(s); f == nil || !strings.Contains(f.message, redisRemoveTasks) || len(s.view) != 0 {
					t.Fatal("unknown role must stop before execution")
				}
			}
			s.delegates = nil
			if f := o.checkTasks(s); f == nil {
				t.Fatal("unknown role without a monitoring delegate")
			}
			writeProjectFile(t, home, redisRemoveTasks, redisRemovalFixture)
			if f := o.checkTasks(s); f != nil || len(s.view) != 0 {
				t.Fatal("no delegated monitoring task", f)
			}
		})
	}
}

func TestRedisSinglePortGuards(t *testing.T) {
	home := t.TempDir()
	o := compatOperation(t, home, "redis", "del-ins", "redis-test-1-6379", "")
	s := o.steps[0]
	writeProjectFile(t, home, redisRemoveTasks, redisRemovalFixture)
	writeProjectFile(t, home, s.play, redisRemovalPlayFixture+"  tasks: [{debug: {msg: unexpected}}]\n")
	if f := o.checkTasks(s); f == nil || !strings.Contains(f.message, s.play) {
		t.Fatal("unknown removal play")
	}
	writeProjectFile(t, home, s.play, redisRemovalPlayFixture)
	for _, scope := range []string{
		"stop redis node systemd services", "remove redis data dir",
		"stop and disable redis exporter service", "uninstall redis engine packages",
		"remove redis logs from vector", "deregister redis node from victoria",
		"stop redis instance systemd service", "remove redis instance data dir", "remove redis data",
	} {
		before, rest, ok := strings.Cut(redisRemovalFixture, "- name: "+scope+"\n")
		if !ok {
			t.Fatal(scope)
		}
		writeProjectFile(t, home, redisRemoveTasks, before+"- name: "+scope+"\n"+strings.Replace(rest, "when:", "unless:", 1))
		for _, delegates := range [][]string{s.delegates, nil} {
			step := *s
			step.delegates = delegates
			if f := o.checkTasks(&step); f == nil || !strings.Contains(f.message, redisRemoveTasks) || len(step.view) != 0 {
				t.Fatalf("missing %s guard accepted, delegates %v", scope, delegates)
			}
		}
	}
}

func TestModuleCitusPasswordBoundary(t *testing.T) {
	for _, action := range []string{"set-user", "add-cls", "add-ins"} {
		for _, stored := range []string{"opaque-fixture", "SCRAM-SHA-256$fixture"} {
			src := strings.Replace(lab, "pg_users: []", "pg_mode: citus\n        pg_users: [{name: app, password: '"+stored+"'}]", 1)
			x := fixture(t, src)
			r := request(x, action, "")
			if action == "set-user" {
				r.Name = "app"
			}
			if action == "add-ins" {
				r.Selector = "pg-test-3"
			}
			b := &recorder{}
			_, res := r.run(t.Context(), b)
			if res.Success || !strings.Contains(res.Message, "Citus") || strings.Contains(res.Message, stored) || len(b.calls) != 0 || !x.unchanged() {
				t.Fatal("Citus credentials must stop before provisioning", action)
			}
		}
	}
}

func TestModuleOutdatedProjects(t *testing.T) {
	for _, tc := range [][4]string{
		{"pgsql", "add-db", "pg-test", "other"}, {"pgsql", "set-db", "pg-test", "demo"}, {"pgsql", "del-db", "pg-test", "demo"},
		{"infra", "add", "infra-2", ""}, {"infra", "set-dashboard", "infra-1", ""},
	} {
		t.Run(tc[0]+"/"+tc[1], func(t *testing.T) {
			home := t.TempDir()
			o := compatOperation(t, home, tc[0], tc[1], tc[2], tc[3])
			writeProjectFile(t, home, "pgsql-db.yml", "- hosts: all\n  tasks:\n    - name: refresh pgbouncer databases\n      when: db_def.pgbouncer|bool\n")
			writeProjectFile(t, home, grafanaTasksFile, "- shell: export GRAFANA_PASSWORD=fixture\n")
			f := o.checkTasks(o.steps[0])
			want := "disabled PgBouncer"
			if tc[0] == "infra" {
				want = "protected environment"
			}
			if f == nil || !strings.Contains(f.message, want) || len(o.steps[0].view) != 0 {
				t.Fatal("incompatible project was not identified", f)
			}
		})
	}
}

func oldInfraGrafana(path string) string {
	const vars = `
  loop: '{{ groups["infra"] | default([]) }}'
  vars: {gf_user: "{{ fixture_user }}", gf_pass: "{{ fixture_password }}", gf_port: 3000}
  shell: |
    curl -X DELETE "http://127.0.0.1:{{ gf_port }}/ui/api/datasources/name/example" -u "{{ gf_user }}:{{ gf_pass }}"
`
	if path == infraRegister {
		return `- name: load victoria datasources to grafana
  tags: [add_ds]
  delegate_to: "{{ infra_host }}"` + vars + "    curl -X POST example\n"
	}
	src := `- name: remove infra datasources from grafana
  tags: [rm_ds]
  delegate_to: "{{ item }}"
  when: infra_seq is defined` + vars
	return "- name: INFRA REMOVE\n  tasks:\n    " + strings.ReplaceAll(strings.TrimSpace(src), "\n", "\n    ") + "\n"
}

func adaptedInfraTask(t *testing.T, path string) task {
	t.Helper()
	home := t.TempDir()
	writeProjectFile(t, home, path, oldInfraGrafana(path))
	view := taskView{}
	if f := view.adapt(path, readTasks(home, path), grafanaTasks(path)); f != nil {
		t.Fatal(f)
	}
	var tasks []any
	if err := yaml.Unmarshal(view[path], &tasks); err != nil {
		t.Fatal(err)
	}
	if path == "infra-rm.yml" {
		tasks = userPlayTasks(tasks)
	}
	return tasks[0].(task)
}

func TestModuleInfraDatasourceLayouts(t *testing.T) {
	for _, path := range []string{infraRegister, "infra-rm.yml"} {
		got := adaptedInfraTask(t, path)
		uri := got["uri"].(task)
		if got["no_log"] != true || got["ignore_errors"] != false || got["shell"] != nil || got["delegate_to"] != "{{ pig_ds.0 }}" || uri["url_password"] == nil || uri["follow_redirects"] != "none" {
			t.Fatal("unprotected datasource task", path)
		}
		if path == "infra-rm.yml" && (uri["method"] != "DELETE" || got["when"] != "infra_seq is defined") {
			t.Fatal("unexpected removal")
		}
	}
	home := t.TempDir()
	writeProjectFile(t, home, infraRegister, strings.Replace(oldInfraGrafana(infraRegister), "  tags:", "  when: custom_condition\n  tags:", 1))
	tasks := readTasks(home, infraRegister)
	if grafanaTasks(infraRegister)(&tasks) {
		t.Fatal("unexpected condition must not be overwritten")
	}
}

func TestModuleCitusNonCredentialOperations(t *testing.T) {
	for _, tc := range []struct {
		action, name, mode string
		allow              bool
	}{
		{"add-user", "new_role", "citus", true},
		{"set-user", "app", "citus", true},
		{"del-user", "retired", "citus", true},
		{"add-cls", "", "'{{ selected_mode }}'", false},
		{"set-user", "app", "'{{ selected_mode }}'", false},
	} {
		src := strings.Replace(lab, "pg_users: []", "pg_mode: "+tc.mode+"\n        pg_users: [{name: app}, {name: retired, password: fixture}]", 1)
		x := fixture(t, src)
		_, f := request(x, tc.action, tc.name).build(x)
		if (f == nil) != tc.allow || !x.unchanged() {
			t.Fatal("unexpected Citus boundary", tc.action, tc.mode, f)
		}
	}
}
