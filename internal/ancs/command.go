// Package ancs provides Agent Native Command Schema (ANCS) metadata support.
// This file defines CommandSchema for structured command metadata representation.
package ancs

import (
	"encoding/json"
	"fmt"
	"reflect"
	"regexp"
	"runtime"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"go.yaml.in/yaml/v4"
)

// CommandSchema represents complete command metadata including ANCS schema,
// arguments, flags, and subcommands for AI agent consumption.
type CommandSchema struct {
	Name        string     `json:"name" yaml:"name"`                                     // Full command path (e.g., "pig ext add")
	Use         string     `json:"use" yaml:"use"`                                       // Usage pattern (e.g., "add <name...>")
	Short       string     `json:"short" yaml:"short"`                                   // Brief description
	Long        string     `json:"long,omitempty" yaml:"long,omitempty"`                 // Detailed description
	Example     string     `json:"example,omitempty" yaml:"example,omitempty"`           // Usage examples
	Schema      *Schema    `json:"schema,omitempty" yaml:"schema,omitempty"`             // ANCS metadata
	Args        []Argument `json:"args,omitempty" yaml:"args,omitempty"`                 // Positional arguments
	Flags       []Flag     `json:"flags,omitempty" yaml:"flags,omitempty"`               // Command flags
	SubCommands []SubCmd   `json:"sub_commands,omitempty" yaml:"sub_commands,omitempty"` // Child commands
}

// Argument represents a positional command argument parsed from cmd.Use.
type Argument struct {
	Name           string `json:"name" yaml:"name"`                                           // Argument name
	Required       bool   `json:"required" yaml:"required"`                                   // true if <arg>, false if [arg]
	Variadic       bool   `json:"variadic" yaml:"variadic"`                                   // true if arg... (accepts multiple values)
	Desc           string `json:"desc,omitempty" yaml:"desc,omitempty"`                       // Description (from Annotations)
	Type           string `json:"type,omitempty" yaml:"type,omitempty"`                       // Type hint (from Annotations)
	AfterDash      bool   `json:"after_dash,omitempty" yaml:"after_dash,omitempty"`           // Native arguments require --
	RequiredUnless string `json:"required_unless,omitempty" yaml:"required_unless,omitempty"` // Alternative CLI flag
}

// Flag represents a command flag with its metadata.
type Flag struct {
	Name     string   `json:"name" yaml:"name"`                           // Flag name (long form)
	Short    string   `json:"short,omitempty" yaml:"short,omitempty"`     // Short form (single char)
	Type     string   `json:"type" yaml:"type"`                           // Value type (string, int, bool, etc.)
	Default  string   `json:"default,omitempty" yaml:"default,omitempty"` // Default value
	Desc     string   `json:"desc" yaml:"desc"`                           // Description
	Required bool     `json:"required" yaml:"required"`                   // Whether flag is required
	Hidden   bool     `json:"hidden,omitempty" yaml:"hidden,omitempty"`   // Whether flag is hidden from help
	Choices  []string `json:"choices,omitempty" yaml:"choices,omitempty"` // Valid values (from Annotations)
}

// SubCmd represents a subcommand with minimal info for listing.
// It provides just the name and short description for command tree display.
type SubCmd struct {
	Name  string `json:"name" yaml:"name"`   // Subcommand name
	Short string `json:"short" yaml:"short"` // Brief description
}

// FromCommand creates a CommandSchema from a Cobra command.
// Returns nil if cmd is nil.
func FromCommand(cmd *cobra.Command) *CommandSchema {
	if cmd == nil {
		return nil
	}

	// Extract schema and set name from command path if not provided
	schema := FromAnnotations(cmd.Annotations)
	if schema != nil && schema.Name == "" {
		schema.Name = cmd.CommandPath()
	}

	cs := &CommandSchema{
		Name:    cmd.CommandPath(),
		Use:     cmd.Use,
		Short:   cmd.Short,
		Long:    cmd.Long,
		Example: strings.TrimSpace(cmd.Example),
		Schema:  schema,
		Args:    parseArgsFromUse(cmd.Use),
		Flags:   extractFlags(cmd),
	}
	if len(cs.Args) == 0 {
		cs.Args = inferArgsFromValidator(cmd)
	}

	// Enrich arguments with desc and type from Annotations
	if cmd.Annotations != nil {
		for i := range cs.Args {
			cs.Args[i].RequiredUnless = cmd.Annotations["args."+cs.Args[i].Name+".required_unless"]
			if desc, ok := cmd.Annotations["args."+cs.Args[i].Name+".desc"]; ok {
				cs.Args[i].Desc = desc
			}
			if argType, ok := cmd.Annotations["args."+cs.Args[i].Name+".type"]; ok {
				cs.Args[i].Type = argType
			}
		}
	}

	// Extract subcommands
	for _, sub := range cmd.Commands() {
		// Skip help command
		if sub.Name() == "help" || sub.Hidden {
			continue
		}
		cs.SubCommands = append(cs.SubCommands, SubCmd{
			Name:  sub.Name(),
			Short: sub.Short,
		})
	}

	return cs
}

// parseArgsFromUse extracts arguments from a Cobra Use string.
// Patterns:
//   - <arg>             → required, not variadic
//   - <arg...> / <arg>... → required, variadic
//   - [arg]             → optional, not variadic
//   - [arg...] / [arg]... → optional, variadic
//   - <a>|<b>           → single alternation argument (a|b)
//
// Arguments are returned in their original order as they appear in the Use string.
var nestedOptionalPattern = regexp.MustCompile(`\[([^\[\]]+) +\[`)
var useArgPattern = regexp.MustCompile(`<([^>]+)>(\.\.\.)?|\[([^\]]+)\](\.\.\.)?`)

func parseArgsFromUse(use string) []Argument {
	var args []Argument

	// Remove command name (first word)
	parts := strings.Fields(use)
	if len(parts) <= 1 {
		return args
	}

	argPart := strings.ReplaceAll(strings.Join(parts[1:], " "), ">|<", "|")

	// Flatten nested optionals such as [CONF [IP...]] for the argument
	// list. Use retains the original dependency between the two positions.
	argPart = nestedOptionalPattern.ReplaceAllString(argPart, "[$1] [")
	// Find all arguments in order
	for _, match := range useArgPattern.FindAllStringSubmatch(argPart, -1) {
		name, trailingDots := match[1], match[2]
		required := name != ""

		if !required {
			name, trailingDots = match[3], match[4]
		}
		name, afterDash := strings.CutPrefix(name, "-- ")
		variadic := trailingDots == "..." || strings.HasSuffix(name, "...")
		name = strings.TrimSuffix(name, "...")

		args = append(args, Argument{
			Name:      name,
			Required:  required,
			Variadic:  variadic,
			AfterDash: afterDash,
		})
	}

	return args
}

// inferArgsFromValidator provides a minimal placeholder only when a pure
// built-in Cobra positional-count validator rejects zero arguments and the
// command omitted placeholders from its Use string. Zero-arg validators,
// cobra.MatchAll flag guards, cobra.ArbitraryArgs, and custom validators must
// not be turned into required positional arguments when Use declares none.
func inferArgsFromValidator(cmd *cobra.Command) []Argument {
	if !isBuiltinRequiredArgsValidator(cmd) {
		return nil
	}
	return []Argument{
		{
			Name:     "args",
			Required: true,
			Variadic: true,
		},
	}
}

func isBuiltinRequiredArgsValidator(cmd *cobra.Command) bool {
	if cmd == nil || cmd.Args == nil {
		return false
	}
	fnPtr := reflect.ValueOf(cmd.Args).Pointer()
	fnInfo := runtime.FuncForPC(fnPtr)
	if fnInfo == nil {
		return false
	}
	name := fnInfo.Name()
	for _, count := range []string{"ExactArgs", "MinimumNArgs", "RangeArgs"} {
		if strings.HasPrefix(name, "github.com/spf13/cobra."+count+".") {
			return cmd.Args(cmd, nil) != nil
		}
	}
	return false
}

// extractFlags extracts flags from a Cobra command.
// Hidden flags are included but marked with Hidden: true.
func extractFlags(cmd *cobra.Command) []Flag {
	var flags []Flag
	seen := make(map[string]struct{})
	flagInherited := make(map[string]bool)

	collectFlags := func(fs *pflag.FlagSet, inherited bool) {
		if fs == nil {
			return
		}
		fs.VisitAll(func(f *pflag.Flag) {
			// Skip help flag as it's auto-added by Cobra
			if f.Name == "help" {
				return
			}
			if _, ok := seen[f.Name]; ok {
				return
			}
			seen[f.Name] = struct{}{}
			flagInherited[f.Name] = inherited

			flag := Flag{
				Name:    f.Name,
				Short:   f.Shorthand,
				Type:    f.Value.Type(),
				Default: f.DefValue,
				Desc:    f.Usage,
				Hidden:  f.Hidden,
			}

			_, explicit := f.Annotations["required"]
			required := f.Annotations[cobra.BashCompOneRequiredFlag]
			flag.Required = explicit || len(required) > 0 && required[0] == "true"
			flags = append(flags, flag)
		})
	}

	// Non-inherited flags include local + persistent on this command
	collectFlags(cmd.NonInheritedFlags(), false)
	// Inherited flags include persistent flags from parent commands
	collectFlags(cmd.InheritedFlags(), true)

	// Enrich flags with choices from Annotations.
	// Parent annotations only apply to inherited flags; local flags must opt-in.
	for i := range flags {
		if choices, ok := findFlagChoices(cmd, flags[i].Name, flagInherited[flags[i].Name]); ok {
			if choices != "" {
				flags[i].Choices = splitChoices(choices)
			}
		}
	}

	return flags
}

// findFlagChoices resolves choices for a flag.
// It always checks the current command first; parent annotations are only
// consulted when the flag is inherited (not redefined locally).
func findFlagChoices(cmd *cobra.Command, flagName string, inherited bool) (string, bool) {
	if cmd == nil {
		return "", false
	}
	key := "flags." + flagName + ".choices"

	if cmd.Annotations != nil {
		if v, ok := cmd.Annotations[key]; ok {
			return v, true
		}
	}

	if !inherited {
		return "", false
	}

	for c := cmd.Parent(); c != nil; c = c.Parent() {
		if c.Annotations == nil {
			continue
		}
		if v, ok := c.Annotations[key]; ok {
			return v, true
		}
	}
	return "", false
}

// splitChoices splits a comma-separated string into a slice of trimmed, non-empty values.
func splitChoices(s string) []string {
	if s == "" {
		return nil
	}
	parts := strings.Split(s, ",")
	var result []string
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			result = append(result, p)
		}
	}
	return result
}

// YAML serializes the CommandSchema to YAML format.
// Returns an error if the receiver is nil.
func (c *CommandSchema) YAML() ([]byte, error) {
	if c == nil {
		return nil, fmt.Errorf("cannot serialize nil CommandSchema to YAML")
	}
	return yaml.Marshal(c)
}

// JSON serializes the CommandSchema to JSON format.
// Returns an error if the receiver is nil.
func (c *CommandSchema) JSON() ([]byte, error) {
	if c == nil {
		return nil, fmt.Errorf("cannot serialize nil CommandSchema to JSON")
	}
	return json.Marshal(c)
}

// JSONPretty serializes the CommandSchema to pretty-printed JSON format.
// Returns an error if the receiver is nil.
func (c *CommandSchema) JSONPretty() ([]byte, error) {
	if c == nil {
		return nil, fmt.Errorf("cannot serialize nil CommandSchema to JSON")
	}
	return json.MarshalIndent(c, "", "  ")
}
