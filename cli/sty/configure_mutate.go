package sty

import (
	"crypto/rand"
	"fmt"
	"math/big"
	"pig/internal/pgver"
	"pig/inventory"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

type mutationOptions struct {
	Mode             string
	TemplateDoc      *inventory.Document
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
	doc, err := inventory.Parse(mode+".yml", []byte(content))
	if err != nil {
		return fmt.Errorf("failed to parse inventory template: %w", err)
	}
	return validateConfigureIPReplacementPlanDoc(doc, mode, primaryIPs)
}

func validateConfigureIPReplacementPlanDoc(doc *inventory.Document, mode string, primaryIPs []string) error {
	if len(primaryIPs) == 0 || strings.HasPrefix(mode, "build/") {
		return nil
	}
	if len(primaryIPs) > MaxConfigureIPs {
		primaryIPs = primaryIPs[:MaxConfigureIPs]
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
	if opts.TemplateDoc != nil {
		if err := validateConfigureIPReplacementPlanDoc(opts.TemplateDoc, opts.Mode, configureMutationIPs(opts)); err != nil {
			return nil, err
		}
	} else if err := validateConfigureIPReplacementPlan(content, opts.Mode, configureMutationIPs(opts)); err != nil {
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
	if pgver.IsBeta(effectiveVersion) {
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
