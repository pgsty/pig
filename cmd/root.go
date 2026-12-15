/*
Copyright 2018-2026 Ruohang Feng <rh@vonng.com>
*/
package cmd

import (
	"errors"
	"fmt"
	"os"
	"pig/cli/license"
	"pig/internal/ancs"
	"pig/internal/config"
	"pig/internal/output"
	"pig/internal/utils"
	"strings"

	"github.com/sirupsen/logrus"
	"github.com/spf13/cobra"
)

// log level parameters
var (
	logLevel     string
	logPath      string
	inventory    string
	pigstyHome   string
	debug        bool
	logFile      *os.File // log file handle, kept open during program lifetime
	outputFormat string   // output format: text, yaml, json
)

// rootCmd represents the base command when called without any subcommands
var rootCmd = &cobra.Command{
	Use:   "pig",
	Short: "Postgres Install Guide",
	Long:  `pig - the Linux Package Manager for PostgreSQL`,
	Example: `
  pig repo add -ru            # overwrite existing repo & update cache
  pig install pg17            # install postgresql 17 PGDG package
  pig install pg_duckdb       # install certain postgresql extension
  pig install pgactive -v 18  # install extension for specific pg major

  check https://pigsty.io/ext/ for details
`,
	Annotations: map[string]string{
		"flags.output.choices": "text,yaml,json,json-pretty",
	},
	PersistentPreRunE: commandModulePreRun,
}

func commandModulePreRun(cmd *cobra.Command, args []string) error {
	if (cmd.Name() == cobra.ShellCompRequestCmd || cmd.Name() == cobra.ShellCompNoDescRequestCmd) && len(args) > 0 {
		target, _, err := cmd.Root().Find(args[:len(args)-1])
		if err == nil && target.Parent() != nil {
			switch target.Parent().Name() {
			case "pgsql", "node", "infra", "etcd", "redis", "inventory", "sty":
				return nil // Complete only after Cobra has parsed the target's project flags.
			}
		}
	}
	return initAllForCommand(cmd)
}

var errConfigInit = errors.New("failed to initialize PIG configuration")

func initCommandOutput(cmd *cobra.Command, _ []string) error {
	if debug {
		logLevel = "debug"
	}
	if err := initLogger(logLevel, logPath); err != nil {
		return err
	}
	if err := initOutputFormat(); err != nil {
		return err
	}
	applyStructuredOutputSilence(cmd)
	return nil
}

func initAllForCommand(cmd *cobra.Command) error {
	if err := initCommandOutput(cmd, nil); err != nil {
		return err
	}
	if commandSkipsConfig(cmd) {
		return nil
	}
	selectedHome := pigstyHome
	if cmd == pigstySetupCmd && !cmd.Flags().Changed("home") && cmd.Flags().Changed("path") {
		selectedHome = cmd.Flag("path").Value.String()
	}
	if err := config.InitConfigWithOptions(inventory, selectedHome, commandInitOptions(cmd)); err != nil {
		return fmt.Errorf("%w: %w", errConfigInit, err)
	}
	if configuredLicense := config.GetLicense(); configuredLicense != "" {
		license.InitLicense(configuredLicense)
	}
	return nil
}

// Version reporting and the pg_exporter HTTP client do not consume
// Pigsty configuration. Keep them available even when ~/.pig/config.yml is
// malformed while the user repairs that file with another tool.
func commandSkipsConfig(cmd *cobra.Command) bool {
	if cmd == nil {
		return false
	}
	path := cmd.CommandPath()
	return path == "pig version" || path == "pig pg_exporter" || strings.HasPrefix(path, "pig pg_exporter ")
}

func commandInitOptions(cmd *cobra.Command) config.InitOptions {
	return config.InitOptions{
		CreateConfig:    !commandAvoidsPersistentConfig(cmd),
		SkipEnvironment: commandSkipsEnvironment(cmd),
	}
}

// Query commands, --plan previews, and the side-effect-free Inventory/Sty
// workflows may read an existing config but must not manufacture ~/.pig/config.yml.
func commandAvoidsPersistentConfig(cmd *cobra.Command) bool {
	if cmd == nil {
		return false
	}
	if planFlag := cmd.Flag("plan"); planFlag != nil && planFlag.Value.String() == "true" {
		return true
	}
	if cmd.Annotations != nil && cmd.Annotations["type"] == "query" {
		return true
	}
	path := cmd.CommandPath()
	return path == "pig repo rm" || isDoRemoval(cmd) ||
		path == "pig inventory" || strings.HasPrefix(path, "pig inventory ") ||
		path == "pig sty" || strings.HasPrefix(path, "pig sty ")
}

func commandSkipsEnvironment(cmd *cobra.Command) bool {
	if cmd == nil {
		return false
	}
	path := cmd.CommandPath()
	if isDoRemoval(cmd) {
		return true
	}
	if path == "pig inventory" || strings.HasPrefix(path, "pig inventory ") {
		// CMDB load alone needs the controller OS defaults/package map in order
		// to preserve inventory_load parity.
		return path != "pig inventory cmdb load"
	}
	if path == "pig sty" || strings.HasPrefix(path, "pig sty ") {
		// Configure performs CPU and OS-aware tuning; native boot needs the
		// detected package manager.
		if path == "pig sty conf" {
			return false
		}
		return path != "pig sty boot" && path != "pig sty __setup-boot"
	}
	return false
}

// validateOutputFormat validates and normalizes the output format.
// Returns the normalized format (lowercase) if valid, otherwise returns "text".
func validateOutputFormat(format string) string {
	normalized, valid := config.NormalizeOutputFormat(format)
	if valid {
		return normalized
	}
	return config.OUTPUT_TEXT
}

// initOutputFormat validates the outputFormat flag and syncs it to config.OutputFormat.
func initOutputFormat() error {
	validated, valid := config.NormalizeOutputFormat(outputFormat)
	if !valid {
		return fmt.Errorf("invalid output format %q (expected one of: %s)", outputFormat, strings.Join(config.ValidOutputFormats, ", "))
	}
	config.OutputFormat = validated

	// Ensure structured output runs non-interactively to avoid sudo prompts.
	if config.IsStructuredOutput() && os.Getenv("PIG_NON_INTERACTIVE") == "" {
		_ = os.Setenv("PIG_NON_INTERACTIVE", "1")
	}
	return nil
}

// applyStructuredOutputSilence toggles Cobra error/usage printing based on
// the parsed global output format.
func applyStructuredOutputSilence(cmd *cobra.Command) {
	if cmd == nil {
		return
	}
	structured := config.IsStructuredOutput()
	if root := cmd.Root(); root != nil {
		root.SilenceUsage = structured
		root.SilenceErrors = structured
	}
}

// initLogger will init logger according to logLevel and logPath
func initLogger(level string, path string) error {
	lvl, err := logrus.ParseLevel(level)
	if err != nil {
		lvl = logrus.InfoLevel
		logrus.Warnf("invalid log level %q, using INFO", level)
	}
	logrus.SetLevel(lvl)

	// write to file if path is not empty
	if path != "" {
		// Close previous log file if exists (prevent leak on re-initialization)
		if logFile != nil {
			logFile.Close()
		}

		f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
		if err != nil {
			return fmt.Errorf("failed to open log file %s: %w", path, err)
		}
		logFile = f // Save file handle for later cleanup
		logrus.SetOutput(f)
		logrus.Infof("log output: %s", path)
		logrus.SetFormatter(&logrus.TextFormatter{
			FullTimestamp: true,
		})
		logrus.Debugf("file logger initialized at level %s", lvl.String())
	} else {
		logrus.SetOutput(os.Stderr)
		logrus.SetFormatter(&logrus.TextFormatter{
			TimestampFormat: "15:04:05",
			FullTimestamp:   true,
			DisableColors:   os.Getenv("NO_COLOR") != "" || os.Getenv("TERM") == "dumb",
		})

		logrus.Debugf("stderr logger initialized at level %s", lvl.String())
	}
	return nil
}

// Execute adds all child commands to the root command and sets flags appropriately.
// This is called by main.main(). It only needs to happen once to the rootCmd.
func Execute() {
	args := reorderOutputBeforeHelp(os.Args[1:])
	rootCmd.SetArgs(args)
	prepareEarlyOutputSettings(args)
	wrapSilentExitSilence(rootCmd)

	// Setup ANCS-aware help after all commands are registered to avoid recursion.
	ancs.SetupHelp(rootCmd)
	if err := rootCmd.Execute(); err != nil {
		if exitCode, handled := emitStructuredExecutionError(err, args); handled {
			os.Exit(exitCode)
		}
		if shouldLogExecutionError(err) {
			logrus.WithError(err).Error("command execution failed")
		}
		if _, coded := errors.AsType[*utils.ExitCodeError](err); coded {
			os.Exit(utils.ExitCode(err))
		}
		os.Exit(output.ExitCode(unhandledExecutionCode(err)))
	}
}

func prepareEarlyOutputSettings(args []string) {
	config.OutputFormat = outputFormatFromArgs(args)
	if config.IsStructuredOutput() && os.Getenv("PIG_NON_INTERACTIVE") == "" {
		_ = os.Setenv("PIG_NON_INTERACTIVE", "1")
	}
	applyStructuredOutputSilence(rootCmd)
}

func emitStructuredExecutionError(err error, args []string) (int, bool) {
	if err == nil || !isStructuredOutputRequested(args) {
		return 0, false
	}
	if utils.IsSilentExit(err) {
		return utils.ExitCode(err), true
	}
	var exitCodeErr *utils.ExitCodeError
	if errors.As(err, &exitCodeErr) {
		return 0, false
	}

	result := output.Fail(unhandledExecutionCode(err), err.Error())
	if printErr := output.Print(result); printErr != nil {
		return 0, false
	}
	return result.ExitCode(), true
}

func unhandledExecutionCode(err error) int {
	if errors.Is(err, errConfigInit) {
		return output.CodeSystemConfigInvalid
	}
	if isUsageExecutionError(err) {
		return output.CodeSystemInvalidArgs
	}
	return output.CodeSystemCommandFailed
}

func shouldLogExecutionError(err error) bool {
	if err == nil {
		return false
	}
	if utils.IsSilentExit(err) {
		return false
	}
	if !config.IsStructuredOutput() {
		return true
	}
	var exitCodeErr *utils.ExitCodeError
	return !errors.As(err, &exitCodeErr)
}

func isUsageExecutionError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, errInvalidLogLines) {
		return true
	}
	msg := strings.ToLower(err.Error())
	// Cobra flag-group violations do not expose a typed argument error.
	return strings.HasPrefix(msg, "if any flags in the group [") ||
		strings.HasPrefix(msg, "at least one of the flags in the group [") ||
		strings.Contains(msg, "unknown command") ||
		strings.Contains(msg, "unknown flag") ||
		strings.Contains(msg, "unknown shorthand flag") ||
		strings.Contains(msg, "flag needs an argument") ||
		strings.Contains(msg, "accepts ") ||
		strings.Contains(msg, "requires at least") ||
		strings.Contains(msg, "requires at most") ||
		strings.Contains(msg, "requires exactly") ||
		strings.Contains(msg, "invalid argument")
}

func reorderOutputBeforeHelp(args []string) []string {
	if len(args) < 2 {
		return args
	}
	// Native pt argv is an opaque boundary. In particular, do not move an
	// output-looking Patronictl argument around native --help.
	if _, native := patroniNativeBoundary(args); native {
		return args
	}

	helpIdx := -1
	for i, arg := range args {
		if arg == "--" {
			break
		}
		if arg == "--help" || arg == "-h" {
			helpIdx = i
			break
		}
	}
	if helpIdx < 0 {
		return args
	}

	outStart, outEnd := findOutputFlagSpan(args, helpIdx+1)
	if outStart < 0 || outEnd <= outStart {
		return args
	}

	outSeg := append([]string{}, args[outStart:outEnd]...)
	remaining := make([]string, 0, len(args)-len(outSeg))
	remaining = append(remaining, args[:outStart]...)
	remaining = append(remaining, args[outEnd:]...)

	if helpIdx > len(remaining) {
		helpIdx = len(remaining)
	}
	reordered := make([]string, 0, len(args))
	reordered = append(reordered, remaining[:helpIdx]...)
	reordered = append(reordered, outSeg...)
	reordered = append(reordered, remaining[helpIdx:]...)
	return reordered
}

func findOutputFlagSpan(args []string, start int) (int, int) {
	for i := start; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			break
		}
		if arg == "-o" || arg == "--output" {
			if i+1 < len(args) {
				return i, i + 2
			}
			return -1, -1
		}
		if strings.HasPrefix(arg, "--output=") || strings.HasPrefix(arg, "-o") {
			return i, i + 1
		}
	}
	return -1, -1
}

func isStructuredOutputRequested(args []string) bool {
	return config.IsStructuredFormat(outputFormatFromArgs(args))
}

func outputFormatFromArgs(args []string) string {
	if boundary, native := patroniNativeBoundary(args); native {
		args = args[:boundary]
	}
	format := config.OUTPUT_TEXT
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--":
			return format
		case arg == "-o" || arg == "--output":
			if i+1 < len(args) {
				format = validateOutputFormat(args[i+1])
				i++
			}
		case strings.HasPrefix(arg, "--output="):
			format = validateOutputFormat(strings.TrimPrefix(arg, "--output="))
		case strings.HasPrefix(arg, "-o"):
			format = validateOutputFormat(strings.TrimPrefix(strings.TrimPrefix(arg, "-o"), "="))
		}
	}
	return format
}

// patroniNativeBoundary returns the full-argv index of the first token owned
// by Patronictl. It is intentionally a small early-scan parser, not a second
// command parser: Cobra remains authoritative for actual dispatch.
func patroniNativeBoundary(args []string) (int, bool) {
	commandIndex := topLevelCommandIndex(args)
	if commandIndex < 0 || (args[commandIndex] != "pt" && args[commandIndex] != "patroni") {
		return 0, false
	}

	valueFlags := map[string]bool{
		"-c": true, "--config-file": true,
		"--dbsu": true, "-d": true, "--dcs-url": true, "--dcs": true,
		"-o": true, "--output": true,
		"-i": true, "--inventory": true,
		"-H": true, "--home": true,
		"--log-level": true, "--log-path": true,
	}
	localCommands := patroniLocalCommandNames()

	for i := commandIndex + 1; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			return i, true
		}
		if valueFlags[arg] {
			i++
			continue
		}
		if strings.HasPrefix(arg, "-") {
			continue
		}
		if localCommands[arg] {
			return 0, false
		}
		return i, true
	}
	return 0, false
}

func patroniLocalCommandNames() map[string]bool {
	names := map[string]bool{"help": true}
	if patroniCmd == nil {
		return names
	}
	for _, sub := range patroniCmd.Commands() {
		names[sub.Name()] = true
		for _, alias := range sub.Aliases {
			names[alias] = true
		}
	}
	return names
}

func topLevelCommandIndex(args []string) int {
	valueFlags := map[string]bool{
		"-o": true, "--output": true,
		"-i": true, "--inventory": true,
		"-H": true, "--home": true,
		"--log-level": true, "--log-path": true,
	}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			if i+1 < len(args) {
				return i + 1
			}
			return -1
		}
		if valueFlags[arg] {
			i++
			continue
		}
		if strings.HasPrefix(arg, "-") {
			continue
		}
		return i
	}
	return -1
}

func init() {
	rootCmd.PersistentFlags().BoolVar(&debug, "debug", false, "enable debug mode")
	rootCmd.PersistentFlags().StringVar(&logLevel, "log-level", "info", "log level: debug, info, warn, error, fatal, panic")
	rootCmd.PersistentFlags().StringVar(&logPath, "log-path", "", "log file path, terminal by default")
	rootCmd.PersistentFlags().StringVarP(&inventory, "inventory", "i", "", "config inventory path")
	rootCmd.PersistentFlags().StringVarP(&pigstyHome, "home", "H", "", "pigsty home path")
	rootCmd.PersistentFlags().StringVarP(&outputFormat, "output", "o", "text", "output format: text, yaml, json, json-pretty")

	rootCmd.AddGroup(
		&cobra.Group{ID: "pgext", Title: "PostgreSQL Extension Manager"},
		&cobra.Group{ID: "pigsty", Title: "Pigsty Management Commands"},
		&cobra.Group{ID: "modules", Title: "Pigsty Module Admin Commands"},
	)
	registerPostgresCommand()
	registerPatroniCommand()
	registerPgBackRestCommand()

	rootCmd.AddCommand(
		contextCmd,
		extCmd,
		repoCmd,
		buildCmd,
		installCmd,

		pgCmd,
		patroniCmd,
		pbCmd,
		pitrCmd,
		peCmd,
		doCmd,
		styCmd,
		inventoryCmd,
		pgsqlCommands(), nodeCommands(), infraCommands(), etcdCommands(), redisCommands(),

		statusCmd,
		licenseCmd,
		versionCmd,
		updateCmd,
	)
	wrapSilentExitSilence(rootCmd)
}
