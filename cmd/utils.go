package cmd

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"pig/cli/get"
	"pig/cli/ops"
	"pig/internal/config"
	"pig/internal/output"
	"pig/internal/utils"

	"github.com/sirupsen/logrus"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"golang.org/x/term"
)

const legacyOutputCaptureLimit = 64 * 1024

const legacyOutputTruncationMarker = "\n... [output truncated; showing beginning and end] ...\n"

var ansiColorSequence = regexp.MustCompile(`\x1b\[[0-9;]*m`)

// Legacy callbacks still write through process globals. Serialize the complete
// compatibility transaction (format check, capture, restore, Result emission)
// so concurrent command execution cannot cross-contaminate output or config.
// Callbacks live below cmd and must not re-enter this wrapper.
var legacyStructuredOutputMu sync.Mutex

// Cobra skips Args on non-runnable groups. Reject typos there, but send
// bare groups straight to help before loading configuration or probing tools.
func commandGroupArgs(cmd *cobra.Command, args []string) error {
	if len(args) == 0 {
		return pflag.ErrHelp
	}
	return cobra.NoArgs(cmd, args)
}

func showCommandHelp(command *cobra.Command, _ []string) error { return command.Help() }

type legacyCommandData struct {
	Kind            string                 `json:"kind,omitempty" yaml:"kind,omitempty"`
	Command         string                 `json:"command" yaml:"command"`
	Args            []string               `json:"args,omitempty" yaml:"args,omitempty"`
	Params          map[string]interface{} `json:"params,omitempty" yaml:"params,omitempty"`
	CapturedOutput  string                 `json:"captured_output,omitempty" yaml:"captured_output,omitempty"`
	OutputRedacted  bool                   `json:"output_redacted,omitempty" yaml:"output_redacted,omitempty"`
	OutputTruncated bool                   `json:"output_truncated,omitempty" yaml:"output_truncated,omitempty"`
	Result          any                    `json:"result,omitempty" yaml:"result,omitempty"`
}

type legacyStructuredPolicy struct {
	RedactCapturedOutput bool
	// Result is filled by the native executor and published only on success.
	Result any
	// Constant diagnostics selected by code, never from a subprocess.
	FailureHints map[int]string
}

type captureResult struct {
	output    string
	truncated bool
	readErr   error
}

type primitiveContractData struct {
	Operation    output.OperationMeta `json:"operation" yaml:"operation"`
	Prechecks    []output.Check       `json:"prechecks,omitempty" yaml:"prechecks,omitempty"`
	StateBefore  interface{}          `json:"state_before,omitempty" yaml:"state_before,omitempty"`
	StateAfter   interface{}          `json:"state_after,omitempty" yaml:"state_after,omitempty"`
	NextActions  []output.NextAction  `json:"next_actions,omitempty" yaml:"next_actions,omitempty"`
	NativeOutput string               `json:"native_output,omitempty" yaml:"native_output,omitempty"`
}

type serviceActionSpec struct {
	Verb       string
	Type       string
	Parallel   string
	Idempotent bool
	Risk       string
	Confirm    string
	Cost       int
}

var systemdServiceActions = map[string]serviceActionSpec{
	"start":   {Verb: "Start", Type: "action", Parallel: "unsafe", Idempotent: true, Risk: "medium", Confirm: "none", Cost: 10000},
	"stop":    {Verb: "Stop", Type: "action", Parallel: "unsafe", Idempotent: true, Risk: "high", Confirm: "recommended", Cost: 10000},
	"restart": {Verb: "Restart", Type: "action", Parallel: "unsafe", Idempotent: false, Risk: "high", Confirm: "recommended", Cost: 30000},
	"reload":  {Verb: "Reload", Type: "action", Parallel: "restricted", Idempotent: true, Risk: "low", Confirm: "none", Cost: 1000},
	"status":  {Verb: "Show", Type: "query", Parallel: "safe", Idempotent: true, Risk: "safe", Confirm: "none", Cost: 500},
}

// newServiceActionCommand shares the identical five-action Cobra workflow
// while leaving PostgreSQL and Patroni with separate systemctl executors.
func newServiceActionCommand(module int, command, target, action string, aliases []string, example string, run func(string) error) *cobra.Command {
	spec, ok := systemdServiceActions[action]
	if !ok {
		panic("unknown systemd service action: " + action)
	}
	short := fmt.Sprintf("%s %s", spec.Verb, target)
	if action == "status" {
		short += " status"
	}
	return &cobra.Command{
		Use:         action,
		Aliases:     aliases,
		Short:       short,
		Annotations: ancsAnn(command+" "+action, spec.Type, "volatile", spec.Parallel, spec.Idempotent, spec.Risk, spec.Confirm, "root", spec.Cost),
		Example:     example,
		Args:        cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runLegacyStructured(module, command+" "+action, args, nil, func() error { return run(action) })
		},
	}
}

func ancsAnn(name, typ, volatility, parallel string, idempotent bool, risk, confirm, osUser string, cost int) map[string]string {
	return map[string]string{
		"name":       name,
		"type":       typ,
		"volatility": volatility,
		"parallel":   parallel,
		"idempotent": strconv.FormatBool(idempotent),
		"risk":       risk,
		"confirm":    confirm,
		"os_user":    osUser,
		"cost":       strconv.Itoa(cost),
	}
}

func mergeAnn(base map[string]string, extra map[string]string) map[string]string {
	if len(extra) == 0 {
		return base
	}
	for k, v := range extra {
		base[k] = v
	}
	return base
}

// runNativeOrResult selects one execution path before the operation. Native
// text streams child output and keeps its exit code. Structured commands may
// need additional queries (PID, role, backup info) to populate the result.
func runNativeOrResult[C, O any](cmd *cobra.Command, cfg C, opts O, native func(C, O) error, report func(C, O) *output.Result) error {
	if config.IsStructuredOutput() {
		return handleAuxResult(report(cfg, opts))
	}
	return runtimeCommandError(cmd, native(cfg, opts))
}

func handleAuxResult(result *output.Result) error {
	if result == nil {
		return fmt.Errorf("nil result")
	}
	if err := output.Print(result); err != nil {
		return err
	}
	if !result.Success {
		// The root already suppresses Cobra and logger diagnostics for
		// structured results. Text results also need to suppress duplicates.
		return &utils.ExitCodeError{Code: result.ExitCode(), Err: errors.New(result.Message), Silent: !config.IsStructuredOutput()}
	}
	return nil
}

func codedErrorResult[T output.StatusCoder](err error, fallback int) *output.Result {
	if err == nil {
		return nil
	}
	if cause, code := matchedStatus[T](err, fallback); code != 0 {
		return output.Fail(code, cause.Error())
	}
	return output.Fail(fallback, err.Error())
}

func wrapCodedError[T output.StatusCoder](err error, prefix string, fallback int) error {
	if err == nil {
		return nil
	}
	if _, ok := errors.AsType[*utils.ExitCodeError](err); ok {
		return err
	}
	if cause, code := matchedStatus[T](err, fallback); code != 0 {
		return &utils.ExitCodeError{Code: output.ExitCode(code), Err: cause}
	}
	if prefix == "" {
		return &utils.ExitCodeError{Code: output.ExitCode(fallback), Err: err}
	}
	return fmt.Errorf("%s: %w", prefix, err)
}

func handleCodedCommandError[T output.StatusCoder](cmd *cobra.Command, err error, fallbackPrefix string, fallbackCode int) error {
	if err == nil {
		return nil
	}
	if config.IsStructuredOutput() {
		return handleAuxResult(codedErrorResult[T](err, fallbackCode))
	}
	return runtimeCommandError(cmd, wrapCodedError[T](err, fallbackPrefix, fallbackCode))
}

// Omitted flags keep the default scope. A supplied empty value must never
// silently select a different target.
func emptySelector(cmd *cobra.Command, names []string) string {
	for _, name := range names {
		if flag := cmd.Flag(name); flag != nil && flag.Changed && strings.TrimSpace(flag.Value.String()) == "" {
			return name
		}
	}
	return ""
}

func rejectEmptySelectors(module int, names ...string) cobra.PositionalArgs {
	return func(cmd *cobra.Command, _ []string) error {
		if name := emptySelector(cmd, names); name != "" {
			return preRunParamError(module, cmd, "invalid target", "--"+name+" must not be empty")
		}
		return nil
	}
}

// Project commands validate before controller discovery. Show one synopsis
// without echoing unexpected positionals or printing the entire flag catalog.
func projectArgs(module int, count cobra.PositionalArgs, selectors ...string) cobra.PositionalArgs {
	return func(cmd *cobra.Command, args []string) error {
		if count != nil && count(cmd, args) != nil {
			return projectInputError(cmd, module, "expected "+cmd.UseLine())
		}
		if name := emptySelector(cmd, selectors); name != "" {
			return projectInputError(cmd, module, "--"+name+" must not be empty")
		}
		for _, name := range []string{"home", "inventory", "path", "dir", "from", "version"} {
			if flag := cmd.Flag(name); flag != nil && flag.Changed {
				if err := config.CheckProjectPaths(flag.Value.String()); err != nil {
					return projectInputError(cmd, module, err.Error())
				}
			}
		}
		return nil
	}
}

func projectInputError(cmd *cobra.Command, module int, message string) error {
	if err := initOutputFormat(); err != nil {
		return err
	}
	return silentRuntimeError(cmd, handleAuxResult(output.Fail(output.GenericParamError(module), message)))
}

func preRunParamError(module int, cmd *cobra.Command, message, detail string) error {
	if err := initOutputFormat(); err != nil {
		return err
	}
	applyStructuredOutputSilence(cmd)
	return runtimeCommandError(cmd, structuredParamError(module, cmd.CommandPath(), message, detail, nil, nil))
}

type pathOption struct {
	flag  string
	value *string
}

// resolveCallerPaths resolves explicit relative path flags against the caller's
// working directory before a DBSU login shell can switch cwd.
func resolveCallerPaths(paths ...pathOption) error {
	for _, path := range paths {
		if path.value == nil || *path.value == "" || filepath.IsAbs(*path.value) {
			continue
		}
		absolute, err := filepath.Abs(*path.value)
		if err != nil {
			return fmt.Errorf("resolve --%s from the caller's working directory: %w", path.flag, err)
		}
		*path.value = absolute
	}
	return nil
}

// handlePlanOutput is the single cmd-layer entry for rendering plans (M5):
// it delegates to output.RenderPlan so there is exactly one render path.
func handlePlanOutput(plan *output.Plan) error {
	if plan == nil {
		return fmt.Errorf("nil plan")
	}
	return output.RenderPlan(plan)
}

func runLegacyStructured(module int, command string, args []string, params map[string]interface{}, fn func() error) error {
	return runLegacyStructuredContract(module, command, "", args, params, nil, fn)
}

func runLegacyStructuredSensitiveWithNextActions(module int, command string, args []string, params map[string]interface{}, nextActions func() []output.NextAction, fn func() error) error {
	return runLegacyStructuredContractWithPolicy(module, command, "", args, params, nextActions, legacyStructuredPolicy{RedactCapturedOutput: true}, fn)
}

func runLegacyStructuredContract(module int, command, kind string, args []string, params map[string]interface{}, nextActions func() []output.NextAction, fn func() error) error {
	return runLegacyStructuredContractWithPolicy(module, command, kind, args, params, nextActions, legacyStructuredPolicy{}, fn)
}

func runLegacyStructuredContractWithPolicy(module int, command, kind string, args []string, params map[string]interface{}, nextActions func() []output.NextAction, policy legacyStructuredPolicy, fn func() error) error {
	if fn == nil {
		return fmt.Errorf("nil command executor for %s", command)
	}
	legacyStructuredOutputMu.Lock()
	defer legacyStructuredOutputMu.Unlock()
	if !config.IsStructuredOutput() {
		return fn()
	}

	data := &legacyCommandData{
		Kind:    kind,
		Command: command,
		Args:    append([]string(nil), args...),
		Params:  normalizeParams(params),
	}

	captured, truncated, err := captureLegacyOutputUnlocked(fn, legacyOutputCaptureLimit)
	outputText := strings.TrimSpace(ansiColorSequence.ReplaceAllString(captured, ""))
	if policy.RedactCapturedOutput {
		data.OutputRedacted = outputText != "" || truncated
	} else {
		data.CapturedOutput = outputText
		data.OutputTruncated = truncated
	}

	if err != nil {
		code := output.StatusCodeOf(err, output.GenericOpFailed(module))
		result := output.Fail(code, command+" failed").
			WithDetail(err.Error()).
			WithData(data)
		if policy.RedactCapturedOutput {
			result.Detail = "sensitive command failed; output and error details withheld"
			if hint := policy.FailureHints[code]; hint != "" {
				result.Detail = hint
			}
			data.OutputRedacted = true
		}
		return handleAuxResult(result)
	}
	data.Result = policy.Result
	result := output.OK(command+" completed", data)
	if nextActions != nil {
		result.WithNextActions(nextActions()...)
	}
	return handleAuxResult(result)
}

// highRiskTextConfirm seams utils.Confirm so tests can stub the prompt.
var highRiskTextConfirm = utils.Confirm

func requireTextHighRiskConfirmation(yes bool, warning, action string) error {
	if config.IsStructuredOutput() || yes {
		return nil
	}
	return highRiskTextConfirm(warning, action)
}

func silenceCobraOnSilentExit(cmd *cobra.Command, err error) error {
	if err != nil && utils.IsSilentExit(err) && cmd != nil {
		cmd.SilenceErrors = true
		cmd.SilenceUsage = true
	}
	return err
}

// runtimeCommandError prints one plain execution error when needed, then
// suppresses Cobra's duplicate Error, Usage, and root logger output.
func runtimeCommandError(cmd *cobra.Command, err error) error {
	if err == nil {
		return nil
	}
	if !config.IsStructuredOutput() && !utils.IsSilentExit(err) && !errors.Is(err, utils.ErrConfirmationDeclined) {
		cause := err
		if exit, ok := err.(*utils.ExitCodeError); ok && exit.Err != nil {
			cause = exit.Err
		}
		fmt.Fprintf(os.Stderr, "Error: %v\n", cause)
	}
	return silentRuntimeError(cmd, err)
}

func silentRuntimeError(cmd *cobra.Command, err error) error {
	if err == nil {
		return nil
	}
	if cmd != nil {
		cmd.SilenceErrors = true
		cmd.SilenceUsage = true
	}
	if utils.IsSilentExit(err) {
		return err
	}
	var exitErr *utils.ExitCodeError
	if errors.As(err, &exitErr) {
		return &utils.ExitCodeError{Code: exitErr.Code, Err: exitErr.Err, Silent: true}
	}
	return &utils.ExitCodeError{Code: utils.ExitCode(err), Err: err, Silent: true}
}

// wrapSilentExitSilence wraps every RunE in the command tree so a silent
// ExitCodeError (subprocess output already streamed to the terminal) also
// silences cobra's duplicate "Error: ..." line — individual RunEs never need
// to remember this. Idempotent: it runs at registration (cmd package init)
// and again in Execute() to catch subcommands attached by later init() funcs.
var (
	silentExitWrappedMu sync.Mutex
	silentExitWrapped   = map[*cobra.Command]bool{}
)

func wrapSilentExitSilence(cmd *cobra.Command) {
	for _, sub := range cmd.Commands() {
		wrapSilentExitSilence(sub)
	}
	silentExitWrappedMu.Lock()
	run := cmd.RunE
	alreadyWrapped := silentExitWrapped[cmd]
	if run != nil && !alreadyWrapped {
		silentExitWrapped[cmd] = true
		cmd.RunE = func(c *cobra.Command, args []string) error {
			return silenceCobraOnSilentExit(c, run(c, args))
		}
	}
	silentExitWrappedMu.Unlock()
}

func structuredParamError(module int, command, message, detail string, args []string, params map[string]interface{}) error {
	if !config.IsStructuredOutput() {
		return &utils.ExitCodeError{Code: output.ExitCode(output.GenericParamError(module)), Err: errors.New(detail)}
	}
	data := &legacyCommandData{
		Command: command,
		Args:    append([]string(nil), args...),
		Params:  normalizeParams(params),
	}
	return handleAuxResult(
		output.Fail(output.GenericParamError(module), message).
			WithDetail(detail).
			WithData(data),
	)
}

// requireStructuredConfirmation is the single fail-closed confirmation gate for
// structured output mode.
func requireStructuredConfirmation(spec structuredConfirmSpec) error {
	detail := "structured output mode does not prompt interactively; rerun with --yes to execute"
	actions := make([]output.NextAction, 0, 2+len(spec.ExtraActions))
	if strings.TrimSpace(spec.ExecuteCommand) == "" {
		detail = "structured output mode does not prompt interactively; mutation arguments are intentionally omitted; rerun the original invocation with --yes to execute"
		actions = append(actions, output.NextAction{
			Reason: "rerun the original invocation with --yes", Required: true,
		})
	} else {
		reason := spec.ExecuteReason
		if reason == "" {
			reason = "execute after explicit confirmation"
		}
		actions = append(actions, output.NextAction{
			Command: spec.ExecuteCommand, Reason: reason, Required: true,
		})
	}
	if spec.PlanCommand != "" {
		reason := spec.PlanReason
		if reason == "" {
			reason = "preview the operation without executing"
		}
		actions = append(actions, output.NextAction{Command: spec.PlanCommand, Reason: reason, Required: false})
		detail += " or --plan to preview"
	}
	actions = append(actions, spec.ExtraActions...)
	return structuredConfirmationError(
		spec.Code,
		spec.Message,
		detail,
		output.OperationMeta{
			Module:       spec.Module,
			Command:      spec.Command,
			Boundary:     spec.Boundary,
			Risk:         spec.Risk,
			Confirmation: "required",
			Executed:     false,
			DryRun:       false,
		},
		actions,
	)
}

// validateRestoreRequest enforces the shared preflight checks for pb restore
// and pitr: at least one recovery target, extra native arguments only after --,
// and rejection of explicitly blank --data values.
func validateRestoreRequest(cmd *cobra.Command, args []string, hasTarget bool, dataDir string, code int, missingMsg, missingDetail string, missingErr error) error {
	if !hasTarget {
		if config.IsStructuredOutput() {
			return handleAuxResult(output.Fail(code, missingMsg).WithDetail(missingDetail))
		}
		if err := cmd.Help(); err != nil {
			return err
		}
		cmd.SilenceUsage = true
		cmd.SilenceErrors = true
		if missingErr == nil {
			missingErr = fmt.Errorf("invalid or missing recovery target")
		}
		return &utils.ExitCodeError{
			Code:   output.ExitCode(code),
			Err:    missingErr,
			Silent: true,
		}
	}
	if err := rejectRestoreExtraArgsBeforeDash(cmd, args, code); err != nil {
		return err
	}
	if cmd.Flags().Changed("data") && strings.TrimSpace(dataDir) == "" {
		return restoreInvalidParamsError(code, fmt.Errorf("data directory (-D/--data) cannot be empty"))
	}
	return nil
}

// rejectRestoreExtraArgsBeforeDash rejects stray positionals before the "--"
// separator on pb restore / pitr: silently forwarding them to pgbackrest is
// how a -d/-D typo tears down a cluster before failing. Shared by pb and pitr.
func rejectRestoreExtraArgsBeforeDash(cmd *cobra.Command, args []string, code int) error {
	if len(args) == 0 {
		return nil
	}
	dashLen := -1
	if cmd != nil {
		dashLen = cmd.ArgsLenAtDash()
	}
	if dashLen == 0 {
		return nil // every positional sits after the -- separator
	}
	// dashLen > 0: stray positionals before the --; dashLen == -1: no -- at all.
	err := fmt.Errorf("extra pgBackRest restore arguments must be placed after --")
	return restoreInvalidParamsError(code, err)
}

func restoreInvalidParamsError(code int, err error) error {
	if err == nil {
		return nil
	}
	if config.IsStructuredOutput() {
		return handleAuxResult(
			output.Fail(code, "invalid restore parameters").
				WithDetail(err.Error()),
		)
	}
	return &utils.ExitCodeError{Code: output.ExitCode(code), Err: err}
}

// structuredConfirmationError emits the fail-closed refusal for a destructive
// command invoked in structured output mode without --yes/--force. Follow-up
// commands live in the typed envelope-level next_actions field (B39) so agents
// never have to parse prose; the operation metadata stays in data.
func structuredConfirmationError(code int, message, detail string, operation output.OperationMeta, nextActions []output.NextAction) error {
	return handleAuxResult(
		output.Fail(code, message).
			WithDetail(detail).
			WithData(&primitiveContractData{
				Operation: operation,
			}).
			WithNextActions(nextActions...),
	)
}

func isJSONLogOutput() bool {
	return config.OutputFormat == config.OUTPUT_JSON
}

var errInvalidLogLines = errors.New("lines must be positive")

func validateLogLines(lines int) error {
	if lines <= 0 {
		return errInvalidLogLines
	}
	return nil
}

func rejectUnsupportedLogOutputFormat(command string) error {
	switch config.OutputFormat {
	case config.OUTPUT_TEXT, config.OUTPUT_JSON:
		return nil
	case config.OUTPUT_YAML, config.OUTPUT_JSON_PRETTY:
		return fmt.Errorf("%s supports structured log output only with -o json (JSONL), use -o text or -o json", command)
	default:
		return nil
	}
}

type logMode int

const (
	logText logMode = iota
	logJSONL
	logFollow
)

// The default log command and its show/tail subcommands share one reader.
// Resolve files, users and service configuration only after selecting a valid mode.
func registerLogReader(root, show, tail *cobra.Command, module int, snapshot string, read func(logMode, string, int) error) {
	root.Flags().BoolP("follow", "f", false, "follow log output")
	tail.Flags().BoolP("follow", "f", false, "(no-op: tail always follows)")
	run := func(cmd *cobra.Command, args []string) error {
		lines, _ := cmd.Flags().GetInt("lines")
		if err := validateLogLines(lines); err != nil {
			if !config.IsStructuredOutput() {
				return runtimeCommandError(cmd, &utils.ExitCodeError{Code: output.ExitCode(output.CodeSystemInvalidArgs), Err: err})
			}
			return handleAuxResult(output.Fail(output.CodeSystemInvalidArgs, err.Error()))
		}
		file := firstArg(args)
		follow, _ := cmd.Flags().GetBool("follow")
		if cmd == tail || follow {
			if config.IsStructuredOutput() {
				params := map[string]any{"lines": lines}
				if cmd == root {
					params["follow"] = true
				}
				if module == output.MODULE_PG && cmd == tail {
					params["file"] = file
				}
				return structuredParamError(module, cmd.CommandPath(),
					"streaming log output is not supported in structured output",
					fmt.Sprintf("use '%s -n N -o json' for a structured snapshot", snapshot), args, params)
			}
			return runtimeCommandError(cmd, read(logFollow, file, lines))
		}
		if err := rejectUnsupportedLogOutputFormat(cmd.CommandPath()); err != nil {
			return handleAuxResult(output.Fail(output.CodeSystemInvalidArgs, err.Error()))
		}
		if isJSONLogOutput() {
			return read(logJSONL, file, lines)
		}
		return runtimeCommandError(cmd, read(logText, file, lines))
	}
	for _, c := range []*cobra.Command{root, show, tail} {
		if root.PersistentFlags().Lookup("lines") == nil {
			c.Flags().IntP("lines", "n", 50, "number of lines to show")
		}
		c.RunE = run
	}
}

func rejectStructuredLogGrep(cmd *cobra.Command, module int) error {
	if !config.IsStructuredOutput() {
		return nil
	}
	// A search expression can contain a literal from a sensitive log entry.
	return structuredParamError(module, cmd.CommandPath(), "log grep is not supported in structured output",
		"use VictoriaLogs for structured log filtering", nil, nil)
}

func captureLegacyOutputUnlocked(fn func() error, limit int) (captured string, truncated bool, runErr error) {
	reader, writer, err := os.Pipe()
	if err != nil {
		return "", false, fmt.Errorf("cannot isolate command output: %w", err)
	}

	oldStdout := os.Stdout
	oldStderr := os.Stderr
	oldFormat := config.OutputFormat
	oldLogrusOut := logrus.StandardLogger().Out
	// The wrapped callback runs in text mode; keep download progress out of
	// its captured diagnostics while preserving warnings and final errors.
	if config.IsStructuredOutput() {
		restoreProgress := get.SetDownloadProgressWriter(io.Discard)
		defer restoreProgress()
	}
	// Rendering legacy text inside a structured envelope must not re-enable
	// sudo prompts or terminal stdin in the wrapped operation.
	oldNonInteractive, hadNonInteractive := os.LookupEnv("PIG_NON_INTERACTIVE")
	if config.IsStructuredOutput() && oldNonInteractive == "" {
		_ = os.Setenv("PIG_NON_INTERACTIVE", "1")
	}

	os.Stdout = writer
	os.Stderr = writer
	logrus.SetOutput(writer)
	config.OutputFormat = config.OUTPUT_TEXT

	done := make(chan captureResult, 1)
	go func() {
		done <- readLimited(reader, limit)
	}()

	defer func() {
		_ = writer.Close()
		os.Stdout = oldStdout
		os.Stderr = oldStderr
		logrus.SetOutput(oldLogrusOut)
		config.OutputFormat = oldFormat
		if hadNonInteractive {
			_ = os.Setenv("PIG_NON_INTERACTIVE", oldNonInteractive)
		} else {
			_ = os.Unsetenv("PIG_NON_INTERACTIVE")
		}
		result := <-done
		_ = reader.Close()
		captured = result.output
		truncated = result.truncated
		if result.readErr != nil && runErr == nil {
			runErr = result.readErr
		}
	}()

	runErr = fn()
	return captured, truncated, runErr
}

func readLimited(r io.Reader, limit int) captureResult {
	if limit <= 0 {
		limit = legacyOutputCaptureLimit
	}
	// Keep the beginning for context and a rolling tail for the final failure.
	// Continue draining even after truncation so a verbose subprocess cannot block.
	headLimit := limit / 2
	tailLimit := limit - headLimit
	var head bytes.Buffer
	tail := make([]byte, 0, tailLimit)
	tmp := make([]byte, 4096)
	result := captureResult{}

	for {
		n, err := r.Read(tmp)
		if n > 0 {
			chunk := tmp[:n]
			if head.Len() < headLimit {
				keep := min(len(chunk), headLimit-head.Len())
				_, _ = head.Write(chunk[:keep])
				chunk = chunk[keep:]
			}
			if len(tail)+len(chunk) > tailLimit {
				result.truncated = true
				if len(chunk) >= tailLimit {
					tail = append(tail[:0], chunk[len(chunk)-tailLimit:]...)
				} else {
					drop := len(tail) + len(chunk) - tailLimit
					tail = append(tail[:copy(tail, tail[drop:])], chunk...)
				}
			} else {
				tail = append(tail, chunk...)
			}
		}
		if err != nil {
			if err != io.EOF {
				result.readErr = err
			}
			break
		}
	}

	result.output = joinLegacyOutput(head.Bytes(), tail, result.truncated)
	return result
}

func joinLegacyOutput(head, tail []byte, truncated bool) string {
	if !truncated {
		return string(head) + string(tail)
	}
	// The byte limit may split a UTF-8 rune at either edge of the omitted text.
	// Drop only those fragments; do not manufacture replacement characters.
	last := len(head) - 1
	for last >= 0 && !utf8.RuneStart(head[last]) {
		last--
	}
	if last >= 0 && !utf8.FullRune(head[last:]) {
		head = head[:last]
	}
	for len(tail) > 0 && !utf8.RuneStart(tail[0]) {
		tail = tail[1:]
	}
	return string(head) + legacyOutputTruncationMarker + string(tail)
}

func normalizeParams(params map[string]interface{}) map[string]interface{} {
	if len(params) == 0 {
		return nil
	}
	out := make(map[string]interface{}, len(params))
	for k, v := range params {
		if v == nil {
			continue
		}
		out[k] = v
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func firstArg(args []string) string {
	if len(args) == 0 {
		return ""
	}
	return args[0]
}

// matchedStatus accepts only failure codes from the command's own module.
func matchedStatus[T output.StatusCoder](err error, fallback int) (T, int) {
	coded, ok := errors.AsType[T](err)
	if ok {
		code := coded.StatusCode()
		category := code % 10000 / 100
		if code/10000 == fallback/10000 && category >= 1 && category <= output.CAT_CONFIRM/100 {
			return coded, code
		}
	}
	return coded, 0
}

type structuredConfirmSpec struct {
	Module         string
	Code           int
	Message        string
	Command        string
	Boundary       string
	Risk           string
	ExecuteCommand string
	ExecuteReason  string
	PlanCommand    string
	PlanReason     string
	ExtraActions   []output.NextAction
}

func opsGroup(module, short string) *cobra.Command {
	c := &cobra.Command{Use: module, GroupID: "modules", Short: short, Example: "  pig " + module + " list --explain -i lab.yml",
		Annotations: ancsAnn("pig "+module, "query", "stable", "safe", true, "safe", "none", "current", 50),
		Args:        commandGroupArgs, RunE: showCommandHelp,
		PersistentPreRunE: initCommandOutput}
	for _, action := range []string{"list", "status"} {
		status := action == "status"
		help := "List declared " + module + " targets without contacting hosts"
		if status {
			help = "Observe live " + module + " state and report drift and unknowns"
		}
		cmd := opsLeaf(c, action+" SEL", help, "-l all", false)
		if status {
			cmd.Flags().Duration("timeout", 10*time.Second, "maximum observation time per target")
		} else {
			cmd.Flags().Bool("explain", false, "show the matching identities on each host")
			if module == "redis" {
				cmd.Flags().String("as", "ins", "display as ins, node or cls")
			}
		}
		cmd.RunE = func(cmd *cobra.Command, args []string) error {
			r, problem := opsRequest(cmd, args)
			if problem == nil {
				problem = r.Query(cmd.Context())
			}
			return silentRuntimeError(cmd, handleAuxResult(problem))
		}
	}
	return c
}

func opsLeaf(parent *cobra.Command, use, short, example string, change bool) *cobra.Command {
	mod := parent.Name()
	action, operand, _ := strings.Cut(use, " ")
	path := "pig " + mod + " " + action
	ann := ancsAnn(path, "query", "stable", "safe", true, "safe", "none", "current", 100)
	if change {
		ann = ancsAnn(path, "action", "volatile", "unsafe", strings.HasPrefix(action, "set-"), "high", "recommended", "current", 5000)
		example += " --plan"
	}
	scope := "Provide a selector either as the argument or with -l. SEL accepts group=, ip=, globs, ~regex, union (,), intersection (,&) and exclusion (,!)."
	syntax := "[" + operand + "]"
	limitRequired := false
	switch operand {
	case "USER", "DB":
		scope = "Provide " + operand + " -l CLS. Select one PostgreSQL cluster by exact name."
		syntax, limitRequired = "<"+operand+">", true
	case "PKG...":
		scope = "Provide [PACKAGE ...] -l SEL. Omit package names to use declared node_packages."
		limitRequired = true
	default:
		if operand != "SEL" {
			scope = "Provide one exact " + operand + " either as the argument or with -l."
		}
		if change {
			ann["args."+operand+".required_unless"] = "--limit"
		}
	}
	c := &cobra.Command{Use: action + " " + syntax, Short: short, Example: "  " + path + " " + example + " -i lab.yml", Annotations: ann,
		Long: short + ".\n" + scope, Args: opsOperands}
	c.Flags().StringArrayP("limit", "l", nil, "one logical scope in the selected inventory")
	if limitRequired {
		_ = c.MarkFlagRequired("limit")
	}
	c.SetFlagErrorFunc(func(cmd *cobra.Command, _ error) error {
		return silentRuntimeError(cmd, handleAuxResult(ops.Request{Module: mod}.Invalid("invalid option or value, see "+path+" --help")))
	})
	complete := func(limit bool) func(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
		return func(cmd *cobra.Command, args []string, prefix string) ([]string, cobra.ShellCompDirective) {
			if cmd.DisableFlagParsing {
				return completeUser(cmd, args, prefix)
			}
			// Cobra probes and parses the same flag set during completion.
			limits, _ := cmd.Flags().GetStringArray("limit")
			if len(limits) == 2 && limits[0] == limits[1] {
				_ = cmd.Flags().Lookup("limit").Value.(pflag.SliceValue).Replace(limits[:1])
			}
			r, f := opsSource(cmd)
			if f != nil {
				return nil, cobra.ShellCompDirectiveNoFileComp
			}
			return r.Complete(prefix, limit), cobra.ShellCompDirectiveNoFileComp
		}
	}
	c.ValidArgsFunction = complete(false)
	_ = c.RegisterFlagCompletionFunc("limit", complete(true))
	parent.AddCommand(c)
	return c
}

// Completion must not create a config, probe the controller or run a dynamic
// inventory. Cobra parses the selected command's flags before this hook.
func loadCompletionProject(cmd *cobra.Command) bool {
	if emptySelector(cmd, []string{"home", "inventory", "path"}) != "" {
		return false
	}
	home := pigstyHome
	if cmd.Name() == "setup" && cmd.Flags().Changed("path") && !cmd.Flags().Changed("home") {
		home = cmd.Flag("path").Value.String()
	}
	return config.CheckProjectPaths(home, inventory) == nil &&
		config.InitConfigWithOptions(inventory, home, config.InitOptions{SkipEnvironment: true}) == nil
}

func opsSource(cmd *cobra.Command) (ops.Request, *output.Result) {
	r := ops.Request{Module: cmd.Parent().Name(), Action: cmd.Name()}
	flags := cmd.Flags()
	for _, key := range []string{"home", "inventory"} {
		if flags.Changed(key) && strings.TrimSpace(cmd.Flag(key).Value.String()) == "" {
			return r, r.Invalid("empty project or inventory option")
		}
	}
	if err := config.InitConfigWithOptions(inventory, pigstyHome, config.InitOptions{SkipEnvironment: true}); err != nil {
		return r, output.Fail(output.CodeSystemConfigInvalid, "cannot resolve Pigsty configuration")
	}
	r.Home, r.File = config.PigstyHome, config.PigstyConfig
	if flags.Changed("output") {
		r.Format = config.OutputFormat
	}
	limits, _ := flags.GetStringArray("limit")
	if len(limits) > 1 || len(limits) == 1 && strings.TrimSpace(limits[0]) == "" {
		return r, r.Invalid("supply one non-empty -l scope")
	}
	if len(limits) == 1 {
		r.Selector = limits[0]
	}
	return r, nil
}

func opsRequest(cmd *cobra.Command, args []string) (ops.Request, *output.Result) {
	r, problem := opsSource(cmd)
	if problem != nil {
		return r, problem
	}
	f := cmd.Flags()
	// Cobra has validated the operands, including add-user's sanitized flags.
	switch {
	case strings.HasSuffix(r.Action, "-user") || strings.HasSuffix(r.Action, "-db"):
		r.Name = args[0]
	case r.Action == "add-pkg":
		r.Packages = args
	case len(args) == 1:
		r.Selector = args[0]
	}
	r.Explain, _ = f.GetBool("explain")
	r.As, _ = f.GetString("as")
	if f.Changed("as") && r.As == "" {
		return r, r.Invalid("use --as cls, node or ins")
	}
	r.Timeout, _ = f.GetDuration("timeout")
	return r, nil
}

var opsProgressModes = []string{"auto", "tui", "plain"}

func opsChange(group *cobra.Command, use, short, example string) *cobra.Command {
	c := opsLeaf(group, use, short, example, true)
	f := c.Flags()
	f.Bool("plan", false, "preview the exact scope, steps, risks and checks offline")
	f.BoolP("yes", "y", false, "confirm this operation, including any data loss")
	f.IntP("forks", "f", 0, "positive Ansible fork count (serial operations require 1)")
	f.CountP("quiet", "q", "reduce output: milestones, recap, errors only")
	f.CountP("verbose", "v", "increase detail: commands and events, checks, task trace, timing and working directory")
	f.String("progress", "auto", "progress display: auto, tui, plain")
	_ = c.RegisterFlagCompletionFunc("progress", cobra.FixedCompletions(opsProgressModes, cobra.ShellCompDirectiveNoFileComp))
	c.Long += `

Use --plan for an offline preview. During execution the tag table tracks
the active task, hosts and final verification. Use --progress=plain for
one line per phase, or add -v to see individual events.
  -q / -qq / -qqq   Milestones, recap, errors only
  -v                Show the playbook command and host events
  -vv               Include preflight and verification commands
  -vvv              Stream safe task events with loop counts and elapsed time
  -vvvv             Include timestamps, pending hosts and working directory
Raw output, credentials and task bodies stay private at every level.`
	c.Example += "\n  pig " + c.CommandPath() + " " + example + " -i lab.yml --plan -vv"
	if ops.RequiresConfirmation(group.Name(), c.Name()) {
		c.Annotations["confirm"] = "required"
	}
	c.RunE = runOpsChange
	return c
}

func opsDisplay(cmd *cobra.Command, r *ops.Request) error {
	f := cmd.Flags()
	quiet, _ := f.GetCount("quiet")
	verbose, _ := f.GetCount("verbose")
	r.Progress, _ = f.GetString("progress")
	if quiet < 0 || quiet > 3 || verbose < 0 || verbose > 4 || quiet > 0 && verbose > 0 {
		return silentRuntimeError(cmd, handleAuxResult(r.Invalid("use up to three -q or four -v flags, without mixing them")))
	}
	r.Verbosity = verbose - quiet
	if r.Progress != "auto" && r.Progress != "plain" && r.Progress != "tui" {
		return silentRuntimeError(cmd, handleAuxResult(r.Invalid("use --progress=auto, tui or plain, raw output is not available for module operations")))
	}
	if !config.IsStructuredOutput() {
		r.Display = cmd.ErrOrStderr()
	}
	return nil
}

func runOpsChange(cmd *cobra.Command, args []string) error {
	f := cmd.Flags()
	if cmd.DisableFlagParsing {
		if help, _ := f.GetBool("help"); help {
			return cmd.Help()
		}
		args = f.Args()
	}
	r, problem := opsRequest(cmd, args)
	if problem != nil {
		return silentRuntimeError(cmd, handleAuxResult(problem))
	}
	flag := func(k string) bool { v, _ := f.GetBool(k); return v }
	r.Yes, r.Plan, r.Offline = flag("yes"), flag("plan"), flag("no-apply")
	if err := opsDisplay(cmd, &r); err != nil {
		return err
	}
	r.WithNode, r.KeepData, r.KeepBackup, r.Uninstall = flag("with-node"), flag("keep-data"), flag("keep-backup"), flag("uninstall")
	r.Forks, _ = f.GetInt("forks")
	r.Only, _ = f.GetString("only")
	if f.Changed("forks") && r.Forks <= 0 || f.Changed("only") && r.Only == "" {
		return silentRuntimeError(cmd, handleAuxResult(r.Invalid("use a positive --forks and non-empty --only")))
	}
	if f.Changed("modules") {
		r.Modules = strings.Split(f.Lookup("modules").Value.String(), ",")
	}
	r.Fields = map[string]any{}
	f.Visit(func(fl *pflag.Flag) {
		k := strings.ReplaceAll(fl.Name, "-", "_")
		switch k {
		case "roles", "extensions":
			r.Fields[k] = strings.Split(fl.Value.String(), ",")
		case "expire_in", "connlimit":
			r.Fields[k], _ = f.GetInt(fl.Name)
		case "pgbouncer", "login", "createdb", "createrole", "inherit":
			r.Fields[k] = flag(fl.Name)
		case "owner", "encoding", "locale", "template", "comment", "expire_at":
			r.Fields[k] = fl.Value.String()
		}
	})
	r.Password, _ = cmd.Context().Value(userPasswordKey{}).(ops.Password)
	r.Password.Plaintext, r.Password.SCRAM = flag("plaintext"), flag("scram")
	opsConfirmation(cmd, &r)
	plan, result := r.Run(cmd.Context())
	if plan != nil {
		return handlePlanOutput(plan)
	}
	if result.Success && !config.IsStructuredOutput() && r.Verbosity == -3 {
		return nil
	}
	err := handleAuxResult(result)
	if r.Display != nil {
		for _, next := range result.NextActions {
			fmt.Fprintln(r.Display, "  "+next.Reason)
			if next.Command != "" {
				fmt.Fprintln(r.Display, "  $ "+next.Command)
			}
		}
	}
	return silentRuntimeError(cmd, err)
}

func opsConfirmation(cmd *cobra.Command, r *ops.Request) {
	if !config.IsStructuredOutput() && os.Getenv("PIG_NON_INTERACTIVE") == "" && term.IsTerminal(int(os.Stdin.Fd())) && r.Password.Source != "stdin" {
		r.Confirm = func(plan string) bool { return requireTextHighRiskConfirmation(false, plan, cmd.CommandPath()) == nil }
	}
	if r.Password.Source == "argument" {
		fmt.Fprintln(cmd.ErrOrStderr(), "Warning: command-line passwords may appear in shell history and process listings")
	}
	if r.Password.Source != "" && !r.Plan && r.Verbosity > -3 {
		mode := "SCRAM-SHA-256 verifier"
		if r.Password.Plaintext {
			mode = "plaintext password"
		}
		fmt.Fprintln(cmd.ErrOrStderr(), "Inventory storage: "+mode)
	}
}

func opsOperands(cmd *cobra.Command, args []string) error {
	f := cmd.Flags()
	action := cmd.Name()
	n := len(args)
	scope := f.Changed("limit")
	valid := n <= 1 && (!scope || n == 0)
	switch {
	case strings.HasSuffix(action, "-user") || strings.HasSuffix(action, "-db"):
		valid = n == 1 && scope
	case action == "add-pkg":
		valid = scope
	case action != "list" && action != "status":
		valid = valid && (scope || n == 1)
	}
	if valid && f.ArgsLenAtDash() < 0 && (n == 0 || strings.TrimSpace(args[0]) != "") {
		return nil
	}
	return silentRuntimeError(cmd, handleAuxResult(ops.Request{Module: cmd.Parent().Name()}.Invalid("expected "+cmd.UseLine()+", use one explicit scope")))
}
