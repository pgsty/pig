package pitr

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"pig/cli/ext"
	"pig/cli/postgres"
	"pig/internal/config"
)

// The Linux job supplies an isolated container and runs this binary as
// postgres. Only operate on clusters created by this test.
func TestLinuxBoundRecoveryAndRestart(t *testing.T) {
	bin := os.Getenv("PIG_TEST_INSTANCE_BIN")
	if bin == "" {
		t.Skip("requires the disposable Linux acceptance container")
	}
	oldUser, oldOS := config.CurrentUser, config.OSType
	oldI, oldA, oldP, oldS, oldPaths := ext.Inited, ext.Active, ext.Postgres, ext.Installs, ext.PathMap
	t.Cleanup(func() {
		config.CurrentUser, config.OSType = oldUser, oldOS
		ext.Inited, ext.Active, ext.Postgres, ext.Installs, ext.PathMap = oldI, oldA, oldP, oldS, oldPaths
	})
	config.CurrentUser, config.OSType = "postgres", config.DistroDEB
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("PIG_NON_INTERACTIVE", "1")
	server := func(name, addr string) string {
		dir := filepath.Join(root, name)
		run := func(tool string, args ...string) {
			t.Helper()
			if out, err := exec.Command(filepath.Join(bin, tool), args...).CombinedOutput(); err != nil {
				t.Fatalf("%s: %s, %v", tool, out, err)
			}
		}
		run("initdb", "-D", dir, "--no-locale", "--no-sync", "--auth-local=trust", "--auth-host=trust")
		if addr == "" {
			if err := os.WriteFile(filepath.Join(dir, "standby.signal"), nil, 0600); err != nil {
				t.Fatal(err)
			}
		}
		t.Cleanup(func() {
			if _, err := os.Stat(filepath.Join(dir, "postmaster.pid")); err == nil {
				run("pg_ctl", "stop", "-D", dir, "-m", "immediate", "-t", "15")
			}
		})
		run("pg_ctl", "start", "-D", dir, "-l", dir+"/server.log", "-t", "20", "-o", "-p 54857 -k "+dir+" -c shared_buffers=16MB -c listen_addresses="+addr)
		return dir
	}
	standby := server("standby", "")
	primary := server("primary", "127.0.0.1")
	if err := ext.DetectPostgres(); err != nil {
		t.Fatal(err)
	}
	state := &SystemState{DataDir: standby, DbSU: "postgres"}
	cfg := state.serverConfig()
	if err := postgres.BindServer(cfg, 0, true); err != nil {
		t.Fatal(err)
	}
	state.server = *cfg
	service := filepath.Join(root, "service.conf")
	if err := os.WriteFile(service, []byte("[other]\nhostaddr=127.0.0.1\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"default", "PGHOSTADDR", "PGSERVICE"} {
		t.Run(key, func(t *testing.T) {
			switch key {
			case "PGHOSTADDR":
				t.Setenv(key, "127.0.0.1")
			case "PGSERVICE":
				t.Setenv(key, "other")
				t.Setenv("PGSERVICEFILE", service)
			}
			if key != "default" {
				// Positive control: even -h alone would reach the TCP primary.
				out, err := exec.Command(filepath.Join(bin, "psql"), "-XAt", "-h", standby, "-p", "54857", "-d", "postgres", "-c", "SHOW data_directory").Output()
				if err != nil || strings.TrimSpace(string(out)) != primary {
					t.Fatalf("invalid control: %q %v", out, err)
				}
			}
			assertStandby(t, state)
			if err := postgres.Psql(cfg, "postgres", &postgres.PsqlOptions{Command: "DO $$ BEGIN IF NOT pg_is_in_recovery() THEN RAISE EXCEPTION 'unexpected primary'; END IF; END $$"}); err != nil {
				t.Fatal(err)
			}
		})
	}
	checkLiveRestart(t, cfg)
	// A development-only prefix on PATH must not hide the installed client.
	dev := filepath.Join(root, "dev/lib/postgresql/18/bin")
	if err := os.MkdirAll(dev, 0700); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(bin, "pg_config"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dev, "pg_config"), raw, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dev+":"+os.Getenv("PATH"))
	if err := ext.DetectPostgres(); err != nil {
		t.Fatal(err)
	}
	if ext.Active == nil || ext.Active.BinPath != dev {
		t.Fatal("missing relocated pg_config control")
	}
	assertStandby(t, state)
}

func assertStandby(t *testing.T, state *SystemState) {
	t.Helper()
	if recovering, err := queryRecoveryState(state); err != nil || !recovering {
		t.Fatalf("expected a recovering standby: %v %v", recovering, err)
	}
	if err := waitForRecoveryComplete(state, 0); err == nil {
		t.Fatal("reported recovery completion on standby")
	}
}

func checkLiveRestart(t *testing.T, cfg *postgres.Config) {
	t.Helper()
	path := filepath.Join(cfg.PgData, "postmaster.opts")
	opts, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	_, pid := postgres.CheckPostgresRunningAsDBSU(cfg.DbSU, cfg.PgData)
	if pid <= 0 {
		t.Fatal("missing live PID")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	for _, contents := range [][]byte{nil, append(opts, opts...), opts[:len(opts)-1]} {
		if contents != nil {
			if err := os.WriteFile(path, contents, 0600); err != nil {
				t.Fatal(err)
			}
		}
		plan := postgres.BuildRestartPlan(cfg, nil)
		if len(plan.Actions) != 0 || plan.NextActions[0].Required {
			t.Fatal("invalid restart plan")
		}
		if err := postgres.Restart(cfg, nil); !errors.Is(err, postgres.ErrServerInstall) {
			t.Fatalf("unsafe restart: %v", err)
		}
		if _, after := postgres.CheckPostgresRunningAsDBSU(cfg.DbSU, cfg.PgData); after != pid {
			t.Fatal("original postmaster stopped")
		}
		assertStandby(t, &SystemState{DataDir: cfg.PgData, DbSU: cfg.DbSU, server: *cfg})
	}
	if err := os.WriteFile(path, opts, 0600); err != nil {
		t.Fatal(err)
	}
}
