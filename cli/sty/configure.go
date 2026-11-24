package sty

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"pig/cli/ext"
	"pig/cli/get"
	"pig/internal/config"
	"pig/internal/output"
	"pig/internal/utils"
	"pig/inventory"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	defaultConfigureOutput = "pigsty.yml"
	defaultTemplateMode    = "meta"
	defaultPrimaryIP       = "10.10.10.10"
	// DefaultConfigureDomain is the domain placeholder used by Pigsty templates.
	DefaultConfigureDomain = "i.pigsty"
	// MaxConfigureIPs is the number of sequential template IP placeholders.
	MaxConfigureIPs     = 10
	defaultNoProxy      = "localhost,127.0.0.1,10.0.0.0/8,192.168.0.0/16,*.pigsty,*.aliyun.com,mirrors.*,mirror.*,*.tsinghua.edu.cn"
	defaultCheckTimeout = 3 * time.Second
)

var (
	lookPathFn                      = exec.LookPath
	runCommandFn                    = runCommandWithTimeout
	currentUserFn                   = detectCurrentUser
	shellOutputFn                   = utils.ShellOutput
	regionDetectFn                  = detectRegionFromNetworkCondition
	inReader              io.Reader = os.Stdin
	errWriter             io.Writer = os.Stderr
	progressWriter        io.Writer = os.Stdout
	goosFn                          = detectedGOOS
	goarchFn                        = detectedGOARCH
	networkInterfacesFn             = net.Interfaces
	interfaceAddrsFn                = func(iface net.Interface) ([]net.Addr, error) { return iface.Addrs() }
	localIPv4CandidatesFn           = localIPv4Candidates

	networkConditionFn = get.NetworkCondition
	internetAccessFn   = func() bool { return get.InternetAccess }
	networkSourceFn    = func() string { return get.Source }
	networkRegionFn    = func() string { return get.Region }
)

// ConfigureOptions contains native configure options.
type ConfigureOptions struct {
	PigstyHome string
	Mode       string
	PrimaryIP  string
	Domain     string
	PGVersion  string
	Region     string
	SSHPort    string
	OutputFile string

	Skip           bool
	UseProxy       bool
	NonInteractive bool
	Generate       bool

	// Optional test hooks. 0 means runtime detection.
	CPUCount         int
	LocaleAvailable  *bool
	DisablePreflight bool
}

const ConfigureKind = "pig.sty.configure/v1"

// ConfigureData is structured output for native configure execution.
type ConfigureData struct {
	Kind                string                   `json:"kind" yaml:"kind"`
	Mode                string                   `json:"mode" yaml:"mode"`
	TemplatePath        string                   `json:"template_path" yaml:"template_path"`
	OutputPath          string                   `json:"output_path" yaml:"output_path"`
	Region              string                   `json:"region" yaml:"region"`
	PrimaryIP           string                   `json:"primary_ip" yaml:"primary_ip"`
	PrimaryIPs          []string                 `json:"primary_ips,omitempty" yaml:"primary_ips,omitempty"`
	IPReplacements      []ConfigureIPReplacement `json:"ip_replacements,omitempty" yaml:"ip_replacements,omitempty"`
	DiscardedIPs        []string                 `json:"discarded_ips,omitempty" yaml:"discarded_ips,omitempty"`
	Domain              string                   `json:"domain,omitempty" yaml:"domain,omitempty"`
	SSHPort             string                   `json:"ssh_port,omitempty" yaml:"ssh_port,omitempty"`
	PGVersion           string                   `json:"pg_version,omitempty" yaml:"pg_version,omitempty"` // requested version, retained for compatibility
	EffectivePGVersion  string                   `json:"effective_pg_version,omitempty" yaml:"effective_pg_version,omitempty"`
	Native              bool                     `json:"native" yaml:"native"`
	GeneratedSecrets    []string                 `json:"generated_secrets,omitempty" yaml:"generated_secrets,omitempty"`
	Warnings            []string                 `json:"warnings,omitempty" yaml:"warnings,omitempty"`
	preludePrinted      bool
	defaultOutputPath   string
	activeInventoryPath string
}

// ConfigureIPReplacement records one template placeholder that consumed a
// user-provided IP address.
type ConfigureIPReplacement struct {
	From string `json:"from" yaml:"from"`
	To   string `json:"to" yaml:"to"`
}

const (
	configureANSIReset   = "\033[0m"
	configureANSIRed     = "\033[0;31m"
	configureANSIGreen   = "\033[0;32m"
	configureANSIYellow  = "\033[0;33m"
	configureANSIBlue    = "\033[0;34m"
	configureANSIMagenta = "\033[0;35m"
	configureANSICyan    = "\033[0;36m"
)

type configureTextStyle struct {
	color bool
}

func (s configureTextStyle) paint(colorCode, text string) string {
	if !s.color {
		return text
	}
	return colorCode + text + configureANSIReset
}

func (s configureTextStyle) ok(msg string) string {
	if !s.color {
		return "[ OK ] " + msg
	}
	return "[" + s.paint(configureANSIGreen, " OK ") + "] " + s.paint(configureANSIGreen, msg)
}

func (s configureTextStyle) warn(msg string) string {
	if !s.color {
		return "[WARN] " + msg
	}
	return "[" + s.paint(configureANSIYellow, "WARN") + "] " + s.paint(configureANSIYellow, msg)
}

func (s configureTextStyle) fail(msg string) string {
	if !s.color {
		return "[FAIL] " + msg
	}
	return "[" + s.paint(configureANSIRed, "FAIL") + "] " + s.paint(configureANSIRed, msg)
}

func (s configureTextStyle) hint(msg string) string {
	return s.paint(configureANSIBlue, msg)
}

func (s configureTextStyle) inputPrompt(msg string) string {
	if !s.color {
		return "[ IN ] " + msg + "\n=> "
	}
	return "[" + s.paint(configureANSIMagenta, " IN ") + "] " +
		configureANSIMagenta + msg + "\n=> " + configureANSIReset
}

func formatConfigureKV(key, value string) string {
	return fmt.Sprintf("%-10s = %s", key, value)
}

func configurePreludeLines(style configureTextStyle, d *ConfigureData) []string {
	lines := []string{
		style.hint(fmt.Sprintf("configure pigsty %s begin", config.PigstyVersion)),
		style.ok(formatConfigureKV("mode", d.Mode)),
		style.ok(formatConfigureKV("template", d.TemplatePath)),
		style.ok(formatConfigureKV("output", d.OutputPath)),
		style.ok(formatConfigureKV("region", d.Region)),
	}
	if d.Domain != "" && d.Domain != DefaultConfigureDomain {
		lines = append(lines, style.ok(formatConfigureKV("domain", d.Domain)))
	}
	if pgVersion := configurePGVersion(d); pgVersion != "" {
		lines = append(lines, style.ok(formatConfigureKV("pg_version", pgVersion)))
	}
	if d.SSHPort != "" {
		lines = append(lines, style.ok(formatConfigureKV("ssh_port", d.SSHPort)))
	}
	return lines
}

func configurePGVersion(d *ConfigureData) string {
	if d == nil {
		return ""
	}
	if version := strings.TrimSpace(d.EffectivePGVersion); version != "" {
		return version
	}
	return strings.TrimSpace(d.PGVersion)
}

func configureIPReplacementLines(style configureTextStyle, replacements []ConfigureIPReplacement) []string {
	if len(replacements) == 0 {
		return nil
	}
	fromWidth := 0
	for _, replacement := range replacements {
		fromWidth = max(fromWidth, len(replacement.From))
	}
	lines := []string{style.ok("Replace IP placeholder:")}
	for _, replacement := range replacements {
		from := fmt.Sprintf("%-*s", fromWidth, replacement.From)
		lines = append(lines, "    "+style.paint(configureANSICyan, from)+"  ->  "+style.paint(configureANSIGreen, replacement.To))
	}
	return lines
}

// Text renders ConfigureData in text output mode.
func (d *ConfigureData) Text() string {
	if d == nil {
		return ""
	}

	style := configureTextStyle{color: output.IsColorEnabled()}
	lines := make([]string, 0, 16+len(d.Warnings))

	if !d.preludePrinted {
		lines = append(lines, configurePreludeLines(style, d)...)
	}
	if len(d.PrimaryIPs) > 1 {
		lines = append(lines, configureIPReplacementLines(style, d.IPReplacements)...)
	} else {
		lines = append(lines, style.ok(formatConfigureKV("primary_ip", d.PrimaryIP)))
	}
	if len(d.GeneratedSecrets) > 0 {
		lines = append(lines, style.ok(formatConfigureKV("passwords", fmt.Sprintf("%d generated", len(d.GeneratedSecrets)))))
	}
	if len(d.Warnings) > 0 {
		for _, w := range d.Warnings {
			if warning := strings.TrimSpace(w); warning != "" {
				lines = append(lines, style.warn(warning))
			}
		}
	}
	lines = append(lines, style.warn("don't forget to check it and change passwords!"))
	if d.OutputPath == "" {
		lines = append(lines, style.fail("output path is empty"))
	} else {
		inventoryArgs := []string{"pig", "inv", "edit"}
		deployArgs := []string{"pig", "sty", "deploy"}
		customOutput := filepath.Base(d.OutputPath) != defaultConfigureOutput
		if d.defaultOutputPath != "" {
			customOutput = filepath.Clean(d.OutputPath) != filepath.Clean(d.defaultOutputPath)
		}
		if !customOutput && d.activeInventoryPath != "" {
			customOutput = filepath.Clean(d.OutputPath) != filepath.Clean(d.activeInventoryPath)
		}
		if customOutput {
			inventoryArgs = append(inventoryArgs, "-i", d.OutputPath)
			deployArgs = append(deployArgs, "-i", d.OutputPath)
		}
		inventoryCommand := utils.ShellQuoteArgs(inventoryArgs)
		deployCommand := utils.ShellQuoteArgs(deployArgs)
		commandWidth := max(18, len(inventoryCommand), len(deployCommand))
		lines = append(lines, style.hint("proceed with:"))
		lines = append(lines, style.hint(fmt.Sprintf("    %-*s # adjust config inventory", commandWidth, inventoryCommand)))
		lines = append(lines, style.hint(fmt.Sprintf("    %-*s # deploy everything", commandWidth, deployCommand)))
	}
	return strings.Join(lines, "\n")
}

// ConfigureNative generates pigsty config with native Go implementation.
func ConfigureNative(opts ConfigureOptions) *output.Result {
	home := strings.TrimSpace(opts.PigstyHome)
	if home == "" {
		return output.Fail(output.CodeStyConfigureInvalidArgs, "pigsty home is required")
	}

	mode, templatePath, err := resolveTemplatePath(home, opts.Mode)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return output.Fail(output.CodeStyConfigureTemplateNotFound, err.Error())
		}
		return output.Fail(output.CodeStyConfigureInvalidArgs, err.Error())
	}

	pgVer, err := validatePGVersion(opts.PGVersion)
	if err != nil {
		return output.Fail(output.CodeStyConfigureInvalidArgs, err.Error())
	}
	templateBytes, err := os.ReadFile(templatePath)
	if err != nil {
		return output.Fail(output.CodeStyConfigureFailed, fmt.Sprintf("failed to read template: %v", err))
	}
	previewPGVersion, err := previewEffectivePGVersion(string(templateBytes), mode, pgVer)
	if err != nil {
		return output.Fail(output.CodeStyConfigureFailed, err.Error())
	}

	region := strings.TrimSpace(strings.ToLower(opts.Region))
	if region == "" {
		region = detectRegion()
	}

	domain, err := normalizeConfigureDomain(opts.Domain)
	if err != nil {
		return output.Fail(output.CodeStyConfigureInvalidArgs, err.Error())
	}

	outputPath := resolveOutputPath(home, opts.OutputFile)
	sameFile, err := configurePathsSameFile(templatePath, outputPath)
	if err != nil {
		return output.Fail(output.CodeStyConfigureWriteFailed, fmt.Sprintf("failed to inspect output path: %v", err))
	}
	if sameFile {
		return output.Fail(output.CodeStyConfigureInvalidArgs,
			fmt.Sprintf("output file %s must not overwrite its source template %s", outputPath, templatePath))
	}
	prelude := &ConfigureData{
		Mode:               mode,
		TemplatePath:       templatePath,
		OutputPath:         outputPath,
		Region:             region,
		Domain:             domain,
		SSHPort:            strings.TrimSpace(opts.SSHPort),
		PGVersion:          strings.TrimSpace(opts.PGVersion),
		EffectivePGVersion: formatOptionalPGVersion(previewPGVersion),
	}
	preludePrinted := false
	beforePrompt := configurePreludePrinter(prelude, &preludePrinted)

	primaryIPs, warnings, err := resolvePrimaryIPs(opts, mode, beforePrompt)
	if err != nil {
		return output.Fail(output.CodeStyConfigureInvalidArgs, err.Error())
	}
	if err := validateConfigureIPReplacementPlan(string(templateBytes), mode, primaryIPs); err != nil {
		return output.Fail(output.CodeStyConfigureInvalidArgs, err.Error())
	}
	primaryIP := primaryIPs[0]
	preflightWarnings, err := runPreflightChecks(opts, mode, primaryIP)
	if err != nil {
		return output.Fail(output.CodeStyConfigureFailed, err.Error())
	}
	warnings = append(warnings, preflightWarnings...)

	if warning := configureBetaWarning(home, mode, pgVer); warning != "" {
		warnings = append(warnings, warning)
	}

	cpuCount := configureCPUCount(opts.CPUCount)
	localeAvailable := detectLocaleAvailable(opts.LocaleAvailable)
	proxy := buildProxyEnv(opts.UseProxy)

	mutationResult, err := mutateTemplateDocument(string(templateBytes), mutationOptions{
		Mode:             mode,
		PrimaryIP:        primaryIP,
		PrimaryIPs:       primaryIPs,
		Domain:           domain,
		Region:           region,
		PGVersion:        pgVer,
		Proxy:            proxy,
		CPUCount:         cpuCount,
		LocaleAvailable:  localeAvailable,
		GeneratePassword: opts.Generate,
	})
	if err != nil {
		return output.Fail(output.CodeStyConfigureFailed, err.Error())
	}
	warnings = append(warnings, mutationResult.Warnings...)
	effectivePG := mutationResult.EffectivePGVersion
	if effectivePG == 0 {
		effectivePG = pgVer
	}
	if warning := configureOSPGWarning(effectivePG); warning != "" {
		warnings = append(warnings, warning)
	}
	candidate := mutationResult.Document
	validationWarnings, failure := validateConfigureCandidate(candidate, opts.DisablePreflight)
	if failure != nil {
		return failure
	}
	warnings = append(warnings, validationWarnings...)

	if err := utils.PutFileMode(outputPath, candidate.Bytes(), 0600); err != nil {
		return output.Fail(output.CodeStyConfigureWriteFailed, fmt.Sprintf("failed to write output: %v", err))
	}

	data := newConfigureData(configureDataInput{
		opts: opts, home: home, mode: mode, templatePath: templatePath, outputPath: outputPath,
		region: region, domain: domain, primaryIPs: primaryIPs, mutation: mutationResult,
		warnings: warnings, preludePrinted: preludePrinted,
	})
	return output.OK(configureSuccessMessage(home, outputPath), data)
}

func configurePreludePrinter(prelude *ConfigureData, printed *bool) func() {
	return func() {
		if config.IsStructuredOutput() || *printed || progressWriter == nil {
			return
		}
		style := configureTextStyle{color: output.IsColorEnabled()}
		fmt.Fprintln(progressWriter, strings.Join(configurePreludeLines(style, prelude), "\n"))
		*printed = true
	}
}

type configureDataInput struct {
	opts                                 ConfigureOptions
	home, mode, templatePath, outputPath string
	region, domain                       string
	primaryIPs                           []string
	mutation                             *templateMutationResult
	warnings                             []string
	preludePrinted                       bool
}

func newConfigureData(input configureDataInput) *ConfigureData {
	var reportedPrimaryIPs []string
	if len(input.primaryIPs) > 1 {
		reportedPrimaryIPs = input.primaryIPs
	}
	reportedDomain := ""
	if input.domain != DefaultConfigureDomain {
		reportedDomain = input.domain
	}
	defaultOutputPath := filepath.Join(input.home, defaultConfigureOutput)
	activeInventoryPath := strings.TrimSpace(config.PigstyConfig)
	if activeInventoryPath == "" {
		activeInventoryPath = defaultOutputPath
	}
	return &ConfigureData{
		Kind: ConfigureKind, Mode: input.mode, TemplatePath: input.templatePath, OutputPath: input.outputPath, Region: input.region,
		PrimaryIP: input.primaryIPs[0], PrimaryIPs: reportedPrimaryIPs,
		IPReplacements: input.mutation.IPReplacements, DiscardedIPs: input.mutation.DiscardedIPs,
		Domain: reportedDomain, SSHPort: strings.TrimSpace(input.opts.SSHPort), PGVersion: strings.TrimSpace(input.opts.PGVersion),
		EffectivePGVersion: formatOptionalPGVersion(input.mutation.EffectivePGVersion), Native: true,
		GeneratedSecrets: input.mutation.Generated, Warnings: input.warnings, preludePrinted: input.preludePrinted,
		defaultOutputPath: defaultOutputPath, activeInventoryPath: activeInventoryPath,
	}
}

func configureSuccessMessage(home, outputPath string) string {
	if outputPath == filepath.Join(home, defaultConfigureOutput) {
		return "pigsty configured"
	}
	return fmt.Sprintf("pigsty configured @ %s", outputPath)
}

func configureBetaWarning(home, mode string, pgVersion int) string {
	if !ext.IsBetaPGMajor(pgVersion) {
		return ""
	}
	betaMode := fmt.Sprintf("pg%d", pgVersion)
	if mode == betaMode {
		return ""
	}
	if _, err := os.Stat(filepath.Join(home, "conf", betaMode+".yml")); err == nil {
		return fmt.Sprintf("PG%d is a beta major, consider the dedicated template: pig sty conf -c %s", pgVersion, betaMode)
	}
	return fmt.Sprintf("PG%d is a beta major, template conf/%s.yml is not tuned for it", pgVersion, mode)
}

func configureOSPGWarning(pgVersion int) string {
	if pgVersion <= 0 || goosFn() != "linux" {
		return ""
	}
	osCode := strings.TrimSpace(config.OSCode)
	if osCode == "" || ext.SupportsOSPG(osCode, pgVersion) {
		return ""
	}
	return fmt.Sprintf("PostgreSQL %d packages are not available on local OS %s (supported: %s); ignore this warning if configuring remote targets on another OS",
		pgVersion, osCode, ext.PostgresInstallableVersionStringForOS(osCode))
}

func configureCPUCount(requested int) int {
	if requested > 0 {
		return requested
	}
	if config.NodeCPUCount > 0 {
		return config.NodeCPUCount
	}
	return runtime.NumCPU()
}

func validateConfigureCandidate(candidate *inventory.Document, disableExternal bool) ([]string, *output.Result) {
	diagnostics := candidate.Validate()
	if inventory.HasErrors(diagnostics) {
		return nil, output.Fail(output.CodeStyConfigureFailed, formatInventoryDiagnostics("rendered inventory is invalid", diagnostics))
	}
	var warnings []string
	for _, diagnostic := range diagnostics {
		if diagnostic.Severity == inventory.SeverityWarning {
			warnings = append(warnings, fmt.Sprintf("%s at %s: %s", diagnostic.Code, diagnostic.Path.String(), diagnostic.Message))
		}
	}
	ansibleInventory, err := exec.LookPath("ansible-inventory")
	if err != nil {
		if !disableExternal {
			warnings = append(warnings, "ansible-inventory not found, external inventory validation skipped")
		}
		return warnings, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	externalDiagnostics := inventory.ValidateWithAnsible(ctx, ansibleInventory, candidate)
	cancel()
	if inventory.HasErrors(externalDiagnostics) {
		return nil, output.Fail(output.CodeStyConfigureFailed, formatInventoryDiagnostics("ansible-inventory rejected rendered inventory", externalDiagnostics))
	}
	return warnings, nil
}

func normalizeConfigureMode(mode string) (string, error) {
	mode = strings.TrimSpace(strings.ReplaceAll(mode, "\\", "/"))
	if mode == "" {
		return defaultTemplateMode, nil
	}
	// Reject traversal before cleaning or stripping the optional conf/ prefix.
	if filepath.IsAbs(mode) || slices.Contains(strings.Split(mode, "/"), "..") {
		return "", fmt.Errorf("invalid conf mode: %s", mode)
	}
	clean := filepath.ToSlash(filepath.Clean(mode))
	if clean == "." || clean == "" {
		return defaultTemplateMode, nil
	}
	clean = strings.TrimSuffix(strings.TrimPrefix(clean, "conf/"), ".yml")
	if clean == "" {
		return "", fmt.Errorf("invalid conf mode: %s", mode)
	}
	for _, r := range clean {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' || r == '/' {
			continue
		}
		return "", fmt.Errorf("invalid conf mode: %s", mode)
	}
	return clean, nil
}

// resolveTemplatePath returns the canonical mode as well as its path, so build
// preflight and version-pinning rules do not depend on how the mode was spelled.
func resolveTemplatePath(home, requestedMode string) (string, string, error) {
	mode, err := normalizeConfigureMode(requestedMode)
	if err != nil {
		return "", "", err
	}
	confDir, err := filepath.Abs(filepath.Join(home, "conf"))
	if err != nil {
		return "", "", err
	}
	candidates := []string{mode}
	if !strings.Contains(mode, "/") {
		for _, group := range []string{"ha", "fork", "app", "demo", "build"} {
			candidates = append(candidates, group+"/"+mode)
		}
	}
	for _, candidate := range candidates {
		target := filepath.Join(confDir, filepath.FromSlash(candidate)+".yml")
		info, err := os.Stat(target)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", "", fmt.Errorf("failed to inspect template conf/%s.yml: %w", candidate, err)
		}
		if info.Mode().IsRegular() {
			return candidate, target, nil
		}
	}
	return "", "", fmt.Errorf("template not found for conf mode %q: %w", mode, os.ErrNotExist)
}

func validatePGVersion(ver string) (int, error) {
	ver = strings.TrimSpace(ver)
	if ver == "" {
		return 0, nil
	}
	v, err := strconv.Atoi(ver)
	if err != nil {
		return 0, fmt.Errorf("invalid pg major version: %s", ver)
	}
	if !ext.IsInstallablePGMajor(v) {
		return 0, fmt.Errorf("invalid pg major version: %s (valid: %s)", ver, ext.PostgresInstallableVersionString())
	}
	return v, nil
}

func previewEffectivePGVersion(content, mode string, requested int) (int, error) {
	doc, err := inventory.Parse(mode+".yml", []byte(content))
	if err != nil {
		return 0, fmt.Errorf("failed to parse inventory template: %w", err)
	}
	templateVersion := configureTemplatePGVersion(doc.Mutate().AllVars(), mode)
	return chooseEffectivePGVersion(mode, requested, templateVersion), nil
}

func resolvePrimaryIPs(opts ConfigureOptions, mode string, beforePrompt func()) ([]string, []string, error) {
	var warnings []string
	style := configureTextStyle{color: output.IsColorEnabled()}
	if opts.Skip && strings.TrimSpace(opts.PrimaryIP) != "" {
		return nil, warnings, errors.New("--skip and --ip are mutually exclusive")
	}
	if strings.HasPrefix(mode, "build/") {
		warnings = append(warnings, "primary_ip replacement skipped for build/* templates")
		return []string{defaultPrimaryIP}, warnings, nil
	}
	if opts.Skip {
		return []string{defaultPrimaryIP}, warnings, nil
	}

	if strings.TrimSpace(opts.PrimaryIP) != "" {
		primaryIPs, err := parsePrimaryIPs(opts.PrimaryIP)
		if err != nil {
			return nil, warnings, err
		}
		return primaryIPs, warnings, nil
	}

	if goosFn() == "darwin" {
		warnings = append(warnings, "macOS detected, fallback to placeholder primary_ip")
		return []string{defaultPrimaryIP}, warnings, nil
	}

	candidates := localIPv4CandidatesFn()
	switch len(candidates) {
	case 0:
		warnings = append(warnings, "failed to probe local IPv4, fallback to placeholder primary_ip")
		return []string{defaultPrimaryIP}, warnings, nil
	case 1:
		return []string{candidates[0].IP}, warnings, nil
	}

	structured := config.IsStructuredOutput()
	for _, candidate := range candidates {
		if candidate.IP != defaultPrimaryIP {
			continue
		}
		if !structured {
			if beforePrompt != nil {
				beforePrompt()
			}
			printLocalIPv4Candidates(errWriter, candidates, style)
			fmt.Fprintln(errWriter, style.ok(formatConfigureKV("primary_ip", defaultPrimaryIP+" (from demo)")))
		}
		return []string{defaultPrimaryIP}, warnings, nil
	}

	nonInteractive := opts.NonInteractive || structured || strings.TrimSpace(os.Getenv("PIG_NON_INTERACTIVE")) != ""
	if nonInteractive {
		if !structured {
			if beforePrompt != nil {
				beforePrompt()
			}
			printLocalIPv4Candidates(errWriter, candidates, style)
		}
		return nil, warnings, fmt.Errorf("multiple IP candidates found, specify --ip in non-interactive mode")
	}

	if beforePrompt != nil {
		beforePrompt()
	}
	printLocalIPv4Candidates(errWriter, candidates, style)

	fmt.Fprint(errWriter, style.inputPrompt(fmt.Sprintf("INPUT primary_ip candidate number [1-%d] or IPv4 address:", len(candidates))))
	var input string
	if _, err := fmt.Fscanln(inReader, &input); err != nil {
		if errors.Is(err, io.EOF) {
			// Piped or closed stdin: report the same actionable guidance as
			// the non-interactive branch instead of a bare EOF read error.
			return nil, warnings, fmt.Errorf("multiple IP candidates found, specify --ip in non-interactive mode")
		}
		return nil, warnings, fmt.Errorf("failed to read primary ip: %w", err)
	}
	selected, err := selectPrimaryIP(input, candidates)
	if err != nil {
		return nil, warnings, err
	}
	return []string{selected}, warnings, nil
}

func parsePrimaryIPs(raw string) ([]string, error) {
	parts := strings.Split(strings.TrimSpace(raw), ",")
	if len(parts) > MaxConfigureIPs {
		return nil, fmt.Errorf("--ip accepts at most %d comma-separated IPv4 addresses", MaxConfigureIPs)
	}
	primaryIPs := make([]string, 0, len(parts))
	seen := make(map[string]struct{}, len(parts))
	for index, part := range parts {
		ip := strings.TrimSpace(part)
		if ip == "" {
			return nil, fmt.Errorf("invalid primary ip at position %d: empty value", index+1)
		}
		parsed := net.ParseIP(ip)
		if parsed == nil || parsed.To4() == nil {
			return nil, fmt.Errorf("invalid primary ip at position %d: %s", index+1, ip)
		}
		normalized := parsed.To4().String()
		if _, exists := seen[normalized]; exists {
			return nil, fmt.Errorf("duplicate primary ip at position %d: %s", index+1, normalized)
		}
		seen[normalized] = struct{}{}
		primaryIPs = append(primaryIPs, normalized)
	}
	return primaryIPs, nil
}

func normalizeConfigureDomain(domain string) (string, error) {
	domain = strings.TrimSpace(domain)
	if domain == "" {
		return DefaultConfigureDomain, nil
	}
	if len(domain) > 253 {
		return "", fmt.Errorf("invalid domain: %s", domain)
	}
	for _, label := range strings.Split(domain, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return "", fmt.Errorf("invalid domain: %s", domain)
		}
		for _, r := range label {
			if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' {
				continue
			}
			return "", fmt.Errorf("invalid domain: %s", domain)
		}
	}
	return domain, nil
}

type localIPv4Candidate struct {
	IP         string
	Interfaces []string
}

func printLocalIPv4Candidates(w io.Writer, candidates []localIPv4Candidate, style configureTextStyle) {
	if w == nil || len(candidates) == 0 {
		return
	}
	fmt.Fprintln(w, style.warn("Multiple IP address candidates found:"))
	width := len(strconv.Itoa(len(candidates)))
	for i, candidate := range candidates {
		index := fmt.Sprintf("%*d", width, i+1)
		ip := fmt.Sprintf("%-15s", candidate.IP)
		fmt.Fprintf(w, "    (%s) %s  %s\n",
			style.paint(configureANSICyan, index),
			style.paint(configureANSIRed, ip),
			style.paint(configureANSIYellow, strings.Join(candidate.Interfaces, ", ")),
		)
	}
}

func selectPrimaryIP(input string, candidates []localIPv4Candidate) (string, error) {
	input = strings.TrimSpace(input)
	if isDecimal(input) {
		selection, err := strconv.Atoi(input)
		if err != nil || selection < 1 || selection > len(candidates) {
			return "", fmt.Errorf("invalid primary ip selection: %s (valid range: 1-%d)", input, len(candidates))
		}
		return candidates[selection-1].IP, nil
	}
	if parsed := net.ParseIP(input); parsed == nil || parsed.To4() == nil {
		return "", fmt.Errorf("invalid primary ip: %s", input)
	} else {
		return parsed.To4().String(), nil
	}
}

func isDecimal(value string) bool {
	if value == "" {
		return false
	}
	for _, r := range value {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func localIPv4Candidates() []localIPv4Candidate {
	interfacesByIP := make(map[string]map[string]struct{})
	ifaces, err := networkInterfacesFn()
	if err != nil {
		return nil
	}
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := interfaceAddrsFn(iface)
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			var ip net.IP
			switch v := addr.(type) {
			case *net.IPNet:
				ip = v.IP
			case *net.IPAddr:
				ip = v.IP
			}
			if ip == nil || ip.IsLoopback() {
				continue
			}
			ip = ip.To4()
			if ip == nil {
				continue
			}
			s := ip.String()
			interfaces, ok := interfacesByIP[s]
			if !ok {
				interfaces = make(map[string]struct{})
				interfacesByIP[s] = interfaces
			}
			interfaces[iface.Name] = struct{}{}
		}
	}

	out := make([]localIPv4Candidate, 0, len(interfacesByIP))
	for ip, interfaceSet := range interfacesByIP {
		interfaces := make([]string, 0, len(interfaceSet))
		for name := range interfaceSet {
			interfaces = append(interfaces, name)
		}
		slices.Sort(interfaces)
		out = append(out, localIPv4Candidate{IP: ip, Interfaces: interfaces})
	}
	slices.SortFunc(out, func(a, b localIPv4Candidate) int {
		return bytes.Compare(net.ParseIP(a.IP).To4(), net.ParseIP(b.IP).To4())
	})
	return out
}

func resolveOutputPath(home, outputFile string) string {
	outputFile = strings.TrimSpace(outputFile)
	if outputFile == "" {
		return filepath.Join(home, defaultConfigureOutput)
	}
	if filepath.IsAbs(outputFile) {
		return outputFile
	}
	return filepath.Join(home, outputFile)
}

func configurePathsSameFile(sourcePath, outputPath string) (bool, error) {
	sourceAbs, err := filepath.Abs(sourcePath)
	if err != nil {
		return false, err
	}
	outputAbs, err := filepath.Abs(outputPath)
	if err != nil {
		return false, err
	}
	if sourceAbs == outputAbs {
		return true, nil
	}

	sourceInfo, err := os.Stat(sourceAbs)
	if err != nil {
		return false, err
	}
	outputInfo, err := os.Stat(outputAbs)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return os.SameFile(sourceInfo, outputInfo), nil
}

func detectRegion() string {
	return regionDetectFn()
}

// detectRegionFromNetworkCondition reuses existing get.NetworkCondition()
// probing logic for region inference.
func detectRegionFromNetworkCondition() string {
	_ = networkConditionFn()
	region := strings.TrimSpace(strings.ToLower(networkRegionFn()))
	if region != "" {
		return region
	}
	if !internetAccessFn() {
		return "default"
	}
	if networkSourceFn() == get.ViaCC {
		return "china"
	}
	return "default"
}

func detectLocaleAvailable(override *bool) bool {
	if override != nil {
		return *override
	}
	out, err := shellOutputFn("locale", "-a")
	if err != nil {
		return false
	}
	lower := strings.ToLower(out)
	return strings.Contains(lower, "c.utf8") || strings.Contains(lower, "c.utf-8")
}

func buildProxyEnv(useProxy bool) map[string]string {
	if !useProxy {
		return nil
	}
	httpProxy := strings.TrimSpace(os.Getenv("HTTP_PROXY"))
	if httpProxy == "" {
		httpProxy = strings.TrimSpace(os.Getenv("http_proxy"))
	}
	httpsProxy := strings.TrimSpace(os.Getenv("HTTPS_PROXY"))
	if httpsProxy == "" {
		httpsProxy = strings.TrimSpace(os.Getenv("https_proxy"))
	}
	allProxy := strings.TrimSpace(os.Getenv("ALL_PROXY"))
	if allProxy == "" {
		allProxy = strings.TrimSpace(os.Getenv("all_proxy"))
	}
	noProxy := strings.TrimSpace(os.Getenv("NO_PROXY"))
	if noProxy == "" {
		noProxy = strings.TrimSpace(os.Getenv("no_proxy"))
	}
	if noProxy == "" {
		noProxy = defaultNoProxy
	}
	if allProxy != "" && httpProxy == "" {
		httpProxy = allProxy
	}
	if allProxy != "" && httpsProxy == "" {
		httpsProxy = allProxy
	}

	proxy := map[string]string{}
	if httpProxy != "" {
		proxy["http_proxy"] = httpProxy
	}
	if httpsProxy != "" {
		proxy["https_proxy"] = httpsProxy
	}
	if allProxy != "" {
		proxy["all_proxy"] = allProxy
	}
	if noProxy != "" {
		proxy["no_proxy"] = noProxy
	}
	return proxy
}

func runPreflightChecks(opts ConfigureOptions, mode, primaryIP string) ([]string, error) {
	if opts.DisablePreflight {
		return nil, nil
	}
	warnings := make([]string, 0, 8)
	warnings = append(warnings, checkKernelWarnings()...)
	warnings = append(warnings, checkMachineWarnings()...)
	warnings = append(warnings, checkAutoModeWarnings(opts.Mode)...)

	packageWarnings, err := checkPackageManagerWarnings()
	if err != nil {
		return warnings, err
	}
	warnings = append(warnings, packageWarnings...)
	warnings = append(warnings, checkVendorVersionWarnings()...)
	warnings = append(warnings, checkSudoWarnings(opts.Skip)...)
	warnings = append(warnings, checkLocalSSHWarnings(opts.SSHPort)...)
	warnings = append(warnings, checkAdminWarnings(mode, primaryIP, opts.Skip, opts.SSHPort)...)
	warnings = append(warnings, checkAnsibleWarnings()...)
	return warnings, nil
}

func checkKernelWarnings() []string {
	switch goosFn() {
	case "linux":
		return nil
	case "darwin":
		return []string{"kernel=darwin, this node can be used as admin node only"}
	default:
		return []string{fmt.Sprintf("kernel=%s is not officially supported, Linux is recommended", goosFn())}
	}
}

func checkMachineWarnings() []string {
	switch goarchFn() {
	case "amd64", "arm64":
		return nil
	default:
		return []string{fmt.Sprintf("machine architecture=%s is not officially supported", goarchFn())}
	}
}

func checkAutoModeWarnings(requestedMode string) []string {
	if strings.TrimSpace(requestedMode) != "" || goosFn() != "linux" {
		return nil
	}
	vendor := strings.ToLower(strings.TrimSpace(config.OSVendor))
	version := strings.TrimSpace(config.OSVersion)
	warnings := make([]string, 0, 2)

	switch vendor {
	case "centos":
		if version == "7" {
			warnings = append(warnings, "mode=meta on CentOS 7.9 (EOL 2024-06-30), consider EL9/EL10")
		}
	case "debian":
		if version == "11" {
			warnings = append(warnings, "mode=meta on Debian 11 (EOL 2024-08-14), consider Debian 12/13")
		}
	case "ubuntu":
		if version == "20" {
			warnings = append(warnings, "mode=meta on Ubuntu 20.04 (EOL 2025-04-23), consider Ubuntu 22.04/24.04/26.04")
		}
	}
	if vendor == "" {
		warnings = append(warnings, "OS vendor unknown, fallback to conf/meta.yml")
	}
	return warnings
}

func checkPackageManagerWarnings() ([]string, error) {
	if goosFn() != "linux" {
		return nil, nil
	}
	switch strings.TrimSpace(config.OSType) {
	case config.DistroDEB:
		if commandExists("apt") || commandExists("apt-get") || commandExists("brew") {
			return nil, nil
		}
		return nil, fmt.Errorf("failed to determine os package manager for deb system")
	case config.DistroEL:
		if commandExists("dnf") || (config.OSMajor == 7 && commandExists("yum")) || commandExists("zypper") || commandExists("brew") {
			return nil, nil
		}
		return nil, fmt.Errorf("failed to determine os package manager for rpm system")
	}

	if commandExists("dpkg") {
		if commandExists("apt") || commandExists("apt-get") || commandExists("brew") {
			return nil, nil
		}
		return nil, fmt.Errorf("failed to determine os package manager for deb system")
	}
	if commandExists("rpm") {
		if commandExists("dnf") || (config.OSMajor == 7 && commandExists("yum")) || commandExists("zypper") || commandExists("brew") {
			return nil, nil
		}
		return nil, fmt.Errorf("failed to determine os package manager for rpm system")
	}
	return []string{"failed to determine os package type (dpkg/rpm not found)"}, nil
}

func checkVendorVersionWarnings() []string {
	if goosFn() != "linux" {
		return nil
	}
	if strings.TrimSpace(config.OSVendor) == "" || strings.TrimSpace(config.OSVersionFull) == "" {
		return []string{"os release is unknown, distro-specific defaults may be inaccurate"}
	}
	return nil
}

func checkSudoWarnings(skip bool) []string {
	if goosFn() == "darwin" {
		return nil
	}
	currentUser := effectiveCurrentUser()
	if currentUser == "" {
		currentUser = "current-user"
	}
	if currentUser == "root" {
		return nil
	}
	if !commandExists("sudo") {
		return []string{"sudo command not found, nopasswd sudo check skipped"}
	}
	if err := runCommandFn(2*time.Second, "sudo", "-n", "ls"); err != nil {
		if skip {
			return []string{fmt.Sprintf("sudo=%s may require password", currentUser)}
		}
		return []string{fmt.Sprintf("sudo=%s missing nopasswd, configure sudoers for deployment", currentUser)}
	}
	return nil
}

func checkLocalSSHWarnings(port string) []string {
	if goosFn() == "darwin" {
		return nil
	}
	if !commandExists("ssh") {
		return []string{"ssh command not found, localhost ssh check skipped"}
	}
	currentUser := effectiveCurrentUser()
	target := "127.0.0.1"
	if currentUser != "" {
		target = fmt.Sprintf("%s@127.0.0.1", currentUser)
	}
	args := []string{"-oBatchMode=yes", "-o", "StrictHostKeyChecking no", "-o", "ConnectTimeout=2"}
	if port = strings.TrimSpace(port); port != "" {
		args = append(args, "-p", port)
	}
	args = append(args, target, "ls")
	if err := runCommandFn(3*time.Second, "ssh", args...); err != nil {
		if port != "" {
			return []string{fmt.Sprintf("ssh localhost check failed on port %s", port)}
		}
		return []string{"ssh localhost check failed"}
	}
	return nil
}

func checkAdminWarnings(mode, primaryIP string, skip bool, port string) []string {
	if goosFn() == "darwin" {
		return nil
	}
	if strings.HasPrefix(mode, "build/") {
		return []string{"admin ssh/sudo check skipped for build/* templates"}
	}
	if skip {
		return []string{"admin ssh/sudo check skipped due to --skip"}
	}
	warnings := make([]string, 0, 2)
	if !commandExists("ssh") {
		warnings = append(warnings, "ssh command not found, admin ssh/sudo check skipped")
		return warnings
	}
	args := []string{"-oBatchMode=yes", "-o", "StrictHostKeyChecking no", "-o", "ConnectTimeout=2"}
	if port = strings.TrimSpace(port); port != "" {
		args = append(args, "-p", port)
	}
	args = append(args, primaryIP, "sudo", "-n", "ls")
	if err := runCommandFn(4*time.Second, "ssh", args...); err != nil {
		if port != "" {
			warnings = append(warnings, fmt.Sprintf("admin ssh/sudo check failed for %s:%s", primaryIP, port))
		} else {
			warnings = append(warnings, fmt.Sprintf("admin ssh/sudo check failed for %s", primaryIP))
		}
	}
	if effectiveCurrentUser() == "root" {
		warnings = append(warnings, "user=root is not recommended")
	}
	return warnings
}

func checkAnsibleWarnings() []string {
	if commandExists("ansible-playbook") {
		return nil
	}
	return []string{"ansible-playbook not found, consider running `pig sty boot` first"}
}

func commandExists(name string) bool {
	_, err := lookPathFn(name)
	return err == nil
}

func effectiveCurrentUser() string {
	return strings.TrimSpace(currentUserFn())
}

func detectCurrentUser() string {
	if u := strings.TrimSpace(config.CurrentUser); u != "" {
		return u
	}
	if cu, err := user.Current(); err == nil && cu != nil {
		return strings.TrimSpace(cu.Username)
	}
	return strings.TrimSpace(os.Getenv("USER"))
}

func runCommandWithTimeout(timeout time.Duration, name string, args ...string) error {
	if timeout <= 0 {
		timeout = defaultCheckTimeout
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	if err := cmd.Run(); err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return fmt.Errorf("%s timeout", name)
		}
		return err
	}
	return nil
}

func detectedGOOS() string {
	if v := strings.TrimSpace(strings.ToLower(config.GOOS)); v != "" {
		return v
	}
	return runtime.GOOS
}

func detectedGOARCH() string {
	if v := strings.TrimSpace(strings.ToLower(config.OSArch)); v != "" {
		return v
	}
	if v := strings.TrimSpace(strings.ToLower(config.GOARCH)); v != "" {
		return v
	}
	return runtime.GOARCH
}

type mutationOptions struct {
	Mode             string
	PrimaryIP        string
	PrimaryIPs       []string
	Domain           string
	Region           string
	PGVersion        int
	Proxy            map[string]string
	CPUCount         int
	LocaleAvailable  bool
	GeneratePassword bool
}

type templateMutationResult struct {
	Document           *inventory.Document
	EffectivePGVersion int
	Generated          []string
	Warnings           []string
	IPReplacements     []ConfigureIPReplacement
	DiscardedIPs       []string
}

var configurePlaceholderIP = regexp.MustCompile(`\b10\.10\.10\.[0-9]{1,3}\b`)

type configurePlaceholderResult struct {
	Content      string
	Provided     int
	Replacements []ConfigureIPReplacement
	DiscardedIPs []string
}

func configureMutationIPs(opts mutationOptions) []string {
	primaryIPs := opts.PrimaryIPs
	if len(primaryIPs) == 0 && strings.TrimSpace(opts.PrimaryIP) != "" {
		primaryIPs = []string{strings.TrimSpace(opts.PrimaryIP)}
	}
	if len(primaryIPs) > MaxConfigureIPs {
		primaryIPs = primaryIPs[:MaxConfigureIPs]
	}
	return primaryIPs
}

func validateConfigureIPReplacementPlan(content, mode string, primaryIPs []string) error {
	if len(primaryIPs) == 0 || strings.HasPrefix(mode, "build/") {
		return nil
	}
	if len(primaryIPs) > MaxConfigureIPs {
		primaryIPs = primaryIPs[:MaxConfigureIPs]
	}
	doc, err := inventory.Parse(mode+".yml", []byte(content))
	if err != nil {
		return fmt.Errorf("failed to parse inventory template: %w", err)
	}

	consumed := make(map[string]struct{}, len(primaryIPs))
	for index, replacement := range primaryIPs {
		source := fmt.Sprintf("10.10.10.%d", index+10)
		if source != replacement {
			consumed[source] = struct{}{}
		}
	}
	for index, replacement := range primaryIPs {
		source := fmt.Sprintf("10.10.10.%d", index+10)
		if source == replacement {
			continue
		}
		if _, replaced := consumed[replacement]; replaced {
			continue
		}
		for _, sourcePath := range doc.PathsByKey(source) {
			sourceParent, sourceOK := sourcePath.Parent()
			if !sourceOK {
				continue
			}
			for _, targetPath := range doc.PathsByKey(replacement) {
				targetParent, targetOK := targetPath.Parent()
				if targetOK && sourceParent.String() == targetParent.String() {
					return fmt.Errorf("--ip value at position %d (%s) collides with unreplaced template key %s at %s; provide the complete template IP sequence or choose a different address",
						index+1, replacement, replacement, targetParent.String())
				}
			}
		}
	}
	return nil
}

func replaceConfigurePlaceholdersDetailed(content string, opts mutationOptions) configurePlaceholderResult {
	primaryIPs := configureMutationIPs(opts)
	result := configurePlaceholderResult{Content: content, Provided: len(primaryIPs)}
	if len(primaryIPs) > 0 && !strings.HasPrefix(opts.Mode, "build/") {
		matched := make([]bool, len(primaryIPs))
		result.Content = configurePlaceholderIP.ReplaceAllStringFunc(result.Content, func(placeholder string) string {
			lastOctet, err := strconv.Atoi(placeholder[strings.LastIndexByte(placeholder, '.')+1:])
			if err != nil {
				return placeholder
			}
			index := lastOctet - 10
			if index < 0 || index >= len(primaryIPs) {
				return placeholder
			}
			matched[index] = true
			return primaryIPs[index]
		})
		for index, replacement := range primaryIPs {
			if matched[index] {
				result.Replacements = append(result.Replacements, ConfigureIPReplacement{
					From: fmt.Sprintf("10.10.10.%d", index+10),
					To:   replacement,
				})
			} else {
				result.DiscardedIPs = append(result.DiscardedIPs, replacement)
			}
		}
	}

	domain := strings.TrimSpace(opts.Domain)
	if domain != "" && domain != DefaultConfigureDomain {
		result.Content = replaceDomainToken(result.Content, DefaultConfigureDomain, domain)
	}
	return result
}

func replaceDomainToken(content, placeholder, replacement string) string {
	if content == "" || placeholder == "" || placeholder == replacement {
		return content
	}
	var rendered strings.Builder
	cursor := 0
	scan := 0
	changed := false
	for scan < len(content) {
		relative := strings.Index(content[scan:], placeholder)
		if relative < 0 {
			break
		}
		start := scan + relative
		end := start + len(placeholder)
		beforeOK := start == 0 || !isDomainTokenByte(content[start-1])
		afterOK := end == len(content) || !isDomainTokenByte(content[end])
		if beforeOK && afterOK {
			rendered.WriteString(content[cursor:start])
			rendered.WriteString(replacement)
			cursor = end
			scan = end
			changed = true
			continue
		}
		scan = start + 1
	}
	if !changed {
		return content
	}
	rendered.WriteString(content[cursor:])
	return rendered.String()
}

func isDomainTokenByte(value byte) bool {
	return (value >= 'a' && value <= 'z') ||
		(value >= 'A' && value <= 'Z') ||
		(value >= '0' && value <= '9') ||
		value == '.' || value == '-' || value == '_'
}

func mutateTemplateDocument(content string, opts mutationOptions) (*templateMutationResult, error) {
	if err := validateConfigureIPReplacementPlan(content, opts.Mode, configureMutationIPs(opts)); err != nil {
		return nil, err
	}
	placeholderResult := replaceConfigurePlaceholdersDetailed(content, opts)
	doc, err := inventory.Parse(opts.Mode+".yml", []byte(placeholderResult.Content))
	if err != nil {
		return nil, fmt.Errorf("failed to parse inventory template: %w", err)
	}
	mutation := doc.Mutate()
	globals := mutation.AllVars()
	warnings := discardedIPWarnings(placeholderResult)
	if err := applyTinyTemplateDefaults(globals, opts.CPUCount); err != nil {
		return nil, err
	}
	if err := applyTemplateRegion(mutation, globals, opts.Region); err != nil {
		return nil, err
	}

	if len(opts.Proxy) > 0 {
		if err := upsertProxyEnv(mutation, opts.Proxy); err != nil {
			return nil, err
		}
	}
	effectivePGVersion, versionWarnings, err := applyTemplatePGVersion(mutation, globals, opts)
	if err != nil {
		return nil, err
	}
	warnings = append(warnings, versionWarnings...)

	if shouldSetLocale(effectivePGVersion, opts.LocaleAvailable) {
		if err := ensureLocaleSettings(mutation); err != nil {
			return nil, err
		}
	}

	var generated []string
	if opts.GeneratePassword {
		generated, err = replacePasswordsInMutation(mutation)
		if err != nil {
			return nil, err
		}
	}

	committed, _, err := mutation.Commit()
	if err != nil {
		if opts.GeneratePassword {
			return nil, fmt.Errorf("failed to commit inventory edits after secret generation")
		}
		return nil, fmt.Errorf("failed to commit inventory edits: %w", err)
	}
	return &templateMutationResult{
		Document: committed, EffectivePGVersion: effectivePGVersion, Generated: generated, Warnings: warnings,
		IPReplacements: placeholderResult.Replacements, DiscardedIPs: placeholderResult.DiscardedIPs,
	}, nil
}

func discardedIPWarnings(result configurePlaceholderResult) []string {
	if len(result.DiscardedIPs) == 0 {
		return nil
	}
	return []string{fmt.Sprintf(
		"%d IPs given, only %d replaced; discard: %s",
		result.Provided, len(result.Replacements), strings.Join(result.DiscardedIPs, ", "))}
}

func applyTinyTemplateDefaults(globals *inventory.MappingEditor, cpuCount int) error {
	if cpuCount <= 0 || cpuCount >= 4 {
		return nil
	}
	if scalarEquals(globals, "node_tune", "oltp") {
		if err := globals.Set("node_tune", "tiny"); err != nil {
			return err
		}
	}
	if scalarEquals(globals, "pg_conf", "oltp.yml") {
		return globals.Set("pg_conf", "tiny.yml")
	}
	return nil
}

func applyTemplateRegion(mutation *inventory.Mutation, globals *inventory.MappingEditor, region string) error {
	// An omitted region already inherits default; override an existing template
	// value in either direction without adding a redundant default declaration.
	_, hasRegion := globals.Lookup("region")
	if region != "" && (region != "default" || hasRegion) {
		if err := globals.Set("region", region, insertAfterExisting(globals, "admin_ip")...); err != nil {
			return err
		}
	}
	if region != "china" {
		return nil
	}
	for _, key := range []string{"docker_registry_mirrors", "PIP_MIRROR_URL"} {
		if err := enableChinaTemplateKey(mutation, key); err != nil {
			return err
		}
	}
	return nil
}

func applyTemplatePGVersion(mutation *inventory.Mutation, globals *inventory.MappingEditor, opts mutationOptions) (int, []string, error) {
	templateVersion := configureTemplatePGVersion(globals, opts.Mode)
	effectiveVersion := chooseEffectivePGVersion(opts.Mode, opts.PGVersion, templateVersion)
	var warnings []string
	canOverride := !isPinnedPGVersionMode(opts.Mode)
	if opts.PGVersion > 0 && canOverride {
		if err := globals.Set("pg_version", opts.PGVersion, insertAfterExisting(globals, "node_repo_modules")...); err != nil {
			return 0, nil, err
		}
		if templateVersion > 0 && templateVersion != opts.PGVersion {
			if _, err := mutation.ReplaceAll(fmt.Sprintf("pg%d-", templateVersion), fmt.Sprintf("pg%d-", opts.PGVersion),
				inventory.WithLiteralTargets(inventory.LiteralScalars|inventory.LiteralComments),
				inventory.WithIdentifier("pg_package_alias")); err != nil {
				return 0, nil, err
			}
		}
		warnings = append(warnings, pgVersionOverrideWarnings(mutation.Document(), opts.PGVersion)...)
	} else if opts.PGVersion > 0 && opts.PGVersion != effectiveVersion {
		warnings = append(warnings, pinnedPGVersionWarning(opts, effectiveVersion))
	}

	// Beta majors beyond the stable window ship from the PGDG testing repos.
	// Only all.vars module lists are changed; group/host overrides remain intact.
	if ext.IsBetaPGMajor(effectiveVersion) {
		enabled, err := enableBetaRepoModules(mutation)
		if err != nil {
			return 0, nil, err
		}
		if !enabled {
			warnings = append(warnings, fmt.Sprintf(
				"beta repo module not enabled: no all.vars repo module list with 'pgsql' in template, add 'beta' manually for PG%d packages", effectiveVersion))
		}
	}
	return effectiveVersion, warnings, nil
}

func pinnedPGVersionWarning(opts mutationOptions, effectiveVersion int) string {
	if effectiveVersion > 0 {
		return fmt.Sprintf("pg_version %d ignored: %s template pins PostgreSQL %d", opts.PGVersion, opts.Mode, effectiveVersion)
	}
	return fmt.Sprintf("pg_version %d ignored: %s template pins its own PostgreSQL version", opts.PGVersion, opts.Mode)
}

func configureTemplatePGVersion(globals *inventory.MappingEditor, mode string) int {
	templateVersion, _ := mappingInteger(globals, "pg_version")
	if templateVersion == 0 && pgMajorTemplateMode.MatchString(mode) {
		templateVersion, _ = strconv.Atoi(strings.TrimPrefix(mode, "pg"))
	}
	return templateVersion
}

func chooseEffectivePGVersion(mode string, requested, templateVersion int) int {
	if requested > 0 && !isPinnedPGVersionMode(mode) {
		return requested
	}
	return templateVersion
}

func isPinnedPGVersionMode(mode string) bool {
	switch mode {
	case "mssql", "polar", "fork/mssql", "fork/polar":
		return true
	}
	return pgMajorTemplateMode.MatchString(mode)
}

func enableChinaTemplateKey(mutation *inventory.Mutation, key string) error {
	doc := mutation.Document()
	before := doc.CommentedKeyCount(key)
	activeBefore := doc.PathsByKey(key)
	if before == 0 && len(activeBefore) == 0 {
		// Most templates do not declare PIP_MIRROR_URL, and specialized
		// inventories may not manage Docker at all. Match the legacy configure
		// contract: activate every declaration that exists, but do not invent a
		// template-specific value when the key is absent.
		return nil
	}
	result, err := mutation.UncommentKey(key)
	if err != nil {
		return err
	}
	if result.Matched != before || result.Changed != before {
		return fmt.Errorf("china mirror key %s was not activated completely: matched=%d changed=%d expected=%d", key, result.Matched, result.Changed, before)
	}
	if remaining := mutation.Document().CommentedKeyCount(key); remaining != 0 {
		return fmt.Errorf("china mirror key %s still has %d inactive declaration(s)", key, remaining)
	}
	if len(result.Paths) != result.Changed {
		return fmt.Errorf("china mirror key %s produced %d paths for %d edits", key, len(result.Paths), result.Changed)
	}
	activeAfter := mutation.Document().PathsByKey(key)
	if len(activeAfter) == 0 {
		return fmt.Errorf("china mirror key %s has no active declaration", key)
	}
	for _, path := range activeAfter {
		if !variableDeclarationPath(path) {
			return fmt.Errorf("china mirror key %s activated outside vars at %s", key, path.String())
		}
	}
	return nil
}

func variableDeclarationPath(path inventory.Path) bool {
	limit := len(path) - 1
	for index := 0; index < limit; index++ {
		segment := path[index]
		if segment.Kind != inventory.KeySegment {
			continue
		}
		if segment.Key == "vars" || (segment.Key == "hosts" && index+2 < len(path)) {
			return true
		}
	}
	return false
}

func pgVersionOverrideWarnings(doc *inventory.Document, target int) []string {
	if doc == nil || target <= 0 {
		return nil
	}
	global := inventory.AllVars("pg_version").String()
	var warnings []string
	for _, path := range doc.PathsByKey("pg_version") {
		if path.String() == global {
			continue
		}
		value, ok := doc.Lookup(path)
		if !ok || value == nil || value.Scalar == nil || fmt.Sprint(value.Scalar.Value) == strconv.Itoa(target) {
			continue
		}
		warnings = append(warnings, fmt.Sprintf("pg_version override at %s remains %v while all.vars requests %d", path.String(), value.Scalar.Value, target))
	}
	return warnings
}

var pgMajorTemplateMode = regexp.MustCompile(`^pg[0-9]+$`)

func mappingInteger(mapping *inventory.MappingEditor, key string) (int, bool) {
	value, ok := mapping.Lookup(key)
	if !ok || value == nil || value.Scalar == nil || value.Scalar.Kind != inventory.IntegerScalar {
		return 0, false
	}
	switch number := value.Scalar.Value.(type) {
	case int:
		return number, true
	case int64:
		return int(number), int64(int(number)) == number
	case uint:
		return int(number), uint(int(number)) == number
	case uint64:
		return int(number), uint64(int(number)) == number
	default:
		return 0, false
	}
}

func formatOptionalPGVersion(version int) string {
	if version <= 0 {
		return ""
	}
	return strconv.Itoa(version)
}

func scalarEquals(mapping *inventory.MappingEditor, key, expected string) bool {
	value, ok := mapping.Lookup(key)
	return ok && value != nil && value.Scalar != nil && fmt.Sprint(value.Scalar.Value) == expected
}

func insertAfterExisting(mapping *inventory.MappingEditor, key string) []inventory.InsertOption {
	if _, ok := mapping.Lookup(key); ok {
		return []inventory.InsertOption{inventory.AfterKey(key)}
	}
	return nil
}

func upsertProxyEnv(mutation *inventory.Mutation, proxy map[string]string) error {
	globals := mutation.AllVars()
	keys := []string{"http_proxy", "https_proxy", "all_proxy", "no_proxy"}
	value, exists := globals.Lookup("proxy_env")
	insertOptions := insertAfterExisting(globals, "region")
	if len(insertOptions) == 0 {
		insertOptions = insertAfterExisting(globals, "admin_ip")
	}
	proxyVars := globals.Mapping("proxy_env", insertOptions...)
	if !exists {
		if err := proxyVars.Ensure(); err != nil {
			return err
		}
		value, _ = globals.Lookup("proxy_env")
	}
	if value == nil || (value.Kind != inventory.MappingValue && value.Kind != inventory.NullValue) {
		return fmt.Errorf("all.vars.proxy_env must be a mapping")
	}
	for _, key := range keys {
		desired := strings.TrimSpace(proxy[key])
		if desired != "" {
			if err := proxyVars.Set(key, desired); err != nil {
				return err
			}
			continue
		}
		if _, exists := proxyVars.Lookup(key); exists {
			if err := proxyVars.Delete(key); err != nil {
				return err
			}
		}
	}
	return nil
}

func enableBetaRepoModules(mutation *inventory.Mutation) (bool, error) {
	globals := mutation.AllVars()
	enabled := false
	for _, key := range []string{"node_repo_modules", "repo_modules"} {
		value, ok := globals.Lookup(key)
		if !ok || value == nil || value.Scalar == nil {
			continue
		}
		modules := strings.Split(fmt.Sprint(value.Scalar.Value), ",")
		for i := range modules {
			modules[i] = strings.TrimSpace(modules[i])
		}
		if slices.Contains(modules, "beta") {
			enabled = true
			continue
		}
		pgsql := slices.Index(modules, "pgsql")
		if pgsql < 0 {
			continue
		}
		if err := globals.Set(key, strings.Join(slices.Insert(modules, pgsql+1, "beta"), ",")); err != nil {
			return false, err
		}
		enabled = true
	}
	return enabled, nil
}

func shouldSetLocale(effectivePGVersion int, localeAvailable bool) bool {
	// Pinned kernel modes follow their resolved major. A version flag that was
	// ignored must not make locale behavior differ from the unflagged command.
	return effectivePGVersion == 0 || effectivePGVersion >= 17 || localeAvailable
}

func ensureLocaleSettings(mutation *inventory.Mutation) error {
	globals := mutation.AllVars()
	if _, exists := globals.Lookup("pg_version"); !exists {
		return nil
	}
	locales := []struct {
		key     string
		comment string
	}{
		{key: "pg_locale", comment: "overwrite default C locale"},
		{key: "pg_lc_collate", comment: "overwrite default C lc_collate"},
		{key: "pg_lc_ctype", comment: "overwrite default C lc_ctype"},
	}
	anchor := "pg_version"
	for _, locale := range locales {
		if err := globals.Set(locale.key, "C.UTF-8", inventory.AfterKey(anchor), inventory.WithInlineComment(locale.comment)); err != nil {
			return err
		}
		anchor = locale.key
	}
	return nil
}

func replacePasswordsInMutation(mutation *inventory.Mutation) ([]string, error) {
	prefixKeys := []string{
		"grafana_admin_password",
		"pg_admin_password",
		"pg_monitor_password",
		"pg_replication_password",
		"patroni_password",
		"haproxy_admin_password",
		"minio_secret_key",
		"etcd_root_password",
	}
	generated := make([]string, 0, len(prefixKeys)+7)
	for _, key := range prefixKeys {
		paths := mutation.Document().PathsByKey(key)
		if len(paths) == 0 {
			continue
		}
		pass, err := randomPassword(24)
		if err != nil {
			return nil, err
		}
		for _, path := range paths {
			if err := mutation.Set(path, pass); err != nil {
				return nil, err
			}
		}
		generated = append(generated, key)
	}

	globalTokens := []string{
		"DBUser.Meta",
		"DBUser.Viewer",
		"S3User.Backup",
		"S3User.Meta",
		"S3User.Data",
		"DBUser.Supa",
		"Vibe.Coding",
	}
	for _, token := range globalTokens {
		pass, err := randomPassword(24)
		if err != nil {
			return nil, err
		}
		count, err := mutation.ReplaceAll(token, pass,
			inventory.WithLiteralTargets(inventory.LiteralScalars|inventory.LiteralComments),
			inventory.WithIdentifier(token))
		if err != nil {
			return nil, err
		}
		if count > 0 {
			generated = append(generated, token)
		}
	}
	return generated, nil
}

func formatInventoryDiagnostics(prefix string, diagnostics []inventory.Diagnostic) string {
	for _, diagnostic := range diagnostics {
		if diagnostic.Severity == inventory.SeverityError {
			return fmt.Sprintf("%s: %s at %s: %s", prefix, diagnostic.Code, diagnostic.Path.String(), diagnostic.Message)
		}
	}
	return prefix
}

var passwordAlphabet = []byte("ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789")

func randomPassword(length int) (string, error) {
	if length <= 0 {
		length = 24
	}
	out := make([]byte, length)
	max := big.NewInt(int64(len(passwordAlphabet)))
	for i := 0; i < length; i++ {
		n, err := rand.Int(rand.Reader, max)
		if err != nil {
			return "", err
		}
		out[i] = passwordAlphabet[n.Int64()]
	}
	return string(out), nil
}
