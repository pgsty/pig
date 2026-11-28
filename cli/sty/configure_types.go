package sty

import (
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"pig/cli/get"
	"pig/internal/config"
	"pig/internal/output"
	"pig/internal/pgver"
	"pig/internal/utils"
	"runtime"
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
	if !pgver.IsBeta(pgVersion) {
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
	if osCode == "" || pgver.SupportsOS(osCode, pgVersion) {
		return ""
	}
	return fmt.Sprintf("PostgreSQL %d packages are not available on local OS %s (supported: %s); ignore this warning if configuring remote targets on another OS",
		pgVersion, osCode, pgver.InstallableStringForOS(osCode))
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
