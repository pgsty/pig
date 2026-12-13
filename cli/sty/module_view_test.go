package sty

import (
	"bytes"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func moduleBoard(t *testing.T, level int) (*ModuleView, *bytes.Buffer) {
	t.Helper()
	out := new(bytes.Buffer)
	v := NewModuleView(out, "pgsql set-svc", "pgsql.yml", "Direct   192.0.2.1, 192.0.2.2", "tui", level, []ModulePhase{
		{Tag: "id", Children: []string{"node-id", "pg-id"}},
		{Tag: "pg_service", Children: []string{"pg_service_config", "pg_service_reload"}},
	}, map[string]string{"192.0.2.1": "pg-test-1", "192.0.2.2": "pg-test-2"})
	if v.live() {
		t.Fatal("a pipe cannot be a terminal")
	}
	return v, out
}

func TestModuleTagProgress(t *testing.T) {
	m, out := moduleBoard(t, 2)
	emit := func(kind string, tags ...string) {
		task := m.taskID
		if kind == "task" {
			task = m.sequence + 1
		}
		m.Observe(ModuleEvent{Seq: m.sequence + 1, Kind: kind, Task: task, Tags: tags, Host: "192.0.2.1", Action: "template"})
	}
	frame := func() string { return strings.Join(m.moduleFrame(110, 24, time.Now()), "\n") }
	has := func(want ...string) {
		t.Helper()
		s := frame()
		for _, part := range want {
			if !strings.Contains(s, part) {
				t.Fatalf("missing %q in:\n%s", part, s)
			}
		}
	}
	emit("task", "always", "node-id", "id")
	emit("run")
	has("▶ id", "▶ node-id", "· pg-id", "192.0.2.1", "pg-test-1", "RUNNING", "pending 1")
	emit("ok")
	emit("task", "pg-id")
	emit("skip")
	emit("task", "pg_service_config", "pg_service")
	emit("run")
	emit("item")
	emit("retry")
	has("Plan 1/3", "✓ id", "✓ node-id", "– pg-id", "▶ pg_service_config", "· pg_service_reload")
	emit("changed")
	emit("task", "pg_service_reload", "pg_service")
	emit("run")
	m.Observe(ModuleEvent{Seq: m.sequence + 1, Task: m.taskID, Kind: "run", Host: "192.0.2.2"})
	emit("ok")
	has("✓ pg_service_config", "▶ pg_service_reload", "pg-test-2", "pending 1")
	for _, w := range []int{15, 36, 45, 61, 80, 115} {
		for _, h := range []int{5, 7, 10, 24} {
			lines := m.moduleFrame(w, h, time.Now())
			if len(lines) > h {
				t.Fatalf("height %d/%d", len(lines), h)
			}
			for _, line := range lines {
				if utf8.RuneCountInString(line) > w {
					t.Fatalf("width %d exceeded by %q", w, line)
				}
			}
		}
	}
	m.Observe(ModuleEvent{Seq: m.sequence + 1, Task: m.taskID, Kind: "ok", Host: "192.0.2.2"})
	m.Verify("verify service reload")
	has("Plan 2/3", "✓ pg_service", "▶ verify   service reload")
	if strings.Contains(frame(), "100%") {
		t.Fatal("unverified step shown as complete")
	}
	m.Finish(true)
	has("Plan 3/3", "100%", "✓ verify")
	if !strings.Contains(out.String(), "item 1") || strings.Contains(out.String(), "\x1b") {
		t.Fatal(out)
	}
}

func TestModuleProgressStops(t *testing.T) {
	for _, kind := range []string{"ignored", "unreachable", "failed", "verification", "gap", "missing", "wrong-host", "wrong-task", "unfinished"} {
		t.Run(kind, func(t *testing.T) {
			m, out := moduleBoard(t, 3)
			if kind != "missing" {
				m.Observe(ModuleEvent{Seq: 1, Kind: "task", Task: 1, Tags: []string{"pg_service_config", "unknown-canary"}, Protected: true, Action: "template"})
				e := ModuleEvent{Seq: 2, Kind: "ok", Task: 1, Host: "192.0.2.1"}
				switch kind {
				case "ignored", "unreachable", "failed":
					e.Kind = kind
				case "gap":
					e.Seq++
				case "wrong-host":
					e.Host = "secret-canary"
				case "wrong-task":
					e.Task++
				case "unfinished":
					e.Kind = "run"
				}
				m.Observe(e)
			}
			if kind == "verification" || kind == "missing" || kind == "unfinished" {
				m.Verify("verify reload")
			}
			m.Finish(kind == "missing" || kind == "unfinished")
			info := strings.Join(m.moduleFrame(110, 24, time.Now()), "\n") + out.String()
			if strings.Contains(info, "100%") || strings.Contains(info, "canary") || strings.Contains(info, "template") {
				t.Fatal(info)
			}
			switch kind {
			case "verification":
				if !strings.Contains(info, "! verify") {
					t.Fatal(info)
				}
			case "ignored", "failed", "unreachable":
				if !strings.Contains(info, "! pg_service_config") {
					t.Fatal(info)
				}
			default:
				if !strings.Contains(info, "Incomplete task events") {
					t.Fatal(info)
				}
			}
		})
	}
}

func TestModuleIncludeDispatch(t *testing.T) {
	m, _ := moduleBoard(t, 1)
	m.Observe(ModuleEvent{Kind: "task", Task: 1, Seq: 1, Action: "include_tasks", Tags: []string{"pg_service", "pg_service_config", "pg_service_reload"}})
	if m.focus != "pg_service" {
		t.Fatal(m.focus)
	}
	m.Observe(ModuleEvent{Kind: "ok", Task: 1, Seq: 2, Host: "192.0.2.1"})
	m.Observe(ModuleEvent{Kind: "task", Task: 3, Seq: 3, Tags: []string{"pg_service", "pg_service_reload"}})
	if m.focus != "pg_service_reload" || m.state["pg_service_config"].seen {
		t.Fatal(m.state)
	}
}

func TestModuleMissingTailAndRemovalTitle(t *testing.T) {
	m, _ := moduleBoard(t, 0)
	m.script = "pgsql-rm.yml"
	m.Observe(ModuleEvent{Kind: "task", Task: 1, Seq: 1, Tags: []string{"pg_service"}})
	if !strings.Contains(m.title, "Decommission") {
		t.Fatal(m.title)
	}
	m.Observe(ModuleEvent{Kind: "ok", Task: 1, Seq: 2, Host: "192.0.2.1"})
	m.CheckSequence(3)
	m.Verify("verify stopped service")
	m.Finish(true)
	if s := strings.Join(m.moduleFrame(95, 18, time.Now()), "\n"); strings.Contains(s, "100%") || !strings.Contains(s, "plan unavailable") {
		t.Fatal(s)
	}
}

func TestModulePlainVerbosity(t *testing.T) {
	for _, level := range []int{-1, 0, 1} {
		m, out := moduleBoard(t, level)
		for i, kind := range []string{"task", "run", "changed", "task", "run", "ok"} {
			tag := "pg_service_config"
			act := "template"
			if i >= 3 {
				tag = "pg_service_reload"
				act = "systemd"
			}
			m.Observe(ModuleEvent{Seq: i + 1, Task: 1 + 3*(i/3), Kind: kind, Tags: []string{"pg_service", tag}, Host: "192.0.2.1", Action: act})
		}
		m.Verify("verify proxy")
		m.Finish(true)
		text := out.String()
		for k, want := range map[string]bool{"CHECK": level >= 0, "VERIFY": level >= 0, "TASK": level > 0, "CHANGED": level > 0, "Execution Plan": false, "/  plan": false} {
			if strings.Contains(text, k) != want {
				t.Fatal(level, k, text)
			}
		}
		if strings.Count(text, "STEP") != 1 || strings.Count(text, "PIGSTY  /") != 1 {
			t.Fatal(level, text)
		}
	}
}

func TestModuleFaultLocation(t *testing.T) {
	m, _ := moduleBoard(t, 0)
	m.scope = "Direct   192.0.2.1, 192.0.2.2    Delegate   192.0.2.5"
	m.Observe(ModuleEvent{Seq: 1, Task: 1, Kind: "task", Action: "systemd", Tags: []string{"pg_service", "pg_service_reload"}})
	m.Observe(ModuleEvent{Seq: 2, Task: 1, Kind: "ignored", Host: "192.0.2.2"})
	m.Finish(false)
	text := strings.Join(m.moduleFrame(46, 12, time.Now()), "\n")
	if strings.Contains(text, "PLAY 0") || !strings.Contains(text, "192.0.2.2 (ignored)") || !strings.Contains(text, "Delegate   192.0.2.5") {
		t.Fatal(text)
	}
}

func TestModuleReloadNeedsWork(t *testing.T) {
	m, _ := moduleBoard(t, 0)
	m.Observe(ModuleEvent{Seq: 1, Task: 1, Kind: "task", Action: "command", Tags: []string{"pg_service", "pg_service_reload"}})
	m.Observe(ModuleEvent{Seq: 2, Task: 1, Kind: "ok", Host: "192.0.2.1"})
	if m.state["pg_service_reload"].ran {
		t.Fatal("config check credited as reload")
	}
	m.Missing("192.0.2.1", "pg_service_reload")
	m.Finish(false)
	text := strings.Join(m.moduleFrame(105, 22, time.Now()), "\n")
	if !strings.Contains(text, "! pg_service_reload") || !strings.Contains(text, "192.0.2.1  /  pg_service_reload") || strings.Contains(text, "100%") {
		t.Fatal(text)
	}
}
