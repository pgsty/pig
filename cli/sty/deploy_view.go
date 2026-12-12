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

var deployColumns = [...]string{"Prepare", "Platform", "Services", "PostgreSQL"}
var deploySteps = [...]string{
	"Identity", "Local CA", "Repository",
	"Node setup", "Infrastructure", "Monitoring",
	"etcd", "Vault", "MinIO",
	"Bootstrap", "Data & backup", "Access & metrics",
}

type deployView struct {
	deployState
	out         io.Writer
	terminal    *os.File
	playbook    string
	color       bool
	lines       int
	lastLabel   string
	interrupted bool
}

func newDeployView(out *os.File, playbook, mode string) *deployView {
	now := time.Now()
	v := &deployView{
		deployState: deployState{began: now, last: now, taskStart: now, play: -1, step: -1,
			title: "Starting Ansible", waiting: make(map[int]time.Time)},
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

func (v *deployView) observe(e deployEvent, now time.Time) {
	v.apply(e, now)
	if v.terminal != nil {
		return
	}
	var label string
	switch e.Kind {
	case "play":
		label = v.playName()
	case "task":
		if e.Label != "" || e.Name != "" {
			label = v.playName() + " / " + v.title
		}
	case "empty":
		label = v.playName() + " / skipped (no hosts)"
	case "failed", "unreachable", "ignored":
		label = v.issue
	case "retry":
		label = fmt.Sprintf("%s / retry %d", v.title, v.retries)
	}
	if label != "" && label != v.lastLabel {
		fmt.Fprintf(v.out, "  %s  %s\n", elapsed(now.Sub(v.began)), label)
		v.lastLabel = label
	}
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
	case v.incomplete || final && v.recap.Kind == "":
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
		var group [5]string
		for c := start; c < start+cols; c++ {
			base := 3 * c
			style := "1"
			if !final && v.step >= base && v.step < base+3 {
				style = "1;36"
			}
			group[0] += v.paint(style, fit(fmt.Sprintf("%02d %s", c+1, deployColumns[c]), cell))
			for row := 0; row < 3; row++ {
				i := base + row
				symbol, tint := v.mark(i, final)
				part := (cell-2)*(row+1)/3 - (cell-2)*row/3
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

func (v *deployView) activity(now time.Time, width int) string {
	detail := fmt.Sprintf("ok %d   skipped %d   pending %d", v.ok, v.skipped, len(v.waiting))
	if v.retries > 0 {
		detail += fmt.Sprintf("   retries %d", v.retries)
	}
	var oldest time.Time
	var id int
	for host, since := range v.waiting {
		if oldest.IsZero() || since.Before(oldest) || since.Equal(oldest) && host < id {
			id, oldest = host, since
		}
	}
	if id != 0 && width >= 58 {
		detail += fmt.Sprintf("   longest #%d  %s", id, elapsed(now.Sub(oldest)))
	}
	return detail
}

// Show individual outcomes for small batches. For larger deployments the
// aggregate and the longest outstanding host remain visible at constant height.
func (v *deployView) hostRows(width int, now time.Time) []string {
	if v.parallel || len(v.waiting) == 0 || len(v.waiting)+v.ok+v.skipped > 3 {
		return nil
	}
	hosts := append([]deployHost(nil), v.recent...)
	for id, start := range v.waiting {
		hosts = append(hosts, deployHost{id, "running", now.Sub(start)})
	}
	if len(hosts) > 3 {
		return nil
	}
	sort.Slice(hosts, func(i, j int) bool { return hosts[i].id < hosts[j].id })
	rows := make([]string, 0, len(hosts))
	for _, h := range hosts {
		style, mark := "33", "!"
		switch h.result {
		case "ok":
			style, mark = "32", "✓"
		case "skip":
			style, mark = "2", "–"
		case "running":
			style, mark = "36", "▶"
		}
		entry := fmt.Sprintf("   %s  host #%-5d  %-12s  %s", mark, h.id, h.result, elapsed(h.duration))
		rows = append(rows, v.paint(style, fit(entry, width)))
	}
	return rows
}

func (v *deployView) frame(width, height int, now time.Time, final bool) []string {
	head := "PIGSTY  /  " + v.playbook
	if final {
		head += "  /  recap"
	}
	clock := elapsed(now.Sub(v.began))
	header := v.paint("1", fit(head, width-len(clock)-1)+" "+clock)
	if height < 5 || width < 36 {
		return []string{v.paint("36", fit(clock+"  "+v.title, width))}
	}
	lines := []string{header}
	if width >= 76 && height >= 13 {
		lines = append(lines, "")
		lines = append(lines, v.board(width, 4, final)...)
	} else if width >= 40 && height >= 18 {
		lines = append(lines, "")
		lines = append(lines, v.board(width, 2, final)...)
	}
	if final {
		return lines
	}
	spinner := []rune("⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏")
	spin := string(spinner[now.UnixMilli()/200%int64(len(spinner))])
	focus := v.title
	if v.plays > 0 {
		focus = v.playName() + "  /  " + v.title
	}
	lines = append(lines, v.paint("2", strings.Repeat("─", width)),
		v.paint("1;36", fit(spin+"  "+focus, width)))
	rows := v.hostRows(width, now)
	if width >= 44 && len(rows) > 0 && len(lines)+len(rows)+2 <= height && v.retries == 0 {
		lines = append(lines, rows...)
	} else {
		lines = append(lines, fit("   "+v.activity(now, width), width))
	}
	lines = append(lines, v.paint("2", fit(v.footer(now, width), width)))
	if v.issue != "" && len(lines) < height {
		lines = append(lines, v.paint("33", fit("!  "+v.issue, width)))
	}
	return lines
}

func (v *deployView) footer(now time.Time, width int) string {
	switch {
	case v.interrupted:
		return "Interrupt requested. Waiting for Ansible to stop."
	case v.incomplete:
		return "Event stream incomplete. Waiting for Ansible recap."
	case v.seq == 0:
		return "Waiting for Ansible events   Ctrl+C interrupt"
	case width < 48:
		return fmt.Sprintf("Task %d  %s  last event %s ago", v.tasks, elapsed(now.Sub(v.taskStart)), elapsed(now.Sub(v.last)))
	}
	status := fmt.Sprintf("Task %d   elapsed %s   last event %s ago",
		v.tasks, elapsed(now.Sub(v.taskStart)), elapsed(now.Sub(v.last)))
	if width >= len(status)+19 {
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
	prefix := "\r"
	if v.lines > 1 {
		prefix += fmt.Sprintf("\x1b[%dA", min(v.lines-1, height-1))
	}
	fmt.Fprint(v.out, prefix+"\x1b[J"+strings.Join(lines, "\n"))
	v.lines = len(lines)
}

func (v *deployView) refresh(now time.Time) {
	if v.terminal != nil {
		v.redraw(now, false)
	}
}

func (v *deployView) finish(now time.Time, err error) {
	if v.terminal != nil {
		v.redraw(now, true)
		fmt.Fprintln(v.out)
	}
	status := v.paint("32", "✓ Ansible finished")
	if v.interrupted && err != nil {
		status = v.paint("33", "! Deployment interrupted")
	} else if err != nil {
		status = v.paint("31", "✗ Ansible failed")
	} else if v.recap.Kind == "" || v.incomplete || v.recap.Hosts == 0 || v.recap.Failures+v.recap.Unreachable > 0 {
		status = v.paint("33", "! Ansible exited 0")
	}
	fmt.Fprintf(v.out, "%s  %s\n  %s\n", status, elapsed(now.Sub(v.began)), v.summary())
	if v.incomplete {
		fmt.Fprintln(v.out, "  Event stream incomplete. Milestones may be missing.")
	}
	if err != nil && !v.interrupted {
		if v.issue != "" {
			fmt.Fprintln(v.out, "  Last issue:", v.issue)
		}
		fmt.Fprintln(v.out, "  Native diagnostics require --progress=raw. Running deploy again changes the targets.")
	}
}
