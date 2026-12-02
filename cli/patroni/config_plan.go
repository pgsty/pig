package patroni

import (
	"net"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"pig/internal/output"
	"pig/internal/utils"
)

// Only show bounded literal forms for known operational settings. Arbitrary
// strings and custom GUCs can hold credentials, including numeric tokens.
var planScalarLiteral = regexp.MustCompile("(?i)^(on|off|true|false|[+-]?[0-9]+([.][0-9]+)?(B|kB|MB|GB|TB|us|ms|s|min|h|d)?)$")

func visibleSetValue(pair SetPair) bool {
	_, value, _ := strings.Cut(pair.Token, "=")
	if value == "" || value == "null" {
		return true
	}
	if !planScalarLiteral.MatchString(value) {
		return false
	}
	switch strings.ToLower(pair.Key) {
	case "max_connections", "shared_buffers", "work_mem", "maintenance_work_mem",
		"effective_cache_size", "max_worker_processes", "max_replication_slots", "max_wal_senders":
		return true
	}
	_, ok := patroniScalarSetKeys[pair.Key]
	return ok
}

// BuildSetPlan renders the selected target and the ordered, redacted native argv.
// --yes deliberately has no representation in the native preview.
func (o CommandOptions) BuildSetPlan(pairs []SetPair) *output.Plan {
	displayOpts := o
	displayOpts.DCSURL, _ = redactDCSURL(o.DCSURL)
	displayPairs := make([]SetPair, len(pairs))
	pairTokens := make([]string, len(pairs))
	valuesVisible := true
	for i, pair := range pairs {
		if !visibleSetValue(pair) {
			pair.Token = pair.Key + "=<redacted>"
			valuesVisible = false
		}
		displayPairs[i] = pair
		pairTokens[i] = pair.Token
	}
	nativeCommand := utils.ShellQuoteArgs(displayOpts.patronictlArgs("patronictl", BuildSetArgs(displayPairs, false)...))

	targetArgs, targetSafe := o.pigTargetArgs()
	applyAction := output.NextAction{
		Reason:   "rerun the original invocation with --yes to apply the change using the original values and target",
		Required: true,
	}
	if targetSafe && valuesVisible {
		executeParts := append([]string{"pig", "pt"}, targetArgs...)
		executeParts = append(executeParts, "set", "--yes")
		applyAction.Command = utils.ShellQuoteArgs(append(executeParts, pairTokens...))
		applyAction.Reason = "apply the reviewed Patroni configuration change"
	}
	verifyDetail := "rerun pig pt list with the same target options"
	if targetSafe {
		verifyDetail = utils.ShellQuoteArgs(o.pigListArgs(targetArgs))
	}

	pgPairs := PostgreSQLSetTokens(pairs)
	nextActions := []output.NextAction{applyAction}
	nextActions = append(nextActions, o.SetNextActions(pgPairs)...)

	return &output.Plan{
		Command:      nativeCommand,
		Boundary:     "pt:dcs-config",
		Confirmation: "patronictl",
		Actions: []output.Action{
			{Step: 1, Description: "Use the selected Patronictl configuration"},
			{Step: 2, Description: "Run one ordered patronictl edit-config operation"},
		},
		Affects: []output.Resource{{
			Type:   "dcs_config",
			Name:   "patroni",
			Impact: "update",
			Detail: strings.Join(pairTokens, ", "),
		}},
		Expected: "Patronictl displays and applies one dynamic-configuration diff",
		Risks: []string{
			"DCS configuration mistakes can affect every cluster member.",
		},
		Preconditions: []output.Check{
			{Name: "patroni config", Status: "selected", Detail: o.configPath()},
			{Name: "patronictl command", Status: "planned", Detail: nativeCommand},
		},
		Verifications: []output.Check{{
			Name: "cluster members", Status: "manual", Detail: verifyDetail,
		}},
		NextActions: nextActions,
	}
}

// SetNextActions analyzes only PostgreSQL-routed pairs while preserving safe
// target options (and omitting copyable commands when DCS credentials were redacted).
func (o CommandOptions) SetNextActions(pgPairs []string) []output.NextAction {
	if len(pgPairs) == 0 {
		return nil
	}
	analysis := AnalyzePGConfigPairs(pgPairs)
	targetArgs, targetSafe := o.pigTargetArgs()
	if !targetSafe {
		reason := "rerun pig pt list with the same target options to check cluster members after the configuration change"
		if analysis.RequiresRestart {
			reason = "rerun pig pt list with the same target options to identify CLUSTER before applying pending PostgreSQL restart parameters with " +
				"pig pt restart CLUSTER --pending (using the same target options): " + strings.Join(analysis.RestartParams, ", ")
		}
		return []output.NextAction{{Reason: reason, Required: false}}
	}
	reason := "check cluster members after the configuration change"
	if analysis.RequiresRestart {
		restartCmd := utils.ShellQuoteArgs(o.pigRestartArgs(targetArgs))
		reason = "identify CLUSTER before applying pending PostgreSQL restart parameters with " +
			restartCmd + ": " + strings.Join(analysis.RestartParams, ", ")
	}
	listCmd := utils.ShellQuoteArgs(o.pigListArgs(targetArgs))
	return []output.NextAction{{Command: listCmd, Reason: reason, Required: false}}
}

func (o CommandOptions) pigListArgs(targetArgs []string) []string {
	args := append([]string{"pig", "pt"}, targetArgs...)
	return append(args, "list")
}

func (o CommandOptions) pigRestartArgs(targetArgs []string) []string {
	args := append([]string{"pig", "pt"}, targetArgs...)
	return append(args, "restart", "CLUSTER", "--pending")
}

func (o CommandOptions) pigTargetArgs() ([]string, bool) {
	var args []string
	if o.ConfigFile != "" {
		if strings.TrimSpace(o.ConfigFile) == "" {
			return nil, false
		}
		args = append(args, "-c", o.ConfigFile)
	}
	if o.DBSU != "" {
		if strings.TrimSpace(o.DBSU) == "" {
			return nil, false
		}
		args = append(args, "--dbsu", o.DBSU)
	}
	if o.DCSURL != "" {
		redacted, changed := redactDCSURL(o.DCSURL)
		if changed || redacted == "" {
			return nil, false
		}
		args = append(args, "--dcs-url", redacted)
	}
	if o.Insecure {
		args = append(args, "--insecure")
	}
	return args, true
}

// redactDCSURL strips userinfo, query parameters, and fragments from DCS URLs
// before rendering them in plans or structured diagnostics. Only explicitly
// verified hierarchical URLs and bare host[:port] endpoints are kept; ambiguous,
// blank, or opaque inputs fail closed to "<redacted>".
func redactDCSURL(raw string) (string, bool) {
	if raw == "" {
		return "", false
	}
	if strings.TrimSpace(raw) == "" {
		return "<redacted>", true
	}
	parts := splitDCSEndpoints(raw)
	anyChanged := false
	for i, part := range parts {
		if strings.TrimSpace(part) == "" {
			return "<redacted>", true
		}
		redacted, changed := redactSingleDCSURL(part)
		if redacted == "<redacted>" {
			return "<redacted>", true
		}
		parts[i] = redacted
		if changed {
			anyChanged = true
		}
	}
	return strings.Join(parts, ","), anyChanged
}

// splitDCSEndpoints splits comma-separated endpoints only before any query (?)
// or fragment (#), preventing commas inside query values from leaking as separate endpoints.
func splitDCSEndpoints(raw string) []string {
	var parts []string
	start := 0
	for i := 0; i < len(raw); i++ {
		switch raw[i] {
		case '?', '#':
			return append(parts, raw[start:])
		case ',':
			parts = append(parts, raw[start:i])
			start = i + 1
		}
	}
	return append(parts, raw[start:])
}

func redactSingleDCSURL(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "<redacted>", true
	}
	if strings.ContainsAny(trimmed, " \t\r\n") {
		return "<redacted>", true
	}
	if strings.Contains(trimmed, "://") {
		return redactHierarchicalURL(trimmed)
	}
	if isSafeBareEndpoint(trimmed) {
		return trimmed, false
	}
	return "<redacted>", true
}

func redactHierarchicalURL(trimmed string) (string, bool) {
	u, err := url.Parse(trimmed)
	if err != nil || u.Scheme == "" || u.Opaque != "" || u.Host == "" || strings.Contains(u.Host, "@") {
		return "<redacted>", true
	}
	if !isSafeHost(u.Hostname()) || (u.Port() != "" && !isASCIIPort(u.Port())) {
		return "<redacted>", true
	}
	if strings.Contains(u.Path, "@") || strings.Contains(u.EscapedPath(), "@") || (u.User == nil && strings.Contains(trimmed, "@")) {
		return "<redacted>", true
	}
	changed := false
	if u.User != nil {
		u.User = url.User("redacted")
		changed = true
	}
	if u.RawQuery != "" || u.ForceQuery || strings.Contains(trimmed, "?") {
		u.RawQuery = "redacted"
		u.ForceQuery = false
		changed = true
	}
	if u.Fragment != "" || strings.Contains(trimmed, "#") {
		u.Fragment = "redacted"
		changed = true
	}
	if !changed {
		return trimmed, false
	}
	return u.String(), true
}

func isSafeBareEndpoint(s string) bool {
	if s == "" || strings.ContainsAny(s, "@?#/\\ \t\r\n") {
		return false
	}
	if strings.Contains(s, ":") {
		host, port, err := net.SplitHostPort(s)
		if err != nil || !isASCIIPort(port) {
			return false
		}
		return isSafeHost(host)
	}
	return isSafeHost(s)
}

func isASCIIPort(port string) bool {
	if port == "" {
		return false
	}
	for i := 0; i < len(port); i++ {
		if port[i] < '0' || port[i] > '9' {
			return false
		}
	}
	n, err := strconv.Atoi(port)
	return err == nil && n >= 1 && n <= 65535
}

func isSafeHost(host string) bool {
	if host == "" {
		return false
	}
	if net.ParseIP(host) != nil {
		return true
	}
	if strings.HasPrefix(host, "-") {
		return false
	}
	for i := 0; i < len(host); i++ {
		c := host[i]
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '.' || c == '-' || c == '_'
		if !ok {
			return false
		}
	}
	return true
}

// safeListErrorDetail produces a PIG-owned diagnostic string for structured
// list/status failures without forwarding raw subprocess stderr that may echo
// relative auth queries, schemeless credentials, or bearer tokens.
func (o CommandOptions) safeListErrorDetail(summary string) string {
	detail := summary + " (config=" + o.configPath()
	if o.DCSURL != "" {
		redacted, _ := redactDCSURL(o.DCSURL)
		detail += ", dcs=" + redacted
	}
	return detail + "; raw patronictl output withheld)"
}
