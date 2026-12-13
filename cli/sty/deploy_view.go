package sty

import (
	"fmt"
	"io"
	"os"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/sys/unix"
)

type deployView struct {
	deployState
	out         io.Writer
	terminal    *os.File
	playbook    string
	color       bool
	previous    []string
	level       int
	lastStep    int
	events      deployTail
	transcript  *deployTranscript
	repo        *repoMonitor
	success     bool
	interrupted bool
}

func newDeployView(out *os.File, playbook, mode string) *deployView {
	now := time.Now()
	v := &deployView{
		deployState: deployState{
			began: now, last: now, taskStart: now, play: -1, step: -1, title: "Starting Ansible",
			targets: make(map[int]string), nodes: make(map[int]string), direct: make(map[int]bool),
			reached: make(map[string]bool), waiting: make(map[int]time.Time), hosts: make(map[int]*deployHost),
		},
		out: out, playbook: playbook, lastStep: -1,
	}
	_, stdoutErr := unix.IoctlGetWinsize(int(os.Stdout.Fd()), unix.TIOCGWINSZ)
	autoTTY := stdoutErr == nil && os.Getenv("CI") == "" && os.Getenv("PIG_NON_INTERACTIVE") == ""
	if mode != "plain" && os.Getenv("TERM") != "dumb" && (mode == "tui" || autoTTY) {
		if _, err := unix.IoctlGetWinsize(int(out.Fd()), unix.TIOCGWINSZ); err == nil {
			v.terminal = out
			v.color = os.Getenv("NO_COLOR") == ""
		}
	}
	return v
}

func elapsed(d time.Duration) string {
	secs := max(0, int(d.Seconds()))
	if secs >= 3600 {
		return fmt.Sprintf("%d:%02d:%02d", secs/3600, secs/60%60, secs%60)
	}
	return fmt.Sprintf("%02d:%02d", secs/60, secs%60)
}

func deployCount(n int, name string) string {
	if n != 1 {
		name += "s"
	}
	return fmt.Sprintf("%d %s", n, name)
}

func (v *deployView) live() bool {
	return v.terminal != nil && v.level >= deployOverview
}

func (v *deployView) observe(e deployEvent, now time.Time) {
	v.apply(e, now)
	if v.level <= deployRecapOnly || v.level >= deployNativeWindow || v.terminal != nil && v.level != deployEventWindow {
		return
	}
	// Normal progress uses validated host labels and omits native result bodies.
	label := v.eventLabel(e)
	if label == "" {
		return
	}
	line := fmt.Sprintf("  %s  %s", elapsed(now.Sub(v.began)), label)
	if v.terminal != nil {
		v.events.push(line)
	} else {
		fmt.Fprintln(v.out, line)
	}
}

func (v *deployView) eventLabel(e deployEvent) string {
	switch e.Kind {
	case "play":
		v.lastStep = -1
		return "PLAY     " + v.playName()
	case "empty":
		return v.playName() + " / skipped (no hosts)"
	case "task":
		if v.level == deployOverview {
			if v.step < 0 || v.lastStep == v.step {
				return ""
			}
			v.lastStep = v.step
			return "STEP     " + deploySteps[v.step]
		}
		task := fmt.Sprintf("TASK     #%d  %s", v.tasks, v.taskLabel())
		if v.tag != "" {
			task += "  [" + v.tag + "]"
		}
		if v.action != "" {
			task += "  · " + v.action
		}
		return task
	case "failed", "unreachable", "ignored":
		return "!        " + v.issue
	case "run", "item", "ok", "skip", "changed", "retry":
		if v.level == deployEventWindow || v.level == deployHostTable && (e.Kind == "changed" || e.Kind == "retry") {
			return v.hostEventLabel(e)
		}
	}
	return ""
}

func (v *deployView) hostEventLabel(e deployEvent) string {
	detail := v.taskLabel()
	// Snapshot the validated message now. The next loop result will reuse
	// this host's slot, but earlier items must keep their own details.
	if h := v.hosts[e.Host]; h != nil && !v.parallel {
		switch {
		case v.level == deployEventWindow && (h.message != "" || h.items > 0 || h.retries > 0):
			detail = v.hostMessage(h, 0)
		case e.Kind == "retry":
			detail += fmt.Sprintf(" (retry %d)", h.retries)
		}
	}
	return fmt.Sprintf("%-8s %-15s  %s", strings.ToUpper(e.Kind), v.hostLabel(e.Host), detail)
}

func (v *deployView) paint(style, text string) string {
	if !v.color {
		return text
	}
	return "\x1b[" + style + "m" + text + "\x1b[0m"
}

func (v *deployView) mark(i int, final bool) (symbol, style string) {
	m := v.marks[i]
	switch {
	case i == v.step && !final:
		return "▶", "1;36"
	case !m.seen:
		return "·", "2"
	case m.issue:
		return "!", "33"
	case v.incomplete || final && (v.recap.Kind == "" || i == v.step && !v.success):
		return "?", "33"
	case m.ran:
		return "✓", "32"
	default:
		return "–", "2"
	}
}

// Clip before adding ANSI escapes. Task and item names can contain wide
// letters, while the board uses single-cell marks and box drawing glyphs.
func fit(s string, width int) string {
	if width <= 0 {
		return ""
	}
	used, last, before := 0, 0, 0
	for i, r := range s {
		if used < width {
			last, before = i, used
		}
		used++
		if r >= 0x1100 && (unicode.IsLetter(r) || unicode.IsNumber(r)) {
			used++
		}
		if used > width {
			return s[:last] + "…" + strings.Repeat(" ", width-before-1)
		}
	}
	return s + strings.Repeat(" ", width-used)
}

func (v *deployView) board(width, cols int, final bool) []string {
	cell := width / cols
	var lines []string
	for start := 0; start < len(deployColumns); start += cols {
		var group [stepsPerColumn + 2]string
		for c := start; c < start+cols; c++ {
			base := stepsPerColumn * c
			style := "1"
			if !final && v.step >= base && v.step < base+stepsPerColumn {
				style = "1;36"
			}
			group[0] += v.paint(style, fit(fmt.Sprintf("%02d %s", c+1, deployColumns[c]), cell))
			for row := 0; row < stepsPerColumn; row++ {
				i := base + row
				symbol, tint := v.mark(i, final)
				part := (cell-2)*(row+1)/stepsPerColumn - (cell-2)*row/stepsPerColumn
				stroke := "━"
				if symbol == "·" || symbol == "–" {
					stroke = "┄"
				}
				group[1] += v.paint(tint, strings.Repeat(stroke, part-1)) + " "
				group[2+row] += v.paint(tint, fit(symbol+" "+deploySteps[i], cell-1)) + " "
			}
			group[1] += "  "
		}
		lines = append(lines, group[:]...)
	}
	return lines
}

// On a narrow screen keep the active step and a row of marks per phase,
// leaving space for the current task and its hosts.
func (v *deployView) compactBoard(width int) []string {
	var rows []string
	for c, label := range deployColumns {
		line := fit(label, 12)
		for row := range stepsPerColumn {
			mark, style := v.mark(c*stepsPerColumn+row, false)
			line += v.paint(style, mark) + " "
		}
		if v.step >= 0 && v.step/stepsPerColumn == c {
			line += v.paint("36", fit(deploySteps[v.step], width-24))
		}
		rows = append(rows, line)
	}
	return rows
}

func (v *deployView) activity(now time.Time, width int) string {
	detail := fmt.Sprintf("ok %d   skipped %d", v.ok, v.skipped)
	if v.retries > 0 {
		detail += fmt.Sprintf("   retries %d", v.retries)
	}
	if v.items > 0 {
		detail += fmt.Sprintf("   items %d", v.items)
	}
	if v.level == deployOverview {
		return fmt.Sprintf("hosts %d   %s", len(v.rows), detail)
	}
	var oldest time.Time
	var id int
	for host, since := range v.waiting {
		if oldest.IsZero() || since.Before(oldest) || since.Equal(oldest) && host < id {
			id, oldest = host, since
		}
	}
	if id != 0 {
		longest := fmt.Sprintf("longest %s  %s", v.hostLabel(id), elapsed(now.Sub(oldest)))
		if len(detail)+len(longest)+6 > width {
			return fmt.Sprintf("pending %d   %s", len(v.waiting), longest)
		}
		detail += "   " + longest
	}
	return detail
}

// The last column gets the remaining width. Reserve enough space for every
// status before the first result arrives so a change never shifts the module.
func (v *deployView) hostRows(width, limit int, now time.Time) []string {
	if v.level < deployHostTable || limit < 2 || len(v.rows) == 0 || v.parallel {
		return nil
	}
	ip, node := 2, 0
	for _, h := range v.rows {
		ip = max(ip, len(v.hostLabel(h.id)))
		if name := v.nodes[h.id]; name != "" {
			node = max(node, len("Nodename"), len(name))
		}
	}
	ip = min(ip, max(15, width/3))
	module := max(len("Module"), len(v.action))
	gap := "  "
	if width < 90 {
		gap = " "
	}
	// Keep the address and state readable on a small terminal.
	const state = 11
	if ip+state+module+3*len(gap)+10 > width {
		module = 0
	}
	if ip+node+state+module+4*len(gap)+14 > width {
		node = 0
	}
	cell := func(s string, n int) string {
		if n == 0 {
			return ""
		}
		return fit(s, n) + gap
	}
	prefix := cell("IP", ip) + cell("Nodename", node) + cell("Status", state) + cell("Module", module)
	space := width - len(prefix)
	rows := []string{v.paint("2", prefix+fit("Message", space))}
	n := min(len(v.rows), limit-1)
	if n < len(v.rows) {
		n--
	}
	for _, h := range v.rows[:n] {
		style := "31"
		switch h.result {
		case "ok":
			style = "32"
		case "skip":
			style = "2"
		case "running":
			style = "36"
		case "changed", "ignored", "retry":
			style = "33"
		}
		line := cell(v.hostLabel(h.id), ip) + cell(v.nodes[h.id], node) +
			v.paint(style, cell(strings.ToUpper(h.result), state)) + cell(v.action, module)
		rows = append(rows, line+fit(v.hostMessage(h, space), space))
	}
	if n < len(v.rows) && len(rows) < limit {
		rows = append(rows, v.paint("2", fit(fmt.Sprintf("… %d more hosts   %s", len(v.rows)-n, v.activity(now, width)), width)))
	}
	return rows
}

func (v *deployView) hostMessage(h *deployHost, space int) string {
	var parts []string
	if h.size != nil {
		usage := h.size.text()
		if space > 0 && h.item == "" && h.items > 0 && h.result == "running" && space < len(usage)+3+utf8.RuneCountInString(h.message) {
			return fmt.Sprintf("item %d · %s", h.items, usage)
		}
		parts = append(parts, usage)
	}
	if h.item != "" {
		parts = append(parts, h.item)
	}
	if h.items > 0 && h.result != "running" {
		parts = append(parts, deployCount(h.items, "item"))
	}
	if h.retries > 0 {
		parts = append(parts, fmt.Sprintf("retry %d", h.retries))
	}
	if h.message != "" {
		parts = append(parts, h.message)
	}
	if len(parts) > 0 {
		return strings.Join(parts, " · ")
	}
	switch h.result {
	case "running":
		return v.runningMessage()
	case "ok":
		return "No changes"
	case "changed":
		return "Updated"
	case "skip":
		return "Skipped"
	case "unreachable":
		return "Could not reach host"
	case "ignored":
		return "Error ignored"
	default:
		return "Task failed"
	}
}

func (v *deployView) runningMessage() string {
	if v.download {
		return "Downloading packages…"
	}
	switch v.action {
	case "package", "apt", "dnf", "yum":
		return "Managing packages…"
	case "command", "shell", "raw", "script":
		return "Running command…"
	case "wait_for", "uri":
		return "Waiting for response…"
	case "copy", "template", "synchronize":
		return "Updating files…"
	default:
		return "Waiting for result…"
	}
}

// The numerator is a position in the static plan, not a count of hosts,
// dynamically included tasks, or seconds remaining.
func (v *deployView) progress(width int, final bool) string {
	if v.total <= 0 || v.incomplete || v.parallel || v.plays > 0 && v.playEnd == 0 {
		return v.paint("2", fit(fmt.Sprintf("Task %d   plan unavailable", v.tasks), width))
	}
	position := v.position
	pct := min(99, 100*position/v.total)
	if final && v.success {
		position, pct = v.total, 100
	}
	left := fmt.Sprintf("Plan %d/%d  ", position, v.total)
	right := fmt.Sprintf("  %3d%%", pct)
	n := width - len(left) - len(right)
	if n < 4 {
		return fit(left+right, width)
	}
	done := pct * n / 100
	return left + v.paint("32", strings.Repeat("━", done)) + v.paint("2", strings.Repeat("─", n-done)) + right
}

func (v *deployView) frame(width, height int, now time.Time, final bool) []string {
	head := "PIGSTY  /  " + v.playbook
	if final {
		head += "  /  recap"
	}
	clock := elapsed(now.Sub(v.began))
	if height < 5 || width < 36 {
		return []string{v.paint("36", fit(clock+"  "+v.taskLabel(), width))}
	}
	start := v.began.Format("15:04:05")
	if width >= 60 {
		clock = "Started " + start + "   Elapsed " + clock
	} else {
		clock = start + "  " + clock
	}
	header := v.paint("1", fit(head, width-len(clock)-1)+" "+clock)
	lines := []string{header, v.progress(width, final)}
	// Shrink the overview before hiding any hosts. Within a task, the number
	// of outstanding replies, retries and loop items never controls layout.
	reserve := 0
	if !final {
		reserve = 5 // framed status, task title and table header or summary
		if v.level >= deployHostTable && !v.parallel {
			reserve += len(v.rows)
		}
	}
	available := height - len(lines) - reserve
	switch {
	case width >= 76 && available >= 8:
		lines = append(lines, v.board(width, 4, final)...)
	case width >= 40 && available >= 16 && final:
		lines = append(lines, v.board(width, 2, final)...)
	case available >= 4 && !final:
		lines = append(lines, v.compactBoard(width)...)
	}
	if !final {
		lines = v.statusLines(lines, width, height, now)
	}
	// History uses leftover space. Enabling it must never displace a host
	// or collapse a board that fit at the default level.
	if v.level >= deployEventWindow && (!final || !v.success) && len(lines)+1 < height {
		lines = v.tailLines(lines, width, height)
	}
	return lines
}

func (v *deployView) taskHeading(width int) string {
	focus := v.taskLabel()
	if v.plays > 0 {
		focus = v.playName() + "  /  " + focus
	}
	if v.tag != "" && width >= len(v.tag)+22 {
		tag := "[" + v.tag + "]"
		return v.paint("1;36", fit(focus, width-len(tag)-2)) + "  " + v.paint("36", tag)
	}
	return v.paint("1;36", fit(focus, width))
}

func (v *deployView) statusLines(lines []string, width, height int, now time.Time) []string {
	rule := v.paint("2", strings.Repeat("─", width))
	if height-len(lines) >= 6 || len(v.rows) == 0 && height-len(lines) >= 4 {
		lines = append(lines, rule)
	}
	lines = append(lines, v.paint("2", fit(v.taskStatus(now, width), width)))
	if height-len(lines) >= 4 || len(v.rows) == 0 {
		lines = append(lines, rule)
	}
	lines = append(lines, v.taskHeading(width))
	rows := v.hostRows(width, height-len(lines), now)
	if len(rows) > 0 {
		lines = append(lines, rows...)
	} else if len(lines) < height && (v.level == deployOverview || v.parallel || len(v.rows) > 0) {
		lines = append(lines, fit(v.activity(now, width), width))
	}
	if v.issue != "" && len(lines) < height {
		lines = append(lines, v.paint("33", fit("!  "+v.issue, width)))
	}
	return lines
}

func (v *deployView) tailLines(lines []string, width, height int) []string {
	title, tail := " Events ", v.events
	if v.level == deployNativeWindow {
		title = " Ansible output "
		tail = v.transcript.lines()
	}
	lines = append(lines, v.paint("2", title+strings.Repeat("─", width-len(title))))
	count := min(deployTailRows, height-len(lines))
	for _, line := range tail[max(0, len(tail)-count):] {
		if v.level == deployNativeWindow {
			lines = append(lines, clipNative(line, width))
		} else {
			lines = append(lines, v.eventLine(line, width))
		}
	}
	return lines
}

func (v *deployView) eventLine(line string, width int) string {
	// Split the timestamp and event kind before adding colors.
	line = strings.TrimRight(fit(line, width), " ")
	clock, rest, ok := strings.Cut(strings.TrimPrefix(line, "  "), "  ")
	if !ok {
		return line
	}
	kind, detail, _ := strings.Cut(rest, " ")
	style := "36"
	switch kind {
	case "PLAY":
		style = "1;35"
	case "!", "RETRY":
		style = "1;31"
	case "CHANGED":
		style = "33"
	case "OK":
		style = "32"
	case "SKIP", "RUN", "ITEM":
		style = "2"
	}
	return v.paint("2", "  "+clock+"  ") + v.paint(style, kind) + " " + detail
}

func (v *deployView) taskStatus(now time.Time, width int) string {
	switch {
	case v.interrupted:
		return "Interrupt requested. Waiting for Ansible to stop."
	case v.incomplete:
		return "Event stream incomplete. Waiting for Ansible recap."
	case v.seq == 0:
		return "Waiting for Ansible events   Ctrl+C interrupt"
	case width < 60:
		return fmt.Sprintf("Task %d  %s  pending %d  last %s ago", v.tasks, elapsed(now.Sub(v.taskStart)), len(v.waiting), elapsed(now.Sub(v.last)))
	}
	status := fmt.Sprintf("Task %d   elapsed %s   pending %d   last event %s ago",
		v.tasks, elapsed(now.Sub(v.taskStart)), len(v.waiting), elapsed(now.Sub(v.last)))
	if width >= len(status)+len("   Ctrl+C interrupt") {
		status += "   Ctrl+C interrupt"
	}
	return status
}

func (v *deployView) redraw(now time.Time, final bool) {
	size, err := unix.IoctlGetWinsize(int(v.terminal.Fd()), unix.TIOCGWINSZ)
	if err != nil {
		return
	}
	width, height := int(size.Col), int(size.Row)
	if width == 0 || height == 0 {
		width, height = 80, 24
	}
	if v.live() && v.transcript != nil && v.transcript.file != nil {
		// Keep even a wrapped log path on screen when a large batch arrives.
		logRows := (len("  Ansible log: "+v.transcript.file.Name()) + width - 1) / width
		height = max(1, height-logRows)
	}
	width-- // leave only the wrap column unused
	lines := v.frame(width, height, now, final)
	v.draw(lines, height)
}

// Leave unchanged lines alone, including the static log link printed before
// this region. Erase only obsolete rows when the next task has fewer hosts.
func (v *deployView) draw(lines []string, height int) {
	old := v.previous
	if len(old) > height {
		old = old[len(old)-height:]
	}
	var out strings.Builder
	cursor := max(0, len(old)-1)
	move := func(row int) {
		if row < cursor {
			fmt.Fprintf(&out, "\x1b[%dA", cursor-row)
		} else if row > cursor {
			// Only allocate lines when the frame grows. Cursor motion inside
			// the retained region must not add newlines to scrollback.
			if down := min(row, len(old)-1) - cursor; down > 0 {
				fmt.Fprintf(&out, "\x1b[%dB", down)
				cursor += down
			}
			out.WriteString(strings.Repeat("\n", row-cursor))
		}
		out.WriteByte('\r')
		cursor = row
	}
	for i := range max(len(old), len(lines)) {
		if i < len(old) && i < len(lines) && old[i] == lines[i] {
			continue
		}
		move(i)
		out.WriteString("\x1b[2K")
		if i < len(lines) {
			out.WriteString(lines[i])
		}
	}
	if out.Len() > 0 {
		move(len(lines) - 1)
		fmt.Fprint(v.out, out.String())
	}
	v.previous = lines
}

func (v *deployView) finish(now time.Time, err error) {
	v.success = err == nil && !v.interrupted && v.recap.Kind == "recap" && !v.incomplete && v.recap.Hosts > 0 && v.recap.Failures+v.recap.Unreachable == 0
	if v.level == deployErrorsOnly && err == nil {
		return
	}
	if v.live() {
		v.redraw(now, true)
		fmt.Fprintln(v.out)
	}
	status := v.paint("32", "✓ Ansible finished")
	if v.interrupted {
		status = v.paint("33", "! Deployment interrupted")
	} else if !v.incomplete && v.recap.Kind == "recap" && v.recap.Hosts == 0 {
		status = v.paint("31", "✗ No hosts processed. Check the playbook and pig inv desc.")
	} else if err != nil {
		status = v.paint("31", "✗ Ansible failed")
	} else if !v.success {
		status = v.paint("33", "! Ansible exited 0")
	}
	if v.level == deployErrorsOnly {
		fmt.Fprintln(v.out, status)
	} else {
		fmt.Fprintf(v.out, "%s  %s", status, elapsed(now.Sub(v.began)))
		if v.tasks > 0 {
			fmt.Fprintf(v.out, "  %s observed", deployCount(v.tasks, "task"))
		}
		fmt.Fprintf(v.out, "\n  %s\n", v.summary())
		if v.incomplete {
			fmt.Fprintln(v.out, "  Event stream incomplete. Milestones may be missing.")
		}
	}
	if err != nil && !v.interrupted {
		if v.issue != "" {
			fmt.Fprintln(v.out, "  Last issue:", v.issue)
		}
		if v.transcript == nil || v.transcript.file == nil {
			fmt.Fprintln(v.out, "  No transcript saved. Running deploy again changes the targets.")
		}
	}
}
