package sty

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"pig/cli/get"
	"pig/internal/config"
	"pig/internal/output"
	"pig/internal/pgver"
	"pig/inventory"
	"slices"
	"strconv"
	"strings"
	"time"
)

// ConfigureNative generates pigsty config with native Go implementation.
func ConfigureNative(opts ConfigureOptions) *output.Result {
	if failure := validateConfigureFlags(opts); failure != nil {
		return failure
	}
	home := opts.PigstyHome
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
	templateDoc, err := inventory.Parse(mode+".yml", templateBytes)
	if err != nil {
		return output.Fail(output.CodeStyConfigureFailed, fmt.Sprintf("failed to parse inventory template: %v", err))
	}
	prepared, err := preparePGTemplate(templateDoc, mode, pgVer)
	if err != nil {
		return output.Fail(output.StatusCodeOf(err, output.CodeStyConfigureFailed), err.Error())
	}

	domain, err := normalizeConfigureDomain(opts.Domain)
	if err != nil {
		return output.Fail(output.CodeStyConfigureInvalidArgs, err.Error())
	}

	outputPath := resolveOutputPath(home, opts.OutputFile)
	if opts.PrimaryIP != "" {
		ips, err := parsePrimaryIPs(opts.PrimaryIP)
		if err != nil || opts.Skip {
			return output.Fail(output.CodeStyConfigureInvalidArgs, "use distinct IPv4 addresses without --skip")
		}
		if err := validateConfigureIPReplacementPlanDoc(prepared.Document, mode, ips); err != nil {
			return output.Fail(output.CodeStyConfigureInvalidArgs, err.Error())
		}
	}
	target, failure := prepareConfigureOutput(opts, templatePath, outputPath)
	if failure != nil {
		return failure
	}
	region := strings.TrimSpace(strings.ToLower(opts.Region))
	if region == "" {
		region = regionDetectFn()
	}

	prelude := &ConfigureData{
		Native:             true,
		Mode:               mode,
		TemplatePath:       templatePath,
		OutputPath:         outputPath,
		Region:             region,
		Domain:             domain,
		SSHPort:            strings.TrimSpace(opts.SSHPort),
		PGVersion:          strings.TrimSpace(opts.PGVersion),
		EffectivePGVersion: formatOptionalPGVersion(prepared.EffectivePGVersion),
	}
	preludePrinted := false
	beforePrompt := configurePreludePrinter(prelude, &preludePrinted)

	primaryIPs, warnings, err := resolvePrimaryIPs(opts, mode, beforePrompt)
	if err != nil {
		return output.Fail(output.CodeStyConfigureInvalidArgs, err.Error())
	}
	if err := validateConfigureIPReplacementPlanDoc(prepared.Document, mode, primaryIPs); err != nil {
		return output.Fail(output.CodeStyConfigureInvalidArgs, err.Error())
	}
	primaryIP := primaryIPs[0]
	preflightWarnings, err := runPreflightChecks(opts, mode, primaryIP)
	if err != nil {
		return output.Fail(output.CodeStyConfigureFailed, err.Error())
	}
	warnings = append(warnings, preflightWarnings...)

	if warning := configureBetaWarning(home, mode, prepared.EffectivePGVersion); warning != "" {
		warnings = append(warnings, warning)
	}

	mutationResult, err := renderConfiguredInventory(opts, prepared, mode, primaryIPs, domain, region, pgVer)
	if err != nil {
		return output.Fail(output.CodeStyConfigureFailed, err.Error())
	}
	warnings = append(warnings, mutationResult.Warnings...)
	if warning := configureOSPGWarning(mode, prepared.EffectivePGVersion); warning != "" {
		warnings = append(warnings, warning)
	}
	candidate := mutationResult.Document
	validationWarnings, failure := validateConfigureCandidate(candidate, opts.DisablePreflight)
	if failure != nil {
		return failure
	}
	warnings = append(warnings, validationWarnings...)

	if failure := target.publish(candidate.Bytes()); failure != nil {
		return failure
	}

	data := newConfigureData(configureDataInput{
		opts: opts, home: home, mode: mode, templatePath: templatePath, outputPath: outputPath,
		region: region, domain: domain, primaryIPs: primaryIPs, mutation: mutationResult,
		warnings: warnings, preludePrinted: preludePrinted,
	})
	data.reviewScope(prepared.Document, candidate, opts, len(primaryIPs))
	return output.OK(configureSuccessMessage(home, outputPath), data).WithNextActions(data.nextActions()...)
}

func (d *ConfigureData) reviewScope(template, candidate *inventory.Document, opts ConfigureOptions, provided int) {
	t := candidate.Topology()
	// conf replaces by octet even across a gap. Count only mappings that
	// moved a host declaration, independently of setup's consecutive slots.
	declared := template.Topology().Hosts
	bound := 0
	if !opts.Skip {
		for _, pair := range d.IPReplacements {
			if slices.Contains(declared, pair.From) && slices.Contains(t.Hosts, pair.To) {
				bound++
			}
		}
	}
	if len(t.Hosts) > 0 && bound < provided && opts.PrimaryIP != "" && !strings.HasPrefix(d.Mode, "build/") {
		d.previewDeployment = true
		d.Warnings = append(d.Warnings, fmt.Sprintf("%d of %d IPs bind declared hosts. References and comments do not add hosts.", bound, provided))
	}
	if play := templatePlaybook(d.Mode); play != "deploy.yml" && !regularFileExists(filepath.Join(d.home, play)) {
		d.previewDeployment = true
		d.Warnings = append(d.Warnings, "Missing "+play+". Check the project before deployment.")
	}
	if note := templateReview(d.Mode); note != "" {
		d.Warnings = append(d.Warnings, note)
	}
	if t.Draft() {
		d.Warnings = append(d.Warnings, "Review "+t.ReviewReason()+" before deployment.")
	}
	d.HostCount, d.BoundIPs, d.Draft = len(t.Hosts), bound, t.Draft() || opts.Skip
}

func renderConfiguredInventory(opts ConfigureOptions, prepared *templateMutationResult, mode string, primaryIPs []string, domain, region string, pgVer int) (*templateMutationResult, error) {
	return renderTemplateDocument(prepared, mutationOptions{
		Mode:             mode,
		PrimaryIP:        primaryIPs[0],
		PrimaryIPs:       primaryIPs,
		Domain:           domain,
		Region:           region,
		PGVersion:        pgVer,
		Proxy:            buildProxyEnv(opts.UseProxy),
		CPUCount:         configureCPUCount(opts.CPUCount),
		LocaleAvailable:  detectLocaleAvailable(opts.LocaleAvailable),
		GeneratePassword: opts.Generate,
	})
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

func validateConfigureCandidate(candidate *inventory.Document, disableExternal bool) ([]string, *output.Result) {
	diagnostics := candidate.ValidateComplete()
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

var templateGroups = []string{"ha", "fork", "app", "demo", "build"}
var errOutsideTemplate = errors.New("template must resolve inside the project conf directory")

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
		for _, group := range templateGroups {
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
			root, err := filepath.EvalSymlinks(confDir)
			if err != nil {
				return "", "", err
			}
			real, err := filepath.EvalSymlinks(target)
			if err != nil || !strings.HasPrefix(real, root+string(os.PathSeparator)) {
				return "", "", errOutsideTemplate
			}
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
	if !pgver.IsInstallable(v) {
		return 0, fmt.Errorf("invalid pg major version: %s (valid: %s)", ver, pgver.InstallableString())
	}
	return v, nil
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

func detectRegionFromNetworkCondition() string {
	return regionFromNetwork(networkProbe(get.ProbeOptions{}))
}

func regionFromNetwork(network get.Network) string {
	if region := strings.ToLower(strings.TrimSpace(network.Region)); region != "" {
		return region
	}
	if network.InternetAccess && network.Source == get.ViaCC {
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

func firstEnv(keys ...string) string {
	for _, key := range keys {
		if v := strings.TrimSpace(os.Getenv(key)); v != "" {
			return v
		}
	}
	return ""
}
