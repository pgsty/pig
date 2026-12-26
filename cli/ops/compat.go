package ops

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v4"
)

// A compatibility view exists only for one step. Keep the project's play,
// roles and templates, pinning defaults and adapting selected legacy tasks. Never
// write through a link, copy an inventory, or modify the project in place.
type taskView map[string][]byte

const (
	userTasks        = "roles/pgsql/tasks/user.yml"
	pgRegister       = "roles/pg_monitor/tasks/register_grafana.yml"
	pgDeregister     = "roles/pg_remove/tasks/grafana.yml"
	pgRemoveDefaults = "roles/pg_remove/defaults/main.yml"
	infraRegister    = "roles/infra/tasks/register.yml"
	grafanaTasksFile = "roles/infra/tasks/grafana.yml"
	etcdTasks        = "roles/etcd/tasks/main.yml"
	redisRemoveTasks = "roles/redis_remove/tasks/main.yml"
)

// The observation play does not load pg_remove. Pin the role defaults used
// by the removal play when any local backup inherits its major from them.
func (o *operation) pinPGRemoveVersion(s *step) *failure {
	needDefault := false
	for _, t := range s.direct {
		m := t.machine
		if !m.enabled("pg_rm_backup", true) || m.str("pgbackrest_method", "local") != "local" {
			continue
		}
		if m.fields["pg_version"] == nil {
			needDefault = true
		} else if major := m.number("pg_version", 0); major <= 0 || strconv.Itoa(major) != m.str("pg_version", "") {
			return badConfig("set a numeric pg_version to verify local backup removal")
		}
	}
	if !needDefault {
		return nil
	}
	raw, err := os.ReadFile(filepath.Join(o.Home, pgRemoveDefaults))
	var defaults struct {
		Version string `yaml:"pg_version"`
	}
	if err != nil || yaml.Unmarshal(raw, &defaults) != nil {
		return dependency("cannot read pg_remove defaults to verify local backup removal")
	}
	major, err := strconv.Atoi(defaults.Version)
	if err != nil || major <= 0 || strconv.Itoa(major) != defaults.Version {
		return dependency("cannot resolve pg_remove default, set pg_version in the inventory")
	}
	if s.pgRemoveVersion != 0 && s.pgRemoveVersion != major {
		return conflict("pg_remove default version changed during preflight")
	}
	s.pgRemoveVersion = major
	s.view[pgRemoveDefaults] = raw
	return nil
}

func (b runner) playArgs(s *step, forks int) ([]string, *failure) {
	args := s.args(forks)
	if len(s.view) == 0 {
		return args, nil
	}
	base, err := filepath.Abs(b.home)
	if err != nil {
		return nil, dependency("cannot resolve Pigsty project")
	}
	dir := filepath.Join(b.dir, "project")
	if err := s.view.stage(base, dir); err != nil {
		return nil, dependency("cannot prepare private Pigsty task view for " + s.play)
	}
	args[0] = filepath.Join(dir, s.play)
	return args, nil
}

// Only the directories on a replacement's path are materialized. Keep the
// play itself a regular file so Ansible resolves dynamic includes from here.
func (v taskView) stage(home, dir string) error {
	dirs := map[string]bool{".": true}
	for path := range v {
		for parent := filepath.Dir(path); parent != "."; parent = filepath.Dir(parent) {
			dirs[parent] = true
		}
	}
	for d := range dirs {
		if err := os.MkdirAll(filepath.Join(dir, d), 0700); err != nil {
			return err
		}
	}
	for d := range dirs {
		entries, err := os.ReadDir(filepath.Join(home, d))
		if err != nil {
			return err
		}
		for _, e := range entries {
			key := filepath.Join(d, e.Name())
			if dirs[key] {
				continue
			}
			src, dst := filepath.Join(home, key), filepath.Join(dir, key)
			raw, replace := v[key]
			switch {
			case replace:
				err = os.WriteFile(dst, raw, 0600)
			case d != "." || key == "roles" || key == "files" || key == "templates" || key == "vars":
				err = os.Symlink(src, dst)
			}
			if err != nil {
				return err
			}
		}
	}
	for key := range v {
		if _, err := os.Lstat(filepath.Join(dir, key)); err != nil {
			return err
		}
	}
	return nil
}

type task = map[string]any

// Decode only known task files. The tree contains project expressions, never
// resolved host variables. No user-supplied data is interpolated here.
func readTasks(home, path string) []any {
	raw, err := os.ReadFile(filepath.Join(home, path))
	var tasks []any
	if err != nil || yaml.Unmarshal(raw, &tasks) != nil {
		return nil
	}
	return tasks
}

func (v taskView) adapt(path string, tasks []any, change func(*[]any) bool) *failure {
	if len(tasks) == 0 || !change(&tasks) {
		return dependency("unrecognized Pigsty task layout in " + path + "; check the matching playbook and role files")
	}
	return v.store(path, tasks)
}

func (v taskView) store(path string, tasks []any) *failure {
	body, err := yaml.Marshal(tasks)
	if err != nil {
		return dependency("cannot prepare Pigsty tasks in " + path)
	}
	v[path] = body
	return nil
}

func named(tasks []any, name string) task {
	var match task
	for _, item := range tasks {
		t, _ := item.(task)
		if t["name"] == name {
			if match != nil {
				return nil
			}
			match = t
		}
	}
	return match
}

func tagged(t task, tag string) bool {
	tags, _ := t["tags"].([]any)
	return t["tags"] == tag || slices.Contains(tags, any(tag))
}

func redisRemovalPlay(plays []any) bool {
	play := named(plays, "REDIS REMOVE")
	roles, _ := play["roles"].([]any)
	pre, _ := play["pre_tasks"].([]any)
	if len(plays) != 1 || play["hosts"] != "all" || len(roles) != 2 || len(pre) != 1 ||
		play["tasks"] != nil || play["post_tasks"] != nil || play["handlers"] != nil {
		return false
	}
	skip, _ := pre[0].(task)
	id, _ := roles[0].(task)
	rm, _ := roles[1].(task)
	return skip["meta"] == "end_host" && id["role"] == "node_id" && rm["role"] == "redis_remove" &&
		rm["when"] == "redis_cluster is defined"
}

// The single-instance and whole-node operations share one role. Check both
// branches before touching a service, including on sites without monitoring.
func redisInstanceGuards(tasks []any) bool {
	const onlyNode = "not redis_port is defined"
	const data = "path={{ '/data/redis' if redis_fs_main in ['/data', '/data/'] else redis_fs_main }}"
	protect := named(tasks, "abort due to redis_safeguard enabled")
	if protect == nil {
		protect = named(tasks, "ABORT due to redis_safeguard enabled")
	}
	stop := named(tasks, "stop redis systemd service")
	units, _ := stop["block"].([]any)
	unit := named(units, "stop redis instance systemd service")
	files, _ := named(tasks, "remove redis data")["block"].([]any)
	dir := named(files, "remove redis instance data dir")
	if len(tasks) != 8 || named(tasks, "assert redis remove identity")["assert"] == nil ||
		protect["when"] != "redis_safeguard|bool" || protect["fail"] == nil ||
		len(units) != 2 || len(files) != 2 ||
		unit["when"] != "redis_port is defined" ||
		unit["systemd"] != `name="{{ redis_cluster }}-{{ redis_node }}-{{ redis_port }}.service" state=stopped enabled=no` ||
		dir["when"] != "redis_port is defined" ||
		dir["file"] != data+"/{{ redis_cluster }}-{{ redis_node }}-{{ redis_port }} state=absent" {
		return false
	}
	return named(units, "stop redis node systemd services")["when"] == onlyNode &&
		named(files, "remove redis data dir")["when"] == onlyNode &&
		named(tasks, "remove redis data")["when"] == "not redis_safeguard|bool and redis_rm_data|bool" &&
		named(tasks, "stop and disable redis exporter service")["when"] == "not redis_safeguard|bool and redis_port is not defined" &&
		named(tasks, "remove redis logs from vector")["when"] == "redis_port is not defined and not redis_safeguard|bool and vector_enabled|default(true)|bool" &&
		named(tasks, "uninstall redis engine packages")["when"] == "not redis_safeguard|bool and redis_rm_pkg|bool and "+onlyNode
}

// Older redis_remove tasks compared quoted inventory keys to an integer.
// Change only the single-port Victoria target filter, never the inventory.
func (o *operation) checkRedisRemoval(s *step) *failure {
	if !redisRemovalPlay(readTasks(o.Home, s.play)) {
		return dependency("cannot verify single-port Redis removal in " + s.play)
	}
	tasks := readTasks(o.Home, redisRemoveTasks)
	parent := named(tasks, "remove redis register from victoria")
	block, _ := parent["block"].([]any)
	if !redisInstanceGuards(tasks) || len(block) != 2 ||
		named(block, "deregister redis node from victoria")["when"] != "redis_port is not defined" {
		return dependency("cannot verify single-port Redis removal in " + redisRemoveTasks)
	}
	remove := named(block, "deregister redis instance from victoria")
	file, _ := remove["copy"].(task)
	body, _ := file["content"].(string)
	const old = "{% if port != redis_port|int %}"
	const fixed = "{% if port|int != redis_port|int %}"
	const loop = "{% for port in redis_instances %}\n"
	const targets = "- labels: { cls: {{ redis_cluster }}, ins: {{ redis_cluster }}-{{ redis_node }}-{{ port }}, instance: {{ inventory_hostname }}:{{ port }} }\n" +
		"  targets: [ redis://{{ inventory_hostname }}:{{ port }} ]\n{% endif %}\n{% endfor %}"
	template := strings.TrimSpace(strings.TrimPrefix(body, "# {{ redis_cluster }}-{{ redis_node }} @ {{ inventory_hostname }}\n"))
	if !tagged(parent, "redis_deregister") || parent["when"] != "not redis_safeguard|bool" ||
		remove["when"] != "redis_port is defined" ||
		remove["delegate_to"] != "{{ item }}" || remove["loop"] != `{{ groups["infra"]|default([]) }}` ||
		file["dest"] != "/infra/targets/redis/{{ redis_cluster }}-{{ redis_node }}.yml" ||
		(template != loop+old+"\n"+targets && template != loop+fixed+"\n"+targets) {
		return dependency("cannot verify the Redis monitoring port filter in " + redisRemoveTasks)
	}
	if strings.Contains(body, fixed) || len(s.delegates) == 0 {
		return nil
	}
	file["content"] = strings.Replace(body, old, fixed, 1)
	return s.view.store(redisRemoveTasks, tasks)
}

func hasStdinUser(tasks []any) bool {
	create := named(tasks, "create postgres user")
	block, _ := create["block"].([]any)
	apply := named(block, "apply user SQL from stdin")
	cmd, _ := apply["command"].(task)
	stdin, _ := cmd["stdin"].(string)
	render := named(block, "prepare sql for user {{ user.name }}")
	return apply["no_log"] == true && tagged(apply, "pg_user_create") &&
		strings.Contains(stdin, "pg-user.sql") && (render == nil || render["when"] == "user.password is not defined")
}

func adaptUser(input *[]any) bool {
	tasks := *input
	create := named(tasks, "create postgres user")
	block, _ := create["block"].([]any)
	render := named(block, "prepare sql for user {{ user.name }}")
	apply := named(block, "create postgres user {{ user.name }}")
	drop := named(tasks, "drop user {{ user.name }}")
	renderText, _ := render["template"].(string)
	cmd, _ := apply["command"].(string)
	dropText, _ := drop["shell"].(string)
	guards, _ := drop["when"].([]any)
	if len(block) != 2 || !strings.Contains(renderText, "pg-user.sql") || !strings.Contains(cmd, "/psql ") ||
		!tagged(drop, "pg_user_drop") || !tagged(apply, "pg_user_create") || apply["when"] != nil ||
		!strings.Contains(dropText, " --force") || !slices.Contains(guards, any("pg_role == 'primary'")) ||
		!slices.Contains(guards, any("user.state is defined and user.state == 'absent'")) ||
		!strings.Contains(cmd, "/pg/tmp/pg-user-{{ user.name }}.sql") || !strings.HasPrefix(dropText, "/pg/bin/pg-drop-role ") ||
		create["when"] != "pg_role == 'primary' and (user.state is not defined or user.state == 'create')" {
		return false
	}
	// Use the project's own template for both password and no-password
	// upserts. Preserve the read-write guard and the original role filters.
	apply["no_log"] = true
	apply["command"] = task{
		"argv": []string{"{{ pg_bin_dir|default('/usr/pgsql/bin') }}/psql", "-h", "{{ pg_localhost|default('/var/run/postgresql') }}",
			"-p", "{{ pg_port|default(5432) | string }}", "-d", "postgres", "-v", "ON_ERROR_STOP=1", "-1", "-XAtwqf", "-"},
		"stdin":                "{{ lookup('template', playbook_dir + '/roles/pgsql/templates/pg-user.sql') }}",
		"expand_argument_vars": false,
	}
	create["block"] = []any{apply}
	// pg-drop-role returns 2 for a missing role. The independent SQL
	// observation still has to prove absence before reporting success.
	delete(drop, "ignore_errors")
	drop["register"] = "pig_role_drop"
	drop["changed_when"] = "pig_role_drop.rc == 0"
	drop["failed_when"] = "pig_role_drop.rc not in [0, 2]"
	drop["shell"] = strings.Replace(dropText, " --force", ` -U "{{ pg_dbsu|default('postgres') }}" --force`, 1)
	return true
}

func userPlayTasks(plays []any) []any {
	if len(plays) != 1 {
		return nil
	}
	play, _ := plays[0].(task)
	tasks, _ := play["tasks"].([]any)
	return tasks
}

func protectUserDefinition(tasks []any) task {
	preflight, _ := named(tasks, "preflight")["block"].([]any)
	return named(preflight, "fetch user definition")
}

func adaptUserPlay(input *[]any, remove bool) bool {
	tasks := userPlayTasks(*input)
	fetch := protectUserDefinition(tasks)
	if fetch["set_fact"] == nil {
		return false
	}
	fetch["no_log"] = true
	if !remove {
		return true
	}
	return adaptPool(tasks)
}

func adaptPool(tasks []any) bool {
	pool := named(tasks, "refresh pgbouncer users")
	block, _ := pool["block"].([]any)
	add := named(block, "add business users to pgbouncer")
	line, _ := add["shell"].(string)
	when, _ := pool["when"].(string)
	if when != "pgbouncer_enabled|default(true)|bool and user_def.pgbouncer is defined and user_def.pgbouncer|bool" ||
		line != "/bin/bash /pg/bin/pgb-user '{{ username }}' AUTO" || add["when"] != nil ||
		!tagged(pool, "pgbouncer") || len(block) < 3 || named(block, "remove absent business user from pgbouncer") != nil {
		return false
	}
	add["when"] = "user_def.state|default('create') != 'absent'"
	delete(add, "ignore_errors")
	remove := task{
		"name": "remove absent business user from pgbouncer", "no_log": true,
		"when":       "user_def.state|default('create') == 'absent'",
		"lineinfile": task{"path": "/etc/pgbouncer/userlist.txt", "state": "absent", "regexp": `^"{{ username | regex_escape }}"[ \t]`},
	}
	for i, entry := range block {
		if t, _ := entry.(task); t["name"] == add["name"] && i > 0 && i+1 < len(block) &&
			named(block[:i], "prepare pgbouncer auth permissions") != nil && named(block[i+1:], "reload pgbouncer") != nil {
			pool["block"] = slices.Insert(block, i, any(remove))
			return true
		}
	}
	return false
}

func hasStdinEtcd(tasks []any) bool {
	t := named(tasks, "enable etcd authentication")
	args, _ := t["args"].(task)
	body, _ := t["shell"].(string)
	return t["no_log"] == true && args["stdin"] == "{{ etcd_root_password }}" &&
		strings.Contains(body, "etcdctl user add root --interactive=false") && !strings.Contains(body, "etcd_root_password") && !strings.Contains(body, "--new-user-password")
}

func adaptEtcd(input *[]any) bool {
	tasks := *input
	t := named(tasks, "enable etcd authentication")
	body, _ := t["shell"].(string)
	if t["tags"] != "etcd_auth" || t["run_once"] != true || t["delegate_to"] != "{{ groups[etcd_cluster][0] }}" ||
		!strings.Contains(body, "etcdctl user add root --new-user-password='{{ etcd_root_password }}'") ||
		!strings.Contains(body, "etcdctl auth enable") || t["environment"] == nil || t["when"] != nil {
		return false
	}
	t["shell"] = `set -e
if etcdctl auth status | grep -q 'Authentication Status: true'; then exit 0; fi
users=$(etcdctl user list)
if ! grep -qx root <<< "$users"; then
  etcdctl user add root --interactive=false
fi
etcdctl auth enable
echo "etcd auth enabled successfully"
`
	t["args"] = task{"executable": "/bin/bash", "stdin": "{{ etcd_root_password }}"}
	t["no_log"] = true
	return true
}

// After a Debian package reinstall, the plugins directory can belong to
// grafana while the parent for its SQLite database is still root-owned.
// Give the service its directory without changing mode or existing contents.
func (o *operation) checkGrafanaDirectory(s *step) *failure {
	const dir = "/var/lib/grafana"
	tasks := readTasks(o.Home, grafanaTasksFile)
	dirs := named(tasks, "make grafana directories")
	paths, _ := dirs["with_items"].([]any)
	if slices.Contains(paths, any(dir)) || slices.Contains(paths, any(dir+"/")) {
		return nil
	}
	return s.view.adapt(grafanaTasksFile, tasks, func(list *[]any) bool {
		if !tagged(dirs, "grafana_dir") || dirs["file"] != "path={{ item }} state=directory owner=grafana group=grafana mode=755" ||
			!slices.Contains(paths, any(dir+"/plugins")) {
			return false
		}
		for i, item := range tasks {
			t, _ := item.(task)
			if t["name"] == dirs["name"] {
				parent := task{
					"name": "prepare grafana data directory", "tags": "grafana_dir", "when": "grafana_enabled|bool",
					"file": task{"path": dir, "state": "directory", "owner": "grafana", "group": "grafana", "follow": false, "recurse": false},
				}
				*list = slices.Insert(tasks, i, any(parent))
				return true
			}
		}
		return false
	})
}

func grafanaTasks(path string) func(*[]any) bool {
	return func(tasks *[]any) bool {
		if path == "infra-rm.yml" {
			play := named(*tasks, "INFRA REMOVE")
			list, _ := play["tasks"].([]any)
			return adaptGrafana(&list, path)
		}
		return adaptGrafana(tasks, path)
	}
}

func legacyGrafana(t task, path string, add, pg bool) bool {
	shell, _ := t["shell"].(string)
	vars, _ := t["vars"].(task)
	loop, _ := t["loop"].(string)
	tag, delegate := "rm_ds", "{{ infra_host }}"
	if add {
		tag = "add_ds"
	}
	if path == "infra-rm.yml" {
		delegate = "{{ item }}"
	}
	if !strings.Contains(shell, "http://127.0.0.1:{{ gf_port }}/ui/api/datasources/name/") ||
		!strings.Contains(shell, "{{ gf_user }}:{{ gf_pass }}") || !strings.Contains(shell, "-X DELETE") ||
		add != strings.Contains(shell, "-X POST") || t["delegate_to"] != delegate || !tagged(t, tag) ||
		loop != `{{ groups["infra"] | default([]) }}` || vars["gf_pass"] == nil || vars["gf_user"] == nil || vars["gf_port"] == nil ||
		(pg && t["when"] == nil) || (path == "infra-rm.yml" && t["when"] != "infra_seq is defined") ||
		(path == infraRegister && t["when"] != nil) {
		return false
	}
	return true
}

func adaptGrafana(list *[]any, path string) bool {
	names := map[string]string{
		pgDeregister:   "remove grafana datasource {{ database.name | default(database) }}",
		pgRegister:     "load grafana datasource {{ database.name | default(database) }}",
		"infra-rm.yml": "remove infra datasources from grafana",
		infraRegister:  "load victoria datasources to grafana",
	}
	t := named(*list, names[path])
	add := path == pgRegister || path == infraRegister
	pg := path == pgRegister || path == pgDeregister
	if !legacyGrafana(t, path, add, pg) {
		return false
	}
	vars, _ := t["vars"].(task)
	loop := t["loop"]
	if pg && add {
		render := named(*list, "render grafana datasource for {{ database.name | default(database) }}")
		if render["copy"] == nil {
			return false
		}
		render["no_log"] = true
	}
	delete(t, "shell")
	delete(t, "args")
	t["ignore_errors"] = false
	t["no_log"] = true
	t["delegate_to"] = "{{ pig_ds.0 }}"
	t["loop_control"] = task{"loop_var": "pig_ds"}
	methods := `["DELETE"]`
	if add {
		methods = `["DELETE","POST"]`
	}
	kinds := `["vmetrics","vlogs","vtraces"]`
	if pg {
		kinds = `["pg"]`
		vars["ds_name"] = "{{ pg_cluster }}-{{ pg_seq }}.{{ database.name | default(database) }}"
	} else {
		vars["ds_name"] = "{{ pig_ds.1 }}-{{ infra_seq }}"
		if add {
			t["when"] = "vars[pig_ds.1 + '_enabled'] | default(false) | bool"
		}
	}
	t["loop"] = fmt.Sprintf(`{{ groups["infra"] | default([]) | product(%s, %s) | list }}`, kinds, methods)
	t["uri"] = grafanaRequest(add)
	if path == pgDeregister {
		*list = append(*list, task{
			"name": "remove generated grafana datasource file", "tags": t["tags"], "when": t["when"],
			"delegate_to": "{{ infra_host }}", "loop": loop, "loop_control": task{"loop_var": "infra_host"},
			"file": task{"path": "/infra/datasources/{{ pg_cluster }}-{{ pg_seq }}.{{ database.name | default(database) }}.json", "state": "absent"},
		})
	}
	return true
}

func grafanaRequest(add bool) task {
	const api = "http://127.0.0.1:{{ gf_port }}/ui/api/datasources/"
	uri := task{
		"url": api + "name/{{ ds_name }}", "method": "DELETE", "status_code": []int{200, 404},
		"url_username": "{{ gf_user }}", "url_password": "{{ gf_pass }}", "force_basic_auth": true,
		"follow_redirects": "none", "use_proxy": false,
	}
	if add {
		uri["url"] = api + "{{ 'name/' + ds_name if pig_ds.2 == 'DELETE' else '' }}"
		uri["method"] = "{{ pig_ds.2 }}"
		uri["status_code"] = "{{ [200,404] if pig_ds.2 == 'DELETE' else [200,201] }}"
		uri["headers"] = task{"Content-Type": "application/json"}
		uri["remote_src"] = true
		uri["src"] = "{{ '/infra/datasources/' + ds_name + '.json' if pig_ds.2 == 'POST' else omit }}"
	}
	return uri
}
