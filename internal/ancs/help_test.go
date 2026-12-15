package ancs

import (
	"strings"
	"testing"

	"pig/internal/config"

	"github.com/spf13/cobra"
)

func TestRenderHelpErrors(t *testing.T) {
	SetupHelp(nil)
	if err := RenderHelp(nil, config.OUTPUT_YAML); err == nil {
		t.Error("expected error for nil command")
	}
	if err := RenderHelp(&cobra.Command{}, "invalid"); err == nil || err.Error() != "unsupported format: invalid" {
		t.Errorf("unexpected format error: %v", err)
	}
}

func TestRenderHelpRoot(t *testing.T) {
	root := &cobra.Command{Use: "test"}
	root.AddCommand(&cobra.Command{Use: "sub", Short: "Sub command"})
	var out strings.Builder
	root.SetOut(&out)
	if err := RenderHelp(root, config.OUTPUT_YAML); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"name: test", "version:", "commands:", "name: sub"} {
		if !strings.Contains(out.String(), field) {
			t.Errorf("missing %q in capability map: %s", field, out.String())
		}
	}
}

func TestHelpFuncFormats(t *testing.T) {
	original := config.OutputFormat
	t.Cleanup(func() { config.OutputFormat = original })
	const hint = "For agent/machine consumption: -o json | -o yaml"
	for _, tc := range []struct {
		name, format, flag string
		want               []string
		text               bool
	}{
		{"text", "text", "", []string{"Long description", "\n\n" + hint}, true},
		{"yaml", "yaml", "", []string{"name: root test", "short: Test command"}, false},
		{"json", "json", "", []string{`"name":"root test"`}, false},
		{"pretty", "json-pretty", "", []string{"\n  \"name\": \"root test\""}, false},
		{"flag first", "text", " JSON ", []string{`"name":"root test"`}, false},
		{"invalid flag", "yaml", "bad", []string{"name: root test"}, false},
		{"invalid config", "bad", "", []string{"Long description", "\n\n" + hint}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			config.OutputFormat = tc.format
			root := &cobra.Command{Use: "root"}
			if tc.flag != "" {
				root.PersistentFlags().String("output", tc.flag, "")
			}
			sub := &cobra.Command{Use: "test <arg>", Short: "Test command", Long: "Long description"}
			root.AddCommand(sub)
			var out strings.Builder
			sub.SetOut(&out)
			HelpFunc(sub, nil)
			for _, part := range tc.want {
				if !strings.Contains(out.String(), part) {
					t.Errorf("missing %q in help: %s", part, out.String())
				}
			}
			if !tc.text && strings.Contains(out.String(), hint) {
				t.Errorf("unexpected hint in structured help: %s", out.String())
			}
		})
	}
}
