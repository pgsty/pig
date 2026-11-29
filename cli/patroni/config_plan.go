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

var errorURLTokenPattern = regexp.MustCompile(`[A-Za-z][A-Za-z0-9+.-]*://[^\s'"<>]+`)

// BuildSetPlan renders the logical Patronictl argv without executing it,
// redacting connection credentials in DCS URLs and preserving non-secret
// target selectors in next actions and verification commands.
// --yes deliberately has no representation here: a plan never mutates state.
func (o CommandOptions) BuildSetPlan(pairs []SetPair) *output.Plan {
	redactedDCS, _ := redactDCSURL(o.DCSURL)
	displayOpts := o
	displayOpts.DCSURL = redactedDCS
	nativeCommand := utils.ShellQuoteArgs(displayOpts.patronictlArgs("patronictl", BuildSetArgs(pairs, false)...))
	pairTokens := make([]string, 0, len(pairs))
	for _, pair := range pairs {
		pairTokens = append(pairTokens, pair.Token)
	}

	targetArgs, targetSafe := o.pigTargetArgs()
	applyAction := output.NextAction{
		Reason:   "rerun the original invocation with --yes to apply the reviewed Patroni configuration change (DCS URL credentials are omitted from the plan)",
		Required: true,
	}
	verifyDetail := "rerun pig pt list with the same target options"
	if targetSafe {
		executeParts := append([]string{"pig", "pt"}, targetArgs...)
		executeParts = append(executeParts, "set")
		executeParts = append(executeParts, pairTokens...)
		executeParts = append(executeParts, "--yes")
		applyAction = output.NextAction{
			Command:  utils.ShellQuoteArgs(executeParts),
			Reason:   "apply the reviewed Patroni configuration change",
			Required: true,
		}
		verifyDetail = utils.ShellQuoteArgs(append(append([]string{"pig", "pt"}, targetArgs...), "list"))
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
			"This plan contains caller-supplied configuration values and may contain sensitive data.",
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

// SetNextActions analyzes only PostgreSQL-routed pairs for default target options.
func SetNextActions(pgPairs []string) []output.NextAction {
	return (CommandOptions{}).SetNextActions(pgPairs)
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
				"pig pt restart CLUSTER --pending: " + strings.Join(analysis.RestartParams, ", ")
		}
		return []output.NextAction{{Reason: reason, Required: false}}
	}
	reason := "check cluster members after the configuration change"
	if analysis.RequiresRestart {
		reason = "identify CLUSTER before applying pending PostgreSQL restart parameters with " +
			"pig pt restart CLUSTER --pending: " + strings.Join(analysis.RestartParams, ", ")
	}
	listCmd := utils.ShellQuoteArgs(append(append([]string{"pig", "pt"}, targetArgs...), "list"))
	return []output.NextAction{{Command: listCmd, Reason: reason, Required: false}}
}

func (o CommandOptions) pigTargetArgs() ([]string, bool) {
	var args []string
	if o.ConfigFile != "" {
		args = append(args, "-c", o.ConfigFile)
	}
	if o.DBSU != "" {
		args = append(args, "--dbsu", o.DBSU)
	}
	if o.DCSURL != "" {
		redacted, changed := redactDCSURL(o.DCSURL)
		if changed {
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
// before rendering them in plans or error details. Only explicitly verified
// hierarchical URLs and bare host[:port] endpoints are kept; ambiguous or
// opaque inputs fail closed to "<redacted>".
func redactDCSURL(raw string) (string, bool) {
	if strings.TrimSpace(raw) == "" {
		return "", false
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
		return "", false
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

// redactErrorDetail scrubs configured DCS URLs and any inline URL credentials
// echoed in subprocess stderr before attaching them to structured results.
func redactErrorDetail(detail, rawDCSURL string) string {
	if detail == "" {
		return ""
	}
	if strings.TrimSpace(rawDCSURL) != "" {
		if redacted, changed := redactDCSURL(rawDCSURL); changed {
			detail = strings.ReplaceAll(detail, rawDCSURL, redacted)
			for _, part := range splitDCSEndpoints(rawDCSURL) {
				trimmed := strings.TrimSpace(part)
				if trimmed == "" {
					continue
				}
				if partRedacted, partChanged := redactSingleDCSURL(trimmed); partChanged {
					detail = strings.ReplaceAll(detail, trimmed, partRedacted)
				}
			}
		}
	}
	return errorURLTokenPattern.ReplaceAllStringFunc(detail, func(token string) string {
		core := strings.TrimRight(token, ".,;:)]}")
		suffix := token[len(core):]
		if !strings.ContainsAny(core, "@?#") {
			return token
		}
		redacted, _ := redactSingleDCSURL(core)
		return redacted + suffix
	})
}
