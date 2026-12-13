package cmd

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"pig/internal/config"
	"pig/internal/output"

	"github.com/spf13/cobra"
	"go.yaml.in/yaml/v4"
)

func TestEarlyOutputFlagFormsAndBoundaries(t *testing.T) {
	for _, format := range []string{"json", "yaml", "json-pretty", "text"} {
		for _, flags := range [][]string{
			{"-o" + format}, {"-o=" + format}, {"-o", format},
			{"--output=" + format}, {"--output", format},
		} {
			for _, prefix := range [][]string{nil, {"pg", "init"}} {
				args := append(append([]string{}, prefix...), flags...)
				if got := outputFormatFromArgs(args); got != format {
					t.Errorf("outputFormatFromArgs(%q) = %q, want %q", args, got, format)
				}
				args = append(append([]string{}, prefix...), append([]string{"--"}, flags...)...)
				if got := outputFormatFromArgs(args); got != config.OUTPUT_TEXT {
					t.Errorf("native args %q selected output %q", args, got)
				}
			}
		}
	}
	for _, test := range []struct {
		args []string
		want string
	}{
		{[]string{"-oJSON"}, "json"},
		{[]string{"-ojson", "--", "-otext"}, "json"},
		{[]string{"-otext", "-oyaml"}, "yaml"},
		{[]string{"-ojson", "--output=text"}, "text"},
		{[]string{"-ojson", "-o"}, "json"},
		{[]string{"-o"}, "text"},
		{[]string{"--output"}, "text"},
		{[]string{"-oxml"}, "text"},
		{[]string{"pt", "list", "-ojson"}, "text"},
		{[]string{"patroni", "--", "list", "-ojson"}, "text"},
		{[]string{"-oyaml", "pt", "list", "-ojson"}, "yaml"},
		{[]string{"pt", "-oyaml", "list", "-ojson"}, "yaml"},
		{[]string{"pt", "status", "-ojson"}, "json"},
	} {
		if got := outputFormatFromArgs(test.args); got != test.want {
			t.Errorf("outputFormatFromArgs(%q) = %q, want %q", test.args, got, test.want)
		}
	}
}

func TestOutputHelpOrderingRespectsBoundaries(t *testing.T) {
	for _, test := range []struct{ args, want []string }{
		{[]string{"--help", "-ojson"}, []string{"-ojson", "--help"}},
		{[]string{"pg", "--help", "-o=json"}, []string{"pg", "-o=json", "--help"}},
		{[]string{"--help", "--", "-ojson"}, []string{"--help", "--", "-ojson"}},
		{[]string{"--", "--help", "-ojson"}, []string{"--", "--help", "-ojson"}},
		{[]string{"pt", "list", "--help", "-ojson"}, []string{"pt", "list", "--help", "-ojson"}},
	} {
		if got := reorderOutputBeforeHelp(test.args); !slices.Equal(got, test.want) {
			t.Errorf("reorderOutputBeforeHelp(%q) = %q, want %q", test.args, got, test.want)
		}
	}
}

// cleanSubprocessEnv isolates GOCOVERDIR per parallel subprocess when running
// under `go test -cover` so concurrent child exits do not race on covmeta files
// or emit GOCOVERDIR warnings on stderr.
func cleanSubprocessEnv(t *testing.T, extra ...string) []string {
	t.Helper()
	base := os.Environ()
	env := make([]string, 0, len(base)+len(extra)+1)
	hasCoverDir := false
	for _, kv := range base {
		if strings.HasPrefix(kv, "GOCOVERDIR=") {
			hasCoverDir = true
			continue
		}
		env = append(env, kv)
	}
	if hasCoverDir {
		env = append(env, "GOCOVERDIR="+t.TempDir())
	}
	// Synchronous CLI helpers exit after their checks complete. Repeating
	// the race runtime's default one-second shutdown delay for every child
	// can exhaust the package timeout in the three-pass shuffled tests.
	if os.Getenv("GORACE") == "" {
		env = append(env, "GORACE=atexit_sleep_ms=0")
	}
	return append(env, extra...)
}

// Exercise Execute itself in a child process to verify the OS exit code and both
// streams. Parsing must fail before any configuration or operational work.
func TestEarlyOutputParseErrors(t *testing.T) {
	const env = "PIG_TEST_EARLY_OUTPUT_ARGS"
	if raw := os.Getenv(env); raw != "" {
		var args []string
		if err := json.Unmarshal([]byte(raw), &args); err != nil {
			t.Fatal(err)
		}
		var guard func(*cobra.Command)
		guard = func(command *cobra.Command) {
			command.PersistentPreRunE = func(*cobra.Command, []string) error {
				return errors.New("unexpected operational initialization")
			}
			for _, sub := range command.Commands() {
				guard(sub)
			}
		}
		guard(rootCmd)
		os.Args = append([]string{"pig"}, args...)
		Execute()
		t.Fatal("invalid invocation succeeded")
	}

	for _, format := range []string{"json", "yaml", "json-pretty"} {
		for _, flags := range [][]string{
			{"-o" + format}, {"-o=" + format}, {"-o", format},
			{"--output=" + format}, {"--output", format},
		} {
			for _, invalid := range [][]string{
				{"nonexistent-command"}, {"pg", "status", "--bad"},
				{"pg", "status", "-Z"}, {"pg", "status", "unexpected"},
				{"pg", "stop", "--timeout=invalid"}, {"pg", "stop", "--timeout"},
			} {
				args := append(append([]string{}, flags...), invalid...)
				t.Run(strings.Join(args, " "), func(t *testing.T) {
					t.Parallel()
					raw, err := json.Marshal(args)
					if err != nil {
						t.Fatal(err)
					}
					child := exec.Command(os.Args[0], "-test.run=^TestEarlyOutputParseErrors$")
					child.Env = cleanSubprocessEnv(t, env+"="+string(raw))
					var stdout, stderr bytes.Buffer
					child.Stdout, child.Stderr = &stdout, &stderr
					var exitErr *exec.ExitError
					if err := child.Run(); !errors.As(err, &exitErr) || exitErr.ExitCode() != 2 {
						t.Fatalf("exit = %v; stdout=%s stderr=%s", err, &stdout, &stderr)
					}
					var result output.Result
					if format == "yaml" {
						decoder := yaml.NewDecoder(&stdout)
						err = decoder.Decode(&result)
						if err == nil && decoder.Decode(new(any)) != io.EOF {
							t.Fatal("stdout contains more than one YAML value")
						}
					} else {
						err = json.Unmarshal(stdout.Bytes(), &result)
					}
					if err != nil || result.Success || result.Code != output.CodeSystemInvalidArgs {
						t.Fatalf("parse error envelope = %+v, decode=%v, stdout=%s", result, err, &stdout)
					}
					if stderr.Len() != 0 {
						t.Fatalf("duplicate error or usage on stderr: %s", &stderr)
					}
				})
			}
		}
	}
}

// Invalid targets must fail before config initialization, confirmation or an
// external process. Use Execute so the actual exit code is part of the test.
func TestRejectAmbiguousTargets(t *testing.T) {
	const key = "PIG_TEST_INVALID_TARGET"
	if raw := os.Getenv(key); raw != "" {
		var args []string
		if err := json.Unmarshal([]byte(raw), &args); err != nil {
			t.Fatal(err)
		}
		for _, parent := range []*cobra.Command{pgCmd, pbCmd} {
			rootCmd.AddCommand(parent)
			parent.PersistentPreRunE = func(*cobra.Command, []string) error {
				t.Fatal("invalid target reached module initialization")
				return nil
			}
		}
		os.Args = append([]string{"pig", "-o", "json"}, args...)
		Execute()
		t.Fatal("invalid target succeeded")
	}
	for _, args := range [][]string{
		{"pg", "kill", "-d", "", "-x"}, {"pg", "kill", "--user=", "--plan"},
		{"pg", "kill", "-s", ""}, {"pg", "kill", "--query=", "-x"},
		{"pg", "vacuum", "app", "-t", "", "-F", "--plan"},
		{"pg", "analyze", "--schema="}, {"pg", "freeze", "--table="},
		{"pg", "analyze", ""}, {"pg", "vacuum", "-a", "db", "--plan"},
		{"pg", "repack", "-a", "-t", "orders"}, {"pg", "repack", "-a", "--schema", "app", "--plan"},
		{"pg", "repack", "--schema=", "-t", "orders"},
		{"pb", "expire", "--set="}, {"pb", "expire", "--set", "", "--plan"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			t.Parallel()
			raw, err := json.Marshal(args)
			if err != nil {
				t.Fatal(err)
			}
			child := exec.Command(os.Args[0], "-test.run=^TestRejectAmbiguousTargets$")
			child.Env = cleanSubprocessEnv(t, key+"="+string(raw))
			out, err := child.CombinedOutput()
			var exit *exec.ExitError
			var result output.Result
			if !errors.As(err, &exit) || exit.ExitCode() != 2 || json.Unmarshal(out, &result) != nil || result.Success || result.ExitCode() != 2 {
				t.Fatalf("expected one parameter error before initialization, got %v: %s", err, out)
			}
		})
	}
}

func TestCommandGroupAndUsageExitCodes(t *testing.T) {
	const key = "PIG_TEST_USAGE_ARGS"
	if raw := os.Getenv(key); raw != "" {
		os.Args = append([]string{"pig", "-o", "json"}, strings.Fields(raw)...)
		Execute()
		os.Exit(0)
	}
	check := func(args string, want int) {
		t.Run(args, func(t *testing.T) {
			t.Parallel()
			child := exec.Command(os.Args[0], "-test.run=^TestCommandGroupAndUsageExitCodes$")
			child.Env = cleanSubprocessEnv(t, key+"="+args, "HOME="+t.TempDir())
			var stdout, stderr bytes.Buffer
			child.Stdout, child.Stderr = &stdout, &stderr
			err := child.Run()
			if child.ProcessState == nil || child.ProcessState.ExitCode() != want || !json.Valid(stdout.Bytes()) {
				t.Fatalf("want exit %d with JSON, got %v: %.240s %.240s", want, err, stdout.String(), stderr.String())
			}
			if want != 0 {
				var result output.Result
				if json.Unmarshal(stdout.Bytes(), &result) != nil || result.Success || result.ExitCode() != want {
					t.Fatalf("expected a parameter error, got %s", &stdout)
				}
			}
		})
	}
	for _, group := range []string{"build", "do", "ext", "inventory cmdb", "pt service", "pe", "pb", "pg", "pg service", "repo"} {
		check(group, 0)
		check(group+" typo", 2)
	}
	check("inventory cmdb init --plan --yes", 2)
	check("pg log -n 0", 2)
}
