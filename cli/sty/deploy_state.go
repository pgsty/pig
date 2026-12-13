package sty

import (
	"encoding/json"
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Each play owns a contiguous group on the board. An unknown task keeps
// the current milestone. A tag outside the play's range cannot advance it.
const (
	nodeID = iota
	pgID
	localCA
	repoCheck
	repoBuild
	repoServe
	nodeSetup
	nodePackages
	nodeTune
	nodeProxy
	infraSetup
	infraDNS
	infraMetrics
	infraGrafana
	nodeMonitor
	etcdSetup
	vaultSetup
	objectStore
	pgInstall
	pgPrimary
	pgReplica
	pgData
	pgAccess
	pgMonitor
)

var deployColumns = [...]string{"Prepare", "Platform", "Services", "PostgreSQL"}
var deploySteps = [...]string{
	"Node identity", "DB identity", "Local CA", "Repo check", "Build repo", "Serve repo",
	"Node setup", "OS packages", "OS tuning", "HAProxy", "Infra setup", "DNS & Nginx",
	"Metrics & alerts", "Grafana", "Node monitoring", "etcd", "Vault", "Object storage",
	"Install & config", "Primary", "Replicas", "Data & backup", "Access & pools", "DB monitoring",
}

const stepsPerColumn = len(deploySteps) / len(deployColumns)

var deployPlays = [...]struct {
	name        string
	first, last int
}{
	{"IDENTITY", nodeID, pgID}, {"CA", localCA, localCA}, {"REPO", repoCheck, repoServe},
	{"NODE INIT", nodeSetup, nodeProxy}, {"INFRA INIT", infraSetup, infraGrafana},
	{"NODE MONITOR", nodeMonitor, nodeMonitor}, {"ETCD INIT", etcdSetup, etcdSetup},
	{"VAULT INIT", vaultSetup, vaultSetup}, {"MINIO INIT", objectStore, objectStore},
	{"PGSQL INIT", pgInstall, pgMonitor},
}

// The callback sends literal keys only. Specific tags precede inherited
// ones. A -1 step only changes the title (e.g. an inherited bootstrap tag).
var deployTasks = []struct {
	key, title string
	step       int
}{
	{"node-id", "Identify nodes", nodeID},
	{"pg-id", "Identify PostgreSQL instances", pgID},
	{"ca_dir", "Prepare CA directory", localCA},
	{"ca_private", "Create CA key", localCA},
	{"ca_cert", "Sign CA certificate", localCA},
	{"repo_check", "Check local repository", repoCheck},
	{"repo_prepare", "Prepare local repository", repoCheck},
	{"repo_pkg", "Download repository packages", repoBuild},
	{"repo_create", "Build repository index", repoBuild},
	{"repo_build", "Prepare software repository", repoBuild},
	{"repo_nginx", "Serve repository with Nginx", repoServe},
	{"node_name", "Set hostnames", nodeSetup},
	{"node_hosts", "Update hosts file", nodeSetup},
	{"node_resolv", "Configure DNS resolver", nodeSetup},
	{"node_sec", "Configure host security", nodeSetup},
	{"node_ca", "Install CA certificates", nodeSetup},
	{"node_repo", "Configure package sources", nodePackages},
	{"node_pkg", "Install system packages", nodePackages},
	{"node_feature", "Configure OS features", nodeTune},
	{"node_kernel", "Configure kernel modules", nodeTune},
	{"node_tune", "Tune operating system", nodeTune},
	{"node_sysctl", "Apply kernel settings", nodeTune},
	{"node_profile", "Install shell profile", nodeTune},
	{"node_admin", "Set up administrators", nodeTune},
	{"node_ntp", "Configure time sync", nodeTune},
	{"node_crontab", "Schedule node maintenance", nodeTune},
	{"haproxy", "Configure HAProxy", nodeProxy},
	{"infra_user", "Create service accounts", infraSetup},
	{"infra_dir", "Prepare service directories", infraSetup},
	{"infra_env", "Configure service environment", infraSetup},
	{"infra_pkg", "Install infrastructure packages", infraSetup},
	{"infra_cert", "Issue service certificates", infraSetup},
	{"dns", "Configure DNS", infraDNS},
	{"nginx", "Configure Nginx", infraDNS},
	{"victoria", "Start VictoriaMetrics", infraMetrics},
	{"alertmanager", "Configure Alertmanager", infraMetrics},
	{"blackbox", "Configure blackbox exporter", infraMetrics},
	{"grafana", "Provision Grafana", infraGrafana},
	{"infra_register", "Register infrastructure", infraGrafana},
	{"node_exporter", "Start node exporter", nodeMonitor},
	{"vector", "Configure Vector", nodeMonitor},
	{"etcd_install", "Install etcd", etcdSetup},
	{"etcd_config", "Configure etcd", etcdSetup},
	{"etcd_launch", "Start etcd", etcdSetup},
	{"etcd_auth", "Enable etcd authentication", etcdSetup},
	{"vault_launch", "Start Vault members", vaultSetup},
	{"minio_install", "Install object storage", objectStore},
	{"minio_config", "Configure object storage", objectStore},
	{"minio_launch", "Start object storage", objectStore},
	{"minio_provision", "Provision buckets", objectStore},
	{"pg_install", "Install PostgreSQL", pgInstall},
	{"pg_config", "Configure PostgreSQL", pgInstall},
	{"pg_cert", "Issue database certificates", pgInstall},
	{"pg_primary", "Start primary", pgPrimary},
	{"pg_init", "Initialize primary", pgPrimary},
	{"pg_replica", "Start replicas", pgReplica},
	{"pg_bootstrap", "Bootstrap PostgreSQL", -1},
	{"pg_user", "Provision users", pgData},
	{"pg_db", "Provision databases", pgData},
	{"pg_provision", "Provision databases", pgData},
	{"pg_backup", "Initialize backups", pgData},
	{"pg_crontab", "Schedule maintenance", pgData},
	{"pgbouncer", "Start PgBouncer", pgAccess},
	{"pg_service", "Configure database services", pgAccess},
	{"pg_access", "Configure client access", pgAccess},
	{"pg_done", "Finish database setup", pgAccess},
	{"pg_exporter", "Start PostgreSQL exporter", pgMonitor},
	{"pgbouncer_exporter", "Start PgBouncer exporter", pgMonitor},
	{"pgbackrest_exporter", "Start pgBackRest exporter", pgMonitor},
	{"pg_register", "Register database monitoring", pgMonitor},
	{"wait for postgres primary", "Wait for primary port", pgPrimary},
	{"check postgres primary ready", "Check primary readiness", pgPrimary},
	{"recheck postgres primary ready", "Recheck primary readiness", pgPrimary},
	{"wait for postgres replica", "Wait for replica port", pgReplica},
	{"check postgres replica ready", "Check replica readiness", pgReplica},
	{"check pgbouncer ready", "Check PgBouncer readiness", pgAccess},
	{"wait for pg_exporter online", "Wait for pg_exporter", pgMonitor},
	{"wait for grafana service online", "Wait for Grafana", infraGrafana},
	{"wait for vmetrics service online", "Wait for VictoriaMetrics", infraMetrics},
	{"wait for nginx service", "Wait for Nginx", infraDNS},
	{"wait for vault member unsealed", "Wait for Vault unseal", vaultSetup},
	{"check minio health status", "Check object storage", objectStore},
	{"wait for silo server ready", "Wait for Silo", objectStore},
	{"wait for etcd server online", "Wait for etcd", etcdSetup},
	{"download repo packages", "Download repository packages", repoBuild},
}

// Include the module, never its arguments. It distinguishes consecutive
// tasks that inherit the same role tag.
var deployActions = strings.Fields(`assert apt apt_repository apt_key archive authorized_key blockinfile
	command copy cron debug dnf fail file find get_url git group hostname include_role include_tasks
	ini_file lineinfile meta mount openssl_privatekey package package_facts pause ping pip raw
	reboot replace script service service_facts set_fact setup shell slurp stat synchronize sysctl
	systemd systemd_service template timezone unarchive uri user wait_for yum yum_repository`)

func deployLabels() string {
	labels := make([]string, 0, len(deployTasks)+len(deployPlays))
	for _, task := range deployTasks {
		labels = append(labels, task.key)
	}
	for _, play := range deployPlays {
		labels = append(labels, play.name)
	}
	data, _ := json.Marshal(append(labels, deployActions...))
	return string(data)
}

type deployEvent struct {
	Seq, Host, Total, Position, End         int
	Kind, Label, Name, Action, Target, Node string
	Parallel                                bool
	Hosts, OK, Changed, Skipped             int
	Failures, Unreachable, Ignored, Rescued int
}

type deployMark struct {
	seen, ran, issue bool
}

type deployHost struct {
	id       int
	result   string
	duration time.Duration
	items    int
}

const maxDeployHostRows = 4

var deployHostPart = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?$`)

// Revalidate the callback field at the terminal boundary. In particular
// reject scoped IPv6, user@host strings, ports and terminal controls.
func deployTarget(value string) string {
	if addr, err := netip.ParseAddr(value); err == nil && addr.Zone() == "" {
		return addr.String()
	}
	if len(value) > 63 || strings.Trim(value, "0123456789.") == "" {
		return ""
	}
	for _, part := range strings.Split(value, ".") {
		if !deployHostPart.MatchString(part) {
			return ""
		}
	}
	return value
}

// Only count readiness tasks observed in this run. A recheck replaces the
// previous observation for that host. There is no extra connection or probe.
type deployCheck struct {
	label   string
	results map[int]bool
}

type deployState struct {
	began, last, taskStart      time.Time
	seq, plays, tasks           int
	total, position, playEnd    int
	tag, action                 string
	play, step                  int // -1 for unrecognized plays
	title, issue                string
	marks                       [len(deploySteps)]deployMark
	targets                     map[int]string
	waiting                     map[int]time.Time
	recent                      []deployHost
	nodes                       map[int]string
	hosts                       map[int]*deployHost
	ok, skipped, retries, items int
	recap                       deployEvent
	incomplete, parallel        bool
	check                       *deployCheck
	checks                      [3]deployCheck
}

// Use the run-local ID for accounting even when two aliases share an IP.
func (s *deployState) hostLabel(id int) string {
	if target := s.targets[id]; target != "" {
		return target
	}
	return fmt.Sprintf("host #%d", id)
}

func (s *deployState) playName() string {
	if s.play >= 0 {
		return deployPlays[s.play].name
	}
	return fmt.Sprintf("PLAY %d", s.plays)
}

func (s *deployState) resetTask(now time.Time) {
	s.taskStart = now
	clear(s.waiting)
	clear(s.hosts)
	s.recent = s.recent[:0]
	s.check = nil
	s.tag = ""
	s.action = ""
	s.ok, s.skipped, s.retries, s.items = 0, 0, 0, 0
}

func (s *deployState) beginTask(e deployEvent, now time.Time) {
	s.tasks++
	if s.parallel {
		s.title = "Parallel tasks"
		return
	}
	s.resetTask(now)
	s.title = "Ansible task"
	if e.Label == "private" {
		s.title = "Protected task"
		return
	}
	if s.step >= 0 {
		s.title = deploySteps[s.step]
	}
	if slices.Contains(deployActions, e.Action) {
		s.action = e.Action
	}
	if s.play >= 0 && deployPlays[s.play].first == pgInstall {
		switch e.Name {
		case "check postgres primary ready", "recheck postgres primary ready":
			s.check = &s.checks[0]
			s.check.label = "primary"
		case "check postgres replica ready":
			s.check = &s.checks[1]
			s.check.label = "replica"
		case "check pgbouncer ready":
			s.check = &s.checks[2]
			s.check.label = "PgBouncer"
		}
	}
	for _, key := range []string{e.Name, e.Label} {
		for _, task := range deployTasks {
			if key != task.key {
				continue
			}
			s.title = task.title
			s.tag = task.key
			if s.play >= 0 {
				play := deployPlays[s.play]
				if play.first <= task.step && task.step <= play.last {
					s.step = task.step
				}
			}
			return
		}
	}
}

func (s *deployState) hostEvent(e deployEvent) {
	if s.targets[e.Host] == "" {
		s.targets[e.Host] = deployTarget(e.Target)
	}
	if node := deployTarget(e.Node); node != "" && node != s.targets[e.Host] {
		if _, err := netip.ParseAddr(node); err != nil {
			s.nodes[e.Host] = node
		}
	}
	if e.Kind == "item" {
		if s.hosts[e.Host] == nil {
			s.hosts[e.Host] = &deployHost{id: e.Host}
		}
		s.hosts[e.Host].items++
	}
}

func (s *deployState) apply(e deployEvent, now time.Time) {
	if e.Seq != s.seq+1 || s.recap.Kind != "" {
		s.incomplete = true
	}
	s.seq, s.last = e.Seq, now
	if e.Host > 0 {
		s.hostEvent(e)
	}
	if e.Position > 0 && e.Position <= s.total {
		s.position = max(s.position, e.Position)
	}
	switch e.Kind {
	case "start":
		s.title = "Reading playbook"
		s.total = e.Total
	case "play":
		s.plays++
		s.play, s.step, s.playEnd = -1, -1, e.End
		for i, play := range deployPlays {
			if play.name == e.Label {
				s.play, s.step = i, play.first
				break
			}
		}
		s.title = "Starting play"
		s.parallel = e.Parallel
		if s.parallel {
			// Interleaved results cannot be attributed to a single step.
			s.step = -1
		}
		s.resetTask(now)
	case "empty":
		s.title = "No matching hosts"
		if s.playEnd <= s.total {
			s.position = max(s.position, s.playEnd)
		}
		if s.play >= 0 {
			for i := deployPlays[s.play].first; i <= deployPlays[s.play].last; i++ {
				s.marks[i].seen = true
			}
		}
	case "task":
		s.beginTask(e, now)
	case "run", "retry":
		if _, ok := s.waiting[e.Host]; !ok {
			s.waiting[e.Host] = now
		}
		if e.Kind == "retry" {
			s.retries++
		}
	case "item":
		s.items++
		return
	case "ok", "changed", "skip", "failed", "unreachable", "ignored":
		s.result(e)
	case "recap":
		s.recap = e
		return
	default:
		s.incomplete = true
	}
	if s.step >= 0 {
		s.marks[s.step].seen = true
	}
}

func (s *deployState) result(e deployEvent) {
	if s.check != nil && e.Kind != "skip" {
		if s.check.results == nil {
			s.check.results = make(map[int]bool)
		}
		s.check.results[e.Host] = e.Kind == "ok" || e.Kind == "changed"
	}
	if start, ok := s.waiting[e.Host]; ok && len(s.recent) < maxDeployHostRows {
		s.recent = append(s.recent, deployHost{id: e.Host, result: e.Kind, duration: s.last.Sub(start)})
	}
	delete(s.waiting, e.Host)
	switch e.Kind {
	case "ok", "changed":
		s.ok++
		if s.step >= 0 {
			s.marks[s.step].ran = true
		}
	case "skip":
		s.skipped++
	default:
		// A failure can be rescued or ignored. The process and final recap
		// decide the outcome, never a single task result.
		if s.step >= 0 {
			s.marks[s.step].issue = true
		}
		s.issue = fmt.Sprintf("%s (%s)  %s / %s", s.hostLabel(e.Host), e.Kind, s.playName(), s.title)
	}
}

func (s *deployState) summary() string {
	r := s.recap
	if r.Kind == "" {
		return "No Ansible recap received. Progress unavailable."
	}
	line := fmt.Sprintf("%d hosts  ok %d  changed %d  skipped %d  failed %d  unreachable %d",
		r.Hosts, r.OK, r.Changed, r.Skipped, r.Failures, r.Unreachable)
	if r.Rescued > 0 || r.Ignored > 0 {
		line += fmt.Sprintf("  rescued %d  ignored %d", r.Rescued, r.Ignored)
	}
	if !s.incomplete {
		line += s.checkSummary()
	}
	return line
}

func (s *deployState) checkSummary() string {
	line := ""
	for _, check := range s.checks {
		if len(check.results) == 0 {
			continue
		}
		if line == "" {
			line = "\n  Playbook readiness checks"
		}
		passed := 0
		for _, ok := range check.results {
			if ok {
				passed++
			}
		}
		line += fmt.Sprintf("  %s %d/%d", check.label, passed, len(check.results))
	}
	return line
}
