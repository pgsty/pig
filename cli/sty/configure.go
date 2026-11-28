package sty

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"pig/cli/ext"
	"pig/cli/get"
	"pig/internal/config"
	"pig/internal/output"
	"pig/internal/utils"
	"pig/inventory"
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

func (s configureTextStyle) tag(colorCode, label, msg string) string {
	if !s.color {
		return "[" + label + "] " + msg
	}
	return "[" + s.paint(colorCode, label) + "] " + s.paint(colorCode, msg)
}

func (s configureTextStyle) ok(msg string) string   { return s.tag(configureANSIGreen, " OK ", msg) }
func (s configureTextStyle) warn(msg string) string { return s.tag(configureANSIYellow, "WARN", msg) }
func (s configureTextStyle) fail(msg string) string { return s.tag(configureANSIRed, "FAIL", msg) }
func (s configureTextStyle) hint(msg string) string { return s.paint(configureANSIBlue, msg) }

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
	for _, w := range d.Warnings {
		if warning := strings.TrimSpace(w); warning != "" {
			lines = append(lines, style.warn(warning))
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

	mutationResult, err := mutateTemplateDocument(string(templateBytes), mutationOptions{
		Mode:             mode,
		PrimaryIP:        primaryIP,
		PrimaryIPs:       primaryIPs,
		Domain:           domain,
		Region:           region,
		PGVersion:        pgVer,
		Proxy:            buildProxyEnv(opts.UseProxy),
		CPUCount:         configureCPUCount(opts.CPUCount),
		LocaleAvailable:  detectLocaleAvailable(opts.LocaleAvailable),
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

func firstEnv(keys ...string) string {
	for _, key := range keys {
		if v := strings.TrimSpace(os.Getenv(key)); v != "" {
			return v
		}
	}
	return ""
}

func buildProxyEnv(useProxy bool) map[string]string {
	if !useProxy {
		return nil
	}
	httpProxy := firstEnv("HTTP_PROXY", "http_proxy")
	httpsProxy := firstEnv("HTTPS_PROXY", "https_proxy")
	allProxy := firstEnv("ALL_PROXY", "all_proxy")
	noProxy := firstEnv("NO_PROXY", "no_proxy")
	if noProxy == "" {
		noProxy = defaultNoProxy
	}
	if allProxy != "" {
		if httpProxy == "" {
			httpProxy = allProxy
		}
		if httpsProxy == "" {
			httpsProxy = allProxy
		}
	}

	proxy := map[string]string{"no_proxy": noProxy}
	if httpProxy != "" {
		proxy["http_proxy"] = httpProxy
	}
	if httpsProxy != "" {
		proxy["https_proxy"] = httpsProxy
	}
	if allProxy != "" {
		proxy["all_proxy"] = allProxy
	}
	return proxy
}
