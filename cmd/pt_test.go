package cmd

import (
	"encoding/json"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"pig/cli/patroni"
	"pig/internal/config"
	"pig/internal/output"
	"pig/internal/utils"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

func TestRedactSetArgs(t *testing.T) {
	got := patroni.RedactSetArgs([]string{
		"primary_conninfo=host=db password=secret",
		"ttl=60",
		"malformed-secret",
		"=hidden",
	})
	want := []string{
		"primary_conninfo=<redacted>",
		"ttl=<redacted>",
		"<redacted>",
		"<redacted>",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("patroni.RedactSetArgs() = %#v, want %#v", got, want)
	}
}

func TestPatroniUnknownNativeCommandAndFlagsForwardUnchanged(t *testing.T) {
	var got []string
	withPatroniRunner(t, func(_ string, args []string) error {
		got = append([]string(nil), args...)
		return nil
	})
	want := []string{"future-command", "cluster name", "--future-flag", "a b", "x=y=z", `quote'\"value`}
	if err := executePtTest(t, append([]string{"pt"}, want...)...); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("forwarded args = %#v, want %#v", got, want)
	}
}

func TestPatroniDCSURLShorthand(t *testing.T) {
	var got []string
	withPatroniRunner(t, func(_ string, args []string) error {
		got = append([]string(nil), args...)
		return nil
	})
	if err := executePtTest(t, "pt", "-d", "etcd3://127.0.0.1:2379", "list"); err != nil {
		t.Fatal(err)
	}
	if patroniDCSURL != "etcd3://127.0.0.1:2379" {
		t.Fatalf("DCS URL = %q", patroniDCSURL)
	}
	if !reflect.DeepEqual(got, []string{"list"}) {
		t.Fatalf("native args = %#v", got)
	}
}

func TestPatroniQueryCIsNativeWhileWrapperCSelectsConfig(t *testing.T) {
	var calls [][]string
	withPatroniRunner(t, func(_ string, args []string) error {
		calls = append(calls, append([]string(nil), args...))
		return nil
	})
	if err := executePtTest(t, "pt", "query", "pg-test", "-c", "select now()", "-d", "postgres", "-U", "dbuser"); err != nil {
		t.Fatal(err)
	}

	t.Chdir(t.TempDir())
	if err := executePtTest(t, "pt", "-c", "conf/patroni.yml", "list", "--watch", "5"); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 2 {
		t.Fatalf("calls = %d", len(calls))
	}
	if !reflect.DeepEqual(calls[0], []string{"query", "pg-test", "-c", "select now()", "-d", "postgres", "-U", "dbuser"}) {
		t.Fatalf("query args = %#v", calls[0])
	}
	wantConfig := filepath.Join(mustCmdGetwd(t), "conf", "patroni.yml")
	selected, err := patroni.ResolveConfigFile("conf/patroni.yml", "postgres")
	if err != nil {
		t.Fatal(err)
	}
	if selected != wantConfig {
		t.Fatalf("selected config = %q, want %q", selected, wantConfig)
	}
	if !reflect.DeepEqual(calls[1], []string{"list", "--watch", "5"}) {
		t.Fatalf("list args = %#v", calls[1])
	}
}

func TestPatroniLeadingDashEscapesRootOptionsAndLocalCollisions(t *testing.T) {
	var calls [][]string
	withPatroniRunner(t, func(_ string, args []string) error {
		calls = append(calls, append([]string(nil), args...))
		return nil
	})

	inputs := []struct {
		input []string
		want  []string
	}{{
		input: []string{"pt", "--", "--future-root-option", "VALUE", "future-command", "--x"},
		want:  []string{"--future-root-option", "VALUE", "future-command", "--x"},
	}}
	for _, collision := range []string{"set", "start", "up", "stop", "dn", "service", "svc", "status", "st", "log", "l"} {
		inputs = append(inputs, struct {
			input []string
			want  []string
		}{
			input: []string{"pt", "--", collision, "opaque=value"},
			want:  []string{collision, "opaque=value"},
		})
	}
	wants := make([][]string, 0, len(inputs))
	for _, test := range inputs {
		input := test.input
		if err := executePtTest(t, input...); err != nil {
			t.Fatalf("%v: %v", input, err)
		}
		wants = append(wants, test.want)
	}
	if !reflect.DeepEqual(calls, wants) {
		t.Fatalf("calls = %#v, want %#v", calls, wants)
	}
}

func TestPatroniHelpBoundary(t *testing.T) {
	calls := 0
	var got [][]string
	withPatroniRunner(t, func(_ string, args []string) error {
		calls++
		got = append(got, append([]string(nil), args...))
		return nil
	})
	if err := executePtTest(t, "pt"); err != nil {
		t.Fatal(err)
	}
	if err := executePtTest(t, "pt", "--help"); err != nil {
		t.Fatal(err)
	}
	if calls != 0 {
		t.Fatalf("Pig help invoked runner %d times", calls)
	}
	if err := executePtTest(t, "pt", "list", "--help"); err != nil {
		t.Fatal(err)
	}
	if err := executePtTest(t, "pt", "restart", "-h"); err != nil {
		t.Fatal(err)
	}
	if err := executePtTest(t, "pt", "--", "--help"); err != nil {
		t.Fatal(err)
	}
	want := [][]string{{"list", "--help"}, {"restart", "-h"}, {"--help"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("native help calls = %#v, want %#v", got, want)
	}
}

func TestPatroniNativeStructuredOutputBoundary(t *testing.T) {
	calls := 0
	withPatroniRunner(t, func(_ string, _ []string) error {
		calls++
		return nil
	})
	for _, args := range [][]string{
		{"-o", "json", "pt", "list"},
		{"pt", "-o", "json", "list"},
	} {
		if err := executePtTest(t, args...); err == nil {
			t.Fatalf("%v succeeded", args)
		}
	}
	if calls != 0 {
		t.Fatalf("structured native requests executed %d times", calls)
	}

	var got []string
	withPatroniRunner(t, func(_ string, args []string) error {
		got = append([]string(nil), args...)
		return nil
	})
	if err := executePtTest(t, "pt", "list", "-o", "json", "--format", "yaml"); err != nil {
		t.Fatal(err)
	}
	want := []string{"list", "-o", "json", "--format", "yaml"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("output-looking native args = %#v, want %#v", got, want)
	}
}

func TestPatroniEarlyOutputScanStopsAtNativeBoundary(t *testing.T) {
	tests := []struct {
		args []string
		want string
	}{
		{[]string{"-o", "json", "pt", "list"}, "json"},
		{[]string{"pt", "-o", "yaml", "list"}, "yaml"},
		{[]string{"pt", "list", "-o", "json"}, "text"},
		{[]string{"pt", "query", "-c", "select 1", "-o", "json"}, "text"},
		{[]string{"pt", "-d", "etcd3://127.0.0.1:2379", "list", "-o", "json"}, "text"},
		{[]string{"pt", "-detcd3://127.0.0.1:2379", "list", "-o", "json"}, "text"},
		{[]string{"pt", "set", "work_mem=4MB", "-o", "json"}, "json"},
	}
	for _, tt := range tests {
		if got := outputFormatFromArgs(tt.args); got != tt.want {
			t.Fatalf("outputFormatFromArgs(%v) = %q, want %q", tt.args, got, tt.want)
		}
	}
	native := []string{"pt", "list", "--help", "-o", "json"}
	if got := reorderOutputBeforeHelp(native); !reflect.DeepEqual(got, native) {
		t.Fatalf("native argv reordered: %#v", got)
	}
}

func TestPatroniSetCommandValidationTranslationPlanAndConfirmation(t *testing.T) {
	var calls int
	var gotPairs []patroni.SetPair
	var gotForce bool
	oldSet := patroniSetExec
	t.Cleanup(func() { patroniSetExec = oldSet })
	patroniSetExec = func(opts patroni.CommandOptions, dbsu string, pairs []patroni.SetPair, force bool) (patroni.CommandOptions, error) {
		calls++
		gotPairs = append([]patroni.SetPair(nil), pairs...)
		gotForce = force
		return opts.Resolved(dbsu)
	}

	for _, args := range [][]string{
		{"pt", "set"},
		{"pt", "set", "missing"},
		{"pt", "set", "=bad"},
		{"pt", "set", "postgresql.use_pg_rewind=true"},
	} {
		if err := executePtTest(t, args...); err == nil {
			t.Fatalf("%v succeeded", args)
		}
	}
	if calls != 0 {
		t.Fatalf("invalid set executed %d times", calls)
	}

	if err := executePtTest(t, "pt", "set", "ttl=60", "work_mem=a=b", "--yes"); err != nil {
		t.Fatal(err)
	}
	if calls != 1 || !gotForce || len(gotPairs) != 2 || gotPairs[0].Route != patroni.SetRoutePatroni || gotPairs[1].Route != patroni.SetRoutePostgreSQL {
		t.Fatalf("calls=%d force=%v pairs=%#v", calls, gotForce, gotPairs)
	}

	if err := executePtTest(t, "pt", "set", "ttl=60"); err != nil {
		t.Fatal(err)
	}
	if calls != 2 || gotForce {
		t.Fatalf("default set calls=%d force=%v", calls, gotForce)
	}

	if err := executePtTest(t, "pt", "set", "ttl=60", "--yes", "--plan"); err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatalf("plan mutated configuration: calls=%d", calls)
	}

	if err := executePtTest(t, "pt", "set", "ttl=60", "-o", "json"); err == nil {
		t.Fatal("structured set without --yes succeeded")
	}
	if calls != 2 {
		t.Fatalf("unconfirmed structured set executed: calls=%d", calls)
	}
	if err := executePtTest(t, "pt", "set", "ttl=60", "--yes", "-o", "json"); err != nil {
		t.Fatal(err)
	}
	if calls != 3 || !gotForce {
		t.Fatalf("confirmed structured set calls=%d force=%v", calls, gotForce)
	}
}

func TestPatroniSetRestartHintRequiresExplicitCluster(t *testing.T) {
	raw := captureStderr(t, func() {
		(patroni.CommandOptions{}).PrintSetHints([]string{"shared_buffers=4GB"})
	})
	if !strings.Contains(raw, "$ pig pt list") ||
		!strings.Contains(raw, "pig pt restart CLUSTER --pending") {
		t.Fatalf("restart hint is incomplete: %q", raw)
	}
	if !strings.Contains(raw, "If changed") ||
		!strings.Contains(raw, "If the change was applied") ||
		!strings.Contains(raw, "If members report pending restart") {
		t.Fatalf("restart hint claims an unverified change: %q", raw)
	}
	if strings.Contains(raw, "$ pig pt restart --pending") {
		t.Fatalf("restart hint emitted invalid replayable command: %q", raw)
	}
	raw = captureStderr(t, func() {
		(patroni.CommandOptions{}).PrintSetHints([]string{"work_mem=4MB"})
	})
	if !strings.Contains(raw, "If the change was applied") {
		t.Fatalf("non-restart hint claims an unverified change: %q", raw)
	}
	scoped := captureStderr(t, func() {
		(patroni.CommandOptions{ConfigFile: "/etc/patroni/other.yml", DBSU: "pgadmin", Insecure: true}).PrintSetHints([]string{"shared_buffers=4GB"})
	})
	if !strings.Contains(scoped, "pig pt -c /etc/patroni/other.yml --dbsu pgadmin --insecure list") ||
		!strings.Contains(scoped, "pig pt -c /etc/patroni/other.yml --dbsu pgadmin --insecure restart CLUSTER --pending") {
		t.Fatalf("scoped text hint lost target selectors: %q", scoped)
	}
	secretHint := captureStderr(t, func() {
		(patroni.CommandOptions{ConfigFile: "/etc/patroni/other.yml", DCSURL: "https://u:SYNTHETIC_HINT@10.0.0.1:2379"}).PrintSetHints([]string{"shared_buffers=4GB"})
	})
	if strings.Contains(secretHint, "SYNTHETIC_HINT") || strings.Contains(secretHint, "$ pig pt list") || !strings.Contains(secretHint, "same target options") {
		t.Fatalf("secret text hint leaked or emitted bare default command: %q", secretHint)
	}
}

func TestPatroniLocalDispatchAndNativeRestartConfig(t *testing.T) {
	oldSystemctl := patroniSystemctlExec
	t.Cleanup(func() { patroniSystemctlExec = oldSystemctl })
	var actions []string
	patroniSystemctlExec = func(action string) error {
		actions = append(actions, action)
		return nil
	}
	var native [][]string
	withPatroniRunner(t, func(_ string, args []string) error {
		native = append(native, append([]string(nil), args...))
		return nil
	})

	for _, args := range [][]string{
		{"pt", "start"},
		{"pt", "dn"},
		{"pt", "svc", "restart"},
		{"pt", "service", "rl"},
		{"pt", "svc", "st"},
	} {
		if err := executePtTest(t, args...); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
	}
	wantActions := []string{"start", "stop", "restart", "reload", "status"}
	if !reflect.DeepEqual(actions, wantActions) {
		t.Fatalf("service actions = %#v, want %#v", actions, wantActions)
	}

	for _, args := range [][]string{
		{"pt", "restart", "pg-test", "--pending"},
		{"pt", "config", "pg", "work_mem=4MB"},
	} {
		if err := executePtTest(t, args...); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
	}
	wantNative := [][]string{
		{"restart", "pg-test", "--pending"},
		{"config", "pg", "work_mem=4MB"},
	}
	if !reflect.DeepEqual(native, wantNative) {
		t.Fatalf("native calls = %#v, want %#v", native, wantNative)
	}

	for name, want := range map[string]*cobra.Command{
		"status": patroniStatusCmd,
		"st":     patroniStatusCmd,
		"log":    patroniLogCmd,
		"l":      patroniLogCmd,
	} {
		found, _, err := patroniCmd.Find([]string{name})
		if err != nil || found != want {
			t.Fatalf("Find(%q) = %v, %v; want %v", name, found, err, want)
		}
	}
}

func TestPatroniServiceDoesNotResolveConfig(t *testing.T) {
	oldSystemctl := patroniSystemctlExec
	t.Cleanup(func() { patroniSystemctlExec = oldSystemctl })
	patroniSystemctlExec = func(string) error { return nil }
	// A conventional config probe under this DBSU would fail with no su/sudo.
	t.Setenv("PATRONICTL_CONFIG_FILE", "")
	t.Setenv("PATH", t.TempDir())
	if err := executePtTestWithoutConfigEnv(t, "pt", "--dbsu", "pig-test-unavailable-dbsu", "svc", "start"); err != nil {
		t.Fatal(err)
	}
}

func withPatroniRunner(t *testing.T, runner func(string, []string) error) {
	t.Helper()
	old := patroniPassthroughExec
	patroniPassthroughExec = func(_ patroni.CommandOptions, dbsu string, args []string) error { return runner(dbsu, args) }
	t.Cleanup(func() { patroniPassthroughExec = old })
}

func executePtTest(t *testing.T, args ...string) error {
	t.Helper()
	t.Setenv("PATRONICTL_CONFIG_FILE", "/tmp/pig-pt-test.yml")
	return executePtTestWithoutConfigEnv(t, args...)
}

func executePtTestWithoutConfigEnv(t *testing.T, args ...string) error {
	t.Helper()
	saveCmdConfigState(t)
	t.Setenv("HOME", t.TempDir())
	t.Cleanup(func() {
		resetPtTestState()
		rootCmd.SetOut(nil)
		rootCmd.SetErr(nil)
		rootCmd.SilenceErrors = false
		rootCmd.SilenceUsage = false
		rootCmd.SetArgs(nil)
	})
	resetPtTestState()
	rootCmd.SetOut(io.Discard)
	rootCmd.SetErr(io.Discard)
	rootCmd.SilenceErrors = true
	rootCmd.SilenceUsage = true
	rootCmd.SetArgs(args)
	err := rootCmd.Execute()
	for _, child := range rootCmd.Commands() {
		if child.Name() == "help" {
			child.Args = cobra.ArbitraryArgs
		}
	}
	return err
}

func resetPtTestState() {
	resetPtCommandFlags(rootCmd)
	patroniDBSU = ""
	patroniSetYes = false
	patroniSetPlan = false
	patroniLogFollow = false
	patroniLogLines = 50
	patroniLogDir = ""
	patroniConfigFile = ""
	patroniDCSURL = ""
	patroniInsecure = false
	outputFormat = "text"
	config.OutputFormat = config.OUTPUT_TEXT
}

func resetPtCommandFlags(command *cobra.Command) {
	reset := func(flag *pflag.Flag) {
		_ = flag.Value.Set(flag.DefValue)
		flag.Changed = false
	}
	command.Flags().VisitAll(reset)
	command.PersistentFlags().VisitAll(reset)
	for _, child := range command.Commands() {
		resetPtCommandFlags(child)
	}
}

func mustCmdGetwd(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	return wd
}

func TestPatroniStructuredStatusConfigResolveFailureEmitsJSON(t *testing.T) {
	t.Cleanup(resetPtTestState)
	t.Setenv("PATRONICTL_CONFIG_FILE", "")
	t.Setenv("PIG_NO_SUDO", "")
	binDir := t.TempDir()
	for _, name := range []string{"sudo", "su"} {
		if err := os.WriteFile(filepath.Join(binDir, name), []byte("#!/bin/sh\necho 'configuration probe denied' >&2\nexit 1\n"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	var execErr error
	raw := captureStdout(t, func() {
		execErr = executePtTestWithoutConfigEnv(t, "pt", "--dbsu", "pig-test-unavailable-dbsu", "status", "-o", "json")
	})
	if execErr == nil {
		t.Fatal("expected conventional config probe failure")
	}
	var payload output.Result
	if err := json.Unmarshal([]byte(strings.TrimSpace(raw)), &payload); err != nil {
		t.Fatalf("expected structured JSON error on stdout, err=%v raw=%q", err, raw)
	}
	if payload.Success || payload.Code != output.CodePtConfigResolveFailed {
		t.Fatalf("expected config resolution failure envelope, got %+v", payload)
	}
}

func TestPatroniSetPlanPreservesTargetsAndOmitsSecretCommand(t *testing.T) {
	t.Cleanup(resetPtTestState)
	cfgPath := filepath.Join(t.TempDir(), "other-patroni.yml")
	if err := os.WriteFile(cfgPath, []byte("scope: other\n"), 0600); err != nil {
		t.Fatal(err)
	}

	raw := captureStdout(t, func() {
		if err := executePtTest(t, "pt", "-c", cfgPath, "--dbsu", "pgadmin", "-d", "etcd3://10.0.0.1:2379,10.0.0.2:2379", "-k", "set", "ttl=60", "--plan", "-o", "json"); err != nil {
			t.Fatalf("safe plan failed: %v", err)
		}
	})
	var safePlan output.Plan
	if err := json.Unmarshal([]byte(strings.TrimSpace(raw)), &safePlan); err != nil {
		t.Fatalf("unmarshal safe plan: %v\nraw=%s", err, raw)
	}
	if len(safePlan.NextActions) == 0 || !strings.Contains(safePlan.NextActions[0].Command, "-c "+cfgPath) ||
		!strings.Contains(safePlan.NextActions[0].Command, "--dbsu pgadmin") ||
		!strings.Contains(safePlan.NextActions[0].Command, "--dcs-url etcd3://10.0.0.1:2379,10.0.0.2:2379") ||
		!strings.Contains(safePlan.NextActions[0].Command, "--insecure") {
		t.Fatalf("safe plan NextActions[0] lost target selectors: %#v", safePlan.NextActions)
	}

	secretRaw := captureStdout(t, func() {
		if err := executePtTest(t, "pt", "-c", cfgPath, "-d", "user:SYNTHETIC_CLI_SECRET@10.0.0.1:2379?token=SYNTHETIC_Q", "set", "ttl=60", "--plan", "-o", "json"); err != nil {
			t.Fatalf("secret plan failed: %v", err)
		}
	})
	if strings.Contains(secretRaw, "SYNTHETIC_") {
		t.Fatalf("secret plan leaked credentials: %s", secretRaw)
	}
	var secretPlan output.Plan
	if err := json.Unmarshal([]byte(strings.TrimSpace(secretRaw)), &secretPlan); err != nil {
		t.Fatalf("unmarshal secret plan: %v\nraw=%s", err, secretRaw)
	}
	if len(secretPlan.NextActions) == 0 || secretPlan.NextActions[0].Command != "" {
		t.Fatalf("secret plan should omit copyable execute command: %#v", secretPlan.NextActions)
	}

	for _, badFlag := range [][]string{
		{"pt", "-c", cfgPath, "--dcs-url=", "set", "ttl=60", "--plan", "-o", "json"},
		{"pt", "-c", cfgPath, "--dcs=", "set", "ttl=60", "--plan", "-o", "json"},
		{"pt", "-c", cfgPath, "-d", "   ", "set", "ttl=60", "--plan", "-o", "json"},
	} {
		var err error
		badOut := captureStdout(t, func() { err = executePtTest(t, badFlag...) })
		if err == nil {
			t.Fatalf("%v should fail closed on empty --dcs-url, got: %s", badFlag, badOut)
		}
		if strings.Contains(badOut, `"command":"pig pt`) {
			t.Fatalf("%v emitted executable plan command: %s", badFlag, badOut)
		}
	}
}

func TestPatroniSetFollowupsUseExecutedEnvironmentTarget(t *testing.T) {
	caller, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	record := filepath.Join(bin, "argv")
	if err := os.WriteFile(filepath.Join(bin, "patronictl"), []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$PT_ARGV\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	const relative = "config/blue member's.yml"
	cfg := filepath.Join(mustCmdGetwd(t), relative)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("PT_ARGV", record)
	t.Setenv("PATRONICTL_CONFIG_FILE", relative)
	t.Setenv("PIG_DBSU", caller.Username)
	prefix := utils.ShellQuoteArgs([]string{"pig", "pt", "-c", cfg, "--dbsu", caller.Username})
	for _, format := range []string{"text", "json"} {
		t.Run(format, func(t *testing.T) {
			var execErr error
			run := func() {
				execErr = executePtTestWithoutConfigEnv(t, "pt", "set", "max_connections=200", "--yes", "-o", format)
			}
			if format == "text" {
				hints := captureStderr(t, run)
				if !strings.Contains(hints, "$ "+prefix+" list") || !strings.Contains(hints, prefix+" restart CLUSTER --pending") {
					t.Fatalf("unscoped text hints: %s", hints)
				}
			} else {
				raw := captureStdout(t, run)
				var result output.Result
				if err := json.Unmarshal([]byte(raw), &result); err != nil || !result.Success || len(result.NextActions) != 1 {
					t.Fatalf("invalid result: %v, %s", err, raw)
				}
				action := result.NextActions[0]
				if action.Command != prefix+" list" || !strings.Contains(action.Reason, prefix+" restart CLUSTER --pending") {
					t.Fatalf("unscoped action: %+v", action)
				}
			}
			if execErr != nil {
				t.Fatal(execErr)
			}
			got, err := os.ReadFile(record)
			want := strings.Join([]string{"-c", cfg, "edit-config", "--pg", "max_connections=200", "--force", ""}, "\n")
			if err != nil || string(got) != want {
				t.Fatalf("executed argv = %q, %v; want %q", got, err, want)
			}
		})
	}
}

func TestPatroniSetValidationBeforeTargetProbe(t *testing.T) {
	t.Setenv("PATRONICTL_CONFIG_FILE", "")
	t.Setenv("PIG_DBSU", "pig-test-unavailable-dbsu")
	t.Setenv("PATH", t.TempDir())
	for _, tc := range []struct {
		args []string
		code int
	}{
		{[]string{"malformed", "--plan"}, output.GenericParamError(output.MODULE_PT)},
		{[]string{"ttl=60"}, output.CodePtConfirmationRequired},
		{[]string{"ttl=60", "--yes"}, output.CodePtNotFound},
	} {
		var runErr error
		raw := captureStdout(t, func() {
			args := append([]string{"pt", "set", "-o", "json"}, tc.args...)
			runErr = executePtTestWithoutConfigEnv(t, args...)
		})
		var result output.Result
		if err := json.Unmarshal([]byte(raw), &result); err != nil || runErr == nil || result.Code != tc.code {
			t.Fatalf("set %v = %s, %v; expected code %d", tc.args, raw, runErr, tc.code)
		}
	}
}
