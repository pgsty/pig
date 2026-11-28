/*
Copyright 2018-2026 Ruohang Feng <rh@vonng.com>

Tests for pig context command.
*/
package context

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"pig/cli/ext"
	"pig/cli/postgres"
	"pig/internal/config"
	"pig/internal/output"
)

/********************
 * Text Rendering & Nil Safety
 ********************/

func TestContextTextNilSafeAndUnavailable(t *testing.T) {
	var (
		nilCtx     *ContextResultData
		nilHost    *HostInfo
		nilPg      *PostgresContext
		nilPatroni *PatroniContext
		nilPb      *PgBackRestContext
		nilExt     *ExtensionsContext
	)
	if nilCtx.Text() != "" || nilHost.text() != "" || nilPg.text() != "" ||
		nilPatroni.text() != "" || nilPb.text() != "" || nilExt.text() != "" {
		t.Fatal("nil receivers must return empty text")
	}

	if got := (&PostgresContext{Available: false}).text(); !strings.Contains(got, "Not Available") {
		t.Errorf("unavailable postgres text = %q", got)
	}
	if got := (&PatroniContext{Available: false}).text(); !strings.Contains(got, "Not Available") {
		t.Errorf("unavailable patroni text = %q", got)
	}
	if got := (&PgBackRestContext{Available: true, Configured: false}).text(); !strings.Contains(got, "Not Configured") {
		t.Errorf("unconfigured pgbackrest text = %q", got)
	}
	if got := (&ExtensionsContext{Available: false}).text(); !strings.Contains(got, "Not Available") {
		t.Errorf("unavailable extensions text = %q", got)
	}
}

func TestContextResultData_Text(t *testing.T) {
	full := &ContextResultData{
		Host: &HostInfo{Hostname: "test-host", OS: "linux", Distro: "el9", Arch: "amd64", Kernel: "5.14.0"},
		Postgres: &PostgresContext{
			Available: true, Running: true, Version: 17, VersionString: "PG17", VersionNum: 170000,
			DataDir: "/pg/data", Port: 5432, PID: 12345, Role: "primary",
			UptimeSeconds: 86400, Connections: 15, MaxConnections: 100,
		},
		Patroni: &PatroniContext{
			Available: true, Running: true, Cluster: "pg-test", Role: "leader", State: "running", Timeline: 3, Lag: "0 MB",
		},
		PgBackRest: &PgBackRestContext{
			Available: true, Configured: true, Stanza: "pg-test",
			LastBackup: "20260205-100000F", LastBackupTime: time.Now().Add(-2 * time.Hour).Unix(), BackupCount: 5,
		},
		Extensions: &ExtensionsContext{
			Available: true, InstalledCount: 3, Extensions: []string{"postgis", "pg_stat_statements", "uuid-ossp"},
		},
	}

	text := full.Text()
	for _, want := range []string{
		"PIG CONTEXT", "test-host", "PostgreSQL", "Running", "5432", "170000", "15/100",
		"Patroni", "Cluster: pg-test", "Role: leader", "Timeline: 3", "Lag: 0 MB",
		"pgBackRest", "Stanza: pg-test", "Backups: 5", "20260205-100000F", "ago",
		"Extensions", "3 installed",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("full Text() missing %q:\n%s", want, text)
		}
	}

	// Module-filtered rendering omits nil modules cleanly.
	filtered := (&ContextResultData{
		Host:     &HostInfo{Hostname: "test-host", OS: "linux", Arch: "amd64"},
		Postgres: &PostgresContext{Available: true, Running: true, Version: 17, Port: 5432},
	}).Text()
	if !strings.Contains(filtered, "test-host") || !strings.Contains(filtered, "PostgreSQL") {
		t.Errorf("filtered Text() missing expected sections:\n%s", filtered)
	}
	for _, omitted := range []string{"Patroni", "pgBackRest", "Extensions"} {
		if strings.Contains(filtered, omitted) {
			t.Errorf("filtered Text() should omit %q:\n%s", omitted, filtered)
		}
	}

	onlyHost := (&ContextResultData{Host: &HostInfo{Hostname: "test-host", OS: "linux", Arch: "amd64"}}).Text()
	if !strings.Contains(onlyHost, "test-host") || strings.Contains(onlyHost, "PostgreSQL") {
		t.Errorf("only-host Text() unexpected:\n%s", onlyHost)
	}
}

func TestSectionTextEdgeCases(t *testing.T) {
	t.Run("extensions list truncates beyond 10", func(t *testing.T) {
		exts := make([]string, 15)
		for i := range exts {
			exts[i] = "ext" + string(rune('a'+i))
		}
		got := (&ExtensionsContext{Available: true, InstalledCount: 15, Extensions: exts}).text()
		if !strings.Contains(got, "15 installed") || !strings.Contains(got, "+5 more") {
			t.Errorf("unexpected truncated extensions text: %q", got)
		}
	})

	t.Run("patroni replica lag and stopped state", func(t *testing.T) {
		replica := (&PatroniContext{Available: true, Running: true, Cluster: "pg-test", Role: "replica", State: "running", Timeline: 3, Lag: "5 MB"}).text()
		if !strings.Contains(replica, "Role: replica") || !strings.Contains(replica, "Lag: 5 MB") {
			t.Errorf("unexpected replica text: %q", replica)
		}
		stopped := (&PatroniContext{Available: true, Running: false, Cluster: "pg-test", State: "stopped"}).text()
		if !strings.Contains(stopped, "○ Stopped") || strings.Contains(stopped, "Timeline:") {
			t.Errorf("unexpected stopped patroni text: %q", stopped)
		}
	})

	t.Run("pgbackrest without timestamp omits relative time", func(t *testing.T) {
		got := (&PgBackRestContext{Available: true, Configured: true, Stanza: "pg-test", LastBackup: "20260205-100000F", BackupCount: 5}).text()
		if !strings.Contains(got, "Last: 20260205-100000F") || (strings.Contains(got, "(") && strings.Contains(got, "ago)")) {
			t.Errorf("unexpected pgbackrest no-time text: %q", got)
		}
	})
}

/********************
 * Collection & Parsing Logic Tests
 ********************/

func TestCollectHostInfo(t *testing.T) {
	host := collectHostInfo()
	if host == nil || host.OS == "" {
		t.Fatalf("unexpected collectHostInfo: %+v", host)
	}
}

func TestFormatDurationAndTimeAgo(t *testing.T) {
	durations := []struct {
		seconds int64
		want    string
	}{
		{0, "0m"},
		{60, "1m"},
		{3600, "1h 0m"},
		{3660, "1h 1m"},
		{86400, "1d 0h 0m"},
		{90061, "1d 1h 1m"},
	}
	for _, tt := range durations {
		if got := formatDuration(tt.seconds); got != tt.want {
			t.Errorf("formatDuration(%d) = %q, want %q", tt.seconds, got, tt.want)
		}
	}

	now := time.Now()
	agoTests := []struct {
		name     string
		ts       time.Time
		contains string
	}{
		{"just now", now.Add(-30 * time.Second), "just now"},
		{"minutes ago", now.Add(-15 * time.Minute), "m ago"},
		{"hours ago", now.Add(-5 * time.Hour), "h ago"},
		{"days ago", now.Add(-3 * 24 * time.Hour), "d ago"},
		{"weeks ago", now.Add(-2 * 7 * 24 * time.Hour), "w ago"},
		{"months ago", now.Add(-60 * 24 * time.Hour), "mo ago"},
		{"future", now.Add(1 * time.Hour), "in future"},
	}
	for _, tt := range agoTests {
		if got := formatTimeAgo(tt.ts); !strings.Contains(got, tt.contains) {
			t.Errorf("formatTimeAgo(%s) = %q, want substring %q", tt.name, got, tt.contains)
		}
	}
}

func TestDetectPostgresRole(t *testing.T) {
	oldUser := config.CurrentUser
	config.CurrentUser = "context-role-test"
	t.Cleanup(func() { config.CurrentUser = oldUser })
	cfg := &postgres.Config{DbSU: config.CurrentUser}

	tests := []struct {
		name       string
		signalFile string
		want       string
	}{
		{"primary (no signal)", "", "primary"},
		{"standby.signal", "standby.signal", "standby"},
		{"recovery.signal", "recovery.signal", "standby"},
		{"recovery.conf", "recovery.conf", "standby"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			if tt.signalFile != "" {
				if err := os.WriteFile(filepath.Join(dir, tt.signalFile), []byte{}, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if got := detectPostgresRole(cfg, dir); got != tt.want {
				t.Errorf("detectPostgresRole(%s) = %q, want %q", tt.name, got, tt.want)
			}
		})
	}
}

func TestCalculateVersionNum(t *testing.T) {
	for _, tt := range []struct {
		ver, want int
	}{
		{17, 170000}, {16, 160000}, {15, 150000}, {14, 140000}, {13, 130000}, {10, 100000}, {9, 90000},
	} {
		if got := calculateVersionNum(tt.ver); got != tt.want {
			t.Errorf("calculateVersionNum(%d) = %d, want %d", tt.ver, got, tt.want)
		}
	}

	for _, tt := range []struct {
		ver  string
		want int
	}{
		{"17", 170000}, {"16.2", 160000}, {"12.4", 120000}, {"9.6", 90600}, {"PG14", 140000}, {"", 0}, {"invalid", 0},
	} {
		if got := calculateVersionNumFromString(tt.ver); got != tt.want {
			t.Errorf("calculateVersionNumFromString(%q) = %d, want %d", tt.ver, got, tt.want)
		}
	}
}

func TestParseConnectionInfo(t *testing.T) {
	tests := []struct {
		name        string
		output      string
		wantConn    int
		wantMaxConn int
		wantErr     bool
	}{
		{"valid with newline", "15|100\n", 15, 100, false},
		{"valid no newline", "25|200", 25, 200, false},
		{"empty", "", 0, 0, true},
		{"invalid", "invalid", 0, 0, true},
		{"partial", "15", 0, 0, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			conn, maxConn, err := parseConnectionInfoOutput(tt.output)
			if (err != nil) != tt.wantErr || conn != tt.wantConn || maxConn != tt.wantMaxConn {
				t.Errorf("parseConnectionInfoOutput(%q) = (%d, %d, %v), want (%d, %d, err=%v)",
					tt.output, conn, maxConn, err, tt.wantConn, tt.wantMaxConn, tt.wantErr)
			}
		})
	}
}

func TestCollectPatroniContext(t *testing.T) {
	hostname, err := os.Hostname()
	if err != nil || hostname == "" {
		t.Fatalf("hostname = %q, err = %v", hostname, err)
	}

	// Share one set of stub scripts across all subtests to avoid repeated script creation overhead.
	binDir := t.TempDir()
	writeContextTestCommand(t, binDir, "patronictl", `if [ -n "$PIG_TEST_PATRONICTL_OUT" ]; then printf '%s\n' "$PIG_TEST_PATRONICTL_OUT"; fi; exit "${PIG_TEST_PATRONICTL_EXIT:-0}"`)
	writeContextTestCommand(t, binDir, "systemctl", "exit 0")
	writeContextTestCommand(t, binDir, "cat", "printf 'scope: pg-test\\n'")
	t.Setenv("PATH", binDir)
	oldCurrentUser := config.CurrentUser
	config.CurrentUser = "context-test-dbsu"
	t.Cleanup(func() { config.CurrentUser = oldCurrentUser })
	t.Setenv("PIG_DBSU", config.CurrentUser)

	t.Run("lag variants", func(t *testing.T) {
		tests := []struct {
			name, role, lag, wantLag string
		}{
			{"leader null lag", "Leader", "null", ""},
			{"replica numeric lag", "Replica", "5", "5 MB"},
			{"replica unknown lag", "Replica", `"unknown"`, ""},
			{"replica star lag", "Replica", `"*"`, ""},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				fixture := `[{"Cluster":"pg-test","Member":"remote","Host":"192.0.2.10","Role":"Replica","State":"running","TL":7,"Lag in MB":0},` +
					`{"Cluster":"pg-test","Member":"` + hostname + `","Host":"192.0.2.11","Role":"` + tt.role + `","State":"running","TL":7,"Lag in MB":` + tt.lag + `}]`
				t.Setenv("PIG_TEST_PATRONICTL_OUT", fixture)
				t.Setenv("PIG_TEST_PATRONICTL_EXIT", "0")

				got := collectPatroniContext()
				if !got.Available || !got.Running || got.Cluster == "" || got.Role != strings.ToLower(tt.role) ||
					got.State != "running" || got.Timeline != 7 || got.Lag != tt.wantLag {
					t.Fatalf("unexpected PatroniContext: %+v (want role=%s lag=%q)", got, strings.ToLower(tt.role), tt.wantLag)
				}
			})
		}
	})

	t.Run("status failures degrade gracefully", func(t *testing.T) {
		tests := []struct {
			name, out, code string
		}{
			{"patronictl error", "", "1"},
			{"empty members", "[]", "0"},
			{"malformed json", "not-json", "0"},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				t.Setenv("PIG_TEST_PATRONICTL_OUT", tt.out)
				t.Setenv("PIG_TEST_PATRONICTL_EXIT", tt.code)

				got := collectPatroniContext()
				if !got.Available || !got.Running || got.Cluster == "" || got.State != "running" ||
					got.Role != "" || got.Timeline != 0 || got.Lag != "" {
					t.Fatalf("unexpected degraded PatroniContext: %+v", got)
				}
			})
		}
	})
}

func writeContextTestCommand(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatalf("write fake %s: %v", name, err)
	}
}

/********************
 * Module Filter Tests
 ********************/

func TestParseModuleFilter(t *testing.T) {
	tests := []struct {
		input string
		want  []string
	}{
		{"", nil},
		{"   ", nil},
		{"postgres", []string{"postgres"}},
		{"postgres,", []string{"postgres"}},
		{"postgres, patroni", []string{"postgres", "patroni"}},
		{" Postgres, !HOST , ,patroni ", []string{"postgres", "!host", "patroni"}},
	}
	for _, tt := range tests {
		if got := ParseModuleFilter(tt.input); !reflect.DeepEqual(got, tt.want) {
			t.Errorf("ParseModuleFilter(%q) = %v, want %v", tt.input, got, tt.want)
		}
	}
}

func TestIsValidModule(t *testing.T) {
	tests := []struct {
		input string
		want  bool
	}{
		{"host", true}, {"postgres", true}, {"patroni", true}, {"pgbackrest", true}, {"extensions", true},
		{"Postgres", true}, {"HOST", true}, {" postgres ", true},
		{"invalid", false}, {"", false}, {"post", false},
	}
	for _, tt := range tests {
		if got := IsValidModule(tt.input); got != tt.want {
			t.Errorf("IsValidModule(%q) = %v, want %v", tt.input, got, tt.want)
		}
	}
}

func TestBuildModuleFilter(t *testing.T) {
	t.Run("nil and empty produce nil filter including all modules", func(t *testing.T) {
		for _, in := range [][]string{nil, {}} {
			f, err := buildModuleFilter(in)
			if err != nil || f != nil {
				t.Fatalf("buildModuleFilter(%v) = (%v, %v), want (nil, nil)", in, f, err)
			}
			for _, mod := range ValidModules {
				if !f.includeModule(mod) {
					t.Errorf("nil filter should include %q", mod)
				}
			}
		}
	})

	t.Run("invalid positive and negated modules return error", func(t *testing.T) {
		for _, in := range [][]string{{"invalid"}, {"!invalid"}} {
			_, err := buildModuleFilter(in)
			if err == nil || !strings.Contains(err.Error(), "invalid module") || !strings.Contains(err.Error(), "valid modules:") {
				t.Errorf("buildModuleFilter(%v) err = %v, want invalid module diagnostic", in, err)
			}
		}
	})

	cases := []struct {
		name    string
		modules []string
		include []string
		exclude []string
	}{
		{"host default included", []string{"postgres"}, []string{ModuleHost, ModulePostgres}, []string{ModulePatroni, ""}},
		{"explicitly exclude host", []string{"postgres", "!host"}, []string{ModulePostgres}, []string{ModuleHost}},
		{"multi module", []string{"postgres", "patroni"}, []string{ModuleHost, ModulePostgres, ModulePatroni}, []string{ModulePgBackRest, ModuleExtensions}},
		{"only exclusions", []string{"!patroni", "!pgbackrest"}, []string{ModuleHost, ModulePostgres, ModuleExtensions}, []string{ModulePatroni, ModulePgBackRest}},
		{"duplicates and mixed case", []string{"Postgres", "postgres", "PATRONI"}, []string{ModuleHost, ModulePostgres, ModulePatroni}, []string{ModuleExtensions}},
		{"all explicit", ValidModules, ValidModules, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f, err := buildModuleFilter(tc.modules)
			if err != nil {
				t.Fatalf("buildModuleFilter(%v) error: %v", tc.modules, err)
			}
			for _, mod := range tc.include {
				if !f.includeModule(mod) {
					t.Errorf("expected %q included", mod)
				}
			}
			for _, mod := range tc.exclude {
				if f.includeModule(mod) {
					t.Errorf("expected %q excluded", mod)
				}
			}
		})
	}
}

func TestCollect(t *testing.T) {
	t.Run("invalid module returns CodeCtxInvalidModule", func(t *testing.T) {
		res, err := Collect([]string{"xxx"})
		if err != nil || res == nil || res.Success || res.Code != output.CodeCtxInvalidModule ||
			!strings.Contains(res.Message, "invalid module") || !strings.Contains(res.Message, "valid modules:") {
			t.Fatalf("unexpected invalid module result: %+v", res)
		}
	})

	t.Run("nil and host-only filters collect host", func(t *testing.T) {
		t.Setenv("PIG_NON_INTERACTIVE", "1")
		for _, mods := range [][]string{nil, {"host"}} {
			res, err := Collect(mods)
			if err != nil || res == nil {
				t.Fatalf("Collect(%v) = %+v, %v", mods, res, err)
			}
			data, ok := res.Data.(*ContextResultData)
			if !res.Success || !ok || data.Host == nil {
				t.Fatalf("Collect(%v) = %+v", mods, res)
			}
		}
	})
}

func TestExtensionsUseCompletedScanAndRetryPartialDiscovery(t *testing.T) {
	dir := t.TempDir()
	pi := &ext.PostgresInstall{LibPath: dir, ExtPath: filepath.Join(dir, "extension")}
	if got := collectExtensionsContext(pi); got.Available {
		t.Fatalf("partial installation without controls = %+v", got)
	}
	if err := os.Mkdir(pi.ExtPath, 0700); err != nil {
		t.Fatal(err)
	}
	if got := collectExtensionsContext(pi); !got.Available || got.InstalledCount != 0 {
		t.Fatalf("retried empty installation = %+v", got)
	}
	pi.ExtPath = filepath.Join(dir, "unavailable")
	if got := collectExtensionsContext(pi); !got.Available || got.InstalledCount != 0 {
		t.Fatalf("completed empty snapshot = %+v", got)
	}
}
