package sty

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"pig/internal/utils"
	"pig/inventory"
)

// du measures occupied blocks, including any packages already cached.
type repoSize struct {
	first, current int64 // KiB
}

func (s repoSize) text() string {
	label := fmt.Sprintf("%.1f MiB", float64(s.current)/1024)
	if s.current != s.first {
		label += fmt.Sprintf(" (%+.1f)", float64(s.current-s.first)/1024)
	}
	return label
}

// Only the observer owns the monitor and view. A worker gets a snapshot of
// active addresses and returns numbers, never text from the remote command.
type repoMonitor struct {
	opts   DeployOptions
	next   time.Time
	cancel context.CancelFunc
	done   chan map[string]int64
}

func (m *repoMonitor) stop() {
	if m == nil {
		return
	}
	if m.cancel != nil {
		m.cancel()
		<-m.done
		m.cancel, m.done = nil, nil
	}
	m.next = time.Time{}
}

func (v *deployView) downloading() bool {
	return !v.interrupted && !v.parallel && !v.incomplete && v.recap.Kind == "" &&
		v.step == repoBuild && v.download && len(v.waiting) > 0
}

func (m *repoMonitor) poll(v *deployView, now time.Time) {
	if !v.downloading() || now.Sub(v.taskStart) < 2*time.Second {
		return
	}
	select {
	case sizes := <-m.done:
		m.cancel()
		m.cancel, m.done = nil, nil
		for id := range v.waiting {
			if !v.direct[id] {
				continue
			}
			h := v.hosts[id]
			size, ok := sizes[v.targets[id]]
			if !ok {
				h.size = nil
				continue
			}
			if h.size == nil {
				h.size = &repoSize{first: size}
			}
			h.size.current = size
		}
	default:
	}
	if m.done != nil || now.Before(m.next) {
		return
	}
	m.next = now.Add(6 * time.Second)
	var targets []string
	for id := range v.waiting {
		if v.direct[id] {
			targets = append(targets, v.targets[id])
		}
	}
	if len(targets) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	done := make(chan map[string]int64, 1)
	m.cancel, m.done = cancel, done
	go func() { done <- m.opts.repoSizes(ctx, targets) }()
}

var repoComponent = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.-]*$`)

func (h *probeHost) repoDir() string {
	home, literal := h.get("repo_home", "/www")
	name, known := h.get("repo_name", "pigsty")
	if !h.infra || !h.direct() || !literal || !known || !filepath.IsAbs(home) || len(home)+len(name) > 512 || !repoComponent.MatchString(name) {
		return ""
	}
	for _, part := range strings.Split(strings.Trim(home, "/"), "/") {
		if !repoComponent.MatchString(part) {
			return ""
		}
	}
	return filepath.Join(home, name)
}

func (opts DeployOptions) repoSizes(ctx context.Context, targets []string) map[string]int64 {
	doc, err := inventory.Load(opts.PigstyConfig)
	if err != nil || ctx.Err() != nil || doc.Revision() != opts.inventoryRevision || inventory.HasErrors(doc.ValidateComplete()) {
		return nil // never re-execute a dynamic inventory for progress
	}
	hosts := declaredHosts(doc, doc.Topology())
	byDir := make(map[string][]string)
	for _, ip := range targets {
		if h := hosts[ip]; h != nil {
			if dir := h.repoDir(); dir != "" {
				byDir[dir] = append(byDir[dir], ip)
			}
		}
	}
	if len(byDir) == 0 {
		return nil
	}
	// Don't let the ad-hoc command reopen a mutable -i after validation.
	// A private copy would change the meaning of adjacent variable files.
	for _, key := range []string{"group_vars", "host_vars"} {
		if _, err := os.Lstat(filepath.Join(filepath.Dir(opts.PigstyConfig), key)); !os.IsNotExist(err) {
			return nil
		}
	}
	tmp, err := os.MkdirTemp("", "pig-repo-")
	if err != nil {
		return nil
	}
	defer os.RemoveAll(tmp)
	path, err := filepath.Abs(filepath.Join(tmp, "inventory.yml"))
	if err != nil || os.WriteFile(path, doc.Bytes(), 0600) != nil {
		return nil
	}
	sizes := make(map[string]int64)
	for dir, ips := range byDir {
		opts.measureRepo(ctx, path, dir, ips, sizes)
	}
	return sizes
}

// Use the ad-hoc command module with a literal path and a strict subset of
// infra. No shell, second playbook, progress pipe, stdin or transcript.
func (opts DeployOptions) measureRepo(ctx context.Context, inventoryPath, dir string, ips []string, sizes map[string]int64) {
	cmd := exec.CommandContext(ctx, "ansible", "-i", inventoryPath, "infra", "--limit", strings.Join(ips, ","),
		"-f", "4", "-T", "3", "-m", "ansible.builtin.command", "-a", "du -sk -- "+dir)
	cmd.Dir = opts.PigstyHome
	cmd.Env = append(cmd.Environ(), "ANSIBLE_LOG_PATH="+os.DevNull, "ANSIBLE_NOCOLOR=1",
		"ANSIBLE_INVENTORY_ENABLED=yaml", "ANSIBLE_LOAD_CALLBACK_PLUGINS=0", "ANSIBLE_STDOUT_CALLBACK=minimal")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 250 * time.Millisecond
	buf := utils.NewLimitedBuffer(64 << 10)
	cmd.Stdout = buf
	// A nonzero exit can mean a single member was unreachable. Keep other
	// hosts' complete replies, but discard the whole round on cancellation.
	_ = cmd.Run()
	if ctx.Err() != nil {
		return
	}
	// Accept only an exact success header and the matching du line. Other
	// Ansible formats or diagnostics simply leave the normal timer in place.
	lines := strings.Split(buf.String(), "\n")
	for i, line := range lines[:len(lines)-1] {
		ip, suffix, found := strings.Cut(line, " | ")
		if !found || !slices.Contains(ips, ip) || (suffix != "CHANGED | rc=0 >>" && suffix != "SUCCESS | rc=0 >>") {
			continue
		}
		number, path, ok := strings.Cut(lines[i+1], "\t")
		size, err := strconv.ParseInt(number, 10, 64)
		if ok && path == dir && err == nil && size >= 0 {
			sizes[ip] = size
		}
	}
}
