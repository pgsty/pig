// Package ancs provides Agent Native Command Schema (ANCS) metadata support.
// This file implements the HelpFunc for structured help output.
package ancs

import (
	"fmt"
	"os"
	"reflect"
	"sync"

	"github.com/spf13/cobra"

	"pig/internal/config"
)

// originalHelpFuncs stores the original help function for each command.
var (
	originalHelpFuncsMu sync.Mutex
	originalHelpFuncs   = map[*cobra.Command]func(*cobra.Command, []string){}
)

// AgentHintText is the hint message shown at the bottom of text-mode help output.
// It informs human users about machine-readable output options.
const AgentHintText = "For agent/machine consumption: -o json | -o yaml"

// SetupHelp configures the command tree to use ANCS-aware help output.
// It saves the original help function and sets the custom one.
// This should be called after the root command is fully configured.
func SetupHelp(rootCmd *cobra.Command) {
	if rootCmd == nil {
		return
	}
	// First pass: capture original help funcs before any mutation.
	originalHelpFuncsMu.Lock()
	walkCommands(rootCmd, func(cmd *cobra.Command) {
		if _, ok := originalHelpFuncs[cmd]; !ok {
			originalHelpFuncs[cmd] = cmd.HelpFunc()
		}
	})
	originalHelpFuncsMu.Unlock()
	// Second pass: set custom help func for all commands.
	walkCommands(rootCmd, func(cmd *cobra.Command) {
		cmd.SetHelpFunc(HelpFunc)
	})
}

// HelpFunc is the ANCS-aware help function that outputs structured data
// when format is yaml/json, otherwise falls back to the original help.
func HelpFunc(cmd *cobra.Command, args []string) {
	// Get format from flag directly since help runs before PersistentPreRunE
	format := getOutputFormat(cmd)

	if config.IsStructuredFormat(format) {
		if err := RenderHelp(cmd, format); err != nil {
			fmt.Fprintf(os.Stderr, "Error rendering help: %v\n", err)
			// Fall back to original help on error
			callOriginalHelp(cmd, args, false)
		}
		return
	}
	// For text format, use original help
	callOriginalHelp(cmd, args, true)
}

// Help runs before PersistentPreRunE, so prefer the root flag over config.
func getOutputFormat(cmd *cobra.Command) string {
	if flag := cmd.Root().PersistentFlags().Lookup("output"); flag != nil {
		if format, ok := config.NormalizeOutputFormat(flag.Value.String()); ok {
			return format
		}
	}
	if format, ok := config.NormalizeOutputFormat(config.OutputFormat); ok {
		return format
	}
	return config.OUTPUT_TEXT
}

// callOriginalHelp invokes the original help function and appends the agent hint.
// If no original function was saved, it uses the default cobra help.
func callOriginalHelp(cmd *cobra.Command, args []string, withHint bool) {
	originalHelpFuncsMu.Lock()
	originalHelpFunc, ok := originalHelpFuncs[cmd]
	originalHelpFuncsMu.Unlock()
	if !ok || originalHelpFunc == nil || sameHelpFunc(originalHelpFunc, HelpFunc) {
		originalHelpFunc = (&cobra.Command{}).HelpFunc()
	}
	originalHelpFunc(cmd, args)
	if withHint {
		fmt.Fprintln(cmd.OutOrStdout(), "\n"+AgentHintText)
	}
}

func sameHelpFunc(a, b func(*cobra.Command, []string)) bool {
	if a == nil || b == nil {
		return false
	}
	return reflect.ValueOf(a).Pointer() == reflect.ValueOf(b).Pointer()
}

func walkCommands(root *cobra.Command, fn func(*cobra.Command)) {
	if root == nil || fn == nil {
		return
	}
	fn(root)
	for _, cmd := range root.Commands() {
		walkCommands(cmd, fn)
	}
}

type structuredSerializer interface {
	YAML() ([]byte, error)
	JSON() ([]byte, error)
	JSONPretty() ([]byte, error)
}

func serializeStructuredHelp(s structuredSerializer, format string) ([]byte, error) {
	if normalized, valid := config.NormalizeOutputFormat(format); valid {
		format = normalized
	}
	switch format {
	case config.OUTPUT_YAML:
		return s.YAML()
	case config.OUTPUT_JSON:
		return s.JSON()
	case config.OUTPUT_JSON_PRETTY:
		return s.JSONPretty()
	default:
		return nil, fmt.Errorf("unsupported format: %s", format)
	}
}

// RenderHelp outputs the command schema in the specified format.
// For the root command, it outputs the complete CapabilityMap.
// For subcommands, it outputs the CommandSchema.
// Supported formats: yaml, json, json-pretty
func RenderHelp(cmd *cobra.Command, format string) error {
	if cmd == nil {
		return fmt.Errorf("cannot render help for nil command")
	}

	var target structuredSerializer
	if cmd.Parent() == nil {
		capMap := BuildCapabilityMap(cmd)
		if capMap == nil {
			return fmt.Errorf("failed to build capability map")
		}
		target = capMap
	} else {
		schema := FromCommand(cmd)
		if schema == nil {
			return fmt.Errorf("failed to extract command schema")
		}
		target = schema
	}

	data, err := serializeStructuredHelp(target, format)
	if err != nil {
		return err
	}

	_, _ = fmt.Fprintln(cmd.OutOrStdout(), string(data))
	return nil
}
