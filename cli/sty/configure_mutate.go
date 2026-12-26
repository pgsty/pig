package sty

import (
	"crypto/rand"
	"fmt"
	"math/big"
	"pig/internal/output"
	"pig/internal/pgver"
	"pig/inventory"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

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
	hosts := doc.Topology().Hosts
	for index, replacement := range primaryIPs {
		source := fmt.Sprintf("10.10.10.%d", index+10)
		if source == replacement {
			continue
		}
		if _, replaced := consumed[replacement]; replaced {
			continue
		}
		// Ansible merges a host across groups even without a duplicate YAML key.
		if slices.Contains(hosts, source) && slices.Contains(hosts, replacement) {
			return fmt.Errorf("--ip value at position %d collides with unreplaced template key %s", index+1, replacement)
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
	cursor, scan := 0, 0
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
			cursor, scan, changed = end, end, true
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

func renderTemplateDocument(prepared *templateMutationResult, opts mutationOptions) (*templateMutationResult, error) {
	placeholderResult := replaceConfigurePlaceholdersDetailed(string(prepared.Document.Bytes()), opts)
	doc, err := inventory.Parse(opts.Mode+".yml", []byte(placeholderResult.Content))
	if err != nil {
		return nil, fmt.Errorf("failed to parse inventory template: %w", err)
	}
	mutation := doc.Mutate()
	globals := mutation.AllVars()
	warnings := discardedIPWarnings(placeholderResult)
	if opts.PGVersion > 0 && opts.PGVersion == prepared.EffectivePGVersion && !pgMajorTemplateMode.MatchString(opts.Mode) {
		warnings = append(warnings, pgVersionOverrideWarnings(doc, opts.PGVersion)...)
	}
	warnings = append(warnings, prepared.Warnings...)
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
	if shouldSetLocale(prepared.EffectivePGVersion, opts.LocaleAvailable) {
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
		Document: committed, EffectivePGVersion: prepared.EffectivePGVersion, Generated: generated, Warnings: warnings,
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

// Resolve the major and check the template before IP selection or external preflight.
func preparePGTemplate(doc *inventory.Document, mode string, requested int) (*templateMutationResult, error) {
	if err := validateTemplateMajor(mode, requested); err != nil {
		return nil, err
	}
	templateVersion, clusterPin := configureTemplatePGVersion(doc, mode)
	major, kernel := resolveTemplatePGVersion(doc, mode, requested, templateVersion)
	scopes := templatePGScopes(doc, kernel, major)
	// A version in a nested list of remote monitoring targets does not
	// configure PostgreSQL on any inventory host.
	if requested != 0 && templateVersion == 0 && kernel == "" && !slices.ContainsFunc(scopes, pgScope.declaresPG) {
		return nil, commandFailedf(output.CodeStyConfigureInvalidArgs, "template %s has no PostgreSQL settings. Omit --pg", mode)
	}
	if citusUnsupported(mode, scopes) {
		return &templateMutationResult{
			Document: doc, EffectivePGVersion: templateVersion,
			Warnings: []string{"Citus does not support PostgreSQL 20. Keeping the template's original PostgreSQL settings."},
		}, nil
	}
	if err := validateKernelPGVersion(scopes, mode, kernel, requested, templateVersion); err != nil {
		return nil, err
	}
	var warnings []string
	if templateKernel(mode) == "mongo" && major == 19 {
		warnings = append(warnings, "Mongo on PostgreSQL 19 requires PG 19 DocumentDB packages on the deployment hosts. Use PostgreSQL 16–18 if those packages are unavailable.")
	}
	if requested > 0 && major != requested {
		warnings = append(warnings, fmt.Sprintf("pg_version %d ignored: %s template pins PostgreSQL %d", requested, mode, major))
	}
	mutation := doc.Mutate()
	if major != templateVersion {
		if err := setTemplateMajor(mutation, clusterPin, major); err != nil {
			return nil, err
		}
		// Re-evaluate inheritance after a major edit.
		scopes = templatePGScopes(mutation.Document(), kernel, major)
		if err := rewritePGPackages(mutation, scopes, mode, templateVersion, major); err != nil {
			return nil, err
		}
	}
	if err := applyKernelPins(mutation, scopes); err != nil {
		return nil, err
	}
	beta := pgver.IsBeta(major)
	if beta || (mode == "pg19" && major == 19) {
		enabled, err := configureBetaRepoModules(mutation.AllVars(), beta)
		if err != nil {
			return nil, err
		}
		if beta && !enabled {
			warnings = append(warnings, fmt.Sprintf(
				"beta repo module not enabled: no all.vars repo module list with 'pgsql' in template, add 'beta' manually for PG%d packages", major))
		}
	}
	return &templateMutationResult{Document: mutation.Document(), EffectivePGVersion: major, Warnings: warnings}, nil
}

func setTemplateMajor(m *inventory.Mutation, pin *inventory.Value, major int) error {
	if pin != nil {
		return m.Set(pin.Path, major)
	}
	globals := m.AllVars()
	return globals.Set("pg_version", major, insertAfterExisting(globals, "node_repo_modules")...)
}

func rewritePGPackages(m *inventory.Mutation, scopes []pgScope, mode string, old, major int) error {
	if mode == "fat" {
		return rewriteScopedPGPackages(m, scopes, old, major, "pg_extensions", "pg_packages")
	}
	return rewriteScopedPGPackages(m, scopes, old, major,
		"repo_packages", "repo_extra_packages", "pg_extensions", "pg_packages", "node_packages", "node_default_packages")
}

// Pigsty accepts comma- or whitespace-separated package aliases in each scalar.
// Replace only complete aliases from roles/node_id/vars, preserving separators.
var pgPackageToken = regexp.MustCompile(`[^,[:space:]\p{Z}\x{85}]+`)

func rewritePGPackageAlias(token, from, to string) string {
	prefix, suffix, group := strings.Cut(token, "-")
	if from == "" {
		// Older standalone templates may lack both a pin and role defaults.
		if prefix != "pg18" && prefix != "pg19" {
			return token
		}
	} else if prefix != from {
		return token
	}
	if !group {
		return to
	}
	switch suffix {
	case "mini", "core", "full", "main", "client", "server", "devel", "basic",
		"time", "gis", "rag", "fts", "olap", "feat", "lang", "type",
		"util", "func", "admin", "stat", "sec", "fdw", "sim", "etl":
		return to + "-" + suffix
	}
	return token
}

func rewriteScopedPGPackages(m *inventory.Mutation, scopes []pgScope, old, major int, keys ...string) error {
	from, to := "", "pg"+strconv.Itoa(major)
	if old > 0 {
		from = "pg" + strconv.Itoa(old)
	}
	replaceAlias := func(token string) string { return rewritePGPackageAlias(token, from, to) }
	for _, scope := range scopes {
		if scope.major != major {
			continue
		}
		for _, key := range keys {
			value, ok := scope.vars.LookupKey(key)
			if !ok {
				continue
			}
			items := value.Sequence
			if value.Scalar != nil {
				items = []inventory.Value{*value}
			}
			for _, item := range items {
				text := literalString(&item)
				if updated := pgPackageToken.ReplaceAllStringFunc(text, replaceAlias); updated != text {
					if err := m.Set(item.Path, updated); err != nil {
						return err
					}
				}
			}
		}
	}
	return nil
}

func configureTemplatePGVersion(doc *inventory.Document, mode string) (int, *inventory.Value) {
	value, _ := doc.Lookup(inventory.AllVars("pg_version"))
	// demo/wool places its single selectable major in pg-meta, where a
	// global --pg would have no effect. Never flatten mixed inventories.
	if value == nil && mode == "demo/wool" && len(doc.PathsByKey("pg_version")) == 1 {
		pin, _ := doc.Lookup(inventory.Keys("all", "children", "pg-meta", "vars", "pg_version"))
		if major := inventoryPGMajor(pin); major > 0 {
			return major, pin
		}
	}
	return inventoryPGMajor(value), nil
}

// Pigsty's named templates have narrower package sets than a custom inventory.
func validateTemplateMajor(mode string, requested int) error {
	if requested == 0 {
		return nil
	}
	var supported []int
	switch mode {
	case "infra":
		return commandFailedf(output.CodeStyConfigureInvalidArgs, "template %s does not configure a PostgreSQL cluster. Omit --pg", mode)
	case "demo/kernel":
		return commandFailedf(output.CodeStyConfigureInvalidArgs, "template %s defines per-cluster PostgreSQL majors and does not accept --pg", mode)
	case "vibe", "app/insforge", "app/keycloak": // AGE, insforge_pg_utils and Keycloak stop at PG 18.
		supported = []int{15, 16, 17, 18}
	case "app/discourse": // Discourse requires matching majors with its upstream PG 18 image.
		supported = []int{18}
	case "fat", "rich", "docker", "supabase", "app/supa", "fork/pgsql", "demo/demo", "demo/saas", "ha/citus", "build/oss":
		supported = []int{15, 16, 17, 18, 19}
	case "app/jumpserver":
		supported = []int{16, 17, 18, 19}
	case "pg19":
		supported = []int{19}
	default:
		return nil
	}
	if !slices.Contains(supported, requested) {
		return commandFailedf(output.CodeStyConfigureInvalidArgs, "template %s does not support PostgreSQL %d (supported majors: %v)", mode, requested, supported)
	}
	return nil
}

// Empty lists denote kernels bound to the major declared in the installed template.
var forkTemplateMajors = map[string][]int{
	"agens": {}, "ivory": {}, "pgtde": {}, "polar": {},
	"mysql": {19}, "mimus": {19}, "mssql": {18, 17},
	"mongo": {16, 17, 18, 19}, "oriole": {16, 17, 18}, "pgedge": {15, 16, 17, 18, 19},
}

func templateKernel(mode string) string {
	name, fork := strings.CutPrefix(mode, "fork/")
	if name == "halo" {
		return "mysql"
	}
	if _, known := forkTemplateMajors[name]; known || (fork && name != "pgsql" && name != "citus") {
		return name
	}
	return ""
}

// Return the effective major and the kernel whose cluster declarations must follow it.
func resolveTemplatePGVersion(doc *inventory.Document, mode string, requested, templateVersion int) (int, string) {
	if pgMajorTemplateMode.MatchString(mode) {
		if templateVersion == 0 {
			templateVersion, _ = strconv.Atoi(strings.TrimPrefix(mode, "pg"))
		}
		return templateVersion, ""
	}
	kernel := templateKernel(mode)
	if requested > 0 {
		return requested, kernel
	}
	if templateVersion != 0 {
		return templateVersion, ""
	}
	if kernel == "mysql" || kernel == "mimus" || kernel == "mssql" {
		if len(doc.PathsByKey("pg_version")) != 0 {
			return 0, ""
		}
		return forkTemplateMajors[kernel][0], kernel
	}
	return 0, ""
}

func validateKernelPGVersion(scopes []pgScope, mode, kernel string, requested, templateVersion int) error {
	if kernel == "" || requested == 0 {
		return nil
	}
	supported := forkTemplateMajors[kernel]
	if (kernel == "pgtde" || kernel == "ivory") && templateVersion == 19 {
		// These PG19 templates can also select the PG18 kernel bundle.
		supported = []int{18, 19}
	} else if len(supported) == 0 {
		supported = declaredKernelMajors(scopes, kernel, templateVersion)
		if kernel == "pgtde" {
			supported = slices.DeleteFunc(supported, func(v int) bool { return v != 18 && v != 19 })
		}
	}
	if !slices.Contains(supported, requested) {
		return commandFailedf(output.CodeStyConfigureInvalidArgs, "kernel template %s does not support PostgreSQL %d (supported majors: %v)", mode, requested, supported)
	}
	return nil
}

func declaredKernelMajors(scopes []pgScope, kernel string, templateVersion int) []int {
	var majors []int
	// A cluster or host pin overrides the global default for a dedicated fork.
	// Walk the same inherited scopes as the rewrite, reading the original pins.
	for _, scope := range scopes {
		if scope.kernel != kernel || scope.vars == nil || slices.Equal(scope.vars.Path, inventory.AllVars()) {
			continue
		}
		if pin, ok := scope.vars.LookupKey("pg_version"); ok {
			if v := inventoryPGMajor(pin); v > 0 && !slices.Contains(majors, v) {
				majors = append(majors, v)
			}
		}
	}
	if len(majors) > 0 {
		slices.Sort(majors)
		return majors
	}
	if templateVersion > 0 {
		return []int{templateVersion}
	}
	return nil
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

func inventoryPGMajor(value *inventory.Value) int {
	if value == nil || value.Scalar == nil || (value.Scalar.Kind != inventory.IntegerScalar && value.Scalar.Kind != inventory.StringScalar) {
		return 0
	}
	v, err := strconv.Atoi(fmt.Sprint(value.Scalar.Value))
	if err != nil {
		return 0
	}
	return v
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

func configureBetaRepoModules(globals *inventory.MappingEditor, beta bool) (bool, error) {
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
		hasBeta := slices.Contains(modules, "beta")
		if beta == hasBeta {
			enabled = enabled || hasBeta
			continue
		}
		if beta {
			pgsql := slices.Index(modules, "pgsql")
			if pgsql < 0 {
				continue
			}
			modules = slices.Insert(modules, pgsql+1, "beta")
			enabled = true
		} else {
			modules = slices.DeleteFunc(modules, func(module string) bool { return module == "beta" })
		}
		if err := globals.Set(key, strings.Join(modules, ",")); err != nil {
			return false, err
		}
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
		if _, exists := globals.Lookup(locale.key); !exists {
			if err := globals.Set(locale.key, "C.UTF-8", inventory.AfterKey(anchor), inventory.WithInlineComment(locale.comment)); err != nil {
				return err
			}
		}
		anchor = locale.key
	}
	return nil
}

func replacePasswordsInMutation(mutation *inventory.Mutation) ([]string, error) {
	keys, tokens := inventory.TemplatePasswordKeys(), inventory.TemplatePasswordTokens()
	generated := make([]string, 0, len(keys)+len(tokens))
	for _, key := range keys {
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

	for _, token := range tokens {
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
	maxVal := big.NewInt(int64(len(passwordAlphabet)))
	for i := 0; i < length; i++ {
		n, err := rand.Int(rand.Reader, maxVal)
		if err != nil {
			return "", err
		}
		out[i] = passwordAlphabet[n.Int64()]
	}
	return string(out), nil
}
