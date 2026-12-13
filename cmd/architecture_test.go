package cmd

import (
	"encoding/json"
	"fmt"
	"pig/cli/ext"
	"pig/cli/pitr"
	"pig/cli/postgres"
	"pig/internal/ancs"
	"pig/internal/output"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"go.yaml.in/yaml/v4"
)

// Compile-time checks guaranteeing exported coded domain errors implement output.StatusCoder.
var (
	_ output.StatusCoder = (*ext.ProbeError)(nil)
	_ output.StatusCoder = (*postgres.ForkError)(nil)
	_ output.StatusCoder = (*postgres.CloneError)(nil)
	_ output.StatusCoder = (*pitr.PITRError)(nil)
)

// Even one custom Cobra template links the reflective text/template evaluator
// into the whole CLI. Customize help and usage with functions instead.
func TestCobraUsesDefaultTemplates(t *testing.T) {
	defaults := &cobra.Command{}
	var check func(*cobra.Command)
	check = func(cmd *cobra.Command) {
		if cmd.UsageTemplate() != defaults.UsageTemplate() ||
			cmd.HelpTemplate() != defaults.HelpTemplate() ||
			cmd.VersionTemplate() != defaults.VersionTemplate() {
			t.Errorf("%s overrides a Cobra template and increases binary size", cmd.CommandPath())
		}
		for _, child := range cmd.Commands() {
			check(child)
		}
	}
	check(rootCmd)
}

// TestArchitectureCommandTreeANCSMetadata validates that all registered commands declare
// valid ANCS annotation enums (catching typos that FromAnnotations would silently default)
// and that every runnable command declares required ANCS metadata.
func TestArchitectureCommandTreeANCSMetadata(t *testing.T) {
	validTypes := map[string]bool{
		ancs.TYPE_QUERY:  true,
		ancs.TYPE_ACTION: true,
	}
	validVolatilities := map[string]bool{
		ancs.VOLATILITY_IMMUTABLE: true,
		ancs.VOLATILITY_STABLE:    true,
		ancs.VOLATILITY_VOLATILE:  true,
	}
	validParallels := map[string]bool{
		ancs.PARALLEL_SAFE:       true,
		ancs.PARALLEL_RESTRICTED: true,
		ancs.PARALLEL_UNSAFE:     true,
	}
	validRisks := map[string]bool{
		ancs.RISK_SAFE:     true,
		ancs.RISK_LOW:      true,
		ancs.RISK_MEDIUM:   true,
		ancs.RISK_HIGH:     true,
		ancs.RISK_CRITICAL: true,
	}
	validConfirms := map[string]bool{
		ancs.CONFIRM_NONE:        true,
		ancs.CONFIRM_RECOMMENDED: true,
		ancs.CONFIRM_REQUIRED:    true,
	}
	validOSUsers := map[string]bool{
		ancs.OS_USER_CURRENT: true,
		ancs.OS_USER_ROOT:    true,
		ancs.OS_USER_DBSU:    true,
	}

	var violations []string
	var walk func(*cobra.Command)
	walk = func(cmd *cobra.Command) {
		path := cmd.CommandPath()
		// Skip Cobra auto-generated commands if present.
		if cmd.Name() == "help" || cmd.Name() == "completion" {
			return
		}
		ann := cmd.Annotations
		isRunnable := cmd.Run != nil || cmd.RunE != nil
		if isRunnable && !cmd.Hidden && len(ann) == 0 {
			violations = append(violations, fmt.Sprintf("%s: runnable command missing ANCS annotations", path))
		}
		if len(ann) > 0 {
			checkEnum := func(key string, allowed map[string]bool, required bool) {
				v, ok := ann[key]
				if !ok {
					if required && isRunnable {
						violations = append(violations, fmt.Sprintf("%s: missing ANCS annotation %q", path, key))
					}
					return
				}
				norm := strings.ToLower(strings.TrimSpace(v))
				if !allowed[norm] {
					violations = append(violations, fmt.Sprintf("%s: invalid ANCS annotation %s=%q", path, key, v))
				}
			}
			checkEnum("type", validTypes, true)
			checkEnum("volatility", validVolatilities, true)
			checkEnum("parallel", validParallels, true)
			checkEnum("risk", validRisks, true)
			checkEnum("confirm", validConfirms, true)
			checkEnum("os_user", validOSUsers, true)

			if v, ok := ann["idempotent"]; ok {
				norm := strings.ToLower(strings.TrimSpace(v))
				if norm != "true" && norm != "false" {
					violations = append(violations, fmt.Sprintf("%s: invalid ANCS annotation idempotent=%q", path, v))
				}
			}
			if v, ok := ann["cost"]; ok {
				if n, err := strconv.Atoi(strings.TrimSpace(v)); err != nil || n < 0 {
					violations = append(violations, fmt.Sprintf("%s: invalid ANCS annotation cost=%q", path, v))
				}
			}
		}

		for _, child := range cmd.Commands() {
			walk(child)
		}
	}
	walk(rootCmd)

	if len(violations) > 0 {
		sort.Strings(violations)
		t.Fatalf("ANCS command metadata violations:\n%s", strings.Join(violations, "\n"))
	}
}

// Verify the public help serializers on every command, including runnable parents.
func TestMachineHelpArgumentSerialization(t *testing.T) {
	var walk func(*cobra.Command)
	walk = func(cmd *cobra.Command) {
		if cmd.Hidden || cmd.Name() == "help" || cmd.Name() == "completion" {
			return
		}
		schema := ancs.FromCommand(cmd)
		jsonBytes, err := schema.JSON()
		if err != nil {
			t.Fatal(err)
		}
		yamlBytes, err := schema.YAML()
		if err != nil {
			t.Fatal(err)
		}
		var fromJSON, fromYAML ancs.CommandSchema
		if err := json.Unmarshal(jsonBytes, &fromJSON); err != nil {
			t.Fatalf("%s JSON: %v", cmd.CommandPath(), err)
		}
		if err := yaml.Unmarshal(yamlBytes, &fromYAML); err != nil {
			t.Fatalf("%s YAML: %v", cmd.CommandPath(), err)
		}
		if !slices.Equal(fromJSON.Args, schema.Args) || !slices.Equal(fromYAML.Args, schema.Args) {
			t.Errorf("%s args differ: schema=%v JSON=%v YAML=%v", cmd.CommandPath(), schema.Args, fromJSON.Args, fromYAML.Args)
		}
		for _, child := range cmd.Commands() {
			walk(child)
		}
	}
	walk(rootCmd)
}

func TestMachineHelpZeroArgumentCommands(t *testing.T) {
	for _, path := range []string{"pe get", "pe list", "pe reload", "pe stat", "pg ps", "pg kill", "build proxy server"} {
		cmd, _, err := rootCmd.Find(strings.Fields(path))
		if err != nil {
			t.Fatal(err)
		}
		if args := ancs.FromCommand(cmd).Args; len(args) != 0 || cmd.ValidateArgs(nil) != nil || cmd.ValidateArgs([]string{"unexpected"}) == nil {
			t.Errorf("%s zero-operand contract disagrees with help: %+v", path, args)
		}
	}
}

func TestMachineHelpConditionalAndForwardedArguments(t *testing.T) {
	for _, tc := range []struct {
		path, name, unless       string
		count                    int
		required, variadic, dash bool
	}{
		{"pg fork", "name|command", "--list", 1, false, false, false},
		{"pg fork start", "name", "--dst-data", 1, false, false, false},
		{"pg fork stop", "name", "--dst-data", 1, false, false, false},
		{"pg fork rm", "name", "--dst-data", 1, false, false, false},
		{"pg init", "initdb-options", "", 1, false, true, true},
		{"pb restore", "pgbackrest-options", "", 1, false, true, true},
		{"pitr", "pgbackrest-options", "", 1, false, true, true},
		{"do pgsql-db", "ansible-args", "", 3, false, true, false},
		{"do pgsql-user", "ansible-args", "", 3, false, true, false},
		{"pt", "arguments", "", 2, false, true, false},
		{"pt set", "key=value", "", 1, true, true, false},
	} {
		cmd, _, err := rootCmd.Find(strings.Fields(tc.path))
		if err != nil {
			t.Fatal(err)
		}
		args := ancs.FromCommand(cmd).Args
		if len(args) != tc.count {
			t.Errorf("%s has %d arguments, want %d", tc.path, len(args), tc.count)
			continue
		}
		arg := args[len(args)-1]
		if arg.Name != tc.name || arg.RequiredUnless != tc.unless || arg.Required != tc.required || arg.Variadic != tc.variadic || arg.AfterDash != tc.dash {
			t.Errorf("%s: unexpected argument %+v", tc.path, arg)
		}
		if tc.unless != "" && cmd.Flag(strings.TrimPrefix(tc.unless, "--")) == nil {
			t.Errorf("%s advertises missing flag %s", tc.path, tc.unless)
		}
	}
}
