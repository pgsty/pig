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
	for _, want := range []string{"✓ Node identity", "– Vault", "– Object storage", "▶ Replicas", "· Data & backup", "Wait for replica port", "pending 1", "02:02", "02:00 ago"} {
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

func TestDeployEventWindow(t *testing.T) {
	v, _ := testDeployView()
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
	if len(v.events) != 10 || !strings.Contains(v.events[0], "#4  Provision databases  [pg_db]  · template") {
		t.Fatal(v.events)
	}
	if !strings.Contains(v.events[8], "Protected task") || strings.Contains(strings.Join(v.events, ""), "copy") || strings.Contains(v.events[9], "secret") {
		t.Fatal("unsafe label in event window")
	}
	for _, width := range []int{60, 79, 109} {
		lines := v.frame(width, 24, v.last, false)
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

func TestDeployHostLabels(t *testing.T) {
	v, _ := testDeployView()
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
		"fe80::1%private", "10.0.999.1", "{{ host }}", "db..local", "private_host", strings.Repeat("a", 64),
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
	if got := clipNative(lines[8], 10); got != "joined 中" {
		t.Fatal(got)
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
		"hosts.ini":   "[test]\n192.0.2.10 ansible_connection=local\nsecret_b ansible_host=192.0.2.11 ansible_connection=local\n",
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
		if v.total != 10 || v.position != v.total || v.tasks == 0 {
			t.Fatalf("plan %d/%d, observed %d tasks\n%s", v.position, v.total, v.tasks, buf)
		}
		for _, want := range []string{"skipped (no hosts)", "Protected task", "Wait for replica port", "Provision databases", "Register database monitoring", "CHANGED  192.0.2.10", "CHANGED  192.0.2.11", "ITEM"} {
			if !strings.Contains(buf.String(), want) {
				t.Errorf("missing %q\n%s", want, buf)
			}
		}
		if strings.Contains(buf.String(), "secret") {
			t.Fatal("callback exposed synthetic data")
		}
	}
}
