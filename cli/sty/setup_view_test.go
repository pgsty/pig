package sty

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"pig/internal/config"
	"pig/internal/output"
)

func TestSetupBoardSizeAndProgress(t *testing.T) {
	now := time.Unix(1000, 0)
	v := &setupView{start: now, since: now.Add(2 * time.Second), phase: setupController, activity: setupBootLabels["install"]}
	v.steps[setupProject] = setupStep{detail: "Local archive extracted", elapsed: 2 * time.Second}
	full := strings.Join(v.frame(79, 24, now.Add(61*time.Second)), "\n")
	for _, want := range []string{"PIGSTY  /  setup", "01:01", "✓ Project", "Local archive extracted", "2.0s", "⠴ Controller", "59.0s", "· Inventory", "· Verify", "Install Ansible"} {
		if !strings.Contains(full, want) {
			t.Fatalf("missing %q: %q", want, full)
		}
	}
	if strings.Contains(full, "\x1b") || strings.Count(full, "\n") != 4 {
		t.Fatalf("non-color board: %q", full)
	}
	for _, height := range []int{1, 3, 5, 24} {
		for width := 1; width <= 110; width++ {
			lines := v.frame(width, height, now)
			if len(lines) > height {
				t.Fatalf("%d x %d: %v", width, height, lines)
			}
			for _, line := range lines {
				if utf8.RuneCountInString(line) > width {
					t.Fatalf("%d: %q", width, line)
				}
			}
			for i := 0; i <= v.phase; i++ {
				if row := v.row(i, width, now, true, false); utf8.RuneCountInString(row) > width {
					t.Fatalf("final %d: %q", width, row)
				}
			}
		}
	}
	v.phase = setupProject
	v.archive()
	if v.steps[setupProject].detail != "Local archive extracted" {
		t.Fatal("local archive reported as a download")
	}
	v.download(1<<20, 2<<20)
	if frame := strings.Join(v.frame(70, 24, now), " "); !strings.Contains(frame, "50%  1.0/2.0 MiB") {
		t.Error(frame)
	}
	v.download(1<<20, -1)
	if frame := strings.Join(v.frame(70, 24, now), " "); strings.Contains(frame, "%") || !strings.Contains(frame, "1.0 MiB") {
		t.Error(frame)
	}
	v.archive()
	if !strings.Contains(v.steps[setupProject].detail, "Downloaded 1.0 MiB") {
		t.Fatal("download missing from project result")
	}
}

func TestSetupDuration(t *testing.T) {
	for d, want := range map[time.Duration]string{
		time.Millisecond:        "<0.1s",
		2900 * time.Millisecond: "2.9s",
		61 * time.Second:        "01:01",
		3662 * time.Second:      "1:01:02",
	} {
		if got := setupDuration(d); got != want {
			t.Errorf("%v: got %q, want %q", d, got, want)
		}
	}
}

func setupTestBoard(out io.Writer, color bool) *setupView {
	start := time.Now()
	v := &setupView{out: out, start: start, since: start, size: func() (int, int) { return 80, 24 }, color: color, stop: make(chan struct{}), done: make(chan struct{})}
	go v.animate()
	return v
}

func TestSetupBoardPauseAndWorkerEvents(t *testing.T) {
	var buf bytes.Buffer
	v := setupTestBoard(&buf, true)
	v.show(setupProject, "Reading source archive")
	v.archive()
	v.pause()
	events := &setupBootEvents{view: v}
	for _, chunk := range []string{strings.Repeat("untrusted", 1000), "\n" + setupBootPrefix + "repos\nprivate\npig-se", "tup:install\n", "pig-setup:private\n"} {
		if n, err := io.WriteString(events, chunk); n != len(chunk) || err != nil {
			t.Fatalf("worker output: %d %v", n, err)
		}
	}
	v.finish(errors.New("private-body"))
	got := buf.String()
	if strings.Contains(got, "untrusted") || strings.Contains(got, "private") || !strings.Contains(got, "Configure signed repos") || !strings.Contains(got, "\r\x1b[4A\x1b[J") || v.lines != 0 || events.step != "install" {
		t.Fatalf("unexpected terminal stream: %.800q", got)
	}
	final := got[strings.LastIndex(got, "\x1b[J"):]
	for _, want := range []string{"\x1b[1;32m✓ Project", "Local archive extracted", "\x1b[1;31m✗ Controller", "Install Ansible"} {
		if !strings.Contains(final, want) || strings.Contains(final, "Inventory") {
			t.Fatalf("failed step: %q", final)
		}
	}
}

func TestSetupBoardRetainsFastStepsAndReuse(t *testing.T) {
	opts := setupFixture(t, true)
	for _, repeat := range []bool{false, true} {
		var args []string
		if !repeat {
			args = []string{"meta", "10.0.0.2"}
		}
		s := prepareFixture(t, opts, args...)
		var buf bytes.Buffer
		s.view = setupTestBoard(&buf, false)
		s.stage("init", "running")
		err := s.run(t.Context())
		s.view.finish(err)
		if err != nil {
			t.Fatal(err)
		}
		stream := buf.String()
		final := stream[strings.LastIndex(stream, "\x1b[J")+3:]
		if strings.Count(final, "✓") != 4 || strings.Contains(final, "\x1b") || strings.Count(strings.TrimSpace(final), "\n") != 3 {
			t.Fatalf("expected four uncolored rows, got %q", final)
		}
		inventory := "Generated pigsty.yml · 1 password"
		if repeat {
			inventory = "Kept pigsty.yml"
		}
		for _, want := range []string{"Existing project reused", "Ansible ready · SSH ready", inventory, "Inventory and Ansible checks passed"} {
			if !strings.Contains(final, want) {
				t.Errorf("missing %q in %q", want, final)
			}
		}
		for _, secret := range []string{"DBUser.DBA", "pg_admin_password", "10.0.0.2", "private-fixture-output", opts.Init.TargetPath} {
			if strings.Contains(stream, secret) {
				t.Errorf("board leaked %q", secret)
			}
		}
	}
}

func TestSetupBoardDraftAndController(t *testing.T) {
	var buf bytes.Buffer
	v := setupTestBoard(&buf, true)
	v.show(setupProject, "Check mirrors")
	v.archive()
	v.show(setupController, "Prepare controller")
	v.controller(&BootData{Mode: "online", Ansible: "bootstrapped", LocalSSH: "repaired"})
	v.show(setupInventory, "Generate pigsty.yml")
	v.inventory(false, true, 13)
	v.show(setupVerify, "Finalize project")
	v.result("Inventory and Ansible checks passed", false)
	v.finish(nil)
	got := buf.String()
	final := got[strings.LastIndex(got, "\x1b[J"):]
	for _, want := range []string{"Signed repos · Ansible installed · SSH configured", "\x1b[1;33m! Inventory", "Generated pigsty.yml · 13 passwords · draft", "✓ Verify"} {
		if !strings.Contains(final, want) {
			t.Errorf("missing %q in %q", want, final)
		}
	}
	if !strings.Contains(got, "\x1b[1;36m") || strings.Contains(final, "\x1b[1;36m") {
		t.Fatal("active color should appear only on the live board")
	}
}

func TestSetupPresentationModes(t *testing.T) {
	old := config.OutputFormat
	t.Cleanup(func() { config.OutputFormat = old })
	t.Setenv("TERM", "xterm")
	t.Setenv("CI", "1")
	config.OutputFormat = config.OUTPUT_TEXT
	if setupTerminal("auto", false) || setupTerminal("plain", false) || !setupTerminal("tui", true) {
		t.Fatal("CI/progress selection")
	}
	t.Setenv("CI", "")
	if setupTerminal("auto", true) {
		t.Fatal("automatic live board in non-interactive mode")
	}
	t.Setenv("TERM", "dumb")
	if setupTerminal("tui", false) {
		t.Fatal("redraw on dumb terminal")
	}
	t.Setenv("TERM", "xterm")
	for _, format := range []string{"json", "json-pretty", "yaml"} {
		config.OutputFormat = format
		if setupTerminal("tui", false) {
			t.Fatalf("live output in %s", format)
		}
	}
}

func TestSetupFailureUsesSafeWorkerActivity(t *testing.T) {
	opts := setupFixture(t, true)
	bootEUID = func() int { return 501 }
	setupBootstrap = bootstrapController
	setupReexec = func(_ []string, w io.Writer, _, _ bool) ReexecOutcome {
		_, _ = io.WriteString(w, "pig-setup:repos\nprivate-body\n")
		b, _ := json.Marshal(output.Fail(output.CodeStyBootstrapFailed, "private-body").WithData(&BootData{Kind: BootResultKind, RepositoryRollback: "restored", Warnings: []string{"private-body"}}))
		return ReexecOutcome{Started: true, Err: errors.New("exit 1"), ExitCode: 1, Output: b}
	}
	s := prepareFixture(t, opts, "meta", "10.0.0.2")
	result := s.Execute(context.Background(), true)
	b, _ := json.Marshal(result)
	if result.Success || !strings.Contains(result.Message, "signing keys") || strings.Contains(string(b), "private-body") || !strings.Contains(result.Text(), "rollback: restored") || !strings.Contains(result.Text(), "partial system changes") {
		t.Fatalf("failure summary: %s", b)
	}
}

func TestSetupDeniedBeforeBootstrap(t *testing.T) {
	opts := setupFixture(t, true)
	bootEUID = func() int { return 501 }
	setupBootstrap = bootstrapController
	setupReexec = func(_ []string, _ io.Writer, _, _ bool) ReexecOutcome {
		return ReexecOutcome{Err: errors.New("sudo denied"), ExitCode: 3}
	}
	s := prepareFixture(t, opts, "meta", "10.0.0.2")
	r := s.Execute(t.Context(), true)
	if r.Code != output.CodeStyBootstrapPermissionDenied || !strings.Contains(r.Message, "sudo") ||
		strings.Contains(r.Text(), "partial system changes") || len(r.NextActions) != 0 {
		t.Fatalf("denied before bootstrap: %s", r.Text())
	}
}

func TestSetupInterruptedWorkerIsNotASudoDenial(t *testing.T) {
	opts := setupFixture(t, true)
	bootEUID = func() int { return 501 }
	setupBootstrap = bootstrapController
	setupReexec = func(_ []string, w io.Writer, _, _ bool) ReexecOutcome {
		_, _ = io.WriteString(w, "pig-setup:install\nprivate-body\n")
		return ReexecOutcome{Started: true, Err: errors.New("interrupted"), ExitCode: 1}
	}
	s := prepareFixture(t, opts, "meta", "10.0.0.2")
	result := s.Execute(t.Context(), true)
	if result.Code != output.CodeStyBootstrapFailed || !strings.Contains(result.Message, "verify") ||
		strings.Contains(result.Text(), "sudo") || strings.Contains(result.Text(), "private-body") {
		t.Fatalf("interrupted worker: %s", result.Text())
	}
}

func TestSetupCompactConfirmation(t *testing.T) {
	opts := setupFixture(t, false)
	opts.Conf.PGVersion = "17"
	s := prepareFixture(t, opts, "rich")
	warning, action := s.Confirmation()
	if action != "Pigsty setup · "+s.data.Home+" · rich · PG 17" ||
		!strings.Contains(warning, "may replace repos") || strings.ContainsAny(warning+action, "\r\n") {
		t.Fatalf("confirmation: %q / %q", warning, action)
	}
	if plan := s.Plan().Text(); !strings.Contains(plan, "auto IP") || !strings.Contains(plan, "generate passwords") {
		t.Fatalf("lost plan details: %s", plan)
	}
}

func TestSetupConfirmationOnRefresh(t *testing.T) {
	opts := setupFixture(t, true)
	opts.Init.Force, opts.Keep = true, true
	setupFile(t, filepath.Join(opts.Init.TargetPath, "pigsty.yml"), setupTemplate)
	s := prepareFixture(t, opts)
	warning, action := s.Confirmation()
	if !strings.Contains(warning, "keep repos") || !strings.Contains(action, "replace Pigsty source") ||
		!strings.Contains(action, "keep pigsty.yml") || !strings.Contains(action, "draft") ||
		strings.Contains(action, "DBUser.DBA") {
		t.Fatalf("refresh: %q / %q", warning, action)
	}
}

func TestSetupNextActionsForDefaultHome(t *testing.T) {
	opts := setupFixture(t, false)
	opts.Init.TargetPath = ""
	s := prepareFixture(t, opts)
	s.data.LocalReady = true
	actions := s.nextActions()
	if len(actions) != 2 || actions[0].Command != "pig inv edit" || actions[0].Required || actions[1].Command != "pig sty deploy" {
		t.Fatalf("default: %+v", actions)
	}
	s.opts.ExplicitHome = s.data.Home
	for _, a := range s.nextActions() {
		if !strings.Contains(a.Command, " -H ") {
			t.Fatalf("explicit Home could override a configured project: %+v", a)
		}
	}
}

func TestSetupRecapKeepsStagesInStructuredOutput(t *testing.T) {
	opts := setupFixture(t, true)
	s := prepareFixture(t, opts, "meta", "10.0.0.2")
	r := s.Execute(t.Context(), true)
	body := r.Text()
	if !r.Success || strings.Count(body, "\n") != 3 || strings.Contains(body, "publish") || !strings.Contains(body, "pigsty.yml") || !strings.Contains(body, "PG 18") {
		t.Fatalf("recap: %q", body)
	}
	suffix := " -H '" + opts.Init.TargetPath + "'"
	edit, deploy := "pig inv edit"+suffix, "pig sty deploy"+suffix
	if !strings.HasSuffix(body, "  → "+edit+"  # optional\n  → "+deploy) ||
		len(r.NextActions) != 2 || r.NextActions[0].Command != edit || r.NextActions[0].Required || r.NextActions[1].Command != deploy {
		t.Fatalf("next actions: %q / %+v", body, r.NextActions)
	}
	if len(s.data.Stages) != 5 || s.data.Stages[4].Status != "published" {
		t.Errorf("lost machine stages: %+v", s.data.Stages)
	}
}
