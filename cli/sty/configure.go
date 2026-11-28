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
	"pig/internal/utils"
	"pig/inventory"
	"slices"
	"strconv"
	"strings"
	"time"
)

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
	templateDoc, err := inventory.Parse(mode+".yml", templateBytes)
	if err != nil {
		return output.Fail(output.CodeStyConfigureFailed, fmt.Sprintf("failed to parse inventory template: %v", err))
	}
	previewPGVersion := previewEffectivePGVersionDoc(templateDoc, mode, pgVer)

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
	if err := validateConfigureIPReplacementPlanDoc(templateDoc, mode, primaryIPs); err != nil {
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
		TemplateDoc:      templateDoc,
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
	if !pgver.IsInstallable(v) {
		return 0, fmt.Errorf("invalid pg major version: %s (valid: %s)", ver, pgver.InstallableString())
	}
	return v, nil
}

func previewEffectivePGVersionDoc(doc *inventory.Document, mode string, requested int) int {
	templateVersion := configureTemplatePGVersion(doc.Mutate().AllVars(), mode)
	return chooseEffectivePGVersion(mode, requested, templateVersion)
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
