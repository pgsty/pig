package postgres

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"pig/cli/ext"
	"pig/internal/config"
	"pig/internal/output"
)

func TestServerSelectionWithPartialDiscovery(t *testing.T) {
	dbsu := withCurrentUserAsDBSU(t)
	oldType, oldPaths := config.OSType, ext.PostgresElSearchPath
	t.Cleanup(func() { config.OSType, ext.PostgresElSearchPath = oldType, oldPaths })
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	useTestPostgresInstall(t, 19, root)
	config.OSType = config.DistroEL
	ext.PostgresElSearchPath = []string{root + "/pgsql-%s/pg_config", root + "/mimus-%s/pg_config"}
	t.Setenv("PATH", "/usr/bin:/bin")
	write := func(path, body string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"pgsql-19", "mimus-19", "custom"} {
		bin := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Join(bin, "extension"), 0700); err != nil {
			t.Fatal(err)
		}
		write(bin+"/pg_config", "#!/bin/sh\necho 'VERSION = PostgreSQL 19.0'\necho BINDIR="+bin+"\necho PKGLIBDIR="+bin+"\necho SHAREDIR="+bin+"\n")
		write(bin+"/postgres", "")
		write(bin+"/pg_ctl", "#!/bin/sh\necho \"$0\" > \"$PIG_SELECTED_CTL\"\n")
	}
	cfg := &Config{PgData: root, DbSU: dbsu}
	write(root+"/PG_VERSION", "19")
	opts := root + "/postmaster.opts"
	marker := root + "/called"
	t.Setenv("PIG_SELECTED_CTL", marker)
	check := func(want string) {
		t.Helper()
		if err := ext.DetectPostgres(); err != nil {
			t.Fatal(err)
		}
		err := Start(cfg, &StartOptions{NoWait: true})
		got, readErr := os.ReadFile(marker)
		if want == "" {
			if !errors.Is(err, ErrServerInstall) || !os.IsNotExist(readErr) || strings.Contains(err.Error(), "sensitive") {
				t.Fatalf("unexpected launch: %v, %q", err, got)
			}
			return
		}
		if err != nil || strings.TrimSpace(string(got)) != root+"/"+want+"/pg_ctl" {
			t.Fatalf("expected %s, got %s: %v", want, got, err)
		}
		if err := os.Remove(marker); err != nil {
			t.Fatal(err)
		}
	}
	write(opts, root+"/pgsql-19/postgres \"sensitive\"")
	if err := os.Remove(root + "/pgsql-19/extension"); err != nil {
		t.Fatal(err)
	}
	check("pgsql-19")
	if err := os.Symlink(root+"/pgsql-19", root+"/alias"); err != nil {
		t.Fatal(err)
	}
	write(opts, root+"/alias/postgres \"-D\"")
	check("pgsql-19")
	if err := os.Symlink(root+"/pgsql-19/postgres", root+"/postmaster"); err != nil {
		t.Fatal(err)
	}
	write(opts, root+"/postmaster \"-D\"")
	check("pgsql-19")
	if err := os.Remove(root + "/pgsql-19/pg_config"); err != nil {
		t.Fatal(err)
	}
	write(opts, root+"/pgsql-19/postgres \"sensitive\"")
	check("")
	write(opts, "")
	check("")
	if err := os.Remove(opts); err != nil {
		t.Fatal(err)
	}
	check("mimus-19")
	t.Setenv("PATH", root+"/custom:/usr/bin:/bin")
	check("")
	write(opts, root+"/custom/postgres \"-D\"")
	check("custom")
	write(opts, root+"/mimus-19/postgres")
	check("mimus-19")
	cfg.PgVersion = 18
	check("")
	cfg.PgVersion = 19
	write(opts, "relative/postgres \"sensitive\"")
	check("")
	if err := os.Remove(opts); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(root+"/missing", opts); err != nil {
		t.Fatal(err)
	}
	check("")
}

func TestOwnerAmbiguitySeparatesClientsAndLifecycle(t *testing.T) {
	dbsu := withCurrentUserAsDBSU(t)
	mockPostmasterIdentity(t)
	cfg := runtimeFixture(t, dbsu, os.Getpid(), "")
	t.Setenv("SERVER_TEST_DATA", cfg.PgData)
	t.Setenv("SERVER_TEST_PID", strconv.Itoa(os.Getpid()))
	t.Setenv("PGHOSTADDR", "127.0.0.1")
	t.Setenv("PGSERVICE", "other")
	fake := map[string]string{
		"ps": `echo "$SERVER_TEST_PID 1 postgres"`,
		"psql": `[ "$SERVER_TEST_FAIL" != yes ] || exit 1
[ -z "$PGHOSTADDR$PGSERVICE" ] || exit 4
case "$*" in
  *"-p 6543 -h /tmp/pig-target"*) ;;
  *) exit 2;;
esac
case "$*" in
  *pg_is_in_recovery*) printf '%s\tt\n' "$SERVER_TEST_DATA";;
  *timeline_id*) echo 99;;
  *) exit 3;;
esac`,
	}
	second := installFakePostgresCommands(t, fake)
	installFakePostgresCommands(t, fake)
	ext.PathMap[second] = &ext.PostgresInstall{MajorVersion: 18, BinPath: second}
	writeOpts := func(s string) {
		if err := os.WriteFile(filepath.Join(cfg.PgData, "postmaster.opts"), []byte(s), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, record := range []string{"", "/unavailable/postgres"} {
		if record != "" {
			writeOpts(record)
		}
		r, err := DetectRole(cfg, nil)
		if err != nil || r.Role != RoleReplica || r.Source != "psql" || getTimeline(cfg, dbsu) != 99 {
			t.Fatalf("bound SQL skipped: %+v, %v", r, err)
		}
		for _, plan := range []*output.Plan{BuildStopPlan(cfg, nil), BuildRestartPlan(cfg, nil)} {
			last := plan.Preconditions[len(plan.Preconditions)-1]
			if last.Name != "pg_ctl" || last.Status != "failed" || plan.NextActions[0].Required || len(plan.Actions) != 0 {
				t.Fatalf("plan did not block: %+v", plan)
			}
		}
		if !errors.Is(Stop(cfg, nil), ErrServerInstall) || !strings.Contains(RestartResult(cfg, nil).Detail, ErrServerInstall.Error()) {
			t.Fatal("execution missed ambiguity")
		}
	}
	t.Setenv("SERVER_TEST_FAIL", "yes")
	if r, err := DetectRole(cfg, nil); err != nil || r.Role != RoleUnknown || !r.Alive {
		t.Fatalf("process alone inferred primary: %+v, %v", r, err)
	}
	writeOpts(filepath.Join(second, "postgres") + "\n")
	for _, plan := range []*output.Plan{BuildStopPlan(cfg, nil), BuildRestartPlan(cfg, nil)} {
		last := plan.Preconditions[len(plan.Preconditions)-1]
		if last.Status != "ok" || last.Detail != filepath.Join(second, "pg_ctl") || !plan.NextActions[0].Required {
			t.Fatalf("missing selected installation: %+v", plan)
		}
	}
}

func TestForkKeepsServerAfterConfiguration(t *testing.T) {
	dbsu := withCurrentUserAsDBSU(t)
	fake := map[string]string{
		"pg_ctl": `echo "$0" > "$TEST_FORK_CTL"`,
		"psql": `case "$*" in *"-Atc SELECT 1"*) exit 0;; esac
while IFS= read -r line; do
  case "$line" in
    *server_version_num*) echo 180000;;
    *pg_backup_stop*) echo test-backup-label;;
    *"__PIG_FORK_SQL_DONE_"*) echo "${line#* }";;
  esac
done`,
	}
	owner := installFakePostgresCommands(t, fake)
	installFakePostgresCommands(t, fake)
	ext.PathMap[owner] = &ext.PostgresInstall{MajorVersion: 18, BinPath: owner}
	oldProbe, oldPort, oldCommand := forkProbeSourceDataDir, forkPortFree, forkDBSUCommand
	t.Cleanup(func() { forkProbeSourceDataDir, forkPortFree, forkDBSUCommand = oldProbe, oldPort, oldCommand })
	forkPortFree = func(int) bool { return true }
	forkDBSUCommand = func(user string, args []string) error {
		if args[0] == "cp" && args[2] == "--reflink=auto" {
			args = append([]string{"cp", "-a"}, args[3:]...)
		}
		return oldCommand(user, args)
	}
	root := t.TempDir()
	src := filepath.Join(root, "source")
	if err := os.MkdirAll(filepath.Join(src, "pg_wal"), 0700); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"PG_VERSION": "18", "postgresql.conf": "", "postmaster.opts": owner + "/postgres \"-D\" \"source\""} {
		if err := os.WriteFile(filepath.Join(src, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, hot := range []bool{true, false} {
		forkProbeSourceDataDir = func(string, int) (string, error) {
			if hot {
				return src, nil
			}
			return "", os.ErrNotExist
		}
		for _, immediate := range []bool{true, false} {
			dst := filepath.Join(t.TempDir(), "copy")
			opts := &Options{DbSU: dbsu, Start: immediate, Instance: InstanceOptions{SourceData: src, DestData: dst, DestPort: 15433, SourcePort: 15432}}
			state, err := precheckInstance(opts)
			if err != nil || state.server.ServerPath == "" || !matchesServer(state.server.ServerPath, owner+"/postgres") {
				t.Fatalf("precheck: %+v, %v", state, err)
			}
			if (state.BackupMode == BackupModeHot) != hot {
				t.Fatalf("wrong copy mode: %v", state.BackupMode)
			}
			marker := filepath.Join(root, "marker")
			t.Setenv("TEST_FORK_CTL", marker)
			if err := executeInstance(opts, state); err != nil {
				t.Fatal(err)
			}
			if hot {
				if label, err := os.ReadFile(filepath.Join(dst, "backup_label")); err != nil || string(label) != "test-backup-label\n" {
					t.Fatalf("hot copy label: %q, %v", label, err)
				}
			}
			info, err := ReadForkInfoAs(dbsu, dst)
			if err != nil || info.Target.ServerPath != state.server.ServerPath {
				t.Fatalf("lost owner: %+v, %v", info, err)
			}
			if _, err := os.Stat(filepath.Join(dst, "postmaster.opts")); !os.IsNotExist(err) {
				t.Fatal("copied source arguments")
			}
			if !immediate {
				if _, err := StartFork(ForkTargetOptions{DbSU: dbsu, DestData: dst, DestPort: 15434}); err != nil {
					t.Fatal(err)
				}
			}
			got, err := os.ReadFile(marker)
			if err != nil || strings.TrimSpace(string(got)) != owner+"/pg_ctl" {
				t.Fatalf("selected %q: %v", got, err)
			}
			if err := os.Remove(marker); err != nil {
				t.Fatal(err)
			}
			// A legacy copy can recover its owner from its own first manual start.
			info.Target.ServerPath = ""
			if err := WriteForkInfoAs(dbsu, dst, info); err != nil {
				t.Fatal(err)
			}
			start := ForkTargetOptions{DbSU: dbsu, DestData: dst, DestPort: 15435}
			if _, err := StartFork(start); !errors.Is(err, ErrServerInstall) {
				t.Fatalf("ambiguous legacy fork started: %v", err)
			}
			if err := os.WriteFile(filepath.Join(dst, "postmaster.opts"), []byte(owner+"/postgres"), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := StartFork(start); err != nil {
				t.Fatal(err)
			}
			info, err = ReadForkInfoAs(dbsu, dst)
			if err != nil || info.Target.ServerPath != state.server.ServerPath {
				t.Fatalf("legacy owner not saved: %+v, %v", info, err)
			}
			if err := os.Remove(marker); err != nil {
				t.Fatal(err)
			}
			info.Target.ServerPath = "/unknown/bin/postgres"
			if err := WriteForkInfoAs(dbsu, dst, info); err != nil {
				t.Fatal(err)
			}
			if _, err := StartFork(ForkTargetOptions{DbSU: dbsu, DestData: dst, DestPort: 15435}); !errors.Is(err, ErrServerInstall) {
				t.Fatalf("unverified fork owner: %v", err)
			}
		}
	}
}

func TestRestartRequiresReusableOptionsBeforeStopping(t *testing.T) {
	dbsu := withCurrentUserAsDBSU(t)
	mockPostmasterIdentity(t)
	cfg := runtimeFixture(t, dbsu, os.Getpid(), "")
	marker := filepath.Join(t.TempDir(), "called")
	t.Setenv("PIG_CTL_MARKER", marker)
	bin := installFakePostgresCommands(t, map[string]string{"pg_ctl": `printf '%s' "$*" > "$PIG_CTL_MARKER"`})
	path := filepath.Join(cfg.PgData, "postmaster.opts")
	line := filepath.Join(bin, "postgres") + " \"-D\" \"sensitive\""
	for _, tc := range []struct {
		name, content     string
		override, allowed bool
	}{
		{"missing", "", false, false},
		{"blank", "\n", false, false},
		{"oversized", line + strings.Repeat("x", 1<<20) + "\n", false, false},
		{"multiline", line + "\n" + line + "\n", false, false},
		{"unterminated", line, false, false},
		{"trailing", line + "\npartial", false, false},
		{"truncated-prefix", line + strings.Repeat("x", 9000) + "\nmore\n", false, false},
		{"nul", line + "\x00\n", false, false},
		{"valid", line + "\n", false, true},
		{"long", line + strings.Repeat("x", 9000) + "\n", false, true},
		{"missing-override", "", true, true},
		{"multi-override", line + "\n" + line + "\n", true, true},
		{"wrong-owner-override", "/other/postgres\n", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_ = os.Remove(marker)
			_ = os.Remove(path)
			if tc.content != "" {
				if err := os.WriteFile(path, []byte(tc.content), 0600); err != nil {
					t.Fatal(err)
				}
			}
			var opts *RestartOptions
			if tc.override {
				opts = &RestartOptions{Options: "-p 5433"}
			}
			plan := BuildRestartPlan(cfg, opts)
			check := plan.Preconditions[len(plan.Preconditions)-1]
			result := RestartResult(cfg, opts)
			called, _ := os.ReadFile(marker)
			if tc.allowed {
				if check.Status != "ok" || len(plan.Actions) != 2 || !plan.NextActions[0].Required || !result.Success || !strings.HasPrefix(string(called), "restart ") {
					t.Fatalf("valid restart refused: %+v %v %q", check, result, called)
				}
				return
			}
			if check.Status != "failed" || len(plan.Actions) != 0 || plan.NextActions[0].Required || !strings.Contains(result.Detail, ErrServerInstall.Error()) || len(called) != 0 || strings.Contains(check.Detail+result.Detail, "sensitive") {
				t.Fatalf("unsafe restart: %+v %v %q", check, result, called)
			}
			if result.Success || (!tc.override && result.Code != output.CodePgRestartFailed) {
				t.Fatalf("unexpected structured restart result: %+v", result)
			}
			if _, err := os.Stat(marker); !os.IsNotExist(err) {
				t.Fatal("pg_ctl invoked")
			}
			if tc.name == "missing" {
				if err := Stop(cfg, nil); err != nil {
					t.Fatalf("stop needs no saved options: %v", err)
				}
			}
		})
	}
}

func TestClientRequiresExecutableOfSelectedMajor(t *testing.T) {
	dbsu := withCurrentUserAsDBSU(t)
	preferred := installFakePostgresCommands(t, map[string]string{"psql": "exit 0"})
	other := &ext.PostgresInstall{BinPath: t.TempDir(), MajorVersion: 18}
	wrong := &ext.PostgresInstall{BinPath: t.TempDir(), MajorVersion: 19}
	for _, pg := range []*ext.PostgresInstall{other, wrong} {
		if err := os.WriteFile(pg.Psql(), []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
			t.Fatal(err)
		}
		ext.PathMap[pg.BinPath] = pg
	}
	cfg := &Config{PgVersion: 18, DbSU: dbsu}
	if got, err := GetPgClient(cfg); err != nil || got.BinPath != preferred {
		t.Fatalf("preferred: %v %v", got, err)
	}
	if err := os.Chmod(filepath.Join(preferred, "psql"), 0600); err != nil {
		t.Fatal(err)
	}
	if got, err := GetPgClient(cfg); err != nil || got != other {
		t.Fatalf("same major: %v %v", got, err)
	}
	if err := os.Remove(other.Psql()); err != nil {
		t.Fatal(err)
	}
	if got, err := GetPgClient(cfg); err == nil || got != nil {
		t.Fatal("selected unavailable or wrong-major client")
	}
	if ext.Installs[18].BinPath != preferred {
		t.Fatal("client lookup changed installation preference")
	}
}
