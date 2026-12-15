package ancs

import (
	"fmt"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

// =============================================================================
// FromCommand Tests
// =============================================================================

func TestFromCommandNil(t *testing.T) {
	cs := FromCommand(nil)
	if cs != nil {
		t.Errorf("expected nil for nil cmd, got %+v", cs)
	}
}

func TestFromCommandBasic(t *testing.T) {
	cmd := &cobra.Command{
		Use:     "add <name...>",
		Short:   "Install extensions",
		Long:    "Install one or more PostgreSQL extensions",
		Example: "  pig ext add postgis",
		Annotations: map[string]string{
			"name":       "pig ext add",
			"type":       "action",
			"volatility": "stable",
			"parallel":   "safe",
			"idempotent": "true",
			"risk":       "low",
			"confirm":    "none",
			"os_user":    "root",
			"cost":       "5000",
		},
	}
	cmd.Flags().IntP("version", "v", 0, "PostgreSQL major version")
	cmd.Flags().BoolP("yes", "y", false, "skip confirmation")

	cs := FromCommand(cmd)
	if cs == nil {
		t.Fatal("expected non-nil CommandSchema")
	}

	if cs.Use != "add <name...>" {
		t.Errorf("expected Use 'add <name...>', got %q", cs.Use)
	}
	if cs.Short != "Install extensions" {
		t.Errorf("expected Short 'Install extensions', got %q", cs.Short)
	}
	if cs.Schema == nil {
		t.Fatal("expected non-nil Schema")
	}
	if cs.Schema.Type != TYPE_ACTION {
		t.Errorf("expected Schema.Type 'action', got %q", cs.Schema.Type)
	}
}

func TestFromCommandNoAnnotations(t *testing.T) {
	cmd := &cobra.Command{
		Use:   "status",
		Short: "Show status",
	}

	cs := FromCommand(cmd)
	if cs == nil {
		t.Fatal("expected non-nil CommandSchema")
	}
	if cs.Schema == nil {
		t.Fatal("expected non-nil Schema with defaults")
	}
	// Should have default values
	if cs.Schema.Type != TYPE_QUERY {
		t.Errorf("expected default Type 'query', got %q", cs.Schema.Type)
	}
}

func TestFromCommandWithSubCommands(t *testing.T) {
	parent := &cobra.Command{
		Use:   "ext",
		Short: "Extension management",
	}
	child1 := &cobra.Command{
		Use:   "add",
		Short: "Install extensions",
	}
	child2 := &cobra.Command{
		Use:   "rm",
		Short: "Remove extensions",
	}
	hidden := &cobra.Command{
		Use:    "hidden",
		Short:  "Hidden command",
		Hidden: true,
	}
	parent.AddCommand(child1, child2, hidden)

	cs := FromCommand(parent)
	if cs == nil {
		t.Fatal("expected non-nil CommandSchema")
	}
	if len(cs.SubCommands) != 2 {
		t.Errorf("expected 2 sub commands, got %d", len(cs.SubCommands))
	}
}

func TestFromCommand_InheritedFlags(t *testing.T) {
	root := &cobra.Command{Use: "root"}
	root.PersistentFlags().String("output", "text", "output format")

	child := &cobra.Command{Use: "child"}
	root.AddCommand(child)

	cs := FromCommand(child)
	if cs == nil {
		t.Fatal("expected non-nil CommandSchema")
	}

	found := false
	for _, f := range cs.Flags {
		if f.Name == "output" {
			found = true
			break
		}
	}
	if !found {
		t.Error("expected inherited persistent flag 'output' to be included")
	}
}

func TestFromCommand_ArgsFallbackWhenUseMissing(t *testing.T) {
	cmd := &cobra.Command{
		Use:  "test",
		Args: cobra.ExactArgs(1),
	}

	cs := FromCommand(cmd)
	if cs == nil {
		t.Fatal("expected non-nil CommandSchema")
	}
	if len(cs.Args) != 1 {
		t.Fatalf("expected 1 inferred arg, got %d", len(cs.Args))
	}
	if cs.Args[0].Name != "args" || !cs.Args[0].Required || !cs.Args[0].Variadic {
		t.Errorf("unexpected inferred arg: %+v", cs.Args[0])
	}

	for _, zeroArgCmd := range []*cobra.Command{
		{Use: "exact0", Args: cobra.ExactArgs(0)},
		{Use: "matchall0", Args: cobra.MatchAll(cobra.ExactArgs(0), func(*cobra.Command, []string) error { return nil })},
		{Use: "arbitrary", Args: cobra.ArbitraryArgs},
		{Use: "custom0", Args: func(_ *cobra.Command, args []string) error {
			if len(args) != 0 {
				return fmt.Errorf("no args")
			}
			return nil
		}},
	} {
		got := FromCommand(zeroArgCmd)
		if len(got.Args) != 0 {
			t.Errorf("%s: expected 0 inferred args, got %+v", zeroArgCmd.Use, got.Args)
		}
	}
}

// =============================================================================
// Task 2.4: Argument Parsing Tests
// =============================================================================

func TestParseArgsFromUse(t *testing.T) {
	tests := []struct {
		use      string
		expected []Argument
	}{
		{"add <name...>", []Argument{{Name: "name", Required: true, Variadic: true}}},
		{"set <key=value>...", []Argument{{Name: "key=value", Required: true, Variadic: true}}},
		{"fork <name>|<command>", []Argument{{Name: "name|command", Required: true, Variadic: false}}},
		{"info <name>", []Argument{{Name: "name", Required: true, Variadic: false}}},
		{"setup [CONF [IP...]]", []Argument{{Name: "CONF"}, {Name: "IP", Variadic: true}}},
		{"list [query]", []Argument{{Name: "query", Required: false, Variadic: false}}},
		{"status", []Argument{}},
		{"get [name...]", []Argument{{Name: "name", Required: false, Variadic: true}}},
		{"cmd <arg1> <arg2>", []Argument{
			{Name: "arg1", Required: true, Variadic: false},
			{Name: "arg2", Required: true, Variadic: false},
		}},
		{"cmd <arg1> [arg2]", []Argument{
			{Name: "arg1", Required: true, Variadic: false},
			{Name: "arg2", Required: false, Variadic: false},
		}},
		// Mixed order tests - verify original order is preserved
		{"cmd <arg1> [arg2] <arg3>", []Argument{
			{Name: "arg1", Required: true, Variadic: false},
			{Name: "arg2", Required: false, Variadic: false},
			{Name: "arg3", Required: true, Variadic: false},
		}},
		{"cmd [opt1] <req1>", []Argument{
			{Name: "opt1", Required: false, Variadic: false},
			{Name: "req1", Required: true, Variadic: false},
		}},
		{"cmd [opt1] <req1> [opt2] <req2>", []Argument{
			{Name: "opt1", Required: false, Variadic: false},
			{Name: "req1", Required: true, Variadic: false},
			{Name: "opt2", Required: false, Variadic: false},
			{Name: "req2", Required: true, Variadic: false},
		}},
	}

	for _, tt := range tests {
		t.Run(tt.use, func(t *testing.T) {
			args := parseArgsFromUse(tt.use)
			if len(args) != len(tt.expected) {
				t.Errorf("expected %d args, got %d for use=%q", len(tt.expected), len(args), tt.use)
				return
			}
			for i, arg := range args {
				if arg.Name != tt.expected[i].Name {
					t.Errorf("arg[%d]: expected Name=%q, got %q", i, tt.expected[i].Name, arg.Name)
				}
				if arg.Required != tt.expected[i].Required {
					t.Errorf("arg[%d]: expected Required=%v, got %v", i, tt.expected[i].Required, arg.Required)
				}
				if arg.Variadic != tt.expected[i].Variadic {
					t.Errorf("arg[%d]: expected Variadic=%v, got %v", i, tt.expected[i].Variadic, arg.Variadic)
				}
			}
		})
	}
}

func TestCommandSchemaSerialization(t *testing.T) {
	var nilCS *CommandSchema
	if data, err := nilCS.YAML(); err == nil || data != nil {
		t.Errorf("nil.YAML() = (%v, %v), want error", data, err)
	}
	if data, err := nilCS.JSON(); err == nil || data != nil {
		t.Errorf("nil.JSON() = (%v, %v), want error", data, err)
	}
	if data, err := nilCS.JSONPretty(); err == nil || data != nil {
		t.Errorf("nil.JSONPretty() = (%v, %v), want error", data, err)
	}

	cs := &CommandSchema{
		Name:        "pig postgres stop",
		Use:         "stop",
		Short:       "Stop server",
		Args:        []Argument{{Name: "target", Desc: "target server", Type: "string"}},
		Flags:       []Flag{{Name: "mode", Short: "m", Type: "string", Default: "fast", Desc: "shutdown mode", Choices: []string{"smart", "fast", "immediate"}}},
		SubCommands: []SubCmd{{Name: "sub", Short: "Sub command"}},
	}

	yamlBytes, err := cs.YAML()
	if err != nil || !strings.Contains(string(yamlBytes), "name: pig postgres stop") || !strings.Contains(string(yamlBytes), "sub_commands:") || !strings.Contains(string(yamlBytes), "choices:") {
		t.Fatalf("YAML() unexpected: err=%v out=%s", err, yamlBytes)
	}

	jsonBytes, err := cs.JSON()
	if err != nil || !strings.Contains(string(jsonBytes), `"name":"pig postgres stop"`) || !strings.Contains(string(jsonBytes), `"sub_commands"`) || !strings.Contains(string(jsonBytes), `"choices"`) {
		t.Fatalf("JSON() unexpected: err=%v out=%s", err, jsonBytes)
	}

	prettyBytes, err := cs.JSONPretty()
	if err != nil || !strings.Contains(string(prettyBytes), "\n") {
		t.Fatalf("JSONPretty() unexpected: err=%v out=%s", err, prettyBytes)
	}
}

// =============================================================================
// Task 6: Flag Extraction Tests
// =============================================================================

func TestFromCommandFlagExtraction(t *testing.T) {
	cmd := &cobra.Command{
		Use:   "test",
		Short: "Test command",
	}
	cmd.Flags().StringP("name", "n", "default", "Name flag")
	cmd.Flags().IntP("count", "c", 10, "Count flag")
	cmd.Flags().BoolP("verbose", "v", false, "Verbose flag")
	if err := cmd.MarkFlagRequired("name"); err != nil {
		t.Fatal(err)
	}

	cs := FromCommand(cmd)
	if cs == nil {
		t.Fatal("expected non-nil CommandSchema")
	}

	// Should have 3 flags (excluding help which is auto-added)
	foundFlags := make(map[string]bool)
	for _, f := range cs.Flags {
		foundFlags[f.Name] = true
		if f.Required != (f.Name == "name") {
			t.Errorf("flag %s: unexpected required=%v", f.Name, f.Required)
		}
	}

	if !foundFlags["name"] {
		t.Error("expected 'name' flag to be extracted")
	}
	if !foundFlags["count"] {
		t.Error("expected 'count' flag to be extracted")
	}
	if !foundFlags["verbose"] {
		t.Error("expected 'verbose' flag to be extracted")
	}
}

func TestFromCommandExampleTrimmed(t *testing.T) {
	cmd := &cobra.Command{
		Use:     "test",
		Short:   "Test command",
		Example: "  \n  pig test example\n  pig test another\n  ",
	}

	cs := FromCommand(cmd)
	if cs == nil {
		t.Fatal("expected non-nil CommandSchema")
	}

	// Example should be trimmed of leading/trailing whitespace
	if cs.Example != "pig test example\n  pig test another" {
		t.Errorf("expected trimmed Example, got %q", cs.Example)
	}
	// Should not start or end with whitespace
	if len(cs.Example) > 0 && (cs.Example[0] == ' ' || cs.Example[0] == '\n') {
		t.Error("Example should not start with whitespace")
	}
}

func TestFromCommandHiddenFlagExtraction(t *testing.T) {
	cmd := &cobra.Command{
		Use:   "test",
		Short: "Test command",
	}
	cmd.Flags().StringP("visible", "v", "", "Visible flag")
	cmd.Flags().StringP("hidden", "h", "", "Hidden flag")
	cmd.Flags().MarkHidden("hidden")

	cs := FromCommand(cmd)
	if cs == nil {
		t.Fatal("expected non-nil CommandSchema")
	}

	var visibleFlag, hiddenFlag *Flag
	for i := range cs.Flags {
		if cs.Flags[i].Name == "visible" {
			visibleFlag = &cs.Flags[i]
		}
		if cs.Flags[i].Name == "hidden" {
			hiddenFlag = &cs.Flags[i]
		}
	}

	if visibleFlag == nil {
		t.Fatal("expected 'visible' flag to be extracted")
	}
	if visibleFlag.Hidden {
		t.Error("expected 'visible' flag to have Hidden=false")
	}

	if hiddenFlag == nil {
		t.Fatal("expected 'hidden' flag to be extracted")
	}
	if !hiddenFlag.Hidden {
		t.Error("expected 'hidden' flag to have Hidden=true")
	}
}

// =============================================================================
// Story 6.2: Flag Choices Tests
// =============================================================================

func TestSplitChoices(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected []string
	}{
		{"normal", "smart,fast,immediate", []string{"smart", "fast", "immediate"}},
		{"single", "text", []string{"text"}},
		{"with spaces", "smart, fast, immediate", []string{"smart", "fast", "immediate"}},
		{"trailing comma", "smart,fast,", []string{"smart", "fast"}},
		{"leading comma", ",smart,fast", []string{"smart", "fast"}},
		{"empty string", "", nil},
		{"only commas", ",,,", nil},
		{"spaces only", " , , ", nil},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := splitChoices(tt.input)
			if len(result) != len(tt.expected) {
				t.Errorf("expected %d choices, got %d: %v", len(tt.expected), len(result), result)
				return
			}
			for i, v := range result {
				if v != tt.expected[i] {
					t.Errorf("choice[%d]: expected %q, got %q", i, tt.expected[i], v)
				}
			}
		})
	}
}

func TestFlagChoicesFromAnnotations(t *testing.T) {
	cmd := &cobra.Command{
		Use:   "stop",
		Short: "Stop server",
		Annotations: map[string]string{
			"flags.mode.choices": "smart,fast,immediate",
		},
	}
	cmd.Flags().StringP("mode", "m", "fast", "shutdown mode")
	cmd.Flags().BoolP("wait", "w", false, "wait for completion")

	cs := FromCommand(cmd)
	if cs == nil {
		t.Fatal("expected non-nil CommandSchema")
	}

	var modeFlag, waitFlag *Flag
	for i := range cs.Flags {
		if cs.Flags[i].Name == "mode" {
			modeFlag = &cs.Flags[i]
		}
		if cs.Flags[i].Name == "wait" {
			waitFlag = &cs.Flags[i]
		}
	}

	if modeFlag == nil {
		t.Fatal("expected 'mode' flag")
	}
	if len(modeFlag.Choices) != 3 {
		t.Fatalf("expected 3 choices for mode, got %d: %v", len(modeFlag.Choices), modeFlag.Choices)
	}
	expectedChoices := []string{"smart", "fast", "immediate"}
	for i, c := range modeFlag.Choices {
		if c != expectedChoices[i] {
			t.Errorf("choice[%d]: expected %q, got %q", i, expectedChoices[i], c)
		}
	}

	if waitFlag == nil {
		t.Fatal("expected 'wait' flag")
	}
	if len(waitFlag.Choices) != 0 {
		t.Errorf("expected no choices for wait flag, got %v", waitFlag.Choices)
	}
}

func TestArgumentDescTypeFromAnnotations(t *testing.T) {
	cmd := &cobra.Command{
		Use:   "add <name...>",
		Short: "Add extensions",
		Annotations: map[string]string{
			"args.name.desc": "extension name(s) to install",
			"args.name.type": "string",
		},
	}

	cs := FromCommand(cmd)
	if cs == nil {
		t.Fatal("expected non-nil CommandSchema")
	}
	if len(cs.Args) != 1 {
		t.Fatalf("expected 1 arg, got %d", len(cs.Args))
	}
	if cs.Args[0].Desc != "extension name(s) to install" {
		t.Errorf("expected Desc 'extension name(s) to install', got %q", cs.Args[0].Desc)
	}
	if cs.Args[0].Type != "string" {
		t.Errorf("expected Type 'string', got %q", cs.Args[0].Type)
	}
}

func TestBackwardCompatNoAnnotations(t *testing.T) {
	// Command without any parameter annotations should produce same output as before
	cmd := &cobra.Command{
		Use:   "status",
		Short: "Show status",
		Annotations: map[string]string{
			"name":       "pig postgres status",
			"type":       "query",
			"volatility": "volatile",
			"parallel":   "safe",
			"idempotent": "true",
			"risk":       "safe",
			"confirm":    "none",
			"os_user":    "dbsu",
			"cost":       "500",
		},
	}
	cmd.Flags().StringP("mode", "m", "fast", "shutdown mode")

	cs := FromCommand(cmd)
	if cs == nil {
		t.Fatal("expected non-nil CommandSchema")
	}

	// mode flag should NOT have choices since no annotation was set
	for _, f := range cs.Flags {
		if f.Name == "mode" {
			if len(f.Choices) != 0 {
				t.Errorf("expected no choices when no annotation, got %v", f.Choices)
			}
			break
		}
	}

	// Args should not have desc/type
	for _, a := range cs.Args {
		if a.Desc != "" {
			t.Errorf("expected empty Desc without annotation, got %q", a.Desc)
		}
		if a.Type != "" {
			t.Errorf("expected empty Type without annotation, got %q", a.Type)
		}
	}
}

func TestMultipleArgsWithAnnotations(t *testing.T) {
	cmd := &cobra.Command{
		Use:   "cmd <src> <dst>",
		Short: "Copy something",
		Annotations: map[string]string{
			"args.src.desc": "source path",
			"args.src.type": "path",
			"args.dst.desc": "destination path",
			"args.dst.type": "path",
		},
	}

	cs := FromCommand(cmd)
	if cs == nil {
		t.Fatal("expected non-nil CommandSchema")
	}
	if len(cs.Args) != 2 {
		t.Fatalf("expected 2 args, got %d", len(cs.Args))
	}

	if cs.Args[0].Name != "src" || cs.Args[0].Desc != "source path" || cs.Args[0].Type != "path" {
		t.Errorf("unexpected first arg: %+v", cs.Args[0])
	}
	if cs.Args[1].Name != "dst" || cs.Args[1].Desc != "destination path" || cs.Args[1].Type != "path" {
		t.Errorf("unexpected second arg: %+v", cs.Args[1])
	}
}

func TestMultipleFlagsWithChoices(t *testing.T) {
	cmd := &cobra.Command{
		Use:   "test",
		Short: "Test",
		Annotations: map[string]string{
			"flags.mode.choices":   "smart,fast,immediate",
			"flags.format.choices": "text,yaml,json,json-pretty",
		},
	}
	cmd.Flags().StringP("mode", "m", "fast", "mode")
	cmd.Flags().StringP("format", "o", "text", "output format")
	cmd.Flags().BoolP("verbose", "v", false, "verbose")

	cs := FromCommand(cmd)
	if cs == nil {
		t.Fatal("expected non-nil CommandSchema")
	}

	flagMap := make(map[string]*Flag)
	for i := range cs.Flags {
		flagMap[cs.Flags[i].Name] = &cs.Flags[i]
	}

	if f, ok := flagMap["mode"]; ok {
		if len(f.Choices) != 3 {
			t.Errorf("expected 3 choices for mode, got %d", len(f.Choices))
		}
	} else {
		t.Error("expected 'mode' flag")
	}

	if f, ok := flagMap["format"]; ok {
		if len(f.Choices) != 4 {
			t.Errorf("expected 4 choices for format, got %d", len(f.Choices))
		}
	} else {
		t.Error("expected 'format' flag")
	}

	if f, ok := flagMap["verbose"]; ok {
		if len(f.Choices) != 0 {
			t.Errorf("expected no choices for verbose, got %v", f.Choices)
		}
	} else {
		t.Error("expected 'verbose' flag")
	}
}

func TestInheritedFlagChoices(t *testing.T) {
	root := &cobra.Command{
		Use: "root",
		Annotations: map[string]string{
			"flags.output.choices": "text,yaml,json,json-pretty",
		},
	}
	root.PersistentFlags().StringP("output", "o", "text", "output format")

	child := &cobra.Command{
		Use:   "child",
		Short: "Child command",
		Annotations: map[string]string{
			"flags.mode.choices": "smart,fast",
		},
	}
	child.Flags().StringP("mode", "m", "smart", "mode")
	root.AddCommand(child)

	cs := FromCommand(child)
	if cs == nil {
		t.Fatal("expected non-nil CommandSchema")
	}

	flagMap := make(map[string]*Flag)
	for i := range cs.Flags {
		flagMap[cs.Flags[i].Name] = &cs.Flags[i]
	}

	// Child's own flag should have choices from child annotations
	if f, ok := flagMap["mode"]; ok {
		if len(f.Choices) != 2 {
			t.Errorf("expected 2 choices for mode, got %d: %v", len(f.Choices), f.Choices)
		}
	} else {
		t.Error("expected 'mode' flag")
	}

	// Inherited flag 'output' should pick up choices from root annotations
	if f, ok := flagMap["output"]; ok {
		expected := []string{"text", "yaml", "json", "json-pretty"}
		if len(f.Choices) != len(expected) {
			t.Fatalf("expected %d choices for output, got %d: %v", len(expected), len(f.Choices), f.Choices)
		}
		for i, c := range expected {
			if f.Choices[i] != c {
				t.Errorf("output choice[%d]: expected %q, got %q", i, c, f.Choices[i])
			}
		}
	} else {
		t.Error("expected 'output' flag")
	}
}

func TestLocalFlagDoesNotInheritParentChoices(t *testing.T) {
	root := &cobra.Command{
		Use: "root",
		Annotations: map[string]string{
			"flags.output.choices": "text,yaml,json,json-pretty",
		},
	}
	root.PersistentFlags().StringP("output", "o", "text", "output format")

	child := &cobra.Command{
		Use:   "child",
		Short: "Child command with local output flag",
	}
	// Shadow inherited output flag with a local flag of different semantics.
	child.Flags().StringP("output", "o", "", "output file path")
	root.AddCommand(child)

	cs := FromCommand(child)
	if cs == nil {
		t.Fatal("expected non-nil CommandSchema")
	}

	var outputFlag *Flag
	for i := range cs.Flags {
		if cs.Flags[i].Name == "output" {
			outputFlag = &cs.Flags[i]
			break
		}
	}
	if outputFlag == nil {
		t.Fatal("expected local 'output' flag")
	}
	if len(outputFlag.Choices) != 0 {
		t.Fatalf("expected no inherited choices for local output flag, got %v", outputFlag.Choices)
	}
}
