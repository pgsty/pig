package sty

import (
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

// ModulePhase is the subset of a Pigsty tag tree selected for one playbook.
type ModulePhase struct {
	Tag      string
	Children []string
}

// ModuleEvent deliberately excludes task names, arguments and result bodies.
// The board accepts only tags in its plan and hosts in its direct limit.
type ModuleEvent struct {
	Seq, Task          int
	Kind, Host, Action string
	Tags               []string
	Protected          bool
}

// ModuleView uses deploy's host table, task timing, progress bar and event
// history. A module play has a variable tag tree and an independent check.
type ModuleView struct {
	*deployView
	levelRequested     int
	script, scope      string
	applying, saved    bool
	lastPhase          string
	phases             []ModulePhase
	direct             map[string]string
	ids                map[string]int
	state              map[string]deployMark
	focus, parent      string
	taskID, sequence   int
	checking, finished bool
	mu                 sync.Mutex
	stop, stopped      chan struct{}
}

func NewModuleView(out io.Writer, title, script, scope, mode string, level int, phases []ModulePhase, hosts map[string]string) *ModuleView {
	f, ok := out.(*os.File)
	if !ok {
		f = os.Stderr
		mode = "plain"
	}
	if level >= 3 {
		mode = "plain"
	}
	v := newDeployView(f, title, mode)
	v.level = min(level, deployEventWindow)
	v.out = out
	v.total = len(phases) + 1 // the final check is independent of the playbook
	v.title = "Checking scope and service state"
	m := &ModuleView{deployView: v, levelRequested: level, phases: phases, direct: hosts, script: script, scope: scope,
		ids: map[string]int{}, state: map[string]deployMark{}}
	if !v.live() {
		fmt.Fprintln(out, "PIGSTY  /  "+title)
		if scope != "" {
			fmt.Fprintln(out, "  "+scope)
		}
		if level >= deployHostTable {
			m.log("CHECK", "Scope and service state")
		}
		return m
	}
	m.stop, m.stopped = make(chan struct{}), make(chan struct{})
	m.refresh(time.Now())
	go m.watch()
	return m
}

func (m *ModuleView) watch() {
	defer close(m.stopped)
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-m.stop:
			return
		case now := <-tick.C:
			m.mu.Lock()
			m.refresh(now)
			m.mu.Unlock()
		}
	}
}

func (m *ModuleView) log(kind, detail string) {
	line := fmt.Sprintf("  %s  %-8s %s", elapsed(time.Since(m.began)), kind, detail)
	if m.live() {
		m.events.push(line)
	} else {
		fmt.Fprintln(m.out, line)
	}
}

// Prompt releases the terminal to confirmation and hidden password input.
// No background redraw may move the cursor while the prompt owns it.
func (m *ModuleView) Prompt(ask func()) {
	if m == nil || !m.live() {
		ask()
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.clearBoard()
	ask()
	m.refresh(time.Now())
}

func (m *ModuleView) clearBoard() {
	if len(m.previous) > 0 {
		m.draw([]string{""}, len(m.previous)+1)
		m.previous = nil
	}
}

func (m *ModuleView) InventorySaved() {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.saved = true
	m.log("SAVED", "Inventory updated and re-read")
}

func (m *ModuleView) Applying() {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.applying = true
	m.title = "Starting " + m.script
	m.taskStart = time.Now()
}

// Command is called with the controller's own argv, never subprocess output.
func (m *ModuleView) Command(line string) {
	if m == nil || m.levelRequested < 1 {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.live() {
		// Keep the untruncated command in terminal scrollback above the board.
		m.clearBoard()
	}
	fmt.Fprintln(m.out, line)
	if m.live() {
		m.refresh(time.Now())
	}
}

func (m *ModuleView) match(e ModuleEvent) (string, string) {
	// Dynamic includes often carry every child tag. They only dispatch
	// work. Let the included tasks light up the individual children.
	var parent, child string
	for _, p := range m.phases {
		named := slices.Contains(e.Tags, p.Tag)
		if named && e.Action == "include_tasks" {
			return p.Tag, p.Tag
		}
		for _, tag := range slices.Backward(p.Children) {
			if slices.Contains(e.Tags, tag) {
				if named {
					return p.Tag, tag
				}
				parent, child = p.Tag, tag
				break
			}
		}
		if named && parent == "" {
			parent, child = p.Tag, p.Tag
		}
	}
	return parent, child
}

func (m *ModuleView) markEvent(kind string) {
	for _, key := range []string{m.parent, m.focus} {
		if key == "" {
			continue
		}
		x := m.state[key]
		switch kind {
		case "changed", "ok":
			// Validation shares a tag with the actual reload in Pigsty.
			if key == m.focus && m.action == "command" && (key == "pg_service_reload" || key == "pgbouncer_reload") {
				continue
			}
			x.ran = true
		case "skip":
		case "ignored", "failed", "unreachable":
			x.issue = true
		default:
			continue
		}
		x.seen = true
		m.state[key] = x
	}
}

// Task titles are local constants. In particular, an Ansible task name can
// already have interpolated a username, loop item or credential.
var moduleTitles = map[string]string{
	"id":                "Check inventory identities",
	"node":              "Configure node services",
	"monitor":           "Register monitoring and logs",
	"infra":             "Configure infrastructure services",
	"repo":              "Prepare package repository",
	"postgres":          "Apply database declarations",
	"redis_instance":    "Configure Redis processes",
	"redis_node":        "Prepare Redis on the node",
	"redis-ha":          "Configure Sentinel monitoring",
	"redis-join":        "Initialize Redis Cluster",
	"redis_exporter":    "Configure Redis exporter",
	"etcd_cert":         "Rotate etcd certificates",
	"preflight":         "Validate the selected declaration",
	"pg_dbsu":           "Prepare the database system account",
	"pg_ssh":            "Exchange database account keys",
	"pg_pkg":            "Install PostgreSQL packages",
	"pg_ext":            "Install PostgreSQL extensions",
	"pg_conf":           "Distribute Patroni configuration",
	"pg_hba":            "Distribute PostgreSQL access rules",
	"pg_reload":         "Reload PostgreSQL configuration",
	"patroni_reload":    "Reload Patroni configuration",
	"pgbouncer_hba":     "Distribute PgBouncer access rules",
	"pgbouncer_reload":  "Reload PgBouncer configuration",
	"pg_service_config": "Render HAProxy services",
	"pg_service_reload": "Reload HAProxy services",
	"pg_user_validate":  "Validate role settings",
	"pg_user_create":    "Apply role settings",
	"pg_user_drop":      "Remove the declared role",
	"pg_db_create":      "Apply database settings",
	"pg_db_drop":        "Remove the declared database",
	"node_pkg_extra":    "Install requested packages",
	"nginx_config":      "Render Nginx configuration",
	"nginx_reload":      "Reload Nginx",
	"etcd_member":       "Check etcd membership",
	"etcd_leave":        "Remove the etcd member",
	"redis-id":          "Identify Redis processes",
	"redis_config":      "Render Redis configuration",
	"redis_launch":      "Start the selected Redis process",
	"redis_register":    "Update Redis monitoring",
}

func moduleTaskTitle(tag, playbook string) string {
	if tag == "" {
		return "Ansible task"
	}
	// Removal roles share many installation tags. Never label a stop or
	// clean-up task as installing or starting a service.
	if strings.Contains(playbook, "-rm.yml") {
		switch tag {
		case "id", "node-id", "pg-id", "redis-id", "etcd_leave":
		case "pg_safeguard", "redis_safeguard", "etcd_safeguard":
			return "Check removal safeguards"
		case "etcd_pause":
			return "Wait before removing etcd"
		default:
			return "Decommission · " + strings.ReplaceAll(tag, "_", " ")
		}
	}
	if title := moduleTitles[tag]; title != "" {
		return title
	}
	for _, task := range deployTasks {
		if task.key == tag {
			return task.title
		}
	}
	return strings.ReplaceAll(tag, "_", " ")
}

func (m *ModuleView) begin(e ModuleEvent, now time.Time) {
	parent, tag := m.match(e)
	if e.Task <= 0 || len(m.waiting) > 0 {
		m.incomplete = true
	}
	m.taskID = e.Task
	m.apply(deployEvent{Seq: m.seq + 1, Kind: "task", Action: e.Action}, now)
	m.tag = tag
	m.title = moduleTaskTitle(tag, m.script)
	if tag == "pg_service_reload" && m.action == "command" {
		m.title = "Check HAProxy configuration"
	}
	if tag == "pgbouncer_reload" && m.action == "command" {
		m.title = "Check PgBouncer readiness"
	}
	if e.Protected {
		m.title = "Protected task"
		m.tag, m.action = "", ""
	}
	m.parent, m.focus = parent, tag
	if m.level >= deployEventWindow {
		m.log("TASK", fmt.Sprintf("#%d  %s%s", m.tasks, m.title, m.details()))
	}
}

func (m *ModuleView) details() string {
	var suffix string
	if m.tag != "" {
		suffix += "  [" + m.tag + "]"
	}
	if m.action != "" {
		suffix += "  " + m.action
	}
	return suffix
}

func (m *ModuleView) Observe(e ModuleEvent) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if e.Seq != m.sequence+1 {
		m.incomplete = true
	}
	m.sequence = e.Seq
	now := time.Now()
	if e.Kind == "task" {
		m.begin(e, now)
		return
	}
	node, known := m.direct[e.Host]
	if !known || m.taskID == 0 || e.Task != m.taskID {
		m.incomplete = true
		return
	}
	switch e.Kind {
	case "run", "ok", "changed", "failed", "unreachable", "ignored", "skip", "retry", "item":
	default:
		m.incomplete = true
		return
	}
	if m.ids[e.Host] == 0 {
		m.ids[e.Host] = len(m.ids) + 1
	}
	id := m.ids[e.Host]
	m.apply(deployEvent{Seq: m.seq + 1, Kind: e.Kind, Host: id, Target: e.Host, Node: node}, now)
	// A task start alone does not establish that its condition matched.
	// Announce a phase once it has a host, never for unrelated meta tasks.
	if m.parent != "" && m.lastPhase != m.parent && e.Kind != "skip" && m.action != "meta" {
		m.lastPhase = m.parent
		m.log("STEP", m.parent+"  ·  "+moduleTaskTitle(m.parent, m.script))
	}
	m.markEvent(e.Kind)
	m.hostLog(e, id, now)
}

func (m *ModuleView) hostLog(e ModuleEvent, id int, now time.Time) {
	switch e.Kind {
	case "failed", "unreachable", "ignored":
		m.issue = e.Host + " (" + e.Kind + ")  " + m.title
	case "retry":
		if m.level < deployHostTable {
			return
		}
	default:
		if m.level < deployEventWindow {
			return
		}
	}
	detail := e.Host + "  " + m.title
	if e.Kind == "item" {
		detail += fmt.Sprintf("  item %d", m.hosts[id].items)
	}
	if m.levelRequested >= 2 {
		detail += fmt.Sprintf("  #%d%s", m.tasks, m.details())
	}
	if m.levelRequested >= 3 {
		detail += fmt.Sprintf("   event %d  elapsed %s", e.Seq, elapsed(now.Sub(m.taskStart)))
	}
	if m.levelRequested >= 4 {
		detail += fmt.Sprintf("  %s  pending %d", now.Format("15:04:05.000"), len(m.waiting))
	}
	m.log(strings.ToUpper(e.Kind), detail)
}

// CheckSequence includes the final event count from the receipt. A missing
// tail is invisible to pairwise sequence checks alone.
func (m *ModuleView) CheckSequence(count int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if count != m.sequence {
		m.incomplete = true
	}
}

// Missing records the absence of a required receipt even when another
// task or host succeeded under the same tag.
func (m *ModuleView) Missing(host, tag string) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.direct[host]; !ok {
		return
	}
	for _, phase := range m.phases {
		if phase.Tag != tag && !slices.Contains(phase.Children, tag) {
			continue
		}
		for _, id := range []string{tag, phase.Tag} {
			m.state[id] = deployMark{seen: true, issue: true}
		}
		m.issue = host + "  /  " + tag + "  ·  required task did not complete"
		return
	}
}

func (m *ModuleView) Verify(check string) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.tasks == 0 || len(m.waiting) != 0 {
		m.incomplete = true
	}
	m.checking = true
	m.resetTask(time.Now())
	m.last = m.taskStart
	m.title, m.tag, m.focus, m.parent = strings.TrimPrefix(check, "verify "), "verify", "verify", "verify"
	if m.level >= deployHostTable {
		m.log("VERIFY", m.title)
	}
	if m.live() {
		m.refresh(time.Now())
	}
}

// Advance leaves a single receipt for a completed play in a longer run.
// Always retain the final board, any problem, and verbose detail.
func (m *ModuleView) Advance()            { m.finish(true, true) }
func (m *ModuleView) Finish(success bool) { m.finish(success, false) }

func (m *ModuleView) finish(success, more bool) {
	if m == nil {
		return
	}
	if m.live() {
		close(m.stop)
		<-m.stopped
	}
	success = success && m.checking
	m.finished, m.success = true, success
	if m.checking {
		m.state["verify"] = deployMark{seen: true, ran: success, issue: !success}
	}
	if m.live() {
		if more && success && !m.incomplete && m.level < deployEventWindow {
			m.clearBoard()
			fmt.Fprintf(m.out, "  ✓ %s  ·  %s  ·  verified in %s\n", m.playbook, m.scope, elapsed(time.Since(m.began)))
			return
		}
		if !m.applying && m.tasks == 0 {
			m.clearBoard()
			return
		}
		m.refresh(time.Now())
		fmt.Fprintln(m.out)
	}
	if !m.applying && m.tasks == 0 && !m.checking {
		return
	}
	outcome := "! stopped"
	if success {
		outcome = "✓ verified"
	}
	if !success || m.level >= deployEventWindow {
		fmt.Fprintf(m.out, "  %s  %s  ·  %d tasks observed\n", outcome, elapsed(time.Since(m.began)), m.tasks)
	}
	if m.incomplete {
		fmt.Fprintln(m.out, "  ? Incomplete task events. Use the step receipt and verification result.")
	}
}

func (m *ModuleView) symbol(tag string) (string, string) {
	x := m.state[tag]
	switch {
	case x.issue:
		return "!", "1;31"
	case !m.finished && (tag == m.focus || tag == m.parent):
		return "▶", "1;36"
	case m.finished && !m.success && (tag == m.focus || tag == m.parent):
		return "?", "33"
	case !x.seen:
		return "·", "2"
	case m.incomplete && tag != "verify":
		return "?", "33"
	case x.ran:
		return "✓", "32"
	default:
		return "–", "2"
	}
}

func (m *ModuleView) phaseLines(width int) []string {
	var rows []string
	for i, p := range m.phases {
		sign, style := m.symbol(p.Tag)
		prefix := fmt.Sprintf("%02d %s %s", i+1, sign, p.Tag)
		line := m.paint(style, fit(prefix, min(24, width)))
		used := min(24, width)
		if m.level == deployOverview {
			rows = append(rows, line)
			continue
		}
		for _, tag := range p.Children {
			n := len(tag) + 4
			if used+n > width {
				rows = append(rows, line)
				used = min(5, width)
				line = strings.Repeat(" ", used)
			}
			s, c := m.symbol(tag)
			line += m.paint(c, fit(s+" "+tag, min(n, width-used)))
			used += n
		}
		rows = append(rows, line)
	}
	return rows
}

// Reserve rows for the running task and host table. Center a long tree on
// the active tag, including when a child wraps onto the following line.
func (m *ModuleView) boardWindow(width, height int) []string {
	board := m.phaseLines(width)
	reserve := 4
	if m.level >= deployHostTable && !m.checking {
		reserve += min(1+len(m.direct), max(2, height/3))
	}
	if m.level >= deployEventWindow {
		reserve += 3
	}
	if m.finished {
		reserve = 1
	}
	space := max(1, height-reserve)
	if len(board) <= space {
		return board
	}
	first := 0
	for i, row := range board {
		if strings.Contains(row, "▶") || strings.Contains(row, "!") {
			first = min(max(0, i-space/2), len(board)-space)
		}
	}
	return board[first : first+space]
}

func (m *ModuleView) scopeLines(width int) []string {
	if m.scope == "" {
		return nil
	}
	line := m.scope
	if m.saved {
		line = "✓ Inventory saved   " + line
	}
	if len(line) <= width {
		return []string{line}
	}
	direct, delegate, ok := strings.Cut(line, "    Delegate   ")
	lines := []string{fit(direct, width)}
	if ok {
		lines = append(lines, fit("Delegate   "+delegate, width))
	}
	return lines
}

func (m *ModuleView) moduleFrame(width, height int, now time.Time) []string {
	if width < 36 || height < 7 {
		return []string{fit(elapsed(now.Sub(m.began))+"  "+m.title, width)}
	}
	done := 0
	for _, p := range m.phases {
		if m.state[p.Tag].seen && p.Tag != m.parent {
			done++
		}
	}
	m.position = max(m.position, done)
	clock := elapsed(now.Sub(m.began))
	if width >= 76 {
		clock = "Started " + m.began.Format("15:04:05") + "   Elapsed " + clock
	}
	head := "PIGSTY  /  " + m.playbook
	lines := []string{m.paint("1", fit(head, width-len(clock)-1)+" "+clock)}
	lines = append(lines, m.scopeLines(width)...)
	lines = append(lines, m.progress(width, m.finished))
	lines = append(lines, m.boardWindow(width, height-len(lines))...)
	lines = m.activityLines(lines, width, height, now)
	if !m.finished && m.level >= deployEventWindow && len(lines)+1 < height && len(m.events) > 0 {
		lines = m.tailLines(lines, width, height)
	}
	return lines[:min(len(lines), height)]
}

func (m *ModuleView) activityLines(lines []string, width, height int, now time.Time) []string {
	switch {
	case m.checking:
		sign, style := m.symbol("verify")
		return append(lines, m.paint(style, fit(sign+" verify   "+m.title, width)))
	case m.finished:
		if m.issue != "" {
			return append(lines, m.paint("1;31", fit("! "+m.issue, width)))
		}
		return lines
	case m.tasks == 0:
		return append(lines, m.paint("1;36", fit("▶ "+m.title+"  ·  "+elapsed(now.Sub(m.taskStart)), width)))
	default:
		return m.statusLines(lines, width, height, now)
	}
}

func (m *ModuleView) refresh(now time.Time) {
	size, err := unix.IoctlGetWinsize(int(m.terminal.Fd()), unix.TIOCGWINSZ)
	if err != nil {
		return
	}
	w, h := int(size.Col), int(size.Row)
	if w == 0 || h == 0 {
		w, h = 80, 24
	}
	m.draw(m.moduleFrame(w-1, h, now), h)
}
