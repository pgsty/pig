package ops

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"pig/cli/sty"
	"pig/internal/utils"
)

// Only these literal tags can appear on the board. Never render task names,
// loop labels, hostvars or module arguments received from a remote host.
// A row is a parent tag followed by its more specific milestones.
var moduleTags = map[string][]string{
	"pgsql.yml": {
		"id node-id pg-id",
		"pg_install pg_dbsu pg_ssh pg_pkg pg_ext pg_link pg_path pg_dir pg_bin pg_alias pg_dummy",
		"pg_bootstrap pg_config pg_cert pg_primary pg_init pg_replica pg_hba pg_reload patroni_reload",
		"pg_provision pg_user pg_db",
		"pg_backup pgbackrest_dir pgbackrest_config pgbackrest_init pgbackrest_backup", "pg_crontab",
		"pg_access pgbouncer pg_vip pg_dns pg_service", "pg_done",
		"monitor pg_exporter pgbouncer_exporter pgbackrest_exporter pg_register",
	},
	"pgsql-rm.yml": {
		"id node-id pg-id pg_safeguard",
		"pg_monitor rm_metrics rm_ds pg_exporter pgbouncer_exporter pgbackrest_exporter rm_logs",
		"pg_access rm_dns vip pg_service pgbouncer", "pg_crontab",
		"pg_bootstrap pg_replica pg_primary pg_meta",
		"pg_backup pgbackrest", "pg_data", "pg_pkg pg_ext",
	},
	"pgsql-user.yml": {"preflight", "postgres pg_user_validate pg_user_drop pg_user_config pg_user_create", "pgbouncer"},
	"pgsql-db.yml":   {"preflight", "postgres pg_db_drop pg_db_config pg_db_baseline pg_db_create", "grafana add_ds rm_ds", "pgbouncer"},
	"node.yml": {
		"id node-id",
		"node node_name node_hosts node_resolv node_sec node_ca node_repo node_pkg node_uv node_feature node_kernel node_tune node_sysctl node_profile node_admin node_ntp node_crontab node_vip",
		"haproxy haproxy_install haproxy_config haproxy_launch haproxy_reload",
		"monitor haproxy_register node_exporter vip_exporter node_register vector",
	},
	"node-rm.yml": {
		"id node-id", "deregister rm_metrics rm_dns rm_proxy rm_logs",
		"vip", "haproxy", "node_exporter", "vip_exporter", "vector", "node_crontab", "profile",
	},
	"infra.yml": {
		"id node-id", "repo repo_check repo_prepare repo_build repo_nginx",
		"node node_name node_hosts node_resolv node_sec node_ca node_repo node_pkg node_tune node_ntp",
		"haproxy haproxy_config haproxy_launch",
		"infra infra_user infra_dir infra_env infra_pkg infra_cert dns nginx alertmanager blackbox",
		"victoria vmetrics vlogs vtraces vmalert",
		"grafana grafana_config grafana_launch grafana_provision", "infra_register add_metrics add_logs add_ds",
		"monitor node_exporter vip_exporter node_register vector",
	},
	"infra-rm.yml": {"id node-id", "deregister rm_metrics rm_ds rm_logs", "service", "config", "env", "data", "package"},
	"etcd.yml": {
		"id node-id", "etcd_assert", "etcd_install", "etcd_dir",
		"etcd_config etcd_conf etcd_cert_issue etcd_cert_copy",
		"etcd_member", "etcd_launch", "etcd_auth", "etcd_register add_metrics",
	},
	"etcd-rm.yml": {"id node-id etcd_safeguard", "etcd_pause", "etcd_deregister rm_metrics", "etcd_leave", "etcd_stop", "etcd_data", "etcd_pkg"},
	"redis.yml": {
		"id node-id redis-id", "redis_node redis_install redis_user redis_dir redis_selinux",
		"redis_exporter redis_exporter_config redis_exporter_launch",
		"redis_instance redis_config redis_launch", "redis_register add_metrics add_logs", "redis-ha", "redis-join",
	},
	"redis-rm.yml": {
		"id node-id redis-id redis_safeguard", "redis_deregister rm_metrics rm_logs",
		"redis_exporter", "redis", "redis_data", "redis_pkg",
	},
}

// A narrow invocation has its own tag tree. Include always-run identity
// tasks, but never promote a selected tag to its entire role.
var selectedTags = map[string]string{
	"etcd_deregister":   "etcd_deregister rm_metrics",
	"pg_service":        "pg_service pg_service_config pg_service_reload",
	"pg_cert":           "pg_cert pg_cert_private pg_cert_issue pg_cert_copy",
	"node_repo":         "node_repo node_repo_remove node_repo_add node_repo_upstream node_repo_cache",
	"node_ntp":          "node_ntp node_ntp_install node_ntp_config node_ntp_launch",
	"node_tune":         "node_tune node_tune_active",
	"repo_build":        "repo_build repo_dir repo_upstream repo_url_pkg repo_cache repo_boot_pkg repo_pkg repo_create repo_use",
	"infra_env":         "infra_env env_patroni env_pg env_pgadmin env_etcd env_pglog env_var",
	"infra_cert":        "infra_cert infra_cert_issue infra_cert_copy",
	"grafana_provision": "grafana_provision dashboard_sync dashboard_init",
	"etcd_cert":         "etcd_cert etcd_cert_issue etcd_cert_copy",
	"redis_exporter":    "redis_exporter redis_exporter_config redis_exporter_launch",
	"redis_register":    "redis_register add_metrics add_logs",
}

// The USER and DB plays include both branches. Never present a drop as
// part of an upsert or suggest that an unconfigured pool will be reloaded.
func businessRows(kind string, remove, pool, grafana, baseline bool) []string {
	rows := []string{"preflight"}
	switch {
	case kind == "user" && remove:
		rows = append(rows, "postgres pg_user_validate pg_user_drop")
	case kind == "user":
		rows = append(rows, "postgres pg_user_validate pg_user_config pg_user_create")
	case remove:
		rows = append(rows, "postgres pg_db_drop")
	case baseline:
		rows = append(rows, "postgres pg_db_config pg_db_create pg_db_baseline")
	default:
		rows = append(rows, "postgres pg_db_config pg_db_create")
	}
	if grafana {
		if remove {
			rows = append(rows, "grafana rm_ds")
		} else {
			rows = append(rows, "grafana add_ds")
		}
	}
	if pool {
		rows = append(rows, "pgbouncer")
	}
	return rows
}

// Keep sibling tags grouped even when -t selects only a few children.
func (s *step) tagRows() []string {
	rows := moduleTags[s.play]
	if s.businessRows != nil {
		return s.businessRows
	}
	if s.tags == "" || len(rows) == 0 {
		return rows
	}
	identity := rows[0]
	const pg = "pg_bootstrap pg_hba pg_reload"
	const pool = "pgbouncer pgbouncer_hba pgbouncer_reload"
	switch s.tags {
	case "pg_hba,pg_reload":
		return []string{identity, pg}
	case "pgbouncer_hba,pgbouncer_reload":
		return []string{identity, pool}
	case "pg_hba,pg_reload,pgbouncer_hba,pgbouncer_reload":
		return []string{identity, pg, pool}
	case "pg_conf,patroni_reload":
		return []string{identity, "pg_bootstrap pg_conf patroni_reload"}
	case "nginx_config,nginx_reload":
		return []string{identity, "nginx nginx_config nginx_reload"}
	case "redis_config,redis_launch":
		return []string{identity, "redis_instance redis_config redis_launch"}
	}
	rows = []string{identity}
	for _, tag := range strings.Split(s.tags, ",") {
		group := selectedTags[tag]
		if group == "" {
			group = tag
		}
		rows = append(rows, group)
	}
	return rows
}

func (s *step) phases() []sty.ModulePhase {
	skip := strings.Split(s.skip, ",")
	var phases []sty.ModulePhase
	for _, row := range s.tagRows() {
		tags := strings.Fields(row)
		if slices.Contains(skip, tags[0]) {
			continue
		}
		if s.play == "redis-rm.yml" && s.vars["redis_port"] != nil {
			switch tags[0] {
			case "redis_exporter", "redis_pkg":
				continue
			case "redis_deregister":
				tags = []string{"redis_deregister", "rm_metrics"}
			}
		}
		if s.play == "redis.yml" && len(s.direct) > 0 {
			if s.vars["redis_port"] != nil && tags[0] == "redis_register" {
				tags = []string{"redis_register", "add_metrics"}
			}
			mode := s.direct[0].Mode
			if tags[0] == "redis-ha" && mode != "sentinel" || tags[0] == "redis-join" && mode != "cluster" ||
				s.vars["redis_port"] != nil && slices.Contains([]string{"redis_node", "redis_exporter", "redis-ha", "redis-join"}, tags[0]) {
				continue
			}
		}
		phases = append(phases, sty.ModulePhase{Tag: tags[0], Children: tags[1:]})
	}
	return phases
}

// Only explicit text previews expand the tag tree here. During execution
// the current playbook owns the board, including its direct and delegated scope.
func (o *operation) describe(s *step) string {
	var b strings.Builder
	if o.Verbosity > 0 {
		// The live runner substitutes its pinned copy for the original file.
		b.WriteString("$ " + utils.ShellQuoteArgs(append([]string{"ansible-playbook", "-i", o.File}, s.args(o.Forks)...)))
	} else {
		b.WriteString(utils.ShellQuoteArgs(s.args(o.Forks)))
	}
	if len(s.delegates) > 0 {
		b.WriteString("\n      Delegate   " + strings.Join(s.delegates, ", "))
	}
	if o.Verbosity >= -1 {
		for _, p := range s.phases() {
			b.WriteString("\n      · " + p.Tag)
			if o.Verbosity >= 0 {
				writeChildren(&b, p)
			}
		}
	}
	return b.String()
}

// Keep the two columns aligned in plain output without wrapping commands.
func writeChildren(b *strings.Builder, p sty.ModulePhase) {
	column := 8 + len(p.Tag)
	padding := max(2, 28-column)
	for _, child := range p.Children {
		if column+padding+len(child) > 96 {
			b.WriteByte('\n')
			column, padding = 0, 28
		}
		fmt.Fprintf(b, "%*s%s", padding, "", child)
		column += padding + len(child)
		padding = 2
	}
}

func (o *operation) subject() string {
	if o.Name != "" {
		return o.Name + " on " + o.selected[0].Cluster
	}
	first := o.selected[0]
	if o.exactCluster() || first.Cluster != "" && strings.TrimPrefix(o.Selector, "cls=") == first.Cluster {
		return first.Cluster
	}
	if strings.HasSuffix(o.Action, "-node") && first.RedisNode != "" {
		return first.RedisNode
	}
	if len(o.selected) == 1 {
		t := first
		if t.Instance != "" {
			return t.Instance
		}
		if t.Node != "" {
			return t.Node
		}
		return t.Host
	}
	return fmt.Sprintf("%d targets", len(o.selected))
}

func (o *operation) stepTitle(s *step, number int) string {
	title := o.Module + " " + o.Action + "  /  " + o.subject()
	if len(o.steps) > 1 {
		title = fmt.Sprintf("%d/%d  /  %s", number, len(o.steps), title)
	}
	switch {
	case len(o.steps) > 1 && len(s.direct) == 1 && (o.Module == "redis" || o.Module == "etcd" && o.Action != "del-ins" || o.Action == "del-ins" && o.Module == "pgsql"):
		return title + "  /  " + s.direct[0].Instance
	case o.Action == "add-ins" && s.tags == "pg_service":
		return title + "  /  Refresh existing services"
	case s.play == "node.yml" && o.Module == "pgsql":
		return title + "  /  Enroll nodes"
	case s.tags == "etcd_leave":
		return title + "  /  Remove member"
	case o.Module == "etcd" && o.Action == "del-ins":
		return title + "  /  Clean up member"
	}
	return title
}

func (s *step) scope() string {
	hosts := s.direct.hosts()
	if s.play == "redis.yml" || s.play == "redis-rm.yml" {
		hosts = nil
		for _, t := range s.direct {
			hosts = append(hosts, fmt.Sprintf("%s:%d", t.Host, t.Port))
		}
	}
	line := "Direct   " + strings.Join(hosts, ", ")
	if len(s.delegates) > 0 {
		line += "    Delegate   " + strings.Join(s.delegates, ", ")
	}
	return line
}

func (o *operation) startView(s *step, number int) *sty.ModuleView {
	if o.Display == nil || o.Verbosity < -1 {
		return nil
	}
	hosts := map[string]string{}
	for _, t := range s.direct {
		hosts[t.Host] = t.Node
	}
	return sty.NewModuleView(o.Display, o.stepTitle(s, number), s.play, s.scope(), o.Progress, o.Verbosity, s.phases(), hosts)
}

// A confirmation must cover subsequent plays too. Keep it independent of
// the terminal size and verbosity so a clipped board cannot hide a risk.
func (o *operation) warning() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s %s  /  %s  ·  %d selected\nInventory   %s", o.Module, o.Action, o.subject(), len(o.selected), o.File)
	if d := o.declaration; d != nil && d.change != "none" {
		fmt.Fprintf(&b, "\n  %s %s in %s at %s", d.change, o.Name, d.key, d.path.String())
	}
	if o.Offline {
		b.WriteString("\nInventory only. Runtime unchanged.")
	}
	for i, s := range o.steps {
		fmt.Fprintf(&b, "\n  %d. %s   %s", i+1, s.play, s.scope())
		if o.Verbosity > 0 {
			fmt.Fprintf(&b, "\n     %s", utils.ShellQuoteArgs(s.args(o.Forks)))
		}
	}
	if o.Uninstall {
		b.WriteString("\n  ! Remove packages")
	}
	for _, risk := range o.risks {
		b.WriteString("\n  ! " + risk)
	}
	return b.String()
}

// trace prints only the argument vector constructed by PIG. The observe
// playbook and private inventory contain sensitive inputs and are never read
// back into the display.
func (b runner) trace(program string, args []string) {
	if b.display == nil || b.level < 1 {
		return
	}
	if !b.stream && b.level < 2 {
		return
	}
	line := "$ " + utils.ShellQuoteArgs(append([]string{program}, args...))
	if b.level >= 4 {
		line = "cwd=" + utils.ShellQuoteArgs([]string{b.home}) + "  " + line
	}
	if b.view != nil {
		b.view.Command(line)
	} else {
		fmt.Fprintln(b.display, line)
	}
}

// Drain the child's stdout as it runs. Neither unrecognized lines nor
// malformed events are echoed or retained as a transcript.
type eventWriter struct {
	view          *sty.ModuleView
	line, receipt []byte
	dropping      bool
}

func (w *eventWriter) Write(p []byte) (int, error) {
	n := len(p)
	for len(p) > 0 {
		chunk, rest, end := bytes.Cut(p, []byte{'\n'})
		if len(w.line)+len(chunk) > 1024*1024 {
			w.dropping = true
		}
		if !w.dropping {
			w.line = append(w.line, chunk...)
		}
		if end {
			if !w.dropping {
				w.receive(w.line)
			}
			w.line, w.dropping = w.line[:0], false
		}
		p = rest
	}
	return n, nil
}

func (w *eventWriter) finish() []byte {
	if !w.dropping && len(w.line) > 0 {
		w.receive(w.line)
	}
	return w.receipt
}

func (w *eventWriter) receive(line []byte) {
	if data, ok := bytes.CutPrefix(line, []byte("PIG_EVENT ")); ok {
		var e sty.ModuleEvent
		if len(data) < 8192 && json.Unmarshal(data, &e) == nil {
			w.view.Observe(e)
		}
	} else if bytes.HasPrefix(line, []byte("PIG_RECEIPT ")) {
		if w.receipt != nil {
			w.receipt = []byte("PIG_RECEIPT invalid")
			return
		}
		w.receipt = bytes.Clone(line)
	}
}
