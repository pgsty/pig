package cmd

import (
	"encoding/json"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"testing"

	"pig/internal/output"

	"go.yaml.in/yaml/v4"
)

var resultFormats = []string{"text", "json", "json-pretty", "yaml"}

// PIG-owned machine output must contain one Result. Native text commands
// keep the child process's own success criteria and exit status.
func checkResult(t *testing.T, format, raw string, code int) output.Result {
	t.Helper()
	var result output.Result
	decode := json.Unmarshal
	if format == "yaml" {
		decode = yaml.Unmarshal
	}
	if err := decode([]byte(raw), &result); err != nil || result.API != output.APIVersion || result.Code != code || result.Success != (code == 0) {
		t.Fatalf("%s: want code %d, got %s (%v)", format, code, raw, err)
	}
	return result
}

func TestNativeTextDiagnostics(t *testing.T) {
	for _, tc := range []struct {
		args string
		exit int
		want string
	}{
		{"pe get --port PRIVATE_SENTINEL", 2, "--port must be between"},
		{"pe get --port -2", 2, "--port must be between"},
		{"pg stop --mode bogus --plan", 2, "invalid stop mode"},
		{"pg log -n 0", 2, "lines must be positive"},
		{"pb log show -n 0", 2, "lines must be positive"},
		{"pt log tail -n -1", 2, "lines must be positive"},
		{"pb info --raw-output json", 1, "--raw-output can only be used with --raw"},
		{"pb info --raw --raw-output bad", 1, "invalid --raw-output"},
		{"pb info --raw -c missing", 1, "pgBackRest config not found"},
		{"pb backup --force -c missing", 1, "pgBackRest config not found"},
	} {
		t.Run(tc.args, func(t *testing.T) {
			out, diagnostic := projectCLIStreams(t, t.TempDir(), tc.exit, "", strings.Fields(tc.args)...)
			if out != "" || !strings.HasPrefix(diagnostic, "Error: "+tc.want) || strings.Count(diagnostic, "\n") != 1 {
				t.Fatalf("stdout=%q stderr=%q", out, diagnostic)
			}
		})
	}
}

func TestPgPromoteCancellationPrintedOnce(t *testing.T) {
	for _, input := range []string{"no\n", ""} {
		dir := t.TempDir()
		out, diagnostic := projectCLIStreams(t, dir, 1, input, "pg", "promote", "-D", dir)
		if out != "" || strings.Count(diagnostic, "Continue with") != 1 || strings.Count(diagnostic, "cancelled") != 1 ||
			strings.Contains(diagnostic, "Usage:") || strings.Contains(diagnostic, "command execution failed") {
			t.Fatalf("input=%q stdout=%q stderr=%q", input, out, diagnostic)
		}
	}
}

func TestEarlyPortErrorPreservesTrailingFormat(t *testing.T) {
	for _, format := range resultFormats[1:] {
		out, diagnostic := projectCLIStreams(t, t.TempDir(), 2, "", "pe", "get", "--port", "PRIVATE_SENTINEL", "-o", format)
		checkResult(t, format, out, output.GenericParamError(output.MODULE_PE))
		if diagnostic != "" {
			t.Fatalf("duplicate %s diagnostic: %s", format, diagnostic)
		}
	}
}

func TestPbOutcomeAcrossFormats(t *testing.T) {
	dbsu, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	const healthy = `[{"name":"audit","extra":"retained","status":{"code":0,"message":"ok"}}]`
	const backup = `[{"name":"audit","backup":[{"label":"20261111-120000F","type":"full"}],"status":{"code":0}}]`
	for _, tc := range []struct {
		name, reply string
		code        int
	}{
		{"healthy", healthy, 0},
		{"missing", `[{"name":"audit","status":{"code":1,"message":"missing stanza path"}}]`, output.CodePbStanzaNotFound},
		{"empty", "[]", output.CodePbStanzaNotFound},
		{"malformed", "PRIVATE_SENTINEL", output.CodePbInfoFailed},
		{"no-config", "", output.CodePbConfigNotFound},
		{"backup", backup, 0},
		{"backup-empty", "[]", output.CodePbBackupFailed},
		{"backup-other", strings.Replace(backup, "audit", "other", 1), output.CodePbBackupFailed},
	} {
		actions := []string{"info", "list"}
		if strings.HasPrefix(tc.name, "backup") {
			actions = []string{"backup"}
		}
		for _, action := range actions {
			for _, format := range resultFormats {
				t.Run(action+"/"+tc.name+"/"+format, func(t *testing.T) {
					dir := t.TempDir()
					if tc.reply != "" {
						projectFile(t, dir, "pgbackrest.conf", "[global]\nrepo1-path="+dir+"/repo\n[audit]\npg1-path="+dir+"/empty\n", 0600)
					}
					projectFile(t, dir, "pgbackrest", `#!/bin/sh
case " $* " in
 *' backup '*) echo backup >> "$HOME/trace"; echo "new backup label = 20261111-120000F";;
 *' info '*) case " $* " in
    *' --output=json '*) echo info >> "$HOME/trace";;
    *) echo native >> "$HOME/trace"; echo native-info; exit 0;;
 esac; printf '%s\n' '`+tc.reply+`';;
 *) exit 33;;
esac
`, 0700)
					args := []string{"-o", format, "pb", action, "-U", dbsu.Username, "-c", filepath.Join(dir, "pgbackrest.conf"), "-s", "audit", "-r", "1"}
					calls := "info\n"
					if action == "backup" {
						args = append(args, "full", "--force")
						calls = "backup\ninfo\n"
					}
					exit := output.ExitCode(tc.code)
					if format == "text" {
						exit = 0
						if tc.reply == "" {
							exit = 1
						}
						switch action {
						case "backup":
							calls = "backup\n"
						case "list":
							calls = "native\n"
						}
					}
					got := projectCLI(t, dir, exit, args...)
					trace, readErr := os.ReadFile(filepath.Join(dir, "trace"))
					if tc.reply == "" {
						if !os.IsNotExist(readErr) {
							t.Fatal("invoked pgBackRest without configuration")
						}
					} else if readErr != nil || string(trace) != calls {
						t.Fatalf("calls %q, want %q (%v)", trace, calls, readErr)
					}
					if format == "text" {
						switch {
						case tc.reply == "", tc.name == "malformed" && action == "info", tc.name == "empty" && action == "info":
							if got != "" {
								t.Fatalf("unexpected data: %q", got)
							}
						case action == "list":
							if got != "native-info\n" {
								t.Fatalf("native list changed: %q", got)
							}
						case action == "backup":
							if got != "new backup label = 20261111-120000F\n" {
								t.Fatalf("backup progress changed: %q", got)
							}
						case tc.name == "missing":
							if strings.Count(got, "missing stanza path") != 1 || strings.Contains(got, "No backups available") {
								t.Fatalf("misleading stanza failure: %s", got)
							}
						default:
							if !strings.Contains(got, "Stanza: audit") {
								t.Fatalf("missing summary: %q", got)
							}
						}
						return
					}
					result := checkResult(t, format, got, tc.code)
					if tc.name == "healthy" && !strings.Contains(got, "retained") {
						t.Fatal("lost unknown native field")
					}
					if tc.code == output.CodePbBackupFailed {
						data, ok := result.Data.(map[string]any)
						if !ok || data["backup_completed"] != true || data["info_verified"] != false || len(result.NextActions) != 1 {
							t.Fatal(result)
						}
						next := result.NextActions[0].Command
						if !strings.HasPrefix(next, "pig pb info ") || !strings.Contains(next, "--stanza audit") || !strings.Contains(next, "--repo 1") || !strings.Contains(next, dir) {
							t.Fatal(next)
						}
					}
				})
			}
		}
	}
}

func TestPbTextPreservesChildFailure(t *testing.T) {
	dbsu, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"backup", "list"} {
		dir := t.TempDir()
		projectFile(t, dir, "pgbackrest.conf", "[audit]\npg1-path="+dir+"\n", 0600)
		projectFile(t, dir, "pgbackrest", "#!/bin/sh\necho native-diagnostic >&2\nexit 37\n", 0700)
		args := []string{"pb", action, "-U", dbsu.Username, "-c", filepath.Join(dir, "pgbackrest.conf"), "-s", "audit"}
		if action == "backup" {
			args = append(args, "--force")
		}
		if got := projectCLI(t, dir, 37, args...); got != "" {
			t.Fatalf("unexpected stdout: %q", got)
		}
	}
}

func fakeControl(t *testing.T, dir string, exit string) {
	t.Helper()
	projectFile(t, dir, "PG_VERSION", "18\n", 0600)
	projectFile(t, dir, "pgsql-18/extension/example.control", "", 0600)
	projectFile(t, dir, "pgsql-18/pg_config", "#!/bin/sh\necho 'VERSION = PostgreSQL 18.1'\nfor k in BINDIR PKGLIBDIR SHAREDIR; do echo \"$k = $HOME/pgsql-18\"; done\n", 0700)
	projectFile(t, dir, "pgsql-18/postgres", "#!/bin/sh\nexit 99\n", 0700)
	projectFile(t, dir, "pgsql-18/pg_ctl", "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"$HOME/trace\"\necho native-control\nexit "+exit+"\n", 0700)
	for _, name := range []string{"sh", "test", "cat"} {
		path, err := exec.LookPath(name)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(path, filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPgTextStartDoesNotPollAfterPgCtlSuccess(t *testing.T) {
	dbsu, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	fakeControl(t, dir, "0")
	got := projectCLI(t, dir, 0, "pg", "start", "-D", dir, "-U", dbsu.Username, "-t", "14", "-O", "-p 5438")
	trace, err := os.ReadFile(filepath.Join(dir, "trace"))
	if got != "native-control\n" || err != nil || string(trace) != "start -D "+dir+" -l /tmp/pig-pg-start.log -w -t 14 -o -p 5438\n" {
		t.Fatalf("start: output %q, calls %q, %v", got, trace, err)
	}
}

func TestPgStoppedAcrossFormats(t *testing.T) {
	dbsu, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"promote", "reload", "restart", "stop"} {
		for _, format := range resultFormats {
			t.Run(action+"/"+format, func(t *testing.T) {
				dir := t.TempDir()
				fakeControl(t, dir, "37")
				args := []string{"-o", format, "pg", action, "-D", dir, "-U", dbsu.Username}
				if action == "promote" {
					args = append(args, "--yes")
				}
				code := output.CodePgNotRunning
				if action == "stop" {
					code = 0
				}
				exit := output.ExitCode(code)
				native := format == "text" && (action == "reload" || action == "promote")
				if native {
					exit = 37
				} else if format == "text" && action == "restart" {
					exit = 1
				}
				got := projectCLI(t, dir, exit, args...)
				trace, err := os.ReadFile(filepath.Join(dir, "trace"))
				if native {
					if got != "native-control\n" || err != nil || !strings.HasPrefix(string(trace), action+" -D "+dir) || strings.Count(string(trace), "\n") != 1 {
						t.Fatalf("native control: %q, %q, %v", got, trace, err)
					}
				} else if !os.IsNotExist(err) {
					t.Fatalf("unexpected pg_ctl invocation: %q", trace)
				}
				if format != "text" {
					checkResult(t, format, got, code)
				}
			})
		}
	}
}

func TestValidationBeforeProbes(t *testing.T) {
	for _, tc := range []struct {
		args string
		code int
	}{
		{"pg stop --mode bogus --plan", output.GenericParamError(output.MODULE_PG)},
		{"pg restart --mode bogus --plan", output.GenericParamError(output.MODULE_PG)},
		{"pg tune --cpu -1", output.GenericParamError(output.MODULE_PG)},
		{"pt log -n 0", output.CodeSystemInvalidArgs},
		{"pgsql add-user alice -l pg-test --plan --yes -i missing", output.MODULE_PGSQL + output.CAT_PARAM + 1},
	} {
		for _, format := range resultFormats {
			t.Run(tc.args+"/"+format, func(t *testing.T) {
				dir := t.TempDir()
				got := projectCLI(t, dir, 2, append([]string{"-o", format}, strings.Fields(tc.args)...)...)
				if format != "text" {
					checkResult(t, format, got, tc.code)
				}
				if _, err := os.Stat(filepath.Join(dir, ".pig", "config.yml")); !os.IsNotExist(err) {
					t.Fatal("validation created configuration")
				}
			})
		}
	}
}

func TestStructuredBoundariesBeforeNativeLookup(t *testing.T) {
	for _, tc := range []struct {
		args, format string
		code         int
	}{
		{"pt list", "json", output.GenericParamError(output.MODULE_PT)},
		{"pt log show", "yaml", output.CodeSystemInvalidArgs},
		{"pt log -f", "json", output.GenericParamError(output.MODULE_PT)},
		{"pt log grep PRIVATE_SENTINEL", "yaml", output.GenericParamError(output.MODULE_PT)},
		{"pg log grep PRIVATE_SENTINEL", "json", output.GenericParamError(output.MODULE_PG)},
		{"pb log show", "json-pretty", output.CodeSystemInvalidArgs},
		{"pg log show", "yaml", output.CodeSystemInvalidArgs},
	} {
		t.Run(tc.args, func(t *testing.T) {
			dir := t.TempDir()
			if tc.args == "pt list" {
				projectFile(t, dir, ".pig/config.yml", "broken: [", 0600)
			}
			raw := projectCLI(t, dir, 2, append([]string{"-o", tc.format}, strings.Fields(tc.args)...)...)
			checkResult(t, tc.format, raw, tc.code)
		})
	}
}

func TestModuleOutputInitialization(t *testing.T) {
	for _, format := range resultFormats {
		t.Run(format, func(t *testing.T) {
			dir := t.TempDir()
			projectFile(t, dir, "inv.yml", opsLab, 0600)
			args := []string{"-o", format, "-i", "inv.yml", "pgsql", "list"}
			logPath := filepath.Join(dir, "pig.log")
			projectCLI(t, dir, 0, append(args, "--log-path", logPath)...)
			if _, err := os.Stat(logPath); err != nil {
				t.Fatal(err)
			}

			// Log setup must fail before an offline declaration can change the file.
			logFailure := projectCLI(t, dir, 1, "-o", format, "-i", "inv.yml", "--log-path", "missing/pig.log",
				"pgsql", "add-user", "alice", "-l", "pg-test", "--no-apply")
			if data, err := os.ReadFile(filepath.Join(dir, "inv.yml")); err != nil || string(data) != opsLab {
				t.Fatalf("inventory changed after log initialization failed: %v", err)
			}
			projectFile(t, dir, ".pig/config.yml", "broken: [", 0600)
			configFailure := projectCLI(t, dir, 8, args...)
			if format != "text" {
				checkResult(t, format, logFailure, output.CodeSystemCommandFailed)
				checkResult(t, format, configFailure, output.CodeSystemConfigInvalid)
			}
		})
	}
}
