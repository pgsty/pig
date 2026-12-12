package sty

import (
	"bufio"
	_ "embed"
	"encoding/json"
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

func runDeployment(opts DeployOptions, playbook string) error {
	args := []string{"ansible-playbook", "-i", opts.PigstyConfig, playbook}
	if !opts.Structured && opts.Progress == "raw" {
		return utils.CommandInDir(args, opts.PigstyHome)
	}

	cmd := exec.Command(args[0], args[1:]...)
	cmd.Dir = opts.PigstyHome
	// Ansible's normal output may contain credentials even with no_log. Never
	// parse, persist or tee it into the progress view or structured envelope.
	if opts.Structured {
		return cmd.Run()
	}
	view := newDeployView(os.Stderr, playbook, opts.Progress)
	events, cleanup, err := prepareDeployCallback(cmd)
	if err != nil {
		fmt.Fprintln(os.Stderr, "Progress unavailable. Running Ansible once without events.")
		err = cmd.Run()
		view.finish(time.Now(), err)
		return err
	}
	defer cleanup()
	return observeDeployment(cmd, events, view)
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
		err := cmd.Wait()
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
