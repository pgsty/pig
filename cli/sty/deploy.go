package sty

import (
	"bufio"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"pig/internal/output"
	"pig/internal/utils"
	"pig/inventory"
)

//go:embed assets/pig_progress.py
var deployCallback []byte

// The signed count is also the Ansible verbosity for positive levels.
const (
	deployErrorsOnly = iota - 3
	deployRecapOnly
	deployOverview
	deployHostTable
	deployEventWindow
	deployNativeWindow
	deployNativeStream
)

// RawOutput gives Ansible the terminal at -vvv and -vvvv. A structured
// request always owns stdout and keeps the post-deploy service checks.
func (opts DeployOptions) RawOutput() bool {
	return !opts.Structured && (opts.Progress == "raw" || opts.Verbosity >= deployNativeStream)
}

func ValidDeployProgress(mode string) bool {
	switch mode {
	case "auto", "tui", "plain", "raw":
		return true
	}
	return false
}

// Ancillary observations must not adopt new targets or ports from a
// replacement inventory. Ansible still receives the original -i argument.
func (opts *DeployOptions) pinInventory() {
	doc, _ := inventory.Load(opts.PigstyConfig)
	opts.inventoryRevision = doc.Revision() // empty for a non-static source
}

func (opts *DeployOptions) prepareObservations(view *deployView) {
	sample := view.terminal != nil && view.level >= deployHostTable && view.playbook != "slim.yml"
	if sample || !opts.RawOutput() && !opts.NoStatus {
		opts.pinInventory()
	}
	if sample && opts.inventoryRevision != "" {
		view.repo = &repoMonitor{opts: *opts}
	}
}

func runDeployment(opts DeployOptions, playbook string) (runErr error) {
	cmd := exec.Command("ansible-playbook", opts.arguments(playbook)...)
	cmd.Dir = opts.PigstyHome
	cmd.Env = append(cmd.Environ(), "PYTHONUNBUFFERED=1")
	// A detached child may inherit stdout/stderr. Do not wait indefinitely
	// for the copy goroutines once ansible-playbook itself has exited.
	cmd.WaitDelay = time.Second
	log := &deployTranscript{}
	logShown := false
	if !opts.NoLog {
		var err error
		log.file, err = newDeployLog()
		if err != nil && !opts.Structured {
			fmt.Fprintln(os.Stderr, "Warning: cannot save Ansible log under ~/.pig/logs/deploy/.")
		}
		defer func() {
			out := io.Writer(os.Stderr)
			if opts.Structured {
				out = io.Discard
			}
			log.finish(out, logShown || opts.Verbosity == deployErrorsOnly && runErr == nil)
		}()
	}

	view := opts.prepareDisplay(cmd, log, playbook)
	logShown = view.live() && log.file != nil
	if logShown {
		fmt.Fprintln(view.out, "  Ansible log:", log.file.Name())
	}
	events, cleanup, err := prepareDeployCallback(cmd)
	if err != nil {
		if view.level >= deployOverview {
			fmt.Fprintln(os.Stderr, "Progress unavailable. Running Ansible once without events.")
		}
	} else {
		defer cleanup()
		opts.prepareObservations(view)
	}
	err = waitDeployment(observeDeployment(cmd, events, view), log)
	if err == nil && !view.incomplete && view.recap.Kind == "recap" && view.recap.Hosts == 0 {
		err = commandFailedf(output.CodeStyDeployNoHosts, "Ansible processed no hosts. Check the playbook and pig inv desc")
	}
	if !opts.Structured && !opts.RawOutput() && cmd.Process == nil {
		fmt.Fprintln(view.out, "Could not start ansible-playbook. Check the executable and the Pigsty directory.")
	}
	if !opts.RawOutput() {
		view.finish(time.Now(), err)
		if err == nil {
			opts.checkServices(view)
		}
	}
	return err
}

func (opts DeployOptions) prepareDisplay(cmd *exec.Cmd, log *deployTranscript, playbook string) *deployView {
	cmd.Stdout, cmd.Stderr = log, log
	if opts.RawOutput() {
		forwardDeployStreams(cmd, log)
	}
	view := newDeployView(os.Stderr, playbook, opts.Progress)
	view.level = opts.Verbosity
	view.transcript = log
	if opts.Structured || opts.RawOutput() {
		// Keep only the recap, without changing the native stream.
		view.level, view.terminal, view.out = deployErrorsOnly, nil, io.Discard
	}
	if view.level == deployNativeWindow {
		if view.terminal != nil {
			log.tail = make(deployTail, 0, deployTailRows)
		} else {
			cmd.Stdout = io.MultiWriter(os.Stderr, log)
			cmd.Stderr = cmd.Stdout
		}
	}
	return view
}

func forwardDeployStreams(cmd *exec.Cmd, log *deployTranscript) {
	if !utils.IsNonInteractive() {
		cmd.Stdin = os.Stdin
	}
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if log.file != nil {
		cmd.Stdout = io.MultiWriter(os.Stdout, log)
		cmd.Stderr = io.MultiWriter(os.Stderr, log)
	}
}

func waitDeployment(err error, log *deployTranscript) error {
	if errors.Is(err, exec.ErrWaitDelay) {
		log.err = err
		return nil // the playbook succeeded but a descendant held its output open
	}
	return err
}

// Use a private search path only for this process. A notification callback
// requires neither the old whitelist nor the newer callbacks_enabled setting.
func prepareDeployCallback(cmd *exec.Cmd) (*os.File, func(), error) {
	plugins, err := callbackSearchPath(cmd)
	if err != nil {
		return nil, nil, err
	}
	dir, err := os.MkdirTemp("", "pig-deploy-")
	if err != nil {
		return nil, nil, err
	}
	path, err := filepath.Abs(dir)
	if err != nil || strings.ContainsAny(path, ":\r\n") {
		os.RemoveAll(dir)
		return nil, nil, fmt.Errorf("invalid callback directory")
	}
	if err := os.WriteFile(filepath.Join(path, "pig_progress.py"), deployCallback, 0600); err != nil {
		os.RemoveAll(dir)
		return nil, nil, err
	}
	reader, writer, err := os.Pipe()
	if err != nil {
		os.RemoveAll(dir)
		return nil, nil, err
	}

	if plugins != "" {
		path += ":" + plugins
	}
	cmd.Env = append(cmd.Environ(), "ANSIBLE_CALLBACK_PLUGINS="+path, "PIG_DEPLOY_LABELS="+deployLabels())
	cmd.ExtraFiles = []*os.File{writer} // fd 3
	return reader, func() {
		reader.Close()
		writer.Close()
		os.RemoveAll(dir)
	}, nil
}

var callbackPathSetting = regexp.MustCompile(`(?im)^\s*(callback_plugins|home)\s*[:=]`)

// ANSIBLE_CALLBACK_PLUGINS replaces the configured path. Only ask Ansible
// to resolve it when a config can customize it. Never interpret INI values
// ourselves or run the playbook a second time to discover its configuration.
func callbackSearchPath(cmd *exec.Cmd) (string, error) {
	env := make(map[string]string)
	for _, entry := range cmd.Environ() {
		key, value, _ := strings.Cut(entry, "=")
		env[key] = value
	}
	if paths, ok := env["ANSIBLE_CALLBACK_PLUGINS"]; ok {
		return paths, nil
	}
	if env["ANSIBLE_HOME"] == "" && !customCallbackPath(cmd.Dir, env) {
		return "~/.ansible/plugins/callback:/usr/share/ansible/plugins/callback", nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	config := exec.CommandContext(ctx, filepath.Join(filepath.Dir(cmd.Path), "ansible-config"), "dump", "--format", "json")
	// Older Ansible versions resolve an empty log path to the working directory.
	// Keep the dump out of any log configured in ansible.cfg.
	config.Dir, config.Env = cmd.Dir, append(cmd.Environ(), "ANSIBLE_LOG_PATH="+os.DevNull)
	config.WaitDelay = time.Second
	data, err := config.Output()
	if err != nil {
		return "", err
	}
	var settings []struct {
		Name  string
		Value json.RawMessage
	}
	if err := json.Unmarshal(data, &settings); err != nil {
		return "", err
	}
	for _, setting := range settings {
		if setting.Name == "DEFAULT_CALLBACK_PLUGIN_PATH" {
			var paths []string
			if err := json.Unmarshal(setting.Value, &paths); err != nil {
				return "", err
			}
			for _, path := range paths {
				if !filepath.IsAbs(path) || strings.ContainsAny(path, ":\x00\r\n") {
					return "", errors.New("invalid callback search path")
				}
			}
			return strings.Join(paths, ":"), nil
		}
	}
	return "", errors.New("callback search path unavailable")
}

func customCallbackPath(dir string, env map[string]string) bool {
	files := []string{filepath.Join(dir, "ansible.cfg"), filepath.Join(env["HOME"], ".ansible.cfg"), "/etc/ansible/ansible.cfg"}
	if path := env["ANSIBLE_CONFIG"]; path != "" {
		if strings.ContainsAny(path, "~$") {
			return true
		}
		if !filepath.IsAbs(path) {
			path = filepath.Join(dir, path)
		}
		files = append([]string{path}, files...)
	}
	for _, path := range files {
		info, err := os.Stat(path)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil || !info.Mode().IsRegular() || info.Size() > 1<<20 {
			return true
		}
		if ext := filepath.Ext(path); ext == ".yml" || ext == ".yaml" {
			return true
		}
		body, err := os.ReadFile(path)
		if err != nil || callbackPathSetting.Match(body) {
			return true
		}
	}
	return false
}

// Every mode owns the same child lifecycle. A supervisor may signal only
// PIG's PID, including when there is no terminal or progress callback.
func observeDeployment(cmd *exec.Cmd, reader *os.File, view *deployView) error {
	interrupts := make(chan os.Signal, 2)
	signal.Notify(interrupts, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(interrupts)
	if err := cmd.Start(); err != nil {
		return err
	}

	var events chan deployEvent
	if reader != nil {
		cmd.ExtraFiles[0].Close()
		events = make(chan deployEvent, 128)
		go readDeployEvents(reader, events)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	var refresh <-chan time.Time
	if view != nil && view.live() {
		tick := time.NewTicker(200 * time.Millisecond)
		defer tick.Stop()
		refresh = tick.C
		defer view.repo.stop()
		view.redraw(time.Now(), false)
	}
	var runErr error
	for done != nil || events != nil {
		select {
		case sig := <-interrupts:
			_ = cmd.Process.Signal(sig)
			if view != nil {
				view.interrupted = true
				view.repo.stop()
			}
		case err := <-done:
			runErr, done = err, nil
			if events != nil {
				// Detached descendants may still hold a duplicate of the write end.
				_ = reader.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
			}
		case now := <-refresh:
			if view.repo != nil && done != nil {
				view.repo.poll(view, now)
			}
			view.redraw(now, false)
		case event, ok := <-events:
			if !ok {
				events = nil
				continue
			}
			view.observe(event, time.Now())
			if view.repo != nil && !view.downloading() {
				view.repo.stop()
			}
		}
	}
	return runErr
}

func readDeployEvents(reader io.Reader, events chan<- deployEvent) {
	defer close(events)
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 4096), 4096)
	for scanner.Scan() {
		var event deployEvent
		if json.Unmarshal(scanner.Bytes(), &event) != nil {
			events <- deployEvent{}
			continue
		}
		events <- event
	}
	// The deadline is set only after the playbook has exited. A descendant
	// holding fd 3 open cannot invalidate a recap we already received.
	if err := scanner.Err(); err != nil && !errors.Is(err, os.ErrDeadlineExceeded) {
		events <- deployEvent{}
	}
}
