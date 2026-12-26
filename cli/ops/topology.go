package ops

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"pig/internal/output"
)

func (o *operation) topology() *failure {
	for _, t := range o.selected {
		for _, key := range []string{"pg_safeguard", "redis_safeguard", "etcd_safeguard", "pg_rm_data", "pg_rm_backup", "redis_rm_data", "etcd_rm_data", "pg_reload", "pgbouncer_enabled", "etcd_learner", "pg_dbsu_ssh_exchange", "repo_enabled", "node_id_from_pg"} {
			m := t.machine
			if m.conflicts[key] || m.fields[key] != nil && !slices.Contains([]string{"true", "false"}, m.str(key, "")) {
				return badConfig("unresolved boolean policy: " + key)
			}
		}
	}
	if f := o.checkStorage(); f != nil {
		return f
	}
	switch o.Module {
	case "pgsql":
		if f := o.pgSteps(); f != nil {
			return f
		}
		return o.pgReloadPolicy()
	case "etcd":
		return o.etcdSteps()
	case "redis":
		return o.redisSteps()
	case "node", "infra":
		return o.machineSteps()
	}
	return param("invalid module action")
}

// Deletion roles consume paths from inventory. Never pass a filesystem
// root, computed path, or a top-level shared directory to a recursive removal.
func (o *operation) checkStorage() *failure {
	if !strings.HasPrefix(o.Action, "del-") {
		return nil
	}
	keys := map[string][]string{"pgsql": {"pg_fs_main", "pg_fs_backup"}, "etcd": {"etcd_data"}, "redis": {"redis_fs_main"}}
	for _, t := range o.selected {
		for _, key := range keys[o.Module] {
			m := t.machine
			if m.fields[key] == nil {
				continue
			}
			v := m.str(key, "")
			if m.conflicts[key] || opaque(m.fields[key]) || !filepath.IsAbs(v) || filepath.Clean(v) != v || strings.Count(v, "/") < 2 || strings.ContainsAny(v, " \t\n") {
				return badConfig("review ambiguous or unsafe removal path in " + key)
			}
		}
	}
	return nil
}

func (o *operation) infra(s *step) { s.delegate(o.x.groups["infra"]...) }

func (o *operation) enroll(ts targets) {
	s := o.add("node", "", ts, "verify node management agents")
	o.infra(s)
	for _, t := range ts {
		if t.machine.enabled("nodename_exchange", false) {
			s.delegate(ts.hosts()...)
		}
	}
}

func (o *operation) pgSteps() *failure {
	ts := o.selected
	cluster := o.x.cluster("pgsql", ts[0].Cluster)
	topology := strings.HasPrefix(o.Action, "add-") || strings.HasPrefix(o.Action, "del-")
	provider := ts[0].machine.str("pg_service_provider", "")

	if f := o.pgScope(ts, cluster, topology, provider); f != nil {
		return f
	}
	switch o.Action {
	case "add-ins", "add-cls":

		o.pgAdd(ts, cluster, provider)
	case "del-ins", "del-cls":

		return o.pgRemove(ts, provider)
	case "set-hba":

		return o.pgHBA(ts)
	case "set-svc":
		s := o.add("pgsql", "pg_service", ts, "verify generated HAProxy backends and reload policy")
		s.delegate(o.x.groups[provider]...)
	case "set-ssh":
		var enabled targets
		for _, t := range ts {
			if t.machine.enabled("pg_dbsu_ssh_exchange", true) {
				enabled = append(enabled, t)
			} else {
				o.notice(t.Host + " SSH exchange disabled, skipped")
			}
		}
		if len(enabled) > 0 {
			o.add("pgsql", "pg_ssh", enabled, "verify DBSU authorized keys")
		}
	case "set-conf":
		s := o.add("pgsql", "pg_conf,patroni_reload", ts, "verify Patroni configuration and reload policy")
		s.skip = "pg_etcd"
	case "set-cert":
		o.add("pgsql", "pg_cert", ts, "verify server certificate against the CA").delegate("localhost")
		o.after = []output.NextAction{{Reason: "Load the distributed certificate separately"}}
	}
	return nil
}

func (o *operation) pgScope(ts, cluster targets, topology bool, provider string) *failure {
	if f := o.pgProvider(ts, cluster, topology, provider); f != nil {
		return f
	}
	for _, t := range ts {
		if strings.HasPrefix(o.Action, "add-") {
			m := t.machine
			if !m.businessPolicyKnown() {
				return badConfig("unresolved PostgreSQL provisioning policy")
			}
			if m.str("pg_mode", "pgsql") == "citus" && (m.conflicts["pg_users"] || opaque(m.fields["pg_users"]) || hasPasswords(m)) {
				return badConfig("Citus password propagation requires a separate reviewed credential workflow")
			}
		}
		if strings.HasPrefix(o.Action, "del-") && t.machine.enabled("pg_safeguard", false) {
			return conflict("pg_safeguard protects this member")
		}
		if o.Action == "del-ins" && t.Role == "primary" || o.Action == "add-ins" && t.Role != "replica" {
			return conflict("only non-primary members may be removed, only new replicas may be added")
		}
	}
	if strings.HasSuffix(o.Action, "-ins") && len(ts) >= len(cluster) {
		return param("instance operations require a proper subset of one cluster")
	}

	return nil
}

// Check the hosts actually distributing configuration. In particular, the
// service refresh after expansion runs on the previous members.
func (o *operation) pgReloadPolicy() *failure {
	for _, s := range o.steps {
		if s.play != "pgsql.yml" || !(s.tags == "pg_service" || o.Action == "set-hba" || o.Action == "set-conf") {
			continue
		}
		for _, t := range s.direct {
			if o.triggerOnly(s, t.Host) {
				continue
			}
			m := t.machine
			if m.conflicts["pg_reload"] || !slices.Contains([]string{"true", "false"}, m.str("pg_reload", "true")) {
				return badConfig("unresolved boolean policy: pg_reload")
			}
			if !m.enabled("pg_reload", true) {
				o.notice(t.Host + " distribution only, pg_reload is disabled")
			}
		}
	}
	return nil
}

func (o *operation) pgAdd(ts, cluster targets, provider string) {
	if o.WithNode {
		o.enroll(ts)
	}
	s := o.add("pgsql", "", ts, "verify initialized members, role and streaming replication")
	o.infra(s)
	s.delegate("localhost")
	o.risks = append(o.risks, "Initialize empty data directories, provision declared roles, databases, services and monitoring")
	if o.Action == "add-ins" {
		old := slices.DeleteFunc(slices.Clone(cluster), func(t *target) bool { return slices.Contains(ts, t) })
		refresh := o.add("pgsql", "pg_service", old, "verify existing member HAProxy backends")
		refresh.delegate(o.x.groups[provider]...)
	} else {
		s.delegate(o.x.groups[provider]...)
		if len(o.x.groups["etcd"]) > 0 {
			s.delegate(o.x.groups["etcd"][0])
		}
	}

}
func (o *operation) pgRemove(ts targets, provider string) *failure {
	if o.Action == "del-ins" && o.Forks > 1 {
		return param("replica removal is serial")
	}
	batch := []targets{ts}
	if o.Action == "del-ins" {
		batch = nil
		for _, t := range ts {
			batch = append(batch, targets{t})
		}
	}
	for _, members := range batch {
		s := o.add("pgsql-rm", "", members, "verify stopped PostgreSQL and selected data retention")
		o.infra(s)
		if o.Action == "del-cls" {
			s.delegate(o.x.groups[provider]...)
			if len(o.x.groups["etcd"]) > 0 {
				s.delegate(o.x.groups["etcd"][0])
			}
		}
		s.vars["pg_rm_pkg"] = o.Uninstall
		if o.KeepData {
			s.vars["pg_rm_data"] = false
		}
		if o.KeepBackup {
			s.vars["pg_rm_backup"] = false
		}
		for _, t := range members {
			o.retention(t, "data", !o.KeepData && t.machine.enabled("pg_rm_data", true))
			o.retention(t, "backup", !o.KeepBackup && t.machine.enabled("pg_rm_backup", true))
		}
	}
	o.risks = append(o.risks, "Stop services and deregister monitoring. Keep topology until removal is verified")
	o.after = []output.NextAction{{Reason: "Edit the retired topology manually, then refresh remaining services with pig pgsql set-svc using the new inventory"}}

	return nil
}
func (o *operation) pgHBA(ts targets) *failure {
	pg, pool := "pg_hba,pg_reload", "pgbouncer_hba,pgbouncer_reload"
	tags := pg + "," + pool
	switch o.Only {
	case "postgres":
		tags = pg
	case "pgbouncer":
		tags = pool
	case "":
	default:
		return param("choose postgres or pgbouncer")
	}
	var enabled targets
	for _, t := range ts {
		if !t.machine.enabled("pgbouncer_enabled", true) && o.Only != "postgres" {
			o.notice(t.Host + " PgBouncer disabled, skipped")
			if o.Only == "pgbouncer" {
				continue
			}
		}
		enabled = append(enabled, t)
	}
	if len(enabled) > 0 {
		o.add("pgsql", tags, enabled, "verify HBA files and configured reload policy")
	}

	return nil
}

func (o *operation) retention(t *target, what string, remove bool) {
	action := "keep"
	if remove {
		action = "remove"
	}
	address := t.Host
	if t.Port != 0 {
		address += fmt.Sprintf(":%d", t.Port)
	}
	o.risks = append(o.risks, address+" "+action+" "+what)
}

var packageName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._+:-]*$`)
var repoName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]*$`)

func (o *operation) machineSteps() *failure {
	node := o.Module == "node"
	ts := o.selected

	if f := o.validatePackages(); f != nil {
		return f
	}
	if node && o.Action == "add" {
		o.enroll(ts)
		return nil
	}
	if o.Action == "del" {
		return o.retireMachines(ts, node)
	}
	tags := map[string]string{"add-pkg": "node_pkg_extra", "set-hosts": "node_hosts", "set-dns": "node_resolv", "set-ntp": "node_ntp", "set-repo": "node_repo", "set-tune": "node_tune", "set-cert": "node_ca"}
	key := "node_repo_modules"
	if !node {
		tags = map[string]string{"add": "", "set-repo": "repo_build", "set-nginx": "nginx_config,nginx_reload", "set-portal": "nginx_index", "set-dns": "dns_record", "set-cert": "infra_cert", "set-env": "infra_env", "set-dashboard": "grafana_provision"}
		key = "repo_modules"
		switch o.Only {
		case "":
		case "patroni", "etcd":
			tags["set-env"] = "env_" + o.Only
		default:
			return param("choose patroni or etcd")
		}
		for _, t := range ts {
			if o.Action == "set-repo" && !t.machine.enabled("repo_enabled", true) {
				return conflict("repository build disabled on selected member")
			}
		}
	}
	tag, ok := tags[o.Action]
	if !ok {
		return param("unexpected action")
	}
	s := o.add(o.Module, tag, ts, "verify "+o.Module+" "+o.Action+" on selected machines")
	if len(o.Packages) > 0 {
		s.vars["node_packages"] = o.Packages
	}
	if len(o.Modules) > 0 {
		s.vars[key] = strings.Join(o.Modules, ",")
	}
	if o.Action == "set-hosts" {
		for _, t := range ts {
			if t.machine.enabled("nodename_exchange", false) {
				s.delegate(ts.hosts()...)
			}
		}
	}
	if o.Action == "add" {
		o.infra(s)
		s.delegate("localhost")
		o.risks = append(o.risks, "Requires an existing controller CA and a live infrastructure peer. Use pig sty deploy for initial setup")
	}
	if o.Action == "set-cert" {
		s.delegate("localhost")
	}
	if node && o.confirm && strings.HasPrefix(o.Action, "set-") {
		o.risks = append(o.risks, "May replace active system configuration or restart services")
	}
	return nil
}

func (o *operation) validatePackages() *failure {
	seen := map[string]bool{}
	for _, m := range o.Modules {
		if !repoName.MatchString(m) || seen[m] {
			return param("expected a comma-separated list of unique module names")
		}
		seen[m] = true
	}
	for _, pkg := range o.Packages {
		if !packageName.MatchString(pkg) {
			return param("invalid literal package name")
		}
	}

	return nil
}

func (o *operation) guard(ctx context.Context, s *step) *failure {
	if o.Module == "etcd" {
		return o.etcdCheck(ctx, s, false)
	}
	if o.Module == "redis" {
		return o.redisCheck(ctx, s, false)
	}
	if o.Module == "pgsql" && (o.Action == "add-cls" || o.Action == "add-ins" || o.Action == "del-ins" || o.Action == "del-cls") {

		return o.guardPG(ctx, s)
	}
	if o.Module == "infra" && o.Action == "add" {

		if f := o.guardInfra(ctx); f != nil {
			return f
		}
	}
	for _, t := range s.direct {
		ev, f := o.observe(ctx, t, map[string]any{"preflight": o.Action})
		if f != nil {
			return f
		}
		if o.Action == "del" && !ev.Verified {
			return conflict("active or unknown workloads block retirement")
		}
		if o.Action == "add" && o.Module == "infra" && ev.Exists {
			return conflict("infrastructure node already initialized")
		}
	}
	return nil
}

func (o *operation) guardPG(ctx context.Context, s *step) *failure {
	// Recheck every surviving member, including later removal candidates.
	// Only earlier, verified retirements are expected to be offline.
	retired := map[string]bool{}
	if o.Action == "del-ins" {
		for _, previous := range o.steps {
			if previous == s {
				break
			}
			retired[previous.direct[0].Host] = true
		}
	}
	for _, t := range o.x.cluster("pgsql", o.selected[0].Cluster) {
		if retired[t.Host] {
			continue
		}
		adding := s.tags != "pg_service" && strings.HasPrefix(o.Action, "add-") && slices.Contains(o.selected, t)
		ev, f := o.observe(ctx, t, map[string]any{"empty": adding})
		if f != nil {
			return f
		}
		if adding {
			if ev.Exists {
				return conflict("existing data or service blocks initialization")
			}
			continue
		}
		if !ev.Ready || ev.Role != "primary" && ev.Role != "replica" || (ev.Role == "primary") != (t.Role == "primary") {
			return conflict("live primary or replica health changed, stop before removal or expansion")
		}
	}
	return nil

}
func (o *operation) guardInfra(ctx context.Context) *failure {
	for _, name := range []string{"ca.crt", "ca.key"} {
		st, e := os.Stat(filepath.Join(o.Home, "files/pki/ca", name))
		if e != nil || !st.Mode().IsRegular() || st.Size() == 0 {
			return dependency("controller CA missing, initialize with pig sty deploy")
		}
	}
	peer := false
	for _, t := range o.x.objects["infra"] {
		if slices.Contains(o.selected, t) {
			continue
		}
		ev, f := o.observe(ctx, t, nil)
		if f == nil && ev.Ready && ev.Exists {
			peer = true
			break
		}
	}
	if !peer {
		return conflict("no live infrastructure peer, use pig sty deploy for first installation")
	}

	return nil
}

func (o *operation) post(ctx context.Context, s *step) *failure {
	if o.Module == "etcd" {
		return o.etcdCheck(ctx, s, true)
	}
	if o.Module == "redis" {
		return o.redisCheck(ctx, s, true)
	}
	if o.Action == "set-ssh" {
		return o.verifyExchange(ctx, s)
	}
	action := o.Action
	if s.tags == "pg_service" {
		action = "set-svc"
	}
	if s.play == "node.yml" && o.Module == "pgsql" {
		action = "add"
	}
	if f := o.verifyDirect(ctx, s, action); f != nil {
		return f
	}
	if action == "del-cls" || action == "add-cls" {
		provider := s.direct[0].machine.str("pg_service_provider", "")
		if provider != "" {
			proxies := &step{direct: s.direct, delegates: o.x.groups[provider]}
			check := "set-svc"
			if action == "del-cls" {
				check = "remove-svc"
			}
			if f := o.verifyDelegates(ctx, proxies, check); f != nil {
				return f
			}
		}
	}
	switch action {
	case "del-ins", "del-cls":
		action = "del"
	case "add", "add-cls", "add-ins":
		action = "register"
	}
	return o.verifyDelegates(ctx, s, action)
}

func (o *operation) verifyDirect(ctx context.Context, s *step, action string) *failure {
	for _, t := range s.direct {
		if action == "set-svc" && len(s.delegates) > 0 {
			continue
		}
		if s.play == "node.yml" {
			t = t.machine.objects["node"][0]
		}
		params := map[string]any{"action": action, "only": o.Only, "packages": o.Packages, "modules": o.Modules, "keep": o.KeepData || !t.machine.enabled("pg_rm_data", true), "cluster": t.Cluster, "remove_backup": !o.KeepBackup && t.machine.enabled("pg_rm_backup", true)}
		if s.pgRemoveVersion > 0 {
			params["pg_remove_version"] = s.pgRemoveVersion
		}
		if action == "set-svc" || (action == "add-ins" || action == "add-cls") && t.machine.str("pg_service_provider", "") == "" {
			params["members"] = o.x.cluster("pgsql", t.Cluster).display("")
		}
		ev, f := o.observe(ctx, t, params)
		if f != nil {
			return f
		}
		if !ev.Verified {
			return failed("requested state was not observed on " + t.Host)
		}
	}
	return nil
}

func (o *operation) verifyExchange(ctx context.Context, s *step) *failure {
	keys := map[string]bool{}
	var grants [][]string
	for _, t := range s.direct {
		ev, f := o.observe(ctx, t, map[string]any{"action": "set-ssh"})
		if f != nil {
			return f
		}
		if !ev.Verified || ev.PublicKey == "" || keys[ev.PublicKey] {
			return failed("missing or duplicate DBSU public key")
		}
		keys[ev.PublicKey] = true
		grants = append(grants, ev.Authorized)
	}
	for _, grant := range grants {
		for key := range keys {
			if !slices.Contains(grant, key) {
				return failed("incomplete DBSU key exchange")
			}
		}
	}
	return nil
}

func (o *operation) verifyDelegates(ctx context.Context, s *step, action string) *failure {
	owner := o.Module
	if s.play == "node.yml" {
		owner = "node"
	}
	reload := true
	if action == "set-svc" {
		for _, member := range s.direct {
			if member.Role == "primary" {
				reload = member.machine.enabled("pg_reload", true)
			}
		}
	}
	for _, host := range s.delegates {
		if host == "localhost" {
			continue
		}
		if action != "set-svc" && action != "del" && action != "register" && action != "remove-svc" {
			continue
		}
		if action != "set-svc" && action != "remove-svc" && !slices.Contains(o.x.groups["infra"], host) {
			continue
		}
		t := o.x.machines[host].objects["node"][0]
		ev, f := o.observe(ctx, t, map[string]any{"delegate": action, "direct": s.direct.display(""), "owner": owner, "cluster": s.direct[0].Cluster, "members": o.x.cluster("pgsql", s.direct[0].Cluster).display(""), "reload": reload})
		if f != nil {
			return f
		}
		if !ev.Verified {
			return failed("delegated verification failed on " + host)
		}
	}
	return nil
}

func (o *operation) pgProvider(ts, cluster targets, topology bool, provider string) *failure {
	if !topology && o.Action != "set-svc" {
		return nil
	}

	if provider != "" && len(o.x.groups[provider]) == 0 {
		return badConfig("undefined pg_service_provider group")
	}
	members := ts
	if topology || provider != "" {
		members = append(slices.Clone(ts), cluster...)
	}
	for _, t := range members {
		if t.Conflict {
			return conflict("unresolved cluster member")
		}
		if t.Cluster != ts[0].Cluster && (topology || provider != "") {
			return param("select members of one PostgreSQL cluster")
		}
		if t.machine.str("pg_service_provider", "") != provider || t.machine.conflicts["pg_service_provider"] {
			return badConfig("inconsistent service providers")
		}
	}
	if provider != "" && o.Action == "set-svc" && len(ts) != len(cluster) {
		return param("remote providers require a full cluster")
	}
	if provider != "" || topology {
		return primary(cluster)
	}
	return nil
}

func (o *operation) retireMachines(ts targets, node bool) *failure {
	if !node && len(o.x.objects["infra"]) <= 1 {
		return conflict("migrate remaining infrastructure dependencies before retiring the final member")
	}
	s := o.add(o.Module+"-rm", "", ts, "verify decommissioning and delegated deregistration")
	o.infra(s)
	if node {
		o.risks = append(o.risks, "Deregister monitoring and DNS, remove agents, VIP, HAProxy, log buffers and system settings. Retain machines and workload declarations")
	} else {
		o.risks = append(o.risks, "Remove infrastructure services, packages, repository, monitoring history, Grafana data and configuration. Deregister on all infrastructure members")
	}
	return nil
}

func hasPasswords(m *machine) bool {
	if list := m.fields["pg_users"]; list != nil {
		for _, user := range list.Sequence {
			if _, ok := user.LookupKey("password"); ok {
				return true
			}
		}
	}
	return false
}
