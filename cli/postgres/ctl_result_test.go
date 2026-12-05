/*
Copyright 2018-2026 Ruohang Feng <rh@vonng.com>

Tests for pg init/start/stop/restart/reload/promote structured output and control logic.
*/
package postgres

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"pig/cli/ext"
	"pig/internal/output"
)

func TestBuildStartArgs(t *testing.T) {
	defaultArgs := strings.Join(buildStartArgs("/usr/bin/pg_ctl", "/pg/data", 120, &StartOptions{}), " ")
	if !strings.Contains(defaultArgs, " -l "+DefaultStartLogFile+" ") {
		t.Fatalf("start args should include default log file %s, got %q", DefaultStartLogFile, defaultArgs)
	}

	customArgs := strings.Join(buildStartArgs("/usr/bin/pg_ctl", "/pg/data", 120, &StartOptions{LogFile: "/tmp/custom.log"}), " ")
	if !strings.Contains(customArgs, " -l /tmp/custom.log ") || strings.Contains(customArgs, DefaultStartLogFile) {
		t.Fatalf("start args should use explicit log file only, got %q", customArgs)
	}
}

func TestCtlResultConstructors(t *testing.T) {
	t.Run("InitOK and InitOKForce", func(t *testing.T) {
		res := InitOK("/pg/data", 17, InitDBSettings{
			Encoding: "UTF8", LocaleProvider: "builtin", Locale: "C.UTF-8", DataChecksums: true,
		})
		data, ok := res.Data.(*PgInitResultData)
		if !res.Success || res.Code != 0 || !ok ||
			data.DataDir != "/pg/data" || data.Version != 17 ||
			data.LocaleProvider != "builtin" || data.Locale != "C.UTF-8" ||
			data.Encoding != "UTF8" || !data.Checksum || data.Force {
			t.Fatalf("unexpected InitOK: res=%+v data=%+v", res, data)
		}

		forceRes := InitOKForce("/pg/data", 17, InitDBSettings{Encoding: "UTF8", Locale: "C"})
		forceData, ok := forceRes.Data.(*PgInitResultData)
		if !forceRes.Success || !ok || !forceData.Force || forceRes.Detail == "" {
			t.Fatalf("unexpected InitOKForce: res=%+v data=%+v", forceRes, forceData)
		}
	})

	t.Run("StartOK variants", func(t *testing.T) {
		res := StartOK(12345, "/pg/data")
		data, ok := res.Data.(*PgStartResultData)
		if !res.Success || res.Code != 0 || res.ExitCode() != 0 || !ok || data.PID != 12345 || data.DataDir != "/pg/data" || data.NoWait || data.Already {
			t.Fatalf("unexpected StartOK: res=%+v data=%+v", res, data)
		}

		noWait := StartOKNoWait("/pg/data")
		nwData, ok := noWait.Data.(*PgStartResultData)
		if !noWait.Success || !ok || nwData.PID != 0 || !nwData.NoWait || noWait.Detail == "" {
			t.Fatalf("unexpected StartOKNoWait: res=%+v data=%+v", noWait, nwData)
		}

		already := StartOKAlready(4242, "/pg/data")
		alData, ok := already.Data.(*PgStartResultData)
		if !already.Success || !strings.Contains(already.Message, "already running (pid 4242)") || !ok || !alData.Already || alData.PID != 4242 || alData.DataDir != "/pg/data" {
			t.Fatalf("unexpected StartOKAlready: res=%+v data=%+v", already, alData)
		}
	})

	t.Run("StopOK variants", func(t *testing.T) {
		res := StopOK(12345, "/pg/data", "fast")
		data, ok := res.Data.(*PgStopResultData)
		if !res.Success || !ok || data.StoppedPID != 12345 || data.Mode != "fast" || data.NoWait || data.Already {
			t.Fatalf("unexpected StopOK: res=%+v data=%+v", res, data)
		}

		noWait := StopOKNoWait(12345, "/pg/data", "smart")
		if d, ok := noWait.Data.(*PgStopResultData); !noWait.Success || !ok || !d.NoWait {
			t.Fatalf("unexpected StopOKNoWait: %+v", noWait)
		}

		already := StopOKAlready("/pg/data", "fast")
		alData, ok := already.Data.(*PgStopResultData)
		if !already.Success || !strings.Contains(already.Message, "already stopped") || !ok || !alData.Already || alData.StoppedPID != 0 {
			t.Fatalf("unexpected StopOKAlready: res=%+v data=%+v", already, alData)
		}
	})

	t.Run("RestartOK ReloadOK PromoteOK", func(t *testing.T) {
		restart := RestartOK(12345, 12346, "/pg/data", "fast")
		rData, ok := restart.Data.(*PgRestartResultData)
		if !restart.Success || !ok || rData.OldPID != 12345 || rData.NewPID != 12346 || rData.NoWait {
			t.Fatalf("unexpected RestartOK: res=%+v data=%+v", restart, rData)
		}

		restartNW := RestartOKNoWait(12345, "/pg/data", "immediate")
		rnwData, ok := restartNW.Data.(*PgRestartResultData)
		if !restartNW.Success || !ok || rnwData.OldPID != 12345 || rnwData.NewPID != 0 || !rnwData.NoWait {
			t.Fatalf("unexpected RestartOKNoWait: res=%+v data=%+v", restartNW, rnwData)
		}

		reload := ReloadOK(12345, "/pg/data")
		relData, ok := reload.Data.(*PgReloadResultData)
		if !reload.Success || !ok || !relData.Reloaded || relData.PID != 12345 {
			t.Fatalf("unexpected ReloadOK: res=%+v data=%+v", reload, relData)
		}

		promote := PromoteOK(2, "standby", "primary", "/pg/data", 12345)
		pData, ok := promote.Data.(*PgPromoteResultData)
		if !promote.Success || promote.Code != 0 || !ok || !pData.Promoted || pData.Timeline != 2 ||
			pData.PreviousRole != "standby" || pData.CurrentRole != "primary" || pData.DataDir != "/pg/data" || pData.PID != 12345 {
			t.Fatalf("unexpected PromoteOK: res=%+v data=%+v", promote, pData)
		}
	})
}

// stubCtlResultChecks replaces the structured-result state-check seams for one test.
func stubCtlResultChecks(t *testing.T, exists, initialized, running bool, pid int) {
	t.Helper()
	origDataDir := ctlCheckDataDirState
	origRunning := ctlCheckRunningState
	t.Cleanup(func() {
		ctlCheckDataDirState = origDataDir
		ctlCheckRunningState = origRunning
	})
	ctlCheckDataDirState = func(dbsu, dataDir string) (bool, bool, error) {
		return exists, initialized, nil
	}
	ctlCheckRunningState = func(dbsu, dataDir string) (bool, int, string, error) {
		return running, pid, "", nil
	}
}

func TestInitRequiresConfirmationIfTargetBecomesInitialized(t *testing.T) {
	dbsu := withCurrentUserAsDBSU(t)
	dir := t.TempDir()
	cfg := &Config{PgData: dir, DbSU: dbsu}
	opts := &InitOptions{Force: true}
	// A supervisor can initialize an empty target between flag parsing and execution.
	version := filepath.Join(dir, "PG_VERSION")
	if err := os.WriteFile(version, []byte("18\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := InitDB(cfg, opts); !errors.Is(err, ErrInitConfirmationRequired) {
		t.Fatalf("text initialization returned %v", err)
	}
	if result := InitResult(cfg, opts); result.Code != output.CodePgConfirmationRequired {
		t.Fatalf("structured initialization returned %+v", result)
	}
	if contents, err := os.ReadFile(version); err != nil || string(contents) != "18\n" {
		t.Fatalf("unconfirmed initialization changed PGDATA: %q, %v", contents, err)
	}
}

func TestInitResultRechecksBeforeOverwrite(t *testing.T) {
	bin := t.TempDir()
	for _, name := range []string{"rm", "mkdir", "initdb"} {
		script := "#!/bin/sh\nif [ \"$1\" = --show ]; then exit \"$PIG_TEST_INIT_SHOW_EXIT\"; fi\nprintf '%s\\n' \"${0##*/}\" >> \"$PIG_TEST_INIT_COMMANDS\"\n"
		if name == "initdb" {
			script += "exit \"${PIG_TEST_INIT_EXIT:-0}\"\n"
		}
		if err := os.WriteFile(filepath.Join(bin, name), []byte(script), 0700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin)
	t.Setenv("PIG_TEST_INIT_SHOW_EXIT", "0")
	dbsu := withCurrentUserAsDBSU(t)
	originalInited, originalActive, originalPostgres := ext.Inited, ext.Active, ext.Postgres
	ext.Inited, ext.Active = true, &ext.PostgresInstall{MajorVersion: 18, BinPath: bin}
	t.Cleanup(func() { ext.Inited, ext.Active, ext.Postgres = originalInited, originalActive, originalPostgres })
	for _, tc := range []struct {
		name                 string
		initialized, running bool
		dirErr, runningErr   error
		code                 int
	}{
		{name: "restarted", initialized: true, running: true, code: output.CodePgInitRunningConflict},
		{name: "unknown running state", initialized: true, runningErr: os.ErrPermission, code: output.CodePgPermissionDenied},
		{name: "directory changed", code: output.CodePgInitFailed},
		{name: "unknown directory", dirErr: os.ErrPermission, code: output.CodePgPermissionDenied},
		{name: "still stopped", initialized: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			marker := filepath.Join(t.TempDir(), "commands")
			t.Setenv("PIG_TEST_INIT_COMMANDS", marker)
			stubCtlResultChecks(t, true, true, false, 0)
			dirChecks, runningChecks := 0, 0
			ctlCheckDataDirState = func(user, target string) (bool, bool, error) {
				if user != dbsu || target != dir {
					t.Fatalf("unexpected probe %s %s", user, target)
				}
				dirChecks++
				if dirChecks == 1 {
					return true, true, nil
				}
				return true, tc.initialized, tc.dirErr
			}
			ctlCheckRunningState = func(user, target string) (bool, int, string, error) {
				if user != dbsu || target != dir {
					t.Fatalf("unexpected probe %s %s", user, target)
				}
				runningChecks++
				if runningChecks == 1 {
					return false, 0, "", nil
				}
				return tc.running, 123, "", tc.runningErr
			}
			result := InitResult(&Config{PgData: dir, DbSU: dbsu}, &InitOptions{Force: true, Yes: true})
			if result.Code != tc.code || result.Success != (tc.code == 0) || dirChecks != 2 {
				t.Fatalf("result=%+v directory checks=%d", result, dirChecks)
			}
			commands, err := os.ReadFile(marker)
			if tc.code == 0 {
				if err != nil || string(commands) != "rm\nmkdir\ninitdb\n" {
					t.Fatalf("commands=%q err=%v", commands, err)
				}
			} else if !os.IsNotExist(err) {
				t.Fatalf("refused overwrite ran commands: %q err=%v", commands, err)
			}
		})
	}
	t.Run("unusable initdb", func(t *testing.T) {
		marker := filepath.Join(t.TempDir(), "commands")
		t.Setenv("PIG_TEST_INIT_COMMANDS", marker)
		t.Setenv("PIG_TEST_INIT_SHOW_EXIT", "1")
		stubCtlResultChecks(t, true, true, false, 0)
		result := InitResult(&Config{PgData: t.TempDir(), DbSU: dbsu}, &InitOptions{Force: true, Yes: true})
		if result.Success || !strings.Contains(result.Message, "initdb preflight failed") {
			t.Fatalf("unexpected result: %+v", result)
		}
		if _, err := os.Stat(marker); !os.IsNotExist(err) {
			t.Fatalf("attempted to replace data after preflight failed: %v", err)
		}
	})
	t.Run("settings and external WAL checked before removal", func(t *testing.T) {
		marker := filepath.Join(t.TempDir(), "commands")
		t.Setenv("PIG_TEST_INIT_COMMANDS", marker)
		stubCtlResultChecks(t, true, true, false, 0)
		for _, args := range [][]string{{"-c", "invalid=private"}, {"--set=invalid=private"}, {"-Xrelative"}, {"--waldir="}, {"--waldir", bin}, {"--pwfile", filepath.Join(bin, "missing")}} {
			result := InitResult(&Config{PgData: t.TempDir(), DbSU: dbsu}, &InitOptions{Force: true, Yes: true, ExtraArgs: args})
			if result.Success || !strings.Contains(result.Message, "preserved") || strings.Contains(result.Detail, "private") {
				t.Fatalf("unexpected preflight result: %+v", result)
			}
		}
		if _, err := os.Stat(marker); !os.IsNotExist(err) {
			t.Fatalf("preflight attempted removal: %v", err)
		}
	})
	t.Run("reports completed removal on native failure", func(t *testing.T) {
		t.Setenv("PIG_TEST_INIT_COMMANDS", filepath.Join(t.TempDir(), "commands"))
		t.Setenv("PIG_TEST_INIT_EXIT", "41")
		stubCtlResultChecks(t, true, true, false, 0)
		cfg, opts := &Config{PgData: t.TempDir(), DbSU: dbsu}, &InitOptions{Force: true, Yes: true, ExtraArgs: []string{"-U", "dbadmin"}}
		if result := InitResult(cfg, opts); result.Success || !result.Data.(*PgInitResultData).Force || !strings.Contains(result.Detail, "previous data directory was removed") {
			t.Fatalf("structured result: %+v", result)
		}
		if err := InitDB(cfg, opts); err == nil || !strings.Contains(err.Error(), "previous data directory was removed") {
			t.Fatalf("text error: %v", err)
		}
	})
	t.Run("text mode restarted", func(t *testing.T) {
		marker := filepath.Join(t.TempDir(), "commands")
		t.Setenv("PIG_TEST_INIT_COMMANDS", marker)
		stubCtlResultChecks(t, true, true, false, 0)
		checks := 0
		ctlCheckRunningState = func(string, string) (bool, int, string, error) { checks++; return checks > 1, 123, "", nil }
		err := InitDB(&Config{PgData: t.TempDir(), DbSU: dbsu}, &InitOptions{Force: true, Yes: true})
		if !errors.Is(err, errInitRunning) {
			t.Fatalf("expected conflict: %v", err)
		}
		if _, err := os.Stat(marker); !os.IsNotExist(err) {
			t.Fatalf("attempted to replace running database: %v", err)
		}
	})
}

// TestStartResultAlreadyRunningReturnsOK verifies idempotent pg start on a running
// server returns success with already:true rather than CodePgAlreadyRunning.
func TestStartResultAlreadyRunningReturnsOK(t *testing.T) {
	stubCtlResultChecks(t, true, true, true, 4242)

	result := StartResult(nil, &StartOptions{})
	data, ok := result.Data.(*PgStartResultData)
	if result == nil || !result.Success || !ok || !data.Already || data.PID != 4242 {
		t.Fatalf("StartResult on running server = %+v (data=%+v), want idempotent already:true pid=4242", result, data)
	}
}

// TestStopResultAlreadyStoppedReturnsOK verifies idempotent pg stop on a stopped
// server returns success with already:true rather than CodePgAlreadyStopped.
func TestStopResultAlreadyStoppedReturnsOK(t *testing.T) {
	stubCtlResultChecks(t, true, true, false, 0)

	result := StopResult(nil, &StopOptions{Mode: "fast"})
	data, ok := result.Data.(*PgStopResultData)
	if result == nil || !result.Success || !ok || !data.Already || data.StoppedPID != 0 || data.Mode != "fast" {
		t.Fatalf("StopResult on stopped server = %+v (data=%+v), want idempotent already:true mode=fast", result, data)
	}
}

func TestExternalWALDirPreflight(t *testing.T) {
	dbsu := withCurrentUserAsDBSU(t)
	target := t.TempDir()
	link := filepath.Join(t.TempDir(), "wal")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if err := checkExternalWALDir(dbsu, link); err != nil {
		t.Fatalf("empty WAL directory through symlink: %v", err)
	}
	if err := checkExternalWALDir(dbsu, filepath.Join(target, "new", "wal")); err != nil {
		t.Fatalf("creatable directory: %v", err)
	}
	if err := os.WriteFile(filepath.Join(target, "segment"), []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := checkExternalWALDir(dbsu, link); err == nil {
		t.Fatal("accepted symlink to a populated WAL directory")
	}
}

func TestCtlErrorCodeExitMapping(t *testing.T) {
	tests := []struct {
		name     string
		code     int
		wantExit int
	}{
		{"CodePgInitDirExists", output.CodePgInitDirExists, 6},
		{"CodePgInitFailed", output.CodePgInitFailed, 1},
		{"CodePgInitRunningConflict", output.CodePgInitRunningConflict, 9},
		{"CodePgAlreadyRunning", output.CodePgAlreadyRunning, 9},
		{"CodePgAlreadyStopped", output.CodePgAlreadyStopped, 9},
		{"CodePgNotRunning", output.CodePgNotRunning, 9},
		{"CodePgStartFailed", output.CodePgStartFailed, 1},
		{"CodePgStopFailed", output.CodePgStopFailed, 1},
		{"CodePgRestartFailed", output.CodePgRestartFailed, 1},
		{"CodePgReloadFailed", output.CodePgReloadFailed, 1},
		{"CodePgTimeout", output.CodePgTimeout, 1},
		{"CodePgPermissionDenied", output.CodePgPermissionDenied, 3},
		{"CodePgNotFound", output.CodePgNotFound, 4},
		{"CodePgAlreadyPrimary", output.CodePgAlreadyPrimary, 9},
		{"CodePgReplicationNotConfigured", output.CodePgReplicationNotConfigured, 8},
		{"CodePgPromoteFailed", output.CodePgPromoteFailed, 1},
	}
	for _, tt := range tests {
		if got := output.ExitCode(tt.code); got != tt.wantExit {
			t.Errorf("ExitCode(%s=%d) = %d, want %d", tt.name, tt.code, got, tt.wantExit)
		}
	}
}

func TestClassifyCtlError(t *testing.T) {
	tests := []struct {
		name         string
		err          error
		defaultCode  int
		expectedCode int
	}{
		{"nil error", nil, output.CodePgStartFailed, 0},
		{"permission denied", fmt.Errorf("permission denied: cannot access /pg/data"), output.CodePgStartFailed, output.CodePgPermissionDenied},
		{"operation not permitted", fmt.Errorf("operation not permitted"), output.CodePgStartFailed, output.CodePgPermissionDenied},
		{"did not start in time", fmt.Errorf("pg_ctl: server did not start in time"), output.CodePgStartFailed, output.CodePgTimeout},
		{"timed out", fmt.Errorf("operation timed out"), output.CodePgStartFailed, output.CodePgTimeout},
		{"not found", fmt.Errorf("pg_ctl: command not found"), output.CodePgStartFailed, output.CodePgNotFound},
		{"generic", fmt.Errorf("something went wrong"), output.CodePgStartFailed, output.CodePgStartFailed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := classifyCtlError(tt.err, tt.defaultCode); got != tt.expectedCode {
				t.Errorf("classifyCtlError(%v) = %d, want %d", tt.err, got, tt.expectedCode)
			}
		})
	}
}

func TestDetectRoleString(t *testing.T) {
	role := detectRoleString(nil)
	if role != "primary" && role != "replica" && role != "unknown" {
		t.Errorf("detectRoleString(nil) = %q, want primary/replica/unknown", role)
	}
}
