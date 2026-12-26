package ops

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"pig/internal/output"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

type live struct{}

func dependency(msg string) *failure { return &failure{category: output.CAT_DEPEND, message: msg} }

func (live) prepare(parent context.Context, o *operation, s *step) *failure {
	ctx, cancel := bounded(parent)
	defer cancel()
	if o.Home == "" {
		return dependency("select a Pigsty project with -H")
	}
	if st, err := os.Stat(filepath.Join(o.Home, s.play)); err != nil || !st.Mode().IsRegular() {
		return dependency("required Pigsty playbook is missing")
	}
	for _, dir := range []string{o.Home, filepath.Dir(o.File)} {
		for _, sub := range []string{"group_vars", "host_vars"} {
			if entries, err := os.ReadDir(filepath.Join(dir, sub)); len(entries) != 0 || err != nil && !os.IsNotExist(err) {
				return badConfig("external group_vars or host_vars can change scope, use one static inventory")
			}
		}
	}

	if f := o.checkTasks(s); f != nil {
		return f
	}
	b, f := o.sandbox(o.x)
	if f != nil {
		return f
	}
	defer b.close()
	data, f := b.command(ctx, "ansible-inventory", "-i", b.file, "--list", "--playbook-dir", o.Home)
	if f != nil {
		return f
	}
	if f = o.x.compare(data); f != nil {
		return f
	}
	play, f := b.playArgs(s, o.Forks)
	if f != nil {
		return f
	}
	args := append([]string{"-i", b.file, "--list-hosts", "--list-tasks"}, play...)
	data, f = b.command(ctx, "ansible-playbook", args...)
	if f != nil {
		return f
	}
	return matchHosts(data, s.direct.hosts())
}

func (o *operation) checkTasks(s *step) *failure {
	s.view = taskView{}
	if f := o.projectTasks(s); f != nil {
		return f
	}
	// Freeze the play used to resolve dynamic includes along with the role
	// replacements. The private inventory and callback remain outside the view.
	if len(s.view) > 0 && s.view[s.play] == nil {
		play, err := os.ReadFile(filepath.Join(o.Home, s.play))
		if err != nil {
			return dependency("cannot read Pigsty playbook " + s.play)
		}
		s.view[s.play] = play
	}
	return nil
}

func (o *operation) projectTasks(s *step) *failure {
	switch o.Module {
	case "infra":
		switch o.Action {
		case "del":
			return o.checkGrafana(s, "infra-rm.yml", "roles/infra/tasks/deregister_grafana.yml")
		case "add", "set-dashboard":
			raw, err := os.ReadFile(filepath.Join(o.Home, grafanaTasksFile))
			if err != nil || bytes.Contains(raw, []byte("export GRAFANA_PASSWORD=")) {
				return dependency("use the Pigsty dashboard task with protected environment variables")
			}
			if o.Action == "add" {
				if f := o.checkGrafanaDirectory(s); f != nil {
					return f
				}
				return o.checkGrafana(s, infraRegister, "")
			}
		}
	case "etcd":
		if o.Action == "add-cls" {
			tasks := readTasks(o.Home, etcdTasks)
			if !hasStdinEtcd(tasks) {
				return s.view.adapt(etcdTasks, tasks, adaptEtcd)
			}
		}
	case "pgsql":
		return o.checkPostgresTasks(s)
	case "redis":
		if o.Action == "del-ins" && s.play == "redis-rm.yml" {
			return o.checkRedisRemoval(s)
		}
	}
	return nil
}

func (o *operation) checkGrafana(s *step, path, shared string) *failure {
	tasks := readTasks(o.Home, path)
	list := tasks
	if path == "infra-rm.yml" {
		list, _ = named(tasks, "INFRA REMOVE")["tasks"].([]any)
	}
	if shared != "" && hasImport(list, shared) {
		// Never resolve or follow an arbitrary import from a project.
		list = readTasks(o.Home, "roles/infra/tasks/deregister_grafana.yml")
		if !grafanaURI(list, true) {
			return dependency("cannot verify shared Grafana datasource removal task")
		}
		return nil
	}
	if grafanaURI(list, shared != "") {
		return nil
	}
	return s.view.adapt(path, tasks, grafanaTasks(path))
}

func hasImport(tasks []any, path string) bool {
	for _, item := range tasks {
		t, _ := item.(task)
		if t["import_tasks"] == path {
			return true
		}
	}
	return false
}

func grafanaURI(tasks []any, remove bool) bool {
	found := false
	for _, item := range tasks {
		t, _ := item.(task)
		shell, _ := t["shell"].(string)
		if strings.Contains(shell, "curl ") {
			return false
		}
		uri, _ := t["uri"].(task)
		if uri["url_password"] != nil && t["no_log"] == true && (!remove || uri["method"] == "DELETE") {
			found = true
		}
	}
	return found
}

func (o *operation) supportsPoolRemoval(tasks []any) bool {
	pool := named(tasks, "refresh pgbouncer users")
	block, _ := pool["block"].([]any)
	remove := named(block, "remove absent business user from pgbouncer")
	line, _ := remove["lineinfile"].(task)
	if line["path"] == "/etc/pgbouncer/userlist.txt" && line["state"] == "absent" &&
		named(block, "add business users to pgbouncer")["when"] == "user_def.state|default('create') != 'absent'" {
		return true
	}
	for _, item := range block {
		t, _ := item.(task)
		script, _ := t["script"].(string)
		if strings.HasPrefix(script, "postgres/pgb-user ") && strings.Contains(script, "--remove") {
			helper, _ := os.ReadFile(filepath.Join(o.Home, "files/postgres/pgb-user"))
			return bytes.Contains(helper, []byte("--remove"))
		}
	}
	return false
}

func (o *operation) checkUserTasks(s *step) *failure {
	tasks := readTasks(o.Home, userTasks)
	if !hasStdinUser(tasks) {
		if f := s.view.adapt(userTasks, tasks, adaptUser); f != nil {
			return f
		}
	}
	if st, err := os.Stat(filepath.Join(o.Home, "roles/pgsql/templates/pg-user.sql")); err != nil || !st.Mode().IsRegular() {
		return dependency("missing Pigsty pg-user.sql template")
	}
	if s.play != "pgsql-user.yml" {
		return nil
	}
	plays := readTasks(o.Home, s.play)
	actions := userPlayTasks(plays)
	remove := o.Action == "del-user" && o.declaration.pool() && slices.ContainsFunc(o.selected, func(t *target) bool { return t.machine.enabled("pgbouncer_enabled", true) }) && !o.supportsPoolRemoval(actions)
	if !remove && protectUserDefinition(actions)["no_log"] == true {
		return nil
	}
	return s.view.adapt(s.play, plays, func(input *[]any) bool { return adaptUserPlay(input, remove) })
}

func (o *operation) checkPostgresTasks(s *step) *failure {
	if s.play == "pgsql-rm.yml" && !o.KeepBackup {
		if f := o.pinPGRemoveVersion(s); f != nil {
			return f
		}
	}
	d := o.declaration
	init := s.play == "pgsql.yml" && s.tags == ""
	if init || d != nil && d.key == "pg_users" {
		if f := o.checkUserTasks(s); f != nil {
			return f
		}
	}
	if d != nil && d.key == "pg_databases" {
		raw, _ := os.ReadFile(filepath.Join(o.Home, s.play))
		if !bytes.Contains(raw, []byte("pgbouncer_enabled|default(true)")) {
			return dependency("upgrade Pigsty to honor disabled PgBouncer")
		}
	}
	if len(o.x.groups["infra"]) > 0 {
		if init || s.play == "pgsql-db.yml" && o.Action != "del-db" {
			return o.checkGrafana(s, pgRegister, "")
		}
		if s.play == "pgsql-rm.yml" || s.play == "pgsql-db.yml" && o.Action == "del-db" {
			return o.checkGrafana(s, pgDeregister, "../../infra/tasks/deregister_grafana.yml")
		}
	}
	return nil
}

var hostHeader = regexp.MustCompile(`^hosts \(([0-9]+)\):$`)

func matchHosts(data []byte, want []string) *failure {
	remaining := 0
	var hosts []string
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if remaining > 0 {
			if !isIP(line) || !slices.Contains(want, line) {
				return conflict("unexpected Ansible host in play")
			}
			if !slices.Contains(hosts, line) {
				hosts = append(hosts, line)
			}
			remaining--
			continue
		}
		if m := hostHeader.FindStringSubmatch(line); m != nil {
			n, err := strconv.Atoi(m[1])
			if err != nil || n > len(want) {
				return conflict("unexpected Ansible host count")
			}
			remaining = n
		}
	}
	if remaining != 0 {
		return conflict("incomplete Ansible host list")
	}
	if !sameHosts(hosts, want) {
		return conflict("Ansible host selection differs from the plan")
	}
	return nil
}

func (x *index) compare(data []byte) *failure {
	var raw struct {
		Meta struct {
			Vars map[string]map[string]any `json:"hostvars"`
		} `json:"_meta"`
	}
	if json.Unmarshal(data, &raw) != nil || len(raw.Meta.Vars) != len(x.machines) {
		return conflict("Ansible inventory differs from the static source")
	}
	if f := x.compareGroups(data); f != nil {
		return f
	}
	for host, m := range x.machines {
		v := raw.Meta.Vars[host]

		if f := m.compareHost(host, v); f != nil {
			return f
		}
	}
	return nil
}

// Ansible can transform group names, flatten nested groups or select a different
// first member. Reconstruct the effective delegated groups including children.
func (x *index) compareGroups(data []byte) *failure {
	var groups map[string]struct {
		Hosts    []string
		Children []string
	}
	if json.Unmarshal(data, &groups) != nil {
		return conflict("invalid effective groups")
	}
	for name, want := range x.groups {
		if name == "all" {
			continue
		}
		var actual []string
		seen := map[string]bool{}
		var visit func(string)
		visit = func(g string) {
			if seen[g] {
				return
			}
			seen[g] = true
			for _, host := range groups[g].Hosts {
				if !slices.Contains(actual, host) {
					actual = append(actual, host)
				}
			}
			for _, child := range groups[g].Children {
				visit(child)
			}
		}
		visit(name)
		if !slices.Equal(want, actual) {
			return conflict("Ansible group membership or order differs from the plan")
		}
	}
	return nil
}

func (m *machine) compareHost(host string, v map[string]any) *failure {
	if v == nil {
		return conflict("inventory host missing from Ansible effective scope")
	}
	for k, a := range v {
		if k == "ansible_connection" && a != "ssh" && a != "smart" || k == "ansible_host" && a != host {
			return badConfig("cannot prove remote host identity")
		}
		if !relevant(k) {
			continue
		}
		expected := m.fields[k]
		if expected == nil || m.conflicts[k] {
			return badConfig("unresolved effective variable or competing declarations")
		}
		l, e := json.Marshal(value(expected))
		r, _ := json.Marshal(a)
		if e != nil || !bytes.Equal(l, r) {
			return conflict("effective Ansible variables differ from the pinned inventory")
		}
	}
	for k := range m.fields {
		if relevant(k) {
			if _, ok := v[k]; !ok {
				return conflict("required inventory variables missing from Ansible")
			}
		}
	}

	return nil
}

func relevant(k string) bool {
	return slices.Contains([]string{"pg_users", "pg_databases", "pg_role", "pg_seq", "pg_cluster", "pg_service_provider", "pg_mode", "pg_dbsu", "infra_seq", "etcd_cluster", "etcd_seq", "etcd_learner", "redis_cluster", "redis_mode", "redis_instances", "redis_node", "node_id_from_pg", "nodename", "node_cluster", "pg_rm_data", "pg_rm_backup", "pg_reload", "pg_dbsu_ssh_exchange", "pg_data", "pg_fs_main", "pg_fs_backup", "redis_rm_data", "redis_fs_main", "etcd_rm_data", "etcd_data", "etcd_peer_port", "etcd_rm_pkg"}, k) || strings.HasSuffix(k, "_safeguard") || strings.HasSuffix(k, "_enabled")
}

func (live) apply(parent context.Context, o *operation, s *step) *failure {
	ctx, cancel := context.WithTimeout(parent, 2*time.Hour)
	defer cancel()
	b, f := o.sandbox(o.x)
	if f != nil {
		return f
	}
	defer b.close()
	b.stream = true
	args, f := b.playArgs(s, o.Forks)
	if f != nil {
		return f
	}
	result, f := b.play(ctx, args...)
	if f != nil {
		return f
	}
	return o.checkReceipt(s, result)
}

func (o *operation) checkReceipt(s *step, result recap) *failure {
	if result.Ignored != 0 {
		return failed("Ansible ignored task errors, inspect affected services")
	}
	hosts := s.direct.hosts()
	for h := range result.Hosts {
		if !slices.Contains(hosts, h) {
			return conflict("unexpected host in execution receipt")
		}
	}
	for _, h := range hosts {
		if result.Hosts[h] <= 0 && !o.triggerOnly(s, h) {
			return failed("no successful operational task on " + h)
		}
		for _, tag := range o.requiredTasks(s, h) {
			if !slices.Contains(result.Completed[h], tag) {
				o.view.Missing(h, tag)
				return failed("no successful " + tag + " task on " + h)
			}
		}
	}
	return nil
}

// These milestones must run in addition to passing the independent probe.
// A service can still be healthy with yesterday's configuration.
func (o *operation) requiredTasks(s *step, h string) []string {
	m := o.x.machines[h]
	if d := o.declaration; d != nil {
		var required []string
		if m.str("pg_role", "") == "primary" {
			tag := "pg_user"
			if d.key == "pg_databases" {
				tag = "pg_db"
			}
			if strings.HasPrefix(o.Action, "del-") {
				tag += "_drop"
			} else {
				tag += "_create"
			}
			required = append(required, tag)
		}
		if d.pool() && m.enabled("pgbouncer_enabled", true) {
			required = append(required, "pgbouncer")
		}
		return required
	}
	switch s.tags {
	case "node_pkg_extra":
		return []string{"node_pkg_extra"}
	case "node_ntp":
		if m.enabled("node_ntp_enabled", true) {
			return []string{"node_ntp_config", "node_ntp_launch"}
		}
	case "nginx_config,nginx_reload":
		return []string{"nginx_config", "nginx_reload"}
	case "etcd_conf,etcd_launch":
		return []string{"etcd_conf", "etcd_launch"}
	case "etcd_cert,etcd_launch":
		return []string{"etcd_cert_copy", "etcd_launch"}
	case "redis_config,redis_launch":
		return []string{"redis_config", "redis_launch"}
	}
	if s.play != "pgsql.yml" || o.triggerOnly(s, h) {
		return nil
	}
	return pgMilestones(s.tags, m)
}

func pgMilestones(tags string, m *machine) []string {
	var required []string
	for tag := range strings.SplitSeq(tags, ",") {
		switch tag {
		case "pg_service":
			required = append(required, "pg_service_config")
			if m.enabled("pg_reload", true) {
				required = append(required, "pg_service_reload")
			}
		case "pg_hba", "pg_conf":
			required = append(required, tag)
		case "pgbouncer_hba", "pgbouncer_reload":
			if m.enabled("pgbouncer_enabled", true) && (tag == "pgbouncer_hba" || m.enabled("pg_reload", true)) {
				required = append(required, tag)
			}
		case "pg_reload", "patroni_reload":
			if m.enabled("pg_reload", true) {
				required = append(required, tag)
			}
		}
	}
	return required
}

func (o *operation) triggerOnly(s *step, h string) bool {
	if s.tags == "redis-ha" {
		return h != s.direct[0].Host
	}
	if s.tags == "pg_service" && len(s.delegates) > 0 {
		return o.x.machines[h].str("pg_role", "") != "primary"
	}
	if o.declaration != nil {
		return o.x.machines[h].str("pg_role", "") != "primary"
	}
	return false
}

func (o *operation) observe(ctx context.Context, t *target, params map[string]any) (evidence, *failure) {
	c, cancel := bounded(ctx)
	defer cancel()
	var ev evidence
	var f *failure
	if o.probeTarget != nil {
		ev, f = o.probeTarget(c, t, params)
	} else {
		ev, f = o.probe(c, o.x, t, params)
	}
	// A failed read says nothing about the outcome of a completed
	// playbook. Preserve the underlying exit category for automation.
	if f != nil {
		return evidence{}, &failure{category: f.category, message: "observation unavailable: " + f.message, unobserved: true}
	}
	return ev, nil
}

func (live) preflight(ctx context.Context, o *operation, s *step) (bool, *failure) {
	if o.declaration != nil {
		return o.checkBusiness(ctx, s, false)
	}
	return false, o.guard(ctx, s)
}

func (live) verify(ctx context.Context, o *operation, s *step) *failure {
	if o.declaration != nil {
		_, f := o.checkBusiness(ctx, s, true)
		return f
	}
	return o.post(ctx, s)
}

func (o *operation) checkBusiness(ctx context.Context, s *step, after bool) (bool, *failure) {
	takeover := false
	for _, t := range s.direct {
		d := o.declaration
		p := map[string]any{"business": d.key, "name": o.Name, "after": after, "remove": strings.HasPrefix(o.Action, "del-"), "objects": "{{ " + d.key + " | default([]) | selectattr('name','equalto','" + o.Name + "') | list }}"}
		if d.change == "insert" {
			p["requested"] = d.fields
		}
		ev, f := o.observe(ctx, t, p)
		if f != nil {
			return false, f
		}
		if !ev.Ready || ev.Role != "primary" && ev.Role != "replica" || (ev.Role == "primary") != (t.Role == "primary") {
			return false, conflict("writable primary or replica health differs from the declaration")
		}
		if !ev.Verified {
			return false, failed("database object, requested attributes or pool verification failed")
		}
		if t.Role == "primary" && ev.Exists && strings.HasPrefix(o.Action, "add-") {
			takeover = true
		}
	}
	if after {
		for _, host := range s.delegates {
			ev, f := o.observe(ctx, o.x.machines[host].objects["node"][0], map[string]any{"datasources": s.direct.display(""), "name": o.Name, "remove": o.Action == "del-db"})
			if f != nil {
				return false, f
			}
			if !ev.Verified {
				return false, failed("Grafana registration verification failed")
			}
		}
	}
	return takeover, nil
}
