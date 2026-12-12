package pitr

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"testing"

	"pig/cli/ext"
	"pig/cli/pgbackrest"
	"pig/cli/postgres"
	"pig/internal/config"
	"pig/internal/output"
)

func testRestoreInstall(t *testing.T, major int) *ext.PostgresInstall {
	t.Helper()
	if config.CurrentUser == "" {
		old := config.CurrentUser
		t.Cleanup(func() { config.CurrentUser = old })
		config.CurrentUser = "pitr-fixture"
	}
	oldI, oldP, oldA, oldS, oldPaths := ext.Inited, ext.Postgres, ext.Active, ext.Installs, ext.PathMap
	t.Cleanup(func() {
		ext.Inited, ext.Postgres, ext.Active, ext.Installs, ext.PathMap = oldI, oldP, oldA, oldS, oldPaths
	})
	pg := &ext.PostgresInstall{MajorVersion: major, BinPath: t.TempDir()}
	if err := os.WriteFile(filepath.Join(pg.BinPath, "postgres"), []byte("#!/bin/sh\nexit 99\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pg.Psql(), []byte("#!/bin/sh\nexit 99\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pg.PgCtl(), []byte("#!/bin/sh\necho \"$0\" > \"$TEST_RESTORE_CTL\"\nexit 43\n"), 0700); err != nil {
		t.Fatal(err)
	}
	ext.Inited, ext.Active, ext.Postgres = true, pg, pg
	ext.Installs = map[int]*ext.PostgresInstall{major: pg}
	ext.PathMap = map[string]*ext.PostgresInstall{pg.BinPath: pg}
	return pg
}

func TestRestoreKeepsOwnerAcrossDelta(t *testing.T) {
	u, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	oldUser := config.CurrentUser
	oldInfo, oldRestore := pitrLoadPgBackRestInfo, pitrRestore
	t.Cleanup(func() { config.CurrentUser = oldUser; pitrLoadPgBackRestInfo, pitrRestore = oldInfo, oldRestore })
	config.CurrentUser = u.Username
	owner := testRestoreInstall(t, 19)
	preferred := testRestoreInstall(t, 19)
	ext.PathMap[owner.BinPath] = owner
	dir := t.TempDir()
	write := func(name, value string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("PG_VERSION", "19")
	services := t.TempDir()
	for name, body := range map[string]string{
		"systemctl": `if [ "$1" = is-active ]; then test "$PIG_TEST_PATRONI" = active; exit $?; fi
echo stopped > "$TEST_RESTORE_CTL"`,
		"sudo": `echo stopped > "$TEST_RESTORE_CTL"; exit 1`,
	} {
		if err := os.WriteFile(filepath.Join(services, name), []byte("#!/bin/sh\n"+body+"\n"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PIG_TEST_PATRONI", "active")
	t.Setenv("PATH", services+":"+os.Getenv("PATH"))
	t.Setenv("PIG_NO_SUDO", "1")
	marker := filepath.Join(dir, "marker")
	t.Setenv("TEST_RESTORE_CTL", marker)
	opts := &Options{Default: true, DbSU: u.Username, Stanza: "demo", ConfigPath: writePITRTestConfig(t, "[demo]\npg1-path="+dir+"\n"), Yes: true, Quiet: true, ExtraArgs: []string{"--delta"}}
	pitrLoadPgBackRestInfo = func(*pgbackrest.Config, string) ([]pgbackrest.PgBackRestInfo, error) {
		return []pgbackrest.PgBackRestInfo{{Name: "demo", DB: []pgbackrest.DBInfo{{Version: "19"}}, Backup: []pgbackrest.BackupInfo{{Label: "demo"}}}}, nil
	}
	restored := 0
	pitrRestore = func(_ *pgbackrest.Config, ro *pgbackrest.RestoreOptions) error {
		restored++
		if ro.DataDir != dir || strings.Join(ro.ExtraArgs, " ") != "--delta" {
			t.Fatal("unexpected restore target")
		}
		return os.Remove(filepath.Join(dir, "postmaster.opts"))
	}
	opts.ForceStop = true
	if _, err := Plan(opts); !errors.Is(err, postgres.ErrServerInstall) {
		t.Fatalf("ambiguous plan: %v", err)
	}
	if out := runWorkflow(opts, false, io.Discard); !errors.Is(out.err, postgres.ErrServerInstall) || restored != 0 {
		t.Fatalf("ambiguous restore executed: %+v", out)
	}
	opts.NoRestart = true
	if _, err := Plan(opts); err != nil {
		t.Fatalf("stopped --no-restart: %v", err)
	}
	oldRunning := pitrCheckPostgresRunningAsDBSU
	t.Cleanup(func() { pitrCheckPostgresRunningAsDBSU = oldRunning })
	pitrCheckPostgresRunningAsDBSU = func(string, string) (bool, int) { return true, 42 }
	if _, err := Plan(opts); !errors.Is(err, postgres.ErrServerInstall) {
		t.Fatalf("--no-restart skipped stop prerequisites: %v", err)
	}
	pitrCheckPostgresRunningAsDBSU = func(string, string) (bool, int) { return true, 0 }
	if _, err := Plan(opts); err == nil || !strings.Contains(err.Error(), "running state") {
		t.Fatalf("unknown state: %v", err)
	}
	pitrCheckPostgresRunningAsDBSU = oldRunning
	opts.NoRestart = false
	write("postmaster.opts", filepath.Join(owner.BinPath, "postgres")+" \"-D\" \"source\"")
	write("PG_VERSION", "18")
	if _, err := Plan(opts); !errors.Is(err, postgres.ErrServerInstall) {
		t.Fatalf("different backup and target majors: %v", err)
	}
	write("PG_VERSION", "19")
	for _, tool := range []string{owner.PgCtl(), filepath.Join(owner.BinPath, "postgres")} {
		if err := os.Chmod(tool, 0600); err != nil {
			t.Fatal(err)
		}
		if out := runWorkflow(opts, false, io.Discard); !errors.Is(out.err, postgres.ErrServerInstall) || restored != 0 {
			t.Fatalf("unavailable %s did not prevent restore: %+v", tool, out)
		}
		if err := os.Chmod(tool, 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, pg := range []*ext.PostgresInstall{owner, preferred} {
		if err := os.Chmod(pg.Psql(), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := Plan(opts); err == nil || !strings.Contains(err.Error(), "psql") {
		t.Fatalf("planned automatic recovery without psql: %v", err)
	}
	if out := runWorkflow(opts, false, io.Discard); out.err == nil || restored != 0 {
		t.Fatal("restore ran without a verification client")
	}
	if err := os.Chmod(owner.Psql(), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("precheck ran a service command: %v", err)
	}
	t.Setenv("PIG_TEST_PATRONI", "inactive")
	state, err := preCheck(opts)
	if err != nil {
		t.Fatal(err)
	}
	plan := BuildPlan(state, opts)
	if last := plan.Preconditions[len(plan.Preconditions)-1]; last.Detail != state.server.ServerPath || last.Status != "ok" {
		t.Fatalf("plan omitted installation: %+v", last)
	}
	out := runWorkflow(opts, false, io.Discard)
	got, err := os.ReadFile(marker)
	if err != nil || restored != 1 || strings.TrimSpace(string(got)) != owner.PgCtl() || out.failurePhase != pitrFailurePhaseStart {
		t.Fatalf("owner lost, got %s, read %v, restore count %d, failure %v", got, err, restored, out.err)
	}
	write("PG_VERSION", "18")
	if _, err := postgres.GetPgInstall(state.serverConfig()); !errors.Is(err, postgres.ErrServerInstall) {
		t.Fatalf("accepted switched major: %v", err)
	}
	write("PG_VERSION", "19")
	delete(ext.PathMap, owner.BinPath)
	if pg, err := postgres.GetPgInstall(state.serverConfig()); err == nil || pg == preferred {
		t.Fatalf("switched to preferred: %v", err)
	}
}

func TestRestoreMajorUsesSetAndRepository(t *testing.T) {
	info := pgbackrest.PgBackRestInfo{
		DB:     []pgbackrest.DBInfo{{ID: 1, RepoKey: 1, Version: "18"}, {ID: 1, RepoKey: 2, Version: "19"}},
		Backup: []pgbackrest.BackupInfo{{Label: "old", Database: pgbackrest.DBRef{ID: 1, RepoKey: 1}}, {Label: "new", Database: pgbackrest.DBRef{ID: 1, RepoKey: 2}}},
	}
	if _, err := restoreMajor(pgbackrest.PgBackRestInfo{Backup: info.Backup}, "new"); err == nil {
		t.Fatal("accepted unknown backup major")
	}
	if _, err := restoreMajor(info, ""); err == nil {
		t.Fatal("guessed major across histories")
	}
	if v, err := restoreMajor(info, "new"); err != nil || v != 19 {
		t.Fatalf("selected %d: %v", v, err)
	}
	info.Backup[1].Database.ID = 2
	if _, err := restoreMajor(info, "new"); err == nil {
		t.Fatal("accepted missing history")
	}
}

func TestRestoreSelectionErrorDoesNotEscalate(t *testing.T) {
	oldStop, oldCheck := pitrStopPostgres, pitrCheckPostgresRunningAsDBSU
	t.Cleanup(func() { pitrStopPostgres, pitrCheckPostgresRunningAsDBSU = oldStop, oldCheck })
	pitrCheckPostgresRunningAsDBSU = func(string, string) (bool, int) { return true, 12345 }
	calls := 0
	pitrStopPostgres = func(*postgres.Config, *postgres.StopOptions) error {
		calls++
		if calls > 1 {
			t.Fatal("retried a tool selection failure")
		}
		return fmt.Errorf("stop: %w", postgres.ErrServerInstall)
	}
	err := ensurePostgresStoppedTo(io.Discard, &SystemState{}, &Options{ForceStop: true}, false)
	if err == nil || err.Code != output.CodePITRStopFailed || !errors.Is(err, postgres.ErrServerInstall) {
		t.Fatalf("wrong failure: %v", err)
	}
}
