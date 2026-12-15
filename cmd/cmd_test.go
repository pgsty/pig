package cmd

import (
	"encoding/json"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"pig/internal/ancs"

	"github.com/spf13/cobra"
	"go.yaml.in/yaml/v4"
)

// allCommands recursively collects all commands from a root command.
func allCommands(cmd *cobra.Command) []*cobra.Command {
	var result []*cobra.Command
	for _, c := range cmd.Commands() {
		if c.Name() == "help" || c.Name() == "completion" || c.Hidden {
			continue
		}
		result = append(result, c)
		result = append(result, allCommands(c)...)
	}
	return result
}

// leafCommands returns commands that have a Run or RunE function (i.e., executable commands).
func leafCommands(cmd *cobra.Command) []*cobra.Command {
	var result []*cobra.Command
	for _, c := range allCommands(cmd) {
		if c.Run != nil || c.RunE != nil {
			result = append(result, c)
		}
	}
	return result
}

// Check raw annotations before FromAnnotations can replace invalid values with defaults.
func TestArchitectureCommandTreeANCSMetadata(t *testing.T) {
	allowed := map[string][]string{
		"type":       {"query", "action"},
		"volatility": {"immutable", "stable", "volatile"},
		"parallel":   {"safe", "restricted", "unsafe"},
		"risk":       {"safe", "low", "medium", "high", "critical"},
		"confirm":    {"none", "recommended", "required"},
		"os_user":    {"current", "root", "dbsu"},
		"idempotent": {"true", "false"},
	}
	var walk func(*cobra.Command)
	walk = func(cmd *cobra.Command) {
		if cmd.Name() == "help" || cmd.Name() == "completion" {
			return
		}
		ann := cmd.Annotations
		if cmd != rootCmd && (!cmd.Hidden || len(ann) > 0) {
			path := cmd.CommandPath()
			if ann["name"] != path {
				t.Errorf("%s: annotation name = %q", path, ann["name"])
			}
			for key, values := range allowed {
				if !slices.Contains(values, ann[key]) {
					t.Errorf("%s: missing or invalid %s=%q", path, key, ann[key])
				}
			}
			if cost, err := strconv.Atoi(ann["cost"]); err != nil || cost < 0 {
				t.Errorf("%s: invalid cost=%q", path, ann["cost"])
			}
		}
		for _, child := range cmd.Commands() {
			walk(child)
		}
	}
	walk(rootCmd)
}

func TestAnnotationsSemanticConsistency(t *testing.T) {
	for _, cmd := range allCommands(rootCmd) {
		ann := cmd.Annotations
		path := cmd.CommandPath()
		schema := ancs.FromAnnotations(ann)
		if schema == nil || schema.Name != path || schema.Type != ann["type"] {
			t.Errorf("%s: metadata changed during parsing: %+v", path, schema)
			continue
		}
		if schema.Type == "query" && schema.Risk != "safe" && schema.Risk != "low" {
			t.Errorf("%s: query risk = %q, want safe or low", path, schema.Risk)
		}
		invocationConsent := ann["consent"] == "invocation"
		if invocationConsent && (schema.Type != "action" || schema.Confirm != "none") {
			t.Errorf("%s: invocation consent requires an action with confirm=none", path)
		}
		if schema.Risk == "high" && schema.Confirm == "none" && !invocationConsent {
			t.Errorf("%s: high risk needs confirmation or explicit invocation consent", path)
		}
		if schema.Risk == "critical" {
			if schema.Confirm != "required" {
				t.Errorf("%s: critical risk requires confirmation", path)
			}
			if cmd.Runnable() && cmd.Flag("plan") == nil && ann["plan"] == "" {
				t.Errorf("%s: critical command needs --plan or a plan annotation explaining its absence", path)
			}
		}
	}
}

func requireCommand(t *testing.T, path string) *cobra.Command {
	t.Helper()
	cmd, remaining, err := rootCmd.Find(strings.Fields(strings.TrimPrefix(path, "pig ")))
	if err != nil || cmd == nil || len(remaining) != 0 || cmd.CommandPath() != path || cmd.Hidden {
		t.Fatalf("expected visible command %q, found %v, remaining %v, err %v", path, cmd, remaining, err)
	}
	return cmd
}

func TestAnnotationsSpecificCommands(t *testing.T) {
	tests := []struct {
		path       string
		typ        string
		risk       string
		confirm    string
		osUser     string
		idempotent string
	}{
		{"pig postgres status", "query", "safe", "none", "dbsu", "true"},
		{"pig postgres start", "action", "medium", "none", "dbsu", "true"},
		{"pig postgres stop", "action", "high", "recommended", "dbsu", "true"},
		{"pig postgres restart", "action", "high", "recommended", "dbsu", "false"},
		{"pig postgres reload", "action", "low", "none", "dbsu", "true"},
		{"pig postgres promote", "action", "critical", "required", "dbsu", "false"},
		{"pig postgres init", "action", "high", "recommended", "dbsu", "false"},
		{"pig pgbackrest info", "query", "safe", "none", "dbsu", "true"},
		{"pig pgbackrest backup", "action", "low", "none", "dbsu", "false"},
		{"pig pgbackrest restore", "action", "critical", "required", "dbsu", "false"},
		{"pig patroni", "action", "high", "recommended", "dbsu", "false"},
		{"pig patroni status", "query", "safe", "none", "dbsu", "true"},
		{"pig ext list", "query", "safe", "none", "current", "true"},
		{"pig ext add", "action", "low", "none", "root", "true"},
		{"pig ext rm", "action", "medium", "recommended", "root", "false"},
		{"pig repo add", "action", "low", "none", "root", "true"},
		{"pig build spec", "action", "low", "none", "current", "true"},
	}

	for _, tt := range tests {
		ann := requireCommand(t, tt.path).Annotations
		for key, want := range map[string]string{
			"type": tt.typ, "risk": tt.risk, "confirm": tt.confirm,
			"os_user": tt.osUser, "idempotent": tt.idempotent,
		} {
			if ann[key] != want {
				t.Errorf("%s: %s=%q, want %q", tt.path, key, ann[key], want)
			}
		}
	}
}

func TestCapabilityMap(t *testing.T) {
	tree := ancs.BuildCapabilityMap(rootCmd)
	if tree == nil || tree.Name != "pig" || tree.Schema == nil {
		t.Fatalf("invalid root capability map: %+v", tree)
	}
	for _, name := range strings.Fields("build context do etcd ext infra install inventory node patroni pg_exporter pgbackrest pgsql pitr postgres redis repo status sty update version") {
		requireCommand(t, "pig "+name)
	}
	visible := make(map[string]*cobra.Command)
	for _, cmd := range allCommands(rootCmd) {
		visible[cmd.CommandPath()] = cmd
	}
	var check func([]*ancs.CommandNode)
	check = func(nodes []*ancs.CommandNode) {
		for _, node := range nodes {
			cmd := visible[node.FullName]
			if cmd == nil {
				t.Errorf("unexpected or duplicate command %q", node.FullName)
				continue
			}
			delete(visible, node.FullName)
			if node.Name != cmd.Name() || node.Schema == nil || *node.Schema != *ancs.FromAnnotations(cmd.Annotations) {
				t.Errorf("%s: unexpected capability metadata: %+v", node.FullName, node)
			}
			check(node.SubCommands)
		}
	}
	check(tree.Commands)
	for path := range visible {
		t.Errorf("missing command %q", path)
	}

	for _, tc := range []struct {
		format string
		encode func() ([]byte, error)
		decode func([]byte, any) error
	}{
		{"JSON", tree.JSON, json.Unmarshal},
		{"YAML", tree.YAML, yaml.Unmarshal},
	} {
		data, err := tc.encode()
		if err != nil {
			t.Fatal(err)
		}
		var got ancs.CapabilityMap
		if err := tc.decode(data, &got); err != nil {
			t.Fatalf("%s: %v", tc.format, err)
		}
		if !reflect.DeepEqual(&got, tree) {
			t.Errorf("%s changed the capability map during serialization", tc.format)
		}
	}
}

func TestSubcommandSchemaFlags(t *testing.T) {
	for _, path := range []string{"pig ext add", "pig ext info", "pig postgres start", "pig pgbackrest backup", "pig pitr"} {
		if schema := ancs.FromCommand(requireCommand(t, path)); len(schema.Flags) == 0 {
			t.Errorf("%s: missing flags", path)
		}
	}
}

func TestFlagChoicesAnnotationsEndToEnd(t *testing.T) {
	if got := rootCmd.Annotations["flags.output.choices"]; got != "text,yaml,json,json-pretty" {
		t.Errorf("unexpected root output choices %q", got)
	}
	for _, tc := range []struct {
		path, flag string
		want       []string
	}{
		{"pig postgres stop", "mode", []string{"smart", "fast", "immediate"}},
		{"pig postgres restart", "mode", []string{"smart", "fast", "immediate"}},
		{"pig postgres status", "output", []string{"text", "yaml", "json", "json-pretty"}},
	} {
		cmd := requireCommand(t, tc.path)
		flags := ancs.FromCommand(cmd).Flags
		i := slices.IndexFunc(flags, func(f ancs.Flag) bool { return f.Name == tc.flag })
		if i < 0 {
			t.Errorf("%s: missing --%s", tc.path, tc.flag)
		} else if !slices.Equal(flags[i].Choices, tc.want) {
			t.Errorf("%s: --%s choices = %v, want %v", tc.path, tc.flag, flags[i].Choices, tc.want)
		}
	}
}
