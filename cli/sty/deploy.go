package sty

import (
	"bufio"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"pig/internal/utils"
)

//go:embed assets/pig_progress.py
var deployCallback []byte

func ValidDeployProgress(mode string) bool {
	switch mode {
	case "auto", "tui", "plain", "raw":
		return true
	}
	return false
}

func runDeployment(opts DeployOptions, playbook string) (runErr error) {
	args := []string{"-i", opts.PigstyConfig, playbook}
	if opts.Verbosity > 0 {
		args = append(args, "-"+strings.Repeat("v", opts.Verbosity))
	}
	cmd := exec.Command("ansible-playbook", args...)
	cmd.Dir = opts.PigstyHome
	cmd.Env = append(cmd.Environ(), "PYTHONUNBUFFERED=1")
	// A detached child may inherit stdout/stderr. Do not wait indefinitely
	// for the copy goroutines once ansible-playbook itself has exited.
	cmd.WaitDelay = time.Second
	log := &deployTranscript{}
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
			log.finish(out, opts.Verbosity == -3 && runErr == nil)
		}()
	}

	if opts.Progress == "raw" && !opts.Structured {
		if !utils.IsNonInteractive() {
			cmd.Stdin = os.Stdin
		}
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		if log.file != nil {
			cmd.Stdout = io.MultiWriter(os.Stdout, log)
			cmd.Stderr = io.MultiWriter(os.Stderr, log)
		}
		return waitDeployment(cmd.Run(), log)
	}
	cmd.Stdout, cmd.Stderr = log, log
	if opts.Structured {
		return waitDeployment(cmd.Run(), log)
	}
	view := newDeployView(os.Stderr, playbook, opts.Progress)
	view.level = opts.Verbosity
	view.transcript = log
	if view.level == 2 {
		if view.terminal != nil {
			log.tail = make(deployTail, 0, deployTailRows)
		} else {
			cmd.Stdout = io.MultiWriter(os.Stderr, log)
			cmd.Stderr = cmd.Stdout
		}
	}
	events, cleanup, err := prepareDeployCallback(cmd)
	if err != nil {
		fmt.Fprintln(os.Stderr, "Progress unavailable. Running Ansible once without events.")
		err = waitDeployment(cmd.Run(), log)
		view.finish(time.Now(), err)
		return err
	}
	defer cleanup()
	return observeDeployment(cmd, events, view)
}

func waitDeployment(err error, log *deployTranscript) error {
	if errors.Is(err, exec.ErrWaitDelay) {
		if log != nil {
			log.err = err
		}
		return nil // the playbook succeeded but a descendant held its output open
	}
	return err
}

// Use a private search path only for this process. A notification callback
// requires neither the old whitelist nor the newer callbacks_enabled setting.
func prepareDeployCallback(cmd *exec.Cmd) (*os.File, func(), error) {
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

	plugins := os.Getenv("ANSIBLE_CALLBACK_PLUGINS")
	if plugins == "" {
		plugins = "~/.ansible/plugins/callback:/usr/share/ansible/plugins/callback"
	}
	cmd.Env = append(cmd.Environ(), "ANSIBLE_CALLBACK_PLUGINS="+path+":"+plugins, "PIG_DEPLOY_LABELS="+deployLabels())
	cmd.ExtraFiles = []*os.File{writer} // fd 3
	return reader, func() {
		reader.Close()
		writer.Close()
		os.RemoveAll(dir)
	}, nil
}

func observeDeployment(cmd *exec.Cmd, reader *os.File, view *deployView) error {
	interrupts := make(chan os.Signal, 2)
	signal.Notify(interrupts, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(interrupts)
	if err := cmd.Start(); err != nil {
		fmt.Fprintln(view.out, "Could not start ansible-playbook. Check the executable and the Pigsty directory.")
		return err
	}
	cmd.ExtraFiles[0].Close()

	events := make(chan deployEvent, 128)
	go readDeployEvents(reader, events)
	done := make(chan error, 1)
	go func() {
		err := waitDeployment(cmd.Wait(), view.transcript)
		// Detached descendants may still hold a duplicate of the write end.
		_ = reader.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
		done <- err
	}()
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	view.refresh(time.Now())
	var runErr error
	for done != nil || events != nil {
		select {
		case sig := <-interrupts:
			view.interrupted = true
			_ = cmd.Process.Signal(sig)
		case err := <-done:
			runErr, done = err, nil
		case now := <-tick.C:
			view.refresh(now)
		case event, ok := <-events:
			if !ok {
				events = nil
				continue
			}
			view.observe(event, time.Now())
		}
	}
	view.finish(time.Now(), runErr)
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
	if scanner.Err() != nil {
		events <- deployEvent{}
	}
}
