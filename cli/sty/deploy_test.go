package sty

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"testing/iotest"
	"time"
	"unicode/utf8"

	"pig/internal/output"
)

func testDeployView() (*deployView, *bytes.Buffer) {
	v := newDeployView(os.Stderr, "deploy.yml", "plain")
	var buf bytes.Buffer
	v.out = &buf
	return v, &buf
}

func TestDeployMilestones(t *testing.T) {
	v, buf := testDeployView()
	send := func(e deployEvent) {
		e.Seq = v.seq + 1
		v.observe(e, v.last.Add(time.Second))
	}
	send(deployEvent{Kind: "start"})
	send(deployEvent{Kind: "play", Label: "IDENTITY"})
	send(deployEvent{Kind: "task", Label: "node-id"})
	send(deployEvent{Kind: "ok", Host: 1})
	send(deployEvent{Kind: "play", Label: "VAULT INIT"})
	send(deployEvent{Kind: "empty"})
	send(deployEvent{Kind: "play", Label: "MINIO INIT"})
	send(deployEvent{Kind: "task"})
	send(deployEvent{Kind: "skip", Host: 2})
	send(deployEvent{Kind: "play", Label: "PGSQL INIT"})
	send(deployEvent{Kind: "task", Label: "pg_replica", Name: "wait for postgres replica"})
	send(deployEvent{Kind: "run", Host: 2})
	send(deployEvent{Kind: "run", Host: 3})
	send(deployEvent{Kind: "ok", Host: 2})
	send(deployEvent{Kind: "retry", Host: 3})
	board := strings.Join(v.frame(90, 24, v.last.Add(2*time.Minute), false), "\n")
	for _, want := range []string{"✓ Node identity", "– Vault", "– Object storage", "▶ Replicas", "· Data & backup", "PGSQL INIT  /  wait for postgres replica", "pending 1", "elapsed 02:04", "02:00 ago"} {
		if !strings.Contains(board, want) {
			t.Errorf("missing %q:\n%s", want, board)
		}
	}
	send(deployEvent{Kind: "ok", Host: 3})
	send(deployEvent{Kind: "task", Label: "pg_db"})
	send(deployEvent{Kind: "failed", Host: 3})
	send(deployEvent{Kind: "task", Label: "private", Name: "secret"})
	send(deployEvent{Kind: "ok", Host: 3})
	send(deployEvent{Kind: "task", Label: "pg_register"})
	send(deployEvent{Kind: "ok", Host: 2})
	send(deployEvent{Kind: "recap", Hosts: 3, OK: 5, Changed: 1, Rescued: 1})
	v.finish(v.last, nil)
	if v.step != pgMonitor || len(v.waiting) != 0 || v.incomplete {
		t.Fatalf("unexpected state: %+v", v.deployState)
	}
	for _, want := range []string{"Protected task", "Ansible finished", "failed 0", "rescued 1"} {
		if !strings.Contains(buf.String(), want) {
			t.Errorf("missing %s: %s", want, buf)
		}
	}
	if strings.ContainsAny(buf.String(), "\x1b\r") || strings.Contains(buf.String(), "secret") {
		t.Fatalf("unsafe plain log: %s", buf)
	}
}

func TestDeployUnknownParallelAndIncomplete(t *testing.T) {
	v, buf := testDeployView()
	for i, event := range []deployEvent{
		{Kind: "play", Label: "secret-play\x1b[2J"},
		{Kind: "task", Label: "secret-tag", Name: "secret-data"},
		{Kind: "ok", Host: 2},
		{Kind: "play", Label: "PGSQL INIT", Parallel: true},
		{Kind: "task", Label: "pg_db"},
		{Kind: "run", Host: 1},
		{Kind: "task", Label: "pg_replica"},
		{Kind: "run", Host: 2},
		{Kind: "ok", Host: 1},
	} {
		event.Seq = i + 1
		v.observe(event, v.last)
	}
	if v.step != -1 || v.marks[pgInstall].seen || len(v.waiting) != 1 || v.playName() != "PGSQL INIT" || v.title != "Parallel tasks" {
		t.Fatalf("parallel progress %+v", v.deployState)
	}
	v.observe(deployEvent{Seq: 11, Kind: "unreachable", Host: 2}, v.last)
	v.finish(v.last, errors.New("secret failure"))
	for _, want := range []string{"PLAY 1", "Ansible failed", "unreachable", "incomplete", "No Ansible recap"} {
		if !strings.Contains(buf.String(), want) {
			t.Errorf("missing %s: %s", want, buf)
		}
	}
	if strings.Contains(buf.String(), "secret") || strings.Contains(buf.String(), "✓") {
		t.Fatal(buf.String())
	}
}

func TestDeployObservedChecks(t *testing.T) {
	v, _ := testDeployView()
	for _, e := range []deployEvent{
		{Kind: "play", Label: "PGSQL INIT"},
		{Kind: "task", Name: "check postgres primary ready"},
		{Kind: "ok", Host: 1},
		{Kind: "skip", Host: 2},
		{Kind: "task", Name: "recheck postgres primary ready"},
		{Kind: "ok", Host: 1},
		{Kind: "task", Name: "check postgres replica ready"},
		{Kind: "skip", Host: 1},
		{Kind: "ok", Host: 2},
		{Kind: "failed", Host: 3},
		{Kind: "task", Label: "private", Name: "check pgbouncer ready"},
		{Kind: "ok", Host: 1},
		{Kind: "recap", Hosts: 3, Failures: 1},
	} {
		e.Seq = v.seq + 1
		v.apply(e, v.last)
	}
	if got := v.checkSummary(); got != "\n  Playbook readiness checks  primary 1/1  replica 1/2" {
		t.Fatal(got)
	}
	v.incomplete = true
	if strings.Contains(v.summary(), "readiness") {
		t.Fatal("partial stream reported readiness")
	}
}

func TestDeployFrameFitsTerminal(t *testing.T) {
	v, _ := testDeployView()
	v.issue = "fake issue"
	v.apply(deployEvent{Seq: 1, Kind: "play", Label: "REPO"}, v.last)
	v.terminal = os.Stderr
	for range 12 {
		v.observe(deployEvent{Seq: v.seq + 1, Kind: "task", Label: "repo_pkg", Action: "command"}, v.last)
	}
	ansi := regexp.MustCompile("\x1b\\[[0-9;]*m")
	for _, color := range []bool{true, false} {
		v.color = color
		for _, width := range []int{1, 16, 35, 36, 40, 51, 75, 76, 79, 110} {
			for _, height := range []int{2, 5, 10, 12, 13, 14, 17, 18, 24, 32} {
				lines := v.frame(width, height, v.began.Add(32*time.Hour), false)
				if len(lines) > height {
					t.Fatalf("got %d rows for %d x %d", len(lines), width, height)
				}
				for _, line := range lines {
					if !color && strings.ContainsRune(line, '\x1b') {
						t.Fatal("unexpected color")
					}
					if utf8.RuneCountInString(ansi.ReplaceAllString(line, "")) > width {
						t.Fatalf("overflow at width %d: %q", width, line)
					}
				}
			}
		}
	}
}

func TestDeployPlanAndObservedTasks(t *testing.T) {
	v, _ := testDeployView()
	send := func(e deployEvent, pos int) {
		t.Helper()
		e.Seq = v.seq + 1
		v.observe(e, v.last)
		if v.position != pos {
			t.Fatalf("%s: got %d want %d", e.Kind, v.position, pos)
		}
	}
	send(deployEvent{Kind: "start", Total: 5}, 0)
	send(deployEvent{Kind: "play", Label: "VAULT INIT", End: 2}, 0)
	send(deployEvent{Kind: "empty"}, 2)
	send(deployEvent{Kind: "play", Label: "PGSQL INIT", Position: 2, End: 5}, 2)
	send(deployEvent{Kind: "task", Position: 3}, 3)
	send(deployEvent{Kind: "task"}, 3) // dynamic include
	send(deployEvent{Kind: "item", Host: 1}, 3)
	send(deployEvent{Kind: "ok", Host: 1}, 3)
	send(deployEvent{Kind: "ok", Host: 2}, 3)
	if v.tasks != 2 || v.items != 1 || v.ok != 2 || !strings.Contains(v.progress(80, false), "Plan 3/5") {
		t.Fatal("task, item and host counts must be independent")
	}
	send(deployEvent{Kind: "task", Position: 5}, 5)
	send(deployEvent{Kind: "play", Label: "PGSQL INIT", Position: 2, End: 5}, 5) // serial batch
	send(deployEvent{Kind: "task", Position: 3}, 5)
	send(deployEvent{Kind: "recap", Hosts: 2}, 5)
	if !strings.Contains(v.progress(80, false), "99%") {
		t.Fatal("premature completion")
	}
	v.finish(v.last, errors.New("failed"))
	if strings.Contains(v.progress(80, true), "100%") {
		t.Fatal("failed deployment showed completion")
	}
	v.finish(v.last, nil)
	if !strings.Contains(v.progress(80, true), "100%") {
		t.Fatal("missing completion")
	}
	v.incomplete = true
	if got := v.progress(80, true); !strings.Contains(got, "Task 4") || strings.Contains(got, "%") {
		t.Fatal(got)
	}
}

func TestDeployVerboseEventWindow(t *testing.T) {
	v, _ := testDeployView()
	v.level = 1
	v.terminal = os.Stderr
	send := func(e deployEvent) {
		e.Seq = v.seq + 1
		v.observe(e, v.last.Add(time.Second))
	}
	send(deployEvent{Kind: "play", Label: "PGSQL INIT"})
	for range 11 {
		send(deployEvent{Kind: "task", Label: "pg_db", Action: "template"})
		send(deployEvent{Kind: "ok", Host: 1})
	}
	send(deployEvent{Kind: "task", Label: "private", Name: "pg_db", Action: "copy"})
	send(deployEvent{Kind: "task", Action: "secret", Name: "secret"})
	if len(v.events) != 10 || !strings.Contains(v.events[0], "#8  Provision databases  [pg_db]  · template") {
		t.Fatal(v.events)
	}
	if !strings.Contains(v.events[8], "Protected task") || strings.Contains(strings.Join(v.events, ""), "copy") || strings.Contains(v.events[9], "secret") {
		t.Fatal("unsafe label in event window")
	}
	for _, width := range []int{60, 79, 109} {
		lines := v.frame(width, 32, v.last, false)
		if !strings.Contains(lines[len(lines)-11], " Events ") {
			t.Fatal("expected 10 visible events")
		}
	}
	v.level = 1
	send(deployEvent{Kind: "ok", Host: 1})
	if !strings.Contains(v.events[9], "OK       host #1") {
		t.Fatal(v.events[9])
	}
	v.level = -1
	if strings.Contains(strings.Join(v.frame(79, 24, v.last, false), ""), " Events ") {
		t.Fatal("quiet board leaked event window")
	}
}

func TestDeployDetailLevels(t *testing.T) {
	v, _ := testDeployView()
	v.level, v.terminal = deployEventWindow, os.Stderr
	send := func(e deployEvent) {
		e.Seq = v.seq + 1
		v.observe(e, v.last.Add(time.Second))
	}
	send(deployEvent{Kind: "play", Label: "ETCD INIT"})
	send(deployEvent{Kind: "task", Label: "etcd_config", Tag: "etcd_files", Name: "render etcd files", Action: "template"})
	for i := 1; i <= 3; i++ {
		send(deployEvent{Kind: "run", Host: i, Target: fmt.Sprintf("192.0.2.%d", i), Node: fmt.Sprintf("node-%d", i)})
	}
	send(deployEvent{Kind: "item", Host: 1, Item: "etcd.conf", Length: 3, Outcome: "changed"})
	send(deployEvent{Kind: "item", Host: 1, Item: "etcd.service", Length: 3, Outcome: "ok"})
	send(deployEvent{Kind: "retry", Host: 2})
	events := strings.Join(v.events, "\n")
	for _, want := range []string{"render etcd files  [etcd_files]", "etcd.conf · item 1/3 · changed", "etcd.service · item 2/3 · ok", "retry 1"} {
		if !strings.Contains(events, want) || strings.Contains(events, "Configure etcd") {
			t.Fatalf("want %q in:\n%s", want, events)
		}
	}

	v.level = deployOverview
	overview := strings.Join(v.frame(99, 24, v.last, false), "\n")
	if strings.Count(overview, "pending") != 1 || !strings.Contains(overview, "hosts 3   ok 0   skipped 0   retries 1   items 2") ||
		strings.Contains(overview, "192.0.2.") || strings.Contains(overview, "longest") || strings.Contains(overview, " Events ") {
		t.Fatal(overview)
	}
	v.transcript = &deployTranscript{tail: deployTail{"native result"}}
	for _, size := range [][2]int{{79, 24}, {110, 32}, {46, 19}, {79, 14}} {
		w, h := size[0], size[1]
		v.level = deployHostTable
		base := v.frame(w, h, v.last, false)
		if strings.Contains(strings.Join(base, "\n"), "etcd.conf") {
			t.Fatal("previous item in the current host table")
		}
		for _, level := range []int{deployEventWindow, deployNativeWindow} {
			v.level = level
			lines := v.frame(w, h, v.last, false)
			if len(lines) > h || len(lines) < len(base) || strings.Join(lines[:len(base)], "\n") != strings.Join(base, "\n") {
				t.Fatalf("level %d displaced the board at %dx%d:\n%s", level, w, h, strings.Join(lines, "\n"))
			}
			if h-len(base) >= 2 {
				tail := strings.Join(lines[len(base):], "\n")
				if strings.Contains(tail, "native result") != (level == deployNativeWindow) || strings.Contains(tail, " Events ") != (level == deployEventWindow) {
					t.Fatal(tail)
				}
			}
		}
	}
	v.level = deployEventWindow
	send(deployEvent{Kind: "task", Label: "private", Name: "hidden title", Action: "template", Tag: "hidden_tag"})
	send(deployEvent{Kind: "item", Host: 1, Item: "hidden item", Message: "hidden message"})
	send(deployEvent{Kind: "task", Label: "etcd_config", Name: "reload service", Action: "command"})
	send(deployEvent{Kind: "failed", Host: 2})
	if strings.Contains(strings.Join(v.events, "\n"), "hidden") || !strings.Contains(v.issue, "ETCD INIT / reload service") {
		t.Fatal(v.events)
	}
}

func TestDeployLevelPlans(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "pigsty.yml")
	setupFile(t, path, setupTemplate)
	setupFile(t, filepath.Join(dir, "deploy.yml"), "- hosts: all\n")
	for _, tc := range []struct {
		level                                  int
		mode                                   string
		structured, noStatus, checks, sampling bool
	}{
		{-1, "tui", false, false, true, false},
		{0, "auto", false, false, true, true},
		{1, "plain", false, false, true, false},
		{2, "tui", false, true, false, true},
		{3, "auto", false, false, false, false},
		{4, "tui", false, false, false, false},
		{4, "auto", true, false, true, false},
		{4, "raw", true, true, false, false},
		{1, "raw", false, false, false, false},
	} {
		opts := DeployOptions{PigstyHome: dir, PigstyConfig: path, Progress: tc.mode, Structured: tc.structured, NoStatus: tc.noStatus, Verbosity: tc.level}
		plan, failure := opts.Plan()
		if failure != nil {
			t.Fatal(failure)
		}
		if (len(plan.Verifications) > 0) != tc.checks || strings.Contains(strings.Join(plan.Risks, " "), "Ansible du") != tc.sampling {
			t.Fatalf("%+v: %+v", tc, plan)
		}
		if tc.level > 0 && !strings.Contains(plan.Actions[0].Description, "-"+strings.Repeat("v", tc.level)) {
			t.Fatalf("%+v: %s", tc, plan.Actions[0].Description)
		}
	}
}

func TestDeployPlainMilestones(t *testing.T) {
	v, buf := testDeployView()
	v.level = deployOverview
	for _, e := range []deployEvent{
		{Kind: "play", Label: "IDENTITY"},
		{Kind: "task", Label: "node-id"},
		{Kind: "task", Label: "node-id"},
		{Kind: "task", Label: "pg-id"},
		{Kind: "play", Label: "IDENTITY"},
		{Kind: "task", Label: "node-id"},
	} {
		e.Seq = v.seq + 1
		v.observe(e, v.last)
	}
	if strings.Count(buf.String(), "Node identity") != 2 || strings.Count(buf.String(), "DB identity") != 1 || strings.Contains(buf.String(), "TASK") {
		t.Fatal(buf.String())
	}
}

func TestDeployHostLabels(t *testing.T) {
	v, _ := testDeployView()
	v.level = 1
	v.terminal = os.Stderr
	send := func(e deployEvent) {
		e.Seq = v.seq + 1
		v.observe(e, v.last.Add(time.Second))
	}
	send(deployEvent{Kind: "play", Label: "PGSQL INIT"})
	send(deployEvent{Kind: "task", Name: "check postgres replica ready"})
	names := []string{"10.10.10.13", "localhost", "2001:db8::1", "pg-test-2.example"}
	for i, target := range names {
		send(deployEvent{Kind: "run", Host: i + 1, Target: target})
	}
	frame := strings.Join(v.frame(99, 32, v.last, false), "\n")
	for _, name := range names {
		if !strings.Contains(frame, name) {
			t.Errorf("missing %q in host rows:\n%s", name, frame)
		}
	}
	if line := v.activity(v.last, 79); !strings.Contains(line, "longest 10.10.10.13") {
		t.Fatal(line)
	}
	send(deployEvent{Kind: "changed", Host: 2})
	send(deployEvent{Kind: "retry", Host: 1})
	send(deployEvent{Kind: "unreachable", Host: 1})
	send(deployEvent{Kind: "ok", Host: 3})
	send(deployEvent{Kind: "failed", Host: 4})
	events := strings.Join(v.events, "\n")
	for _, want := range []string{"CHANGED  localhost", "RETRY    10.10.10.13", "10.10.10.13 (unreachable)", "pg-test-2.example (failed)"} {
		if !strings.Contains(events, want) {
			t.Errorf("missing %q in events:\n%s", want, events)
		}
	}
	if strings.Contains(events+frame, "host #") || !strings.Contains(v.issue, "pg-test-2.example") {
		t.Fatal("inconsistent host labels")
	}
	// A result may arrive without a start event. A shared address must
	// never coalesce the readiness results of different inventory hosts.
	send(deployEvent{Kind: "ok", Host: 5, Target: names[0]})
	if !strings.Contains(v.checkSummary(), "replica 3/5") {
		t.Fatal(v.checkSummary())
	}
}

func TestDeployUnsafeHostLabels(t *testing.T) {
	v, buf := testDeployView()
	for i, unsafe := range []string{
		"db\nforged", "db\x1b[2J", "user:pass@db", "postgres://db", "10.0.0.1:22",
		"fe80::1%private", "10.0.999.1", "{{ host }}", "db..local", "private_host", "private-host", "db-secret", strings.Repeat("a", 64),
	} {
		v.observe(deployEvent{Seq: i + 1, Kind: "changed", Host: i + 1, Target: unsafe}, v.last)
		if v.hostLabel(i+1) != fmt.Sprintf("host #%d", i+1) || strings.Contains(buf.String(), unsafe) {
			t.Fatalf("accepted unsafe target %q", unsafe)
		}
	}
}

func TestDeployNativeWindow(t *testing.T) {
	log := &deployTranscript{tail: make(deployTail, 0, deployTailRows)}
	for i := range 15 {
		fmt.Fprintf(log, "line %d\n", i)
	}
	fmt.Fprint(log, "\x1b[33mjoined")
	fmt.Fprint(log, "\t中文\x1b[0m\r\npartial")
	lines := log.lines()
	if len(lines) != 10 || lines[0] != "line 7" || lines[8] != "joined 中文" || lines[9] != "partial" {
		t.Fatal(lines)
	}
	for width, want := range map[int]string{0: "", 1: "…", 7: "joined…", 10: "joined 中…", 11: "joined 中文"} {
		if got := clipNative(lines[8], width); got != want {
			t.Fatalf("at %d columns got %q, want %q", width, got, want)
		}
	}
	fmt.Fprint(log, strings.Repeat("x", 1<<20))
	if len(log.partial) > 4096 {
		t.Fatal("unbounded line buffer")
	}
	fmt.Fprint(log, "\n\x1b[2Jbad\a\n")
	v, _ := testDeployView()
	v.level, v.transcript = 2, log
	board := strings.Join(v.frame(79, 24, v.last, false), "\n")
	if strings.ContainsAny(board, "\x1b\a") || !strings.Contains(board, " Ansible output ") || !strings.Contains(board, "bad") {
		t.Fatal("native output missing or includes terminal controls")
	}
}

func TestDeployPrivateLogs(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	for range 2 {
		file, err := newDeployLog()
		if err != nil {
			t.Fatal(err)
		}
		info, err := file.Stat()
		file.Close()
		if err != nil || info.Mode().Perm() != 0600 {
			t.Fatal("expected a private log file")
		}
	}
	logs := filepath.Join(dir, ".pig", "logs", "deploy")
	names, err := os.ReadDir(logs)
	if err != nil || len(names) != 2 {
		t.Fatal("expected unique log names")
	}
	if err := os.Chmod(logs, 0755); err != nil {
		t.Fatal(err)
	}
	if _, err := newDeployLog(); err == nil {
		t.Fatal("accepted shared log directory")
	}
	other := t.TempDir()
	t.Setenv("HOME", other)
	if err := os.Symlink(dir, filepath.Join(other, ".pig")); err != nil {
		t.Fatal(err)
	}
	if _, err := newDeployLog(); err == nil {
		t.Fatal("followed a symlink")
	}
}

func TestDeployLogWriteFailure(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	file, err := newDeployLog()
	if err != nil {
		t.Fatal(err)
	}
	file.Close() // simulate a failing destination
	log := &deployTranscript{file: file, tail: make(deployTail, 0, deployTailRows)}
	const native = "secret result\n"
	n, err := log.Write([]byte(native))
	if n != len(native) || err != nil || log.err == nil || len(log.lines()) != 1 {
		t.Fatal("log failure interrupted the output stream")
	}
	var buf bytes.Buffer
	log.finish(&buf, true)
	if !strings.Contains(buf.String(), "incomplete Ansible log") || strings.Contains(buf.String(), "secret") {
		t.Fatal("expected a warning without native data")
	}
}

func TestDeployCallbackSearchPath(t *testing.T) {
	dir := t.TempDir()
	cmd := exec.Command(filepath.Join(dir, "ansible-playbook"))
	cmd.Dir = dir
	cmd.Env = []string{"HOME=" + dir, "ANSIBLE_CONFIG=controller.cfg"}
	cfg := filepath.Join(dir, "controller.cfg")
	if err := os.WriteFile(cfg, []byte("[defaults]\ncallback_plugins = ./custom callbacks\n"), 0600); err != nil {
		t.Fatal(err)
	}
	// A missing or incompatible ansible-config must leave the invocation
	// untouched, so the original stdout callback can still load.
	if _, _, err := prepareDeployCallback(cmd); err == nil || len(cmd.ExtraFiles) != 0 || len(cmd.Env) != 2 {
		t.Fatal("overrode an unknown callback path")
	}
	probe := `#!/bin/sh
test "$*" = "dump --format json" && test "$ANSIBLE_CONFIG" = controller.cfg && test -f controller.cfg || exit 1
test "$ANSIBLE_LOG_PATH" = /dev/null || exit 1
printf '%s\n' '[{"name":"OTHER","value":"do-not-export-this-setting"},{"name":"DEFAULT_CALLBACK_PLUGIN_PATH","value":["/custom callbacks","/etc/callbacks"]}]'
`
	if err := os.WriteFile(filepath.Join(dir, "ansible-config"), []byte(probe), 0700); err != nil {
		t.Fatal(err)
	}
	_, cleanup, err := prepareDeployCallback(cmd)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	env := strings.Join(cmd.Env, "\n")
	if !strings.Contains(env, ":/custom callbacks:/etc/callbacks\n") || strings.Contains(env, "do-not-export-this-setting") {
		t.Fatal("did not preserve exactly the configured plugin search path")
	}
}

func TestDeployRecapWithInheritedPipe(t *testing.T) {
	reader := io.MultiReader(strings.NewReader(`{"kind":"recap","seq":1,"hosts":1}`+"\n"), iotest.ErrReader(os.ErrDeadlineExceeded))
	events := make(chan deployEvent, 2)
	readDeployEvents(reader, events)
	v, _ := testDeployView()
	for event := range events {
		v.apply(event, v.last)
	}
	v.finish(v.last, nil)
	if !v.success || v.incomplete {
		t.Fatal("open descriptor invalidated a complete recap")
	}
}

func TestDeployForwardsTermination(t *testing.T) {
	// Run in a separate test process so a regression cannot terminate go test.
	mode := os.Getenv("PIG_TEST_DEPLOY_SIGNAL")
	if mode == "" {
		for _, mode := range []string{"plain", "raw", "json"} {
			cmd := exec.Command(os.Args[0], "-test.run=^TestDeployForwardsTermination$")
			cmd.Env = append(os.Environ(), "PIG_TEST_DEPLOY_SIGNAL="+mode)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("%s: %v\n%s", mode, err, out)
			}
		}
		return
	}
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("ANSIBLE_CALLBACK_PLUGINS", "")
	script := `#!/bin/sh
trap 'exit 42' TERM
kill -TERM "$PPID"
for n in 1 2 3 4 5 6 7 8 9 10; do sleep 0.1; done
exit 1
`
	if err := os.WriteFile(filepath.Join(dir, "ansible-playbook"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	opts := DeployOptions{PigstyHome: dir, PigstyConfig: "pigsty.yml", Progress: mode, Structured: mode == "json", NoLog: true}
	var exit *exec.ExitError
	if !errors.As(runDeployment(opts, "deploy.yml"), &exit) || exit.ExitCode() != 42 {
		t.Fatal("did not wait for the interrupted playbook")
	}
}

func TestDeployObserverRunsOnceAndCleansUp(t *testing.T) {
	for _, kind := range []string{"absent", "malformed", "failure", "inherited", "inherited-output", "success"} {
		t.Run(kind, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("TMPDIR", home)
			t.Setenv("PATH", home+":"+os.Getenv("PATH"))
			t.Setenv("ANSIBLE_CALLBACK_PLUGINS", "/existing")
			for name, body := range map[string]string{
				"install.yml": "---", "pigsty.yml": "---",
				"ansible-playbook": `#!/bin/sh
echo "$*" >> invocations
echo "$ANSIBLE_CALLBACK_PLUGINS" > plugins
echo 'secret subprocess output'
echo 'secret stderr' >&2
case "` + kind + `" in
absent) exit 0 ;;
malformed) printf 'secret-data\n' >&3 ;;
failure) exit 2 ;;
inherited) sleep 5 >/dev/null 2>&1 & ;;
inherited-output) sleep 5 & ;;
esac
printf '%s\n' '{"kind":"play","seq":1,"label":"REPO"}' '{"kind":"recap","seq":2,"hosts":1}' >&3`,
			} {
				if err := os.WriteFile(filepath.Join(home, name), []byte(body), 0700); err != nil {
					t.Fatal(err)
				}
			}
			start := time.Now()
			err := Deploy(DeployOptions{PigstyHome: home, PigstyConfig: filepath.Join(home, "pigsty.yml"), Progress: "plain"})
			if kind == "failure" {
				if lifecycleStatusCode(err) != output.CodeStyDeployFailed {
					t.Fatalf("lost failure: %v", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if strings.HasPrefix(kind, "inherited") && time.Since(start) > 3*time.Second {
				t.Error("waited for detached child")
			}
			invocation, _ := os.ReadFile(filepath.Join(home, "invocations"))
			if string(invocation) != "-i "+filepath.Join(home, "pigsty.yml")+" install.yml\n" {
				t.Fatalf("unexpected invocations: %q", invocation)
			}
			plugins, _ := os.ReadFile(filepath.Join(home, "plugins"))
			path, suffix, _ := strings.Cut(strings.TrimSpace(string(plugins)), ":")
			if _, err := os.Stat(path); !os.IsNotExist(err) || suffix != "/existing" || !strings.Contains(path, "pig-deploy-") {
				t.Errorf("temporary callback path: %q, stat: %v", plugins, err)
			}
			if os.Getenv("ANSIBLE_CALLBACK_PLUGINS") != "/existing" {
				t.Error("changed parent environment")
			}
			files, _ := filepath.Glob(filepath.Join(home, ".pig", "logs", "deploy", "*.log"))
			if len(files) != 1 {
				t.Fatalf("transcripts=%v", files)
			}
			body, err := os.ReadFile(files[0])
			if err != nil || string(body) != "secret subprocess output\nsecret stderr\n" {
				t.Fatalf("missing native transcript: %v", err)
			}
		})
	}
}

// PIG_TEST_ANSIBLE=/absolute/path/to/ansible-playbook go test ./cli/sty -run TestDeployAnsibleCallback -count=1
// Uses only controller actions, with two synthetic hosts and no SSH or facts.
func TestDeployAnsibleCallback(t *testing.T) {
	exe := os.Getenv("PIG_TEST_ANSIBLE")
	if exe == "" {
		t.Skip("PIG_TEST_ANSIBLE not set")
	}
	dir := t.TempDir()
	for name, body := range map[string]string{
		"ansible.cfg": "[defaults]\n",
		"hosts.ini":   "[test]\n192.0.2.10 ansible_connection=local nodename=pg-test-1\nsecret_b ansible_host=192.0.2.11 ansible_connection=local\n",
		"include.yml": "- name: secret inner task\n  debug: {msg: secret}\n  tags: [pg_db]\n",
		"deploy.yml": `
- name: VAULT INIT
  hosts: missing
  gather_facts: false
  tasks:
    - debug: {msg: never}
- name: PGSQL INIT
  hosts: all
  gather_facts: false
  tasks:
    - name: secret
      no_log: true
      debug: {msg: secret}
    - name: wait for postgres replica
      debug: {msg: secret}
      tags: [pg_bootstrap, pg_replica]
    - name: secret item
      debug: {msg: secret}
      changed_when: true
      loop: [one, two]
    - include_tasks: include.yml
    - fail: {msg: secret}
      ignore_errors: true
    - block:
        - fail: {msg: secret}
      rescue:
        - debug: {msg: rescued}
    - debug: {msg: secret}
      tags: [pg_register]
    - fail: {msg: secret}
      when: inject and inventory_hostname == 'secret_b'
`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, inject := range []bool{false, true} {
		cmd := exec.Command(exe, "-i", "hosts.ini", "deploy.yml", "-e", `{"inject":`+strconv.FormatBool(inject)+`}`)
		cmd.Dir = dir
		cmd.Env = []string{"HOME=" + dir, "PATH=" + os.Getenv("PATH"), "LANG=C.UTF-8", "ANSIBLE_CONFIG=" + filepath.Join(dir, "ansible.cfg")}
		reader, cleanup, err := prepareDeployCallback(cmd)
		if err != nil {
			t.Fatal(err)
		}
		defer cleanup()
		v, buf := testDeployView()
		v.level = 1
		err = observeDeployment(cmd, reader, v)
		if (err != nil) != inject || v.incomplete || v.recap.Hosts != 2 || v.recap.Rescued != 2 || v.recap.Ignored != 2 || (v.recap.Failures == 1) != inject {
			t.Fatalf("inject=%t: %v, recap=%+v\n%s", inject, err, v.recap, buf)
		}
		if !v.reached["192.0.2.10"] || v.reached["192.0.2.11"] {
			t.Fatal("alias confused with literal host", v.reached)
		}
		for id, ip := range v.targets {
			if ip == "192.0.2.10" && v.nodes[id] != "pg-test-1" {
				t.Fatal("missing inventory nodename", v.nodes)
			}
		}
		if v.total != 10 || v.position != v.total || v.tasks == 0 {
			t.Fatalf("plan %d/%d, observed %d tasks\n%s", v.position, v.total, v.tasks, buf)
		}
		for _, want := range []string{"skipped (no hosts)", "Protected task", "wait for postgres replica", "Provision databases", "Register database monitoring", "CHANGED  192.0.2.10", "CHANGED  192.0.2.11", "ITEM"} {
			if !strings.Contains(buf.String(), want) {
				t.Errorf("missing %q\n%s", want, buf)
			}
		}
		if strings.Contains(buf.String(), "secret") {
			t.Fatal("callback exposed synthetic data")
		}
	}
}

func TestDeployTaskTable(t *testing.T) {
	v, buf := testDeployView()
	v.terminal = os.Stderr
	send := func(e deployEvent) {
		e.Seq = v.seq + 1
		v.observe(e, v.last.Add(time.Second))
	}
	send(deployEvent{Kind: "start", Total: 120})
	send(deployEvent{Kind: "play", Label: "INFRA INIT", End: 120})
	send(deployEvent{Kind: "task", Label: "grafana", Name: "sync grafana dashboards", Action: "copy", Position: 30})
	for i := 1; i <= 7; i++ {
		node := "pg-" + strings.Repeat("a", i)
		if i == 6 {
			node = "PRIVATE_SENTINEL\x1b[2J"
		}
		send(deployEvent{Kind: "run", Host: i, Target: fmt.Sprintf("192.0.2.%d", i), Node: node})
	}
	initial := v.frame(105, 24, v.last, false)
	v.draw(initial, 24)
	buf.Reset()
	v.draw(initial, 24)
	if buf.Len() != 0 {
		t.Fatal("unchanged frame redrawn")
	}
	send(deployEvent{Kind: "item", Host: 1, Item: "grafana.ini.j2 -> /etc/grafana/grafana.ini", Length: 4, Outcome: "changed", Bytes: new(int64(1024))})
	if rows := strings.Join(v.hostRows(150, 14, v.last), "\n"); !strings.Contains(rows, "grafana.ini.j2 -> /etc/grafana/grafana.ini · item 1/4 · changed · 1024 bytes") {
		t.Fatal(rows)
	}
	send(deployEvent{Kind: "item", Host: 1, Item: "dashboard.yml", Length: 4, Outcome: "ok", Bytes: new(int64(256))})
	send(deployEvent{Kind: "retry", Host: 2})
	send(deployEvent{Kind: "changed", Host: 7})
	send(deployEvent{Kind: "skip", Host: 3})
	current := v.frame(105, 24, v.last, false)
	screen := strings.Join(current, "\n")
	for _, label := range []string{v.began.Format("15:04:05"), "Elapsed", "25%", "INFRA INIT  /  sync grafana dashboards", "Nodename", "Module", "dashboard.yml · item 2/4 · ok · 256 bytes", "retry 1", "CHANGED", "SKIP"} {
		if !strings.Contains(screen, label) {
			t.Errorf("missing %q\n%s", label, screen)
		}
	}
	if strings.Contains(screen, "PRIVATE") || strings.Contains(screen, " Events ") || strings.Contains(screen, "item 1/4") || len(v.events) > 0 || len(current) != len(initial) {
		t.Fatal(screen)
	}
	if current[10] != strings.Repeat("─", 105) || !strings.HasPrefix(current[11], "Task 1   elapsed ") || current[12] != current[10] ||
		!strings.HasPrefix(current[13], "INFRA INIT  /  sync grafana dashboards") || !strings.HasSuffix(current[13], "[grafana]") ||
		strings.Join(strings.Fields(current[14]), " ") != "IP Nodename Status Module Message" {
		t.Fatal("expected status and divider between milestones and task", screen)
	}
	table := strings.Join(current[14:], "\n")
	if strings.Contains(strings.ToLower(table), "elapsed") || strings.Contains(table, "[grafana]") || strings.Contains(screen, "Provision Grafana") {
		t.Fatal("timer repeated in host table", screen)
	}
	found, module := 0, -1
	for i, line := range current {
		if !strings.HasPrefix(line, "192.0.2.") {
			continue
		}
		found++
		if found == 1 {
			module = strings.Index(line, "copy")
		}
		if strings.Fields(line)[0] != strings.Fields(initial[i])[0] || module < 0 || strings.Index(line, "copy") != module {
			t.Fatal("host or module moved", line, screen)
		}
	}
	if found != 7 {
		t.Fatal(screen)
	}
	v.draw(current, 24)
	if strings.Contains(buf.String(), "Plan 30") || strings.Contains(buf.String(), "Prepare") || strings.Contains(buf.String(), "\x1b[J") || strings.Contains(buf.String(), "\n") {
		t.Fatal("redrawing unchanged lines", buf.String())
	}
	for i := 1; i <= 6; i++ {
		send(deployEvent{Kind: "ok", Host: i})
	}
	if len(v.hostRows(100, 20, v.last)) != 8 || len(v.waiting) != 0 {
		t.Fatal("completed rows disappeared")
	}
	for _, width := range []int{36, 42, 55, 66, 80, 100} {
		for h := 5; h <= 28; h++ {
			rows := v.frame(width, h, v.last, false)
			if len(rows) > h {
				t.Fatal("too many rows", h, rows)
			}
			for _, row := range rows {
				if utf8.RuneCountInString(row) > width {
					t.Fatalf("overflow %d: %q", width, row)
				}
			}
		}
	}
	send(deployEvent{Kind: "task", Label: "private", Action: "copy", Name: "sync grafana dashboards"})
	send(deployEvent{Kind: "ok", Host: 8, Target: "192.0.2.8"})
	rows := strings.Join(v.frame(100, 24, v.last, false), "\n")
	if strings.Contains(rows, "Nodename") || strings.Contains(rows, "copy") || strings.Contains(rows, "dashboard") || !strings.Contains(rows, "Protected task") || strings.Count(rows, "192.0.2.") != 1 {
		t.Fatal(rows)
	}
}

func TestDeployTaskMessages(t *testing.T) {
	v, _ := testDeployView()
	send := func(e deployEvent) {
		e.Seq = v.seq + 1
		v.observe(e, v.last.Add(time.Second))
	}
	send(deployEvent{Kind: "play", Label: "INFRA INIT"})
	send(deployEvent{Kind: "task", Label: "grafana", Name: "wait for grafana service online", Action: "uri"})
	send(deployEvent{Kind: "run", Host: 1, Target: "10.10.10.10", Node: "pg-meta-1"})
	for i, outcome := range []string{"skipped", "failed", "ok"} {
		send(deployEvent{Kind: "item", Host: 1, Length: 3, Outcome: outcome, HTTP: []int{0, 503, 200}[i]})
		rows := v.hostRows(79, 8, v.last)
		want := []string{"item 1/3 · skipped", "item 2/3 · failed · HTTP 503", "item 3/3 · ok · HTTP 200"}[i]
		if len(rows) != 2 || !strings.Contains(rows[1], want) || len(v.waiting) != 1 {
			t.Fatal(rows)
		}
	}
	send(deployEvent{Kind: "failed", Host: 1})
	if row := v.hostRows(79, 8, v.last)[1]; !strings.Contains(row, "3 items") || strings.Contains(row, "HTTP 200") || len(v.waiting) != 0 {
		t.Fatal(row)
	}
	for _, tc := range []struct {
		action string
		event  deployEvent
		want   string
	}{
		{"command", deployEvent{RC: new(0)}, "rc=0"},
		{"shell", deployEvent{RC: new(2)}, "rc=2"},
		{"package", deployEvent{State: "current"}, "Nothing to do"},
		{"systemd", deployEvent{State: "started"}, "started"},
		{"systemd", deployEvent{State: "secret\x1b[2J"}, ""},
		{"secret", deployEvent{State: "started", HTTP: 200, RC: new(0)}, ""},
		{"uri", deployEvent{HTTP: 700}, ""},
	} {
		if got := tc.event.moduleMessage(tc.action); got != tc.want {
			t.Fatalf("%s: got %q, want %q", tc.action, got, tc.want)
		}
	}
}

func TestDeployHeadingAndLongItem(t *testing.T) {
	v, _ := testDeployView()
	send := func(e deployEvent) {
		e.Seq = v.seq + 1
		v.apply(e, v.last)
	}
	send(deployEvent{Kind: "play", Label: "ETCD INIT"})
	send(deployEvent{Kind: "task", Name: "generate etcd config", Label: "etcd_config", Tag: "etcd_config_file", Action: "template"})
	send(deployEvent{Kind: "run", Host: 1, Target: "10.10.10.10", Node: "pg-meta-1"})
	item := "etcd.conf -> /etc/etcd/etcd.conf mode=0644 owner=etcd group=etcd " + strings.Repeat("extra ", 10) + "last"
	send(deployEvent{Kind: "item", Host: 1, Item: item, Outcome: "changed"})
	for _, width := range []int{60, 79, 144, 200, 238} {
		title := v.taskHeading(width)
		if !strings.HasPrefix(title, "ETCD INIT  /  generate etcd config") || !strings.HasSuffix(title, "[etcd_config_file]") || len(title) != width {
			t.Fatal(title)
		}
		row := v.hostRows(width, 6, v.last)[1]
		if strings.Contains(row, "[etcd_") || utf8.RuneCountInString(row) != width || strings.ContainsAny(row, "\r\n") {
			t.Fatal(row)
		}
		if width <= 144 && !strings.HasSuffix(row, "…") || width >= 200 && !strings.Contains(row, item+" · item 1 · changed") {
			t.Fatal(row)
		}
	}
	send(deployEvent{Kind: "changed", Host: 1})
	if row := v.hostRows(238, 6, v.last)[1]; !strings.Contains(row, item+" · 1 item") {
		t.Fatal(row)
	}
	if fit("目录文件", 6) != "目录… " || fit("目录文件", 5) != "目录…" {
		t.Fatal("wide characters broke clipping")
	}
	for _, unsafe := range []string{"postgres://admin:pass@host/db", "word\nforged", "x\x1b[2J", "password=hidden", "secret-value"} {
		send(deployEvent{Kind: "task", Name: unsafe, Tag: unsafe, Action: "copy"})
		send(deployEvent{Kind: "item", Host: 1, Item: unsafe})
		if strings.Contains(strings.Join(v.frame(180, 24, v.last, false), "\n"), unsafe) {
			t.Fatalf("displayed %q", unsafe)
		}
	}
}

// Observe the pipe itself so even a short-lived item and a protected task
// are covered independently of the terminal refresh interval.
func TestDeployAnsibleDisplayFields(t *testing.T) {
	exe := os.Getenv("PIG_TEST_ANSIBLE")
	if exe == "" {
		t.Skip("PIG_TEST_ANSIBLE not set")
	}
	dir := t.TempDir()
	setupFile(t, filepath.Join(dir, "ansible.cfg"), "[defaults]\n")
	setupFile(t, filepath.Join(dir, "templates", "packages.j2"), "patroni postgresql18-contrib\n")
	setupFile(t, filepath.Join(dir, "deploy.yml"), `
- name: ETCD INIT
  hosts: localhost
  connection: local
  gather_facts: false
  vars:
    target_name: PRIVATE_SENTINEL
    target_value: violet-orchid-938
    entries: [{name: "{{ target_value }}"}, {key: "{{ target_value }}"}]
  tasks:
    - name: generate etcd config
      tags: [etcd_config_file, etcd_config]
      debug: {msg: "{{ config_file }}"}
      loop_control: {loop_var: config_file, label: "{{ config_file.password }}"}
      loop:
        - {src: etcd.conf, dest: /etc/etcd/etcd.conf, mode: "0644", password: PRIVATE_SENTINEL}
    - name: check {{ target_name }}
      debug: {msg: PRIVATE_SENTINEL}
      loop: [postgresql18-server, "postgres://admin:PRIVATE_SENTINEL@example/db"]
    - name: check status output
      debug: {msg: "all database services are ready"}
    - name: check mapped items
      debug: {msg: "{{ item }}"}
      loop: "{{ entries }}"
    - name: check templated items
      debug: {msg: "{{ item }}"}
      loop:
        - {src: "{{ target_value }}", dest: "/tmp/{{ target_value }}"}
        - "{{ target_value }}"
    - name: download repo packages
      shell: ":"
      loop: "{{ lookup('template', 'packages.j2').splitlines() | reject('equalto', '') | list }}"
    - name: protect config
      no_log: true
      debug: {msg: "{{ item }}"}
      loop: [never-shown]
`)
	cmd := exec.Command(exe, "-i", "localhost,", "deploy.yml")
	cmd.Dir = dir
	cmd.Env = []string{"HOME=" + dir, "PATH=" + os.Getenv("PATH"), "LANG=C.UTF-8", "ANSIBLE_CONFIG=" + filepath.Join(dir, "ansible.cfg")}
	reader, cleanup, err := prepareDeployCallback(cmd)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	cmd.ExtraFiles[0].Close()
	_ = reader.SetReadDeadline(time.Now().Add(20 * time.Second))
	body, err := io.ReadAll(reader)
	if runErr := cmd.Wait(); runErr != nil || err != nil {
		t.Fatalf("command %v, read %v", runErr, err)
	}
	for _, forbidden := range []string{"PRIVATE_SENTINEL", "postgres://", "never-shown", "protect config", "violet-orchid-938"} {
		if bytes.Contains(body, []byte(forbidden)) {
			t.Fatal("callback exposed protected data")
		}
	}
	for _, want := range []string{"generate etcd config", "etcd_config_file", "etcd.conf -> /etc/etcd/etcd.conf mode=0644", "check {{ target_name }}", "postgresql18-server", "patroni postgresql18-contrib", "all database services are ready"} {
		if !bytes.Contains(body, []byte(want)) {
			t.Fatalf("missing %q in events: %s", want, body)
		}
	}
}

func TestDeployPlanSiblingHostsAndNestedScope(t *testing.T) {
	home := t.TempDir()
	opts := DeployOptions{PigstyHome: home, PigstyConfig: filepath.Join(home, "inventory.yml")}
	const body = `all:
  children:
    infra:
      hosts: {192.0.2.1: {}}
      children:
        edge: {}
edge:
  hosts: {192.0.2.1: {}, 192.0.2.2: {}}
`
	if err := os.WriteFile(opts.PigstyConfig, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct{ play, want string }{
		{"- hosts: all\n- hosts: localhost\n", "2 hosts + localhost"},
		{"- hosts: infra\n", "deferred"},
	} {
		if err := os.WriteFile(filepath.Join(home, "deploy.yml"), []byte(tt.play), 0600); err != nil {
			t.Fatal(err)
		}
		p, failure := opts.Plan()
		if failure != nil || len(p.Preconditions) != 1 || p.Preconditions[0].Status != tt.want || len(p.Affects) != 4 || p.Affects[3].Impact != "192.0.2.1, 192.0.2.2" {
			t.Fatalf("scope for %q = %+v, failure = %+v", tt.play, p, failure)
		}
	}
}

func TestDeployPlanDefersOpaqueMembership(t *testing.T) {
	home := t.TempDir()
	opts := DeployOptions{PigstyHome: home, PigstyConfig: filepath.Join(home, "inventory.yml")}
	setupFile(t, filepath.Join(home, "deploy.yml"), "- hosts: all\n")
	const base = `all:
  vars:
    admin_ip: 192.0.2.1
    nodes: &nodes {192.0.2.2: {}}
    group: &group {hosts: *nodes}
    groups: &groups {db: *group}
  children:
    infra: {hosts: {192.0.2.1: {infra_seq: 1}}}
`
	for _, body := range []string{
		base + "edge: {hosts: *nodes}",
		base + "edge: *group",
		base + "edge: {children: *groups}",
		base + "edge: {<<: *group}",
		"edge: {hosts: {192.0.2.2: {}}}",
	} {
		setupFile(t, opts.PigstyConfig, body+"\n")
		p, failure := opts.Plan()
		if failure != nil || len(p.Preconditions) != 1 || p.Preconditions[0].Status != "deferred" {
			t.Errorf("%s: incomplete target estimate: %+v, failure: %+v", body, p, failure)
		}
	}
}
