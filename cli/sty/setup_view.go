package sty

import (
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"golang.org/x/sys/unix"

	"pig/internal/config"
)

// Keep the deploy board's visual vocabulary. Setup has a fixed sequence but
// no meaningful percentage across repository, package and inventory work.
var setupPhases = [...]string{"Project", "Controller", "Inventory", "Verify"}

const (
	setupProject = iota
	setupController
	setupInventory
	setupVerify
)

type setupStep struct {
	detail  string
	elapsed time.Duration
	warning bool
}

// Display only fixed labels, release versions and numeric progress. Keep paths,
// user choices, package-manager output and sudo prompts out of the renderer.
type setupView struct {
	mu           sync.Mutex
	out          io.Writer
	size         func() (width, height int)
	color        bool
	start, since time.Time
	steps        [len(setupPhases)]setupStep
	phase, lines int
	activity     string
	read, total  int64
	stop         chan struct{}
	done         chan struct{}
}

func setupTerminal(mode string, unattended bool) bool {
	if mode == "plain" || config.IsStructuredOutput() || os.Getenv("TERM") == "dumb" {
		return false
	}
	if mode != "tui" && (unattended || os.Getenv("CI") != "") {
		return false
	}
	_, err := unix.IoctlGetWinsize(int(os.Stdout.Fd()), unix.TIOCGWINSZ)
	return mode == "tui" || err == nil
}

func startSetupView(mode string, unattended bool, now time.Time) *setupView {
	if !setupTerminal(mode, unattended) {
		return nil
	}
	out := os.Stderr
	if _, err := unix.IoctlGetWinsize(int(out.Fd()), unix.TIOCGWINSZ); err != nil {
		return nil
	}
	size := func() (int, int) {
		win, err := unix.IoctlGetWinsize(int(out.Fd()), unix.TIOCGWINSZ)
		if err != nil || win.Col == 0 || win.Row == 0 {
			return 80, 24
		}
		return int(win.Col), int(win.Row)
	}
	v := &setupView{out: out, size: size, start: now, since: now, color: os.Getenv("NO_COLOR") == "", stop: make(chan struct{}), done: make(chan struct{})}
	go v.animate()
	return v
}

func (v *setupView) animate() {
	defer close(v.done)
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case now := <-tick.C:
			v.mu.Lock()
			if v.lines > 0 {
				v.draw(now)
			}
			v.mu.Unlock()
		case <-v.stop:
			return
		}
	}
}

func (v *setupView) finish(err error) {
	if v == nil {
		return
	}
	close(v.stop)
	<-v.done

	// Leave the attempted steps in scrollback, including those shorter than
	// one animation tick. The command's regular result follows on stdout.
	width, height := v.size()
	now := time.Now()
	var rows []string
	for i := 0; i <= v.phase; i++ {
		rows = append(rows, v.row(i, setupWidth(width), now, true, err != nil))
	}
	fmt.Fprint(v.out, v.erase(height)+strings.Join(rows, "\n")+"\n\n")
	v.lines = 0
}

func (v *setupView) pause() {
	if v == nil {
		return
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.lines > 0 {
		_, height := v.size()
		fmt.Fprint(v.out, v.erase(height))
		v.lines = 0
	}
}

func (v *setupView) show(phase int, activity string) {
	if v == nil {
		return
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	now := time.Now()
	if phase != v.phase {
		v.steps[v.phase].elapsed = now.Sub(v.since)
		v.since = now
	}
	v.phase, v.activity, v.read, v.total = phase, activity, 0, 0
	v.draw(now)
}

// The result becomes visible only after the phase succeeds. On failure keep
// the last attempted action instead, even when paused for a prompt.
func (v *setupView) result(detail string, warning bool) {
	if v == nil {
		return
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	v.steps[v.phase].detail, v.steps[v.phase].warning = detail, warning
}

// A cached or offline archive never reports network bytes. Capture this
// before switching to extraction, which clears live download progress.
func (v *setupView) archive() {
	if v == nil {
		return
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	detail := "Local archive extracted"
	if v.read > 0 {
		detail = fmt.Sprintf("Downloaded %.1f MiB · extracted", float64(v.read)/(1<<20))
	}
	v.steps[setupProject].detail = detail
}

func (v *setupView) controller(boot *BootData) {
	if v == nil {
		return
	}
	var parts []string
	switch boot.Mode {
	case "online":
		parts = append(parts, "Signed repos")
	case "offline":
		parts = append(parts, "Offline repo")
	case "existing":
		parts = append(parts, "Existing repos")
	}
	switch boot.Ansible {
	case "bootstrapped":
		parts = append(parts, "Ansible installed")
	case "ready":
		parts = append(parts, "Ansible ready")
	}
	switch boot.LocalSSH {
	case "ok":
		parts = append(parts, "SSH ready")
	case "repaired":
		parts = append(parts, "SSH configured")
	case "warning":
		parts = append(parts, "Check SSH")
	}
	if boot.Locale == "repaired" {
		parts = append(parts, "Locale fixed")
	}
	v.result(strings.Join(parts, " · "), len(boot.Warnings) > 0)
}

func (v *setupView) inventory(reuse, draft bool, passwords int) {
	if v == nil {
		return
	}
	detail := "Generated pigsty.yml"
	switch {
	case reuse:
		detail = "Kept pigsty.yml"
	case passwords == 1:
		detail += " · 1 password"
	case passwords > 1:
		detail += fmt.Sprintf(" · %d passwords", passwords)
	}
	if draft {
		detail += " · draft"
	}
	v.result(detail, draft)
}

// The downloader can call this for every buffer. Redraw only at the clock
// rate, even on a fast local mirror.
func (v *setupView) download(read, total int64) {
	if v == nil {
		return
	}
	v.mu.Lock()
	v.read, v.total = read, total
	v.mu.Unlock()
}

func setupElapsed(d time.Duration) string {
	seconds := max(0, int(d.Seconds()))
	if seconds >= 3600 {
		return fmt.Sprintf("%d:%02d:%02d", seconds/3600, seconds/60%60, seconds%60)
	}
	return fmt.Sprintf("%02d:%02d", seconds/60, seconds%60)
}

func (v *setupView) paint(code, text string) string {
	if !v.color || code == "" {
		return text
	}
	return "\x1b[" + code + "m" + text + "\x1b[0m"
}

func (v *setupView) erase(height int) string {
	prefix := "\r"
	if up := min(v.lines-1, height-1); up > 0 {
		prefix += fmt.Sprintf("\x1b[%dA", up)
	}
	return prefix + "\x1b[J"
}

func setupWidth(cols int) int {
	return min(80, max(1, cols-1))
}

func (v *setupView) draw(now time.Time) {
	width, height := v.size()
	frame := v.frame(setupWidth(width), height, now)
	fmt.Fprint(v.out, v.erase(height)+strings.Join(frame, "\n"))
	v.lines = len(frame)
}

func (v *setupView) current() string {
	if v.read == 0 {
		return v.activity
	}
	if v.total <= 0 {
		return fmt.Sprintf("Download Pigsty  %.1f MiB", float64(v.read)/(1<<20))
	}
	pct := min(100, int(100*float64(v.read)/float64(v.total)))
	return fmt.Sprintf("Download Pigsty  %d%%  %.1f/%.1f MiB", pct, float64(v.read)/(1<<20), float64(v.total)/(1<<20))
}

func (v *setupView) frame(width, height int, now time.Time) []string {
	clock := setupElapsed(now.Sub(v.start))
	if width < 34 || height < len(setupPhases)+1 {
		return []string{v.paint("1;36", setupClip(clock+"  "+v.current(), width))}
	}
	const head = "PIGSTY  /  setup"
	header := v.paint("1;36", "PIGSTY") + v.paint("2", "  /  ") + v.paint("1", "setup")
	header += strings.Repeat(" ", width-len(head)-len(clock)) + v.paint("1;33", clock)
	lines := []string{header}
	for i := range setupPhases {
		lines = append(lines, v.row(i, width, now, false, false))
	}
	return lines
}

func setupDuration(d time.Duration) string {
	switch {
	case d < 100*time.Millisecond:
		return "<0.1s"
	case d < time.Minute:
		return fmt.Sprintf("%.1fs", d.Seconds())
	default:
		return setupElapsed(d)
	}
}

func (v *setupView) row(i, width int, now time.Time, final, failed bool) string {
	if i > v.phase {
		return v.paint("2", setupClip("· "+setupPhases[i], width))
	}
	step := v.steps[i]
	mark, style, detailStyle := "✓", "1;32", ""
	if step.warning {
		mark, style, detailStyle = "!", "1;33", "33"
	}
	if i == v.phase {
		step.elapsed = now.Sub(v.since)
		switch {
		case !final:
			spin := []rune("⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏")
			mark = string(spin[max(0, now.Sub(v.start).Milliseconds())/200%int64(len(spin))])
			style, detailStyle, step.detail = "1;36", "36", v.current()
		case failed:
			mark, style, detailStyle, step.detail = "✗", "1;31", "31", v.activity
		}
	}
	const indent = 14 // mark, space, longest phase name, two spaces
	label := mark + " " + setupPhases[i]
	if width < 34 {
		return v.paint(style, setupClip(label+"  "+step.detail, width))
	}
	label += strings.Repeat(" ", indent-utf8.RuneCountInString(label))
	clock := setupDuration(step.elapsed)
	detail := setupClip(step.detail, width-indent-len(clock)-2)
	gap := strings.Repeat(" ", width-indent-utf8.RuneCountInString(detail)-len(clock))
	return v.paint(style, label) + v.paint(detailStyle, detail) + gap + v.paint("36", clock)
}

func setupClip(s string, width int) string {
	if width <= 0 {
		return ""
	}
	chars := []rune(s)
	if len(chars) <= width {
		return s
	}
	return string(chars[:width-1]) + "…"
}
