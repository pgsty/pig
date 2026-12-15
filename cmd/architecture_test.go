package cmd

import (
	"encoding/json"
	"pig/cli/ext"
	"pig/cli/pitr"
	"pig/cli/postgres"
	"pig/internal/ancs"
	"pig/internal/output"
	"slices"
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

// Verify the public help serializers on every command, including runnable parents.
func TestMachineHelpArgumentSerialization(t *testing.T) {
	for _, cmd := range append([]*cobra.Command{rootCmd}, allCommands(rootCmd)...) {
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
		for format, got := range map[string]ancs.CommandSchema{"JSON": fromJSON, "YAML": fromYAML} {
			if got.Name != cmd.CommandPath() || got.Schema == nil || *got.Schema != *schema.Schema {
				t.Errorf("%s %s: unexpected name or metadata: %q %+v", cmd.CommandPath(), format, got.Name, got.Schema)
			}
			if !slices.Equal(got.Args, schema.Args) {
				t.Errorf("%s %s args = %v, want %v", cmd.CommandPath(), format, got.Args, schema.Args)
			}
		}
	}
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
