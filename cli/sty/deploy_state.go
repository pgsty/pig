package sty

import (
	"encoding/json"
	"fmt"
	"time"
)

// The order is display order, not a denominator or an execution plan.
// Tags refine the last play. They never advance an unrelated or unknown play.
var deployPlays = [...]string{
	"IDENTITY", "CA", "REPO", "NODE INIT", "INFRA INIT", "NODE MONITOR",
	"ETCD INIT", "VAULT INIT", "MINIO INIT", "PGSQL INIT",
}

const pgStart = 9

// More specific tags precede inherited tags. Only these literal keys travel
// across the callback pipe. Titles are owned by PIG, never rendered templates.
var deployTasks = []struct {
	key, title string
	pgOffset   int
}{
	{"node-id", "Identify nodes", 0},
	{"pg-id", "Identify PostgreSQL instances", 0},
	{"repo_check", "Check local repository", 0},
	{"repo_pkg", "Download repository packages", 0},
	{"repo_create", "Build repository index", 0},
	{"repo_build", "Prepare software repository", 0},
	{"node_repo", "Configure package sources", 0},
	{"node_pkg", "Install system packages", 0},
	{"node_admin", "Set up administrators", 0},
	{"haproxy", "Configure HAProxy", 0},
	{"infra_pkg", "Install infrastructure packages", 0},
	{"dns", "Configure DNS", 0},
	{"nginx", "Configure Nginx", 0},
	{"victoria", "Start VictoriaMetrics", 0},
	{"grafana", "Provision Grafana", 0},
	{"node_exporter", "Start node exporter", 0},
	{"vector", "Configure Vector", 0},
	{"etcd_launch", "Start etcd", 0},
	{"pg_install", "Install PostgreSQL", 0},
	{"pg_config", "Configure PostgreSQL", 0},
	{"pg_cert", "Issue database certificates", 0},
	{"pg_primary", "Start primary", 0},
	{"pg_init", "Initialize primary", 0},
	{"pg_replica", "Start replicas", 0},
	{"pg_bootstrap", "Bootstrap PostgreSQL", 0},
	{"pg_user", "Provision users", 1},
	{"pg_db", "Provision databases", 1},
	{"pg_provision", "Provision databases", 1},
	{"pg_backup", "Initialize backups", 1},
	{"pg_crontab", "Schedule maintenance", 1},
	{"pgbouncer", "Start PgBouncer", 2},
	{"pg_service", "Configure database services", 2},
	{"pg_access", "Configure client access", 2},
	{"pg_done", "Finish database setup", 2},
	{"pg_exporter", "Start PostgreSQL exporter", 2},
	{"pg_register", "Register database monitoring", 2},
	{"wait for postgres primary", "Wait for primary port", 0},
	{"check postgres primary ready", "Check primary readiness", 0},
	{"recheck postgres primary ready", "Recheck primary readiness", 0},
	{"wait for postgres replica", "Wait for replica port", 0},
	{"check postgres replica ready", "Check replica readiness", 0},
	{"check pgbouncer ready", "Check PgBouncer readiness", 2},
	{"wait for pg_exporter online", "Wait for pg_exporter", 2},
	{"wait for grafana service online", "Wait for Grafana", 0},
	{"wait for vmetrics service online", "Wait for VictoriaMetrics", 0},
	{"wait for nginx service", "Wait for Nginx", 0},
	{"wait for vault member unsealed", "Wait for Vault unseal", 0},
	{"check minio health status", "Check MinIO health", 0},
	{"wait for etcd server online", "Wait for etcd", 0},
	{"download repo packages", "Download repository packages", 0},
}

func deployLabels() string {
	labels := make([]string, 0, len(deployTasks)+len(deployPlays))
	for _, task := range deployTasks {
		labels = append(labels, task.key)
	}
	labels = append(labels, deployPlays[:]...)
	data, _ := json.Marshal(labels)
	return string(data)
}

type deployEvent struct {
	Seq, Host                               int
	Kind, Label, Name                       string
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
}

// Only count readiness tasks observed in this run. A recheck replaces the
// previous observation for that host. There is no extra connection or probe.
type deployCheck struct {
	label   string
	results map[int]bool
}

type deployState struct {
	began, last, taskStart time.Time
	seq, plays, tasks      int
	play, step             int // -1 for unrecognized plays
	title, issue           string
	marks                  [len(deploySteps)]deployMark
	waiting                map[int]time.Time
	recent                 []deployHost
	ok, skipped, retries   int
	recap                  deployEvent
	incomplete, parallel   bool
	check                  *deployCheck
	checks                 [3]deployCheck
}

func (s *deployState) playName() string {
	if s.play >= 0 {
		return deployPlays[s.play]
	}
	return fmt.Sprintf("PLAY %d", s.plays)
}

func (s *deployState) resetTask(now time.Time) {
	s.taskStart = now
	clear(s.waiting)
	s.recent = s.recent[:0]
	s.check = nil
	s.ok, s.skipped, s.retries = 0, 0, 0
}

func (s *deployState) beginTask(e deployEvent, now time.Time) {
	s.tasks++
	if s.parallel {
		s.title = "Parallel tasks"
		return
	}
	s.resetTask(now)
	s.title = fmt.Sprintf("Task %d", s.tasks)
	if e.Label == "private" {
		s.title = "Protected task"
		return
	}
	if s.play == pgStart {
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
			if s.play == pgStart {
				s.step = pgStart + task.pgOffset
			}
			return
		}
	}
}

func (s *deployState) apply(e deployEvent, now time.Time) {
	if e.Seq != s.seq+1 || s.recap.Kind != "" {
		s.incomplete = true
	}
	s.seq, s.last = e.Seq, now
	switch e.Kind {
	case "start":
		s.title = "Reading playbook"
	case "play":
		s.plays++
		s.play = -1
		for i, name := range deployPlays {
			if name == e.Label {
				s.play = i
				break
			}
		}
		s.step = s.play
		s.title = "Starting play"
		s.parallel = e.Parallel
		s.resetTask(now)
	case "empty":
		s.title = "No matching hosts"
	case "task":
		s.beginTask(e, now)
	case "run", "retry":
		if _, ok := s.waiting[e.Host]; !ok {
			s.waiting[e.Host] = now
		}
		if e.Kind == "retry" {
			s.retries++
		}
	case "ok", "skip", "failed", "unreachable", "ignored":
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
		s.check.results[e.Host] = e.Kind == "ok"
	}
	if start, ok := s.waiting[e.Host]; ok && len(s.recent) < 3 {
		s.recent = append(s.recent, deployHost{e.Host, e.Kind, s.last.Sub(start)})
	}
	delete(s.waiting, e.Host)
	switch e.Kind {
	case "ok":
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
		s.issue = fmt.Sprintf("%s / %s / host #%d (%s)", s.playName(), s.title, e.Host, e.Kind)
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
