package sty

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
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
	for _, want := range []string{"✓ Identity", "– Vault", "– MinIO", "▶ Bootstrap", "· Data & backup", "Wait for replica port", "pending 1", "02:02", "02:00 ago"} {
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
	if v.step != 11 || len(v.waiting) != 0 || v.incomplete {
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
	if v.step != pgStart || len(v.waiting) != 1 || v.playName() != "PGSQL INIT" || v.title != "Parallel tasks" {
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
	ansi := regexp.MustCompile("\x1b\\[[0-9;]*m")
	for _, color := range []bool{true, false} {
		v.color = color
		for _, width := range []int{1, 16, 35, 36, 40, 51, 75, 76, 79, 110} {
			for _, height := range []int{2, 5, 12, 13, 17, 18, 24} {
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

func TestDeployObserverRunsOnceAndCleansUp(t *testing.T) {
	for _, kind := range []string{"absent", "malformed", "failure", "inherited", "success"} {
		t.Run(kind, func(t *testing.T) {
			home := t.TempDir()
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
			if kind == "inherited" && time.Since(start) > 3*time.Second {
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
		"hosts.ini":   "[test]\nsecret_a ansible_connection=local\nsecret_b ansible_connection=local\n",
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
		err = observeDeployment(cmd, reader, v)
		if (err != nil) != inject || v.incomplete || v.recap.Hosts != 2 || v.recap.Rescued != 2 || v.recap.Ignored != 2 || (v.recap.Failures == 1) != inject {
			t.Fatalf("inject=%t: %v, recap=%+v\n%s", inject, err, v.recap, buf)
		}
		for _, want := range []string{"skipped (no hosts)", "Protected task", "Wait for replica port", "Provision databases", "Register database monitoring"} {
			if !strings.Contains(buf.String(), want) {
				t.Errorf("missing %q\n%s", want, buf)
			}
		}
		if strings.Contains(buf.String(), "secret") {
			t.Fatal("callback exposed synthetic data")
		}
	}
}
