package sty

import (
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"time"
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
	events      deployTail
	transcript  *deployTranscript
	success     bool
	interrupted bool
}

func newDeployView(out *os.File, playbook, mode string) *deployView {
	now := time.Now()
	v := &deployView{
		deployState: deployState{began: now, last: now, taskStart: now, play: -1, step: -1,
			title: "Starting Ansible", targets: make(map[int]string), nodes: make(map[int]string), hosts: make(map[int]*deployHost), waiting: make(map[int]time.Time)},
		out: out, playbook: playbook,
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

func (v *deployView) live() bool {
	return v.terminal != nil && v.level >= deployOverview
}

func (v *deployView) observe(e deployEvent, now time.Time) {
	oldStep := v.step
	v.apply(e, now)
	if v.level <= -2 || v.level == 2 {
		return
	}
	// Normal progress uses validated host labels and omits native result bodies.
	if v.level == -1 && e.Kind == "task" && oldStep == v.step {
		return
	}
	label := v.eventLabel(e)
	if label == "" {
		return
	}
	line := fmt.Sprintf("  %s  %s", elapsed(now.Sub(v.began)), label)
	if v.terminal != nil {
		if v.level >= 0 {
			v.events.push(line)
		}
	} else {
		fmt.Fprintln(v.out, line)
	}
}

func (v *deployView) eventLabel(e deployEvent) string {
	switch e.Kind {
	case "play":
		return "PLAY     " + v.playName()
	case "empty":
		return v.playName() + " / skipped (no hosts)"
	case "task":
		if v.level < 0 && v.step >= 0 {
			return "STEP     " + deploySteps[v.step]
		}
		task := fmt.Sprintf("TASK     #%d  %s", v.tasks, v.title)
		if v.tag != "" && !strings.Contains(v.tag, " ") {
			task += "  [" + v.tag + "]"
		}
		if v.action != "" {
			task += "  · " + v.action
		}
		return task
	case "failed", "unreachable", "ignored":
		return "!        " + v.issue
	case "retry":
		return fmt.Sprintf("RETRY    %-15s  %s  (%d)", v.hostLabel(e.Host), v.title, v.retries)
	case "run", "item", "ok", "skip", "changed":
		if v.level > 0 || v.level == 0 && e.Kind == "changed" {
			return fmt.Sprintf("%-8s %-15s  %s", strings.ToUpper(e.Kind), v.hostLabel(e.Host), v.title)
		}
	}
	return ""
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

// All frame strings are fixed, single-cell glyphs or bounded numbers. Clip
// before adding ANSI escapes, so the last column never wraps on redraw.
func fit(s string, width int) string {
	if width <= 0 {
		return ""
	}
	if n := utf8.RuneCountInString(s); n <= width {
		return s + strings.Repeat(" ", width-n)
	}
	return string([]rune(s)[:width-1]) + "…"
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
// leaving the lower half of a 24-line terminal for recent events.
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
	detail := fmt.Sprintf("ok %d   skipped %d   pending %d", v.ok, v.skipped, len(v.waiting))
	if v.retries > 0 {
		detail += fmt.Sprintf("   retries %d", v.retries)
	}
	if v.items > 0 {
		detail += fmt.Sprintf("   items %d", v.items)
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

// Show individual outcomes for small batches. For larger deployments the
// aggregate and the longest outstanding host remain visible at constant height.
func (v *deployView) hostRows(width int, now time.Time) []string {
	if v.level < 0 || v.items > 0 || v.parallel || len(v.waiting) == 0 || len(v.waiting)+v.ok+v.skipped > maxDeployHostRows {
		return nil
	}
	hosts := append([]deployHost(nil), v.recent...)
	for id, start := range v.waiting {
		hosts = append(hosts, deployHost{id: id, result: "running", duration: now.Sub(start)})
	}
	if len(hosts) > maxDeployHostRows {
		return nil
	}
	sort.Slice(hosts, func(i, j int) bool { return hosts[i].id < hosts[j].id })
	rows := make([]string, 0, len(hosts))
	for _, h := range hosts {
		style, mark := "33", "!"
		switch h.result {
		case "ok", "changed":
			style, mark = "32", "✓"
		case "skip":
			style, mark = "2", "–"
		case "running":
			style, mark = "36", "▶"
		}
		label := v.hostLabel(h.id)
		status := h.result
		if node := v.nodes[h.id]; node != "" {
			label += "  " + node
			status = strings.ToUpper(status)
		}
		entry := fmt.Sprintf("   %s  %-15s  %-12s  %s", mark, label, status, elapsed(h.duration))
		rows = append(rows, v.paint(style, fit(entry, width)))
	}
	return rows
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
		return []string{v.paint("36", fit(clock+"  "+v.title, width))}
	}
	header := v.paint("1", fit(head, width-len(clock)-1)+" "+clock)
	lines := []string{header, v.progress(width, final)}
	switch {
	case width >= 76 && height >= 14:
		lines = append(lines, v.board(width, 4, final)...)
	case width >= 40 && (height >= 32 || height >= 22 && (final || v.level < 0)):
		lines = append(lines, v.board(width, 2, final)...)
	case height >= 10 && !final:
		lines = append(lines, v.compactBoard(width)...)
	}
	if !final {
		lines = v.statusLines(lines, width, height, now)
	}
	if v.level >= 0 && (!final || !v.success) && len(lines)+1 < height {
		lines = v.tailLines(lines, width, height)
	}
	if !final && len(lines) < height && v.transcript != nil && v.transcript.file != nil {
		lines = append(lines, v.paint("2", clipNative("  Log  "+v.transcript.file.Name(), width)))
	}
	return lines
}

func (v *deployView) statusLines(lines []string, width, height int, now time.Time) []string {
	spinner := []rune("⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏")
	spin := string(spinner[now.UnixMilli()/200%int64(len(spinner))])
	focus := v.title
	if v.plays > 0 {
		focus = v.playName() + "  /  " + v.title
	}
	if height > len(lines)+deployTailRows+4 || v.level < 0 && height > len(lines)+3 {
		lines = append(lines, v.paint("2", strings.Repeat("─", width)))
	}
	lines = append(lines, v.paint("1;36", fit(spin+"  "+focus, width)))
	rows := v.hostRows(width, now)
	reserve := 1
	if v.level >= 0 {
		reserve += deployTailRows + 1
	}
	if width >= 44 && len(rows) > 0 && len(lines)+len(rows)+reserve <= height && v.retries == 0 {
		lines = append(lines, rows...)
	} else {
		lines = append(lines, fit("   "+v.activity(now, width), width))
	}
	lines = append(lines, v.paint("2", fit(v.taskStatus(now, width), width)))
	if v.issue != "" && len(lines) < height {
		lines = append(lines, v.paint("33", fit("!  "+v.issue, width)))
	}
	return lines
}

func (v *deployView) tailLines(lines []string, width, height int) []string {
	title, tail := " Events ", v.events
	if v.level == 2 {
		title = " Ansible output "
		tail = v.transcript.lines()
	}
	lines = append(lines, v.paint("2", title+strings.Repeat("─", width-len(title))))
	count := min(deployTailRows, height-len(lines))
	for _, line := range tail[max(0, len(tail)-count):] {
		if v.level == 2 {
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
	width = min(width-1, 112)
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
	v.success = err == nil && v.recap.Kind == "recap" && !v.incomplete && v.recap.Hosts > 0 && v.recap.Failures+v.recap.Unreachable == 0
	if v.level == -3 && err == nil {
		return
	}
	if v.terminal != nil && v.level > -2 {
		v.redraw(now, true)
		fmt.Fprintln(v.out)
	}
	status := v.paint("32", "✓ Ansible finished")
	if v.interrupted && err != nil {
		status = v.paint("33", "! Deployment interrupted")
	} else if !v.incomplete && v.recap.Kind == "recap" && v.recap.Hosts == 0 {
		status = v.paint("31", "✗ No hosts processed. Check the playbook and pig inv desc.")
	} else if err != nil {
		status = v.paint("31", "✗ Ansible failed")
	} else if !v.success {
		status = v.paint("33", "! Ansible exited 0")
	}
	fmt.Fprintf(v.out, "%s  %s", status, elapsed(now.Sub(v.began)))
	if v.tasks > 0 {
		fmt.Fprintf(v.out, "  %d tasks observed", v.tasks)
	}
	fmt.Fprintf(v.out, "\n  %s\n", v.summary())
	if v.incomplete {
		fmt.Fprintln(v.out, "  Event stream incomplete. Milestones may be missing.")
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
