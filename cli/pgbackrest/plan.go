package pgbackrest

import (
	"errors"
	"fmt"
	"regexp"
	"strings"

	"pig/internal/output"
	"pig/internal/utils"
)

const pgBackRestBoundary = "pb:pgbackrest-only"

// expireDryRun runs pgbackrest expire --dry-run and returns its combined
// output. Injectable for tests. INFO console logging is forced so the preview
// detail is present regardless of the config file's console log level.
var expireDryRun = func(cfg *Config, opts *ExpireOptions) (string, error) {
	args := []string{"--dry-run", "--log-level-console=info"}
	if opts != nil && opts.Set != "" {
		args = append(args, "--set="+opts.Set)
	}
	return RunPgBackRestOutput(cfg, "expire", args)
}

// planConfig resolves the effective config for plan display so plans show the
// stanza and data directory execution would actually use. Resolution itself
// only reads the config file (any further plan-time work, like the expire
// dry-run, is the plan builder's own documented behavior). On failure, the
// plan retains caller-selected flags and the error explains the unresolved target.
func planConfig(cfg *Config) (*Config, error) {
	eff, err := GetTargetConfig(cfg)
	if err != nil {
		return cfg.withDefaults(), err
	}
	return eff, nil
}

func blockedStanzaPlan(command, confirmation string, err error) *output.Plan {
	return &output.Plan{Command: command, Boundary: pgBackRestBoundary, Confirmation: confirmation,
		Preconditions: []output.Check{{Name: "stanza selection", Status: "blocked", Detail: err.Error()}}}
}

// commandConfig merges the user-provided config with the resolved stanza so
// rebuilt commands replay against a deterministic target: user flags
// (--config/--repo/--dbsu) are preserved verbatim, and the stanza is pinned
// from auto-detection when the user did not specify one. Pass a nil effCfg to
// skip pinning (e.g. when stanza selection is ambiguous).
func commandConfig(userCfg, effCfg *Config) *Config {
	out := &Config{}
	if userCfg != nil {
		*out = *userCfg
	}
	out.DbSU = utils.GetDBSU(out.DbSU)
	if out.Stanza == "" && effCfg != nil {
		out.Stanza = effCfg.Stanza
	}
	return out
}

func unresolvedConfigCheck() output.Check {
	return output.Check{
		Name:   "config resolution",
		Status: "unresolved",
		Detail: "pgBackRest config could not be read; stanza and data directory shown as defaults",
	}
}

// BuildRestorePlan returns a side-effect-free primitive plan for pgBackRest restore.
func BuildRestorePlan(cfg *Config, opts *RestoreOptions) *output.Plan {
	if err := ValidateRestoreOptions(opts); err != nil {
		return &output.Plan{Command: "pig pb restore --plan", Boundary: pgBackRestBoundary, Confirmation: "required",
			Preconditions: []output.Check{{Name: "recovery target", Status: "blocked", Detail: err.Error()}}}
	}
	effCfg, configErr := planConfig(cfg)
	cmdCfg := commandConfig(cfg, effCfg)
	if _, ambiguous := errors.AsType[ambiguousStanzas](configErr); ambiguous {
		return blockedStanzaPlan(buildRestoreCommand(cmdCfg, opts, true, false), "required", configErr)
	}
	normalizedTime := normalizeTime(opts.Time)
	// Commands render from the same normalization pass as the displayed
	// target, so a time-only input crossing midnight between two normalize
	// calls can never make the plan text and the replay command disagree.
	cmdOpts := *opts
	cmdOpts.Time = normalizedTime
	dataDir := getDataDir(effCfg, opts.DataDir)
	targetType, targetValue := determineRestoreTarget(opts, normalizedTime)
	targetDetail := targetType
	if targetValue != "" {
		targetDetail = fmt.Sprintf("%s=%s", targetType, targetValue)
	}
	if opts.Set != "" {
		targetDetail = strings.TrimSpace(targetDetail + " backup_set=" + opts.Set)
	}
	if action := determineTargetAction(opts); action != "" {
		targetDetail = strings.TrimSpace(targetDetail + " target_action=" + action)
	}
	if opts.TargetTimeline != "" {
		targetDetail = strings.TrimSpace(targetDetail + " target_timeline=" + opts.TargetTimeline)
	}

	plan := &output.Plan{
		Command:      buildRestoreCommand(cmdCfg, &cmdOpts, true, false),
		Boundary:     pgBackRestBoundary,
		Confirmation: "required",
		Actions: []output.Action{
			{Step: 1, Description: "Validate restore target and pgBackRest parameters"},
			{Step: 2, Description: "Check that the target PostgreSQL data directory is not running"},
			{Step: 3, Description: "Execute pgBackRest restore only; do not stop/start PostgreSQL or Patroni"},
			{Step: 4, Description: "Leave post-restore startup, promotion, and HA validation to the caller"},
		},
		Affects: []output.Resource{
			{Type: "data_dir", Name: dataDir, Impact: "overwrite", Detail: "pgBackRest restore target"},
			{Type: "repository", Name: restoreRepoName(effCfg), Impact: "read", Detail: "backup source"},
			{Type: "service", Name: "patroni/postgresql", Impact: "not-managed", Detail: "primitive boundary does not manage lifecycle"},
		},
		Expected: "pgBackRest restore completes; PostgreSQL and Patroni lifecycle remain unchanged",
		Risks: []string{
			"Restore can overwrite the target PostgreSQL data directory.",
			"This primitive does not stop Patroni, stop PostgreSQL, start PostgreSQL, promote, or verify HA state.",
			"Use pig pitr for orchestrated recovery on managed Pigsty clusters.",
		},
		Preconditions: []output.Check{
			{Name: "recovery target", Status: "required", Detail: targetDetail},
			{Name: "postgres stopped", Status: "required", Detail: fmt.Sprintf("%s must not be running", dataDir)},
			{Name: "pgbackrest stanza", Status: "required", Detail: restoreStanzaName(effCfg)},
			{Name: "patroni lifecycle", Status: "not-managed", Detail: "pb restore will not pause, stop, or rejoin Patroni"},
		},
		Verifications: []output.Check{
			{Name: "restore command", Status: "pending", Detail: "pgBackRest restore exit status"},
			{Name: "post restore state", Status: "manual", Detail: "start and validate PostgreSQL explicitly"},
		},
		NextActions: []output.NextAction{
			{Command: buildRestoreCommand(cmdCfg, &cmdOpts, false, true), Reason: "execute low-level pgBackRest restore after explicit confirmation", Required: true},
			{Command: "pig pitr ... --plan", Reason: "orchestrated restore with PostgreSQL and Patroni lifecycle", Required: false},
			{Command: "pig pg status", Reason: "inspect local PostgreSQL state before and after restore", Required: false},
			{Command: infoCommand(cmdCfg), Reason: "inspect available backup sets", Required: false},
		},
	}
	if configErr != nil {
		plan.Preconditions = append(plan.Preconditions, unresolvedConfigCheck())
	}
	return plan
}

// BuildExpirePlan previews native expiry as DBSU. The dry run reads the repository
// and may write logs or locks. Only recognized expiry records enter the plan.
func BuildExpirePlan(cfg *Config, opts *ExpireOptions) *output.Plan {
	if opts == nil {
		opts = &ExpireOptions{}
	}
	effCfg, configErr := planConfig(cfg)
	cmdCfg := commandConfig(cfg, effCfg)
	target := "retention policy"
	confirmation := "recommended"
	targeted := opts.Set != ""
	if targeted {
		target = "backup set " + opts.Set
		confirmation = "required"
	}
	if _, ambiguous := errors.AsType[ambiguousStanzas](configErr); ambiguous {
		return blockedStanzaPlan(buildExpireCommand(cmdCfg, opts, true, false), confirmation, configErr)
	}
	repo := "auto"
	if effCfg.Repo != "" {
		repo = "repo" + effCfg.Repo
	} else {
		target += " (pgBackRest may expire backups in multiple repositories)"
	}
	plan := &output.Plan{
		Command:      buildExpireCommand(cmdCfg, opts, true, false),
		Boundary:     pgBackRestBoundary,
		Confirmation: confirmation,
		Actions: []output.Action{
			{Step: 1, Description: "Resolve pgBackRest stanza and repository"},
			{Step: 2, Description: "Preview pgBackRest expire scope"},
			{Step: 3, Description: "Execute pgBackRest expire only when run without --plan"},
		},
		Affects: []output.Resource{
			{Type: "repository", Name: repo, Impact: "delete", Detail: target},
		},
		Expected: "Expired backups and WAL archives are removed by pgBackRest policy",
		Risks: []string{
			"Expired backup files and WAL archives may be permanently deleted.",
			"This primitive does not validate PostgreSQL or Patroni recovery posture.",
		},
		Preconditions: []output.Check{
			{Name: "pgbackrest stanza", Status: "required", Detail: restoreStanzaName(effCfg)},
			{Name: "expire target", Status: "planned", Detail: target},
		},
		NextActions: []output.NextAction{
			{Command: buildExpireCommand(cmdCfg, opts, false, targeted), Reason: "execute backup expiration", Required: true},
			{Command: infoCommand(cmdCfg), Reason: "verify retained backup sets", Required: false},
		},
	}
	if configErr != nil {
		plan.Preconditions = append(plan.Preconditions, unresolvedConfigCheck())
		return plan
	}
	if out, err := expireDryRun(effCfg, opts); err == nil {
		var partial bool
		plan.DryRunOutput, partial = expirePreview(out)
		check := output.Check{Name: "dry run", Status: "ok", Detail: "native pgbackrest expire --dry-run completed"}
		if partial {
			check.Status = "partial"
			check.Detail = "native dry run completed with warnings or unrecognized expiration records; review the native preview before applying"
		}
		plan.Verifications = append(plan.Verifications, check)
	} else {
		plan.Verifications = append(plan.Verifications, output.Check{
			Name: "dry run", Status: "unavailable", Detail: commandFailure("expire", err).Error()})
	}
	return plan
}

// BuildDeletePlan returns a side-effect-free primitive plan for pgBackRest stanza-delete.
func BuildDeletePlan(cfg *Config, opts *DeleteOptions) *output.Plan {
	if opts == nil {
		opts = &DeleteOptions{}
	}
	effCfg, configErr := planConfig(cfg)
	stanzas, ambiguous := errors.AsType[ambiguousStanzas](configErr)
	cmdCfg := commandConfig(cfg, effCfg)
	plan := &output.Plan{
		Command:      buildDeleteCommand(cmdCfg, true, false),
		Boundary:     pgBackRestBoundary,
		Confirmation: "required",
		Actions: []output.Action{
			{Step: 1, Description: "Resolve pgBackRest stanza"},
			{Step: 2, Description: "Delete the stanza and all backups only when explicitly confirmed"},
		},
		Affects: []output.Resource{
			{Type: "stanza", Name: restoreStanzaName(effCfg), Impact: "delete", Detail: "all backups for stanza"},
			{Type: "repository", Name: restoreRepoName(effCfg), Impact: "delete", Detail: "stanza backup contents"},
		},
		Expected: "pgBackRest stanza and all associated backups are deleted",
		Risks: []string{
			"Stanza deletion is irreversible.",
			"All backups for the stanza are permanently removed.",
		},
		Preconditions: []output.Check{
			{Name: "explicit confirmation", Status: "required", Detail: "rerun with --yes for structured execution"},
			{Name: "pgbackrest stanza", Status: "required", Detail: restoreStanzaName(effCfg)},
		},
		NextActions: []output.NextAction{
			{Command: buildDeleteCommand(cmdCfg, false, true), Reason: "execute irreversible stanza deletion", Required: true},
			{Command: infoCommand(cmdCfg), Reason: "inspect backup inventory before deletion", Required: false},
		},
	}
	if configErr != nil && !ambiguous {
		plan.Preconditions = append(plan.Preconditions, unresolvedConfigCheck())
	}
	if ambiguous {
		// A blocked plan must not read as "this will delete <first stanza>".
		ambiguousDetail := "ambiguous: " + strings.Join(stanzas, ", ")
		for i := range plan.Affects {
			if plan.Affects[i].Type == "stanza" {
				plan.Affects[i].Name = "ambiguous"
			}
		}
		for i := range plan.Preconditions {
			if plan.Preconditions[i].Name == "pgbackrest stanza" {
				plan.Preconditions[i].Detail = ambiguousDetail
			}
		}
		plan.Preconditions = append(plan.Preconditions, output.Check{
			Name: "stanza selection", Status: "blocked", Detail: configErr.Error()})
		plan.NextActions = deletePlanPreviewActions(cfg, stanzas)
	}
	return plan
}

// deletePlanPreviewActions renders one per-stanza `pb delete --plan` preview,
// preserving the caller's --config/--repo/--dbsu so replays hit the same
// pgBackRest deployment the refusal was raised against.
func deletePlanPreviewActions(cfg *Config, stanzas []string) []output.NextAction {
	actions := make([]output.NextAction, 0, len(stanzas))
	for _, stanza := range stanzas {
		pinned := commandConfig(cfg, nil)
		pinned.Stanza = stanza
		actions = append(actions, output.NextAction{
			Command:  buildDeleteCommand(pinned, true, false),
			Reason:   "preview deletion scope for stanza " + stanza,
			Required: false,
		})
	}
	return actions
}

// RestoreCommand renders a replayable `pig pb restore` invocation including
// user-provided global flags (--stanza/--config/--repo/--dbsu); the stanza is
// pinned from auto-detection when unspecified so replays are deterministic.
func RestoreCommand(cfg *Config, opts *RestoreOptions, plan bool, yes bool) string {
	effCfg, _ := planConfig(cfg)
	return buildRestoreCommand(commandConfig(cfg, effCfg), opts, plan, yes)
}

// ExpireCommand renders a replayable `pig pb expire` invocation (see RestoreCommand).
func ExpireCommand(cfg *Config, opts *ExpireOptions, plan bool, yes bool) string {
	effCfg, _ := planConfig(cfg)
	return buildExpireCommand(commandConfig(cfg, effCfg), opts, plan, yes)
}

// DeleteCommand renders a replayable `pig pb delete` invocation (see
// RestoreCommand). Callers must refuse ambiguous stanza selection
// (RequireExplicitStanza) before suggesting this command, so pinning the
// auto-detected stanza here is only ever the single configured one.
func DeleteCommand(cfg *Config, plan bool, yes bool) string {
	effCfg, _ := planConfig(cfg)
	return buildDeleteCommand(commandConfig(cfg, effCfg), plan, yes)
}

// commandPrefix renders the pig pb invocation prefix with the config-level
// flags so rebuilt commands target the same stanza/config/repo as the
// original invocation.
func commandPrefix(cfg *Config, subcommand string) []string {
	parts := []string{"pig", "pb", subcommand}
	if cfg == nil {
		return parts
	}
	if cfg.Stanza != "" {
		parts = append(parts, "--stanza", utils.ShellQuoteArg(cfg.Stanza))
	}
	if cfg.ConfigPath != "" && cfg.ConfigPath != DefaultConfigPath {
		parts = append(parts, "--config", utils.ShellQuoteArg(cfg.ConfigPath))
	}
	if cfg.Repo != "" {
		parts = append(parts, "--repo", utils.ShellQuoteArg(cfg.Repo))
	}
	if cfg.DbSU != "" {
		parts = append(parts, "--dbsu", utils.ShellQuoteArg(cfg.DbSU))
	}
	return parts
}

func infoCommand(cfg *Config) string {
	return strings.Join(commandPrefix(cfg, "info"), " ")
}

func buildRestoreCommand(cfg *Config, opts *RestoreOptions, includePlan bool, includeYes bool) string {
	parts := commandPrefix(cfg, "restore")
	if opts.Default {
		parts = append(parts, "--default")
	}
	if opts.Immediate {
		parts = append(parts, "--immediate")
	}
	if opts.Time != "" {
		// Normalized (timezone-completed, date-anchored) so replaying the
		// command later or elsewhere hits the same recovery point: a bare
		// "12:00:00" would otherwise re-resolve to the replay day.
		parts = append(parts, "--time", utils.ShellQuoteArg(normalizeTime(opts.Time)))
	}
	if opts.Name != "" {
		parts = append(parts, "--name", utils.ShellQuoteArg(opts.Name))
	}
	if opts.LSN != "" {
		parts = append(parts, "--lsn", utils.ShellQuoteArg(opts.LSN))
	}
	if opts.XID != "" {
		parts = append(parts, "--xid", utils.ShellQuoteArg(opts.XID))
	}
	if opts.Set != "" {
		parts = append(parts, "--set", utils.ShellQuoteArg(opts.Set))
	}
	if opts.DataDir != "" {
		parts = append(parts, "--data", utils.ShellQuoteArg(opts.DataDir))
	}
	if opts.Exclusive {
		parts = append(parts, "--exclusive")
	}
	if opts.TargetAction != "" {
		parts = append(parts, "--target-action", utils.ShellQuoteArg(opts.TargetAction))
	}
	if opts.TargetTimeline != "" {
		parts = append(parts, "--target-timeline", utils.ShellQuoteArg(opts.TargetTimeline))
	}
	if includeYes {
		parts = append(parts, "--yes")
	}
	if includePlan {
		parts = append(parts, "--plan")
	}
	if len(opts.ExtraArgs) > 0 {
		parts = append(parts, "--")
		for _, arg := range opts.ExtraArgs {
			parts = append(parts, utils.ShellQuoteArg(arg))
		}
	}
	return strings.Join(parts, " ")
}

func buildExpireCommand(cfg *Config, opts *ExpireOptions, includePlan bool, includeYes bool) string {
	parts := commandPrefix(cfg, "expire")
	if opts != nil && opts.Set != "" {
		parts = append(parts, "--set", utils.ShellQuoteArg(opts.Set))
	}
	if includeYes {
		parts = append(parts, "--yes")
	}
	if includePlan {
		parts = append(parts, "--plan")
	}
	return strings.Join(parts, " ")
}

func buildDeleteCommand(cfg *Config, includePlan bool, includeYes bool) string {
	parts := commandPrefix(cfg, "delete")
	if includeYes {
		parts = append(parts, "--yes")
	}
	if includePlan {
		parts = append(parts, "--plan")
	}
	return strings.Join(parts, " ")
}

func restoreRepoName(cfg *Config) string {
	if cfg != nil && cfg.Repo != "" {
		return "repo" + cfg.Repo
	}
	return "repo1"
}

func restoreStanzaName(cfg *Config) string {
	if cfg != nil && cfg.Stanza != "" {
		return cfg.Stanza
	}
	return "auto-detect"
}

// Keep only recognized expiry records. Native command headers can contain configuration values.
const expireLabel = `\d{8}-\d{6}F(?:_\d{8}-\d{6}[DI])?`

const archiveID = `\d+(?:\.\d+)?-\d+`

const walSegment = `[0-9A-F]{16}(?:[0-9A-F]{8})?`

var expireRecord = regexp.MustCompile(`(?m)\bINFO:[ \t]+(?:\[DRY-RUN\] )?((?:repo\d+: )?(?:` +
	`(?:expire (?:full|diff|incr|adhoc|time-based) backup(?: set)?|remove expired backup):? ` + expireLabel + `(?:, ` + expireLabel + `)*|` +
	`(?:` + archiveID + ` )?remove archive, start = ` + walSegment + `, stop = ` + walSegment + `|` +
	archiveID + ` remove (?:archive path [0-9A-F]{16}|history file [0-9A-F]{8}\.history)|` +
	`remove expired backup history (?:path [0-9]{4}|manifest ` + expireLabel + `\.manifest\.gz)))[ \t]*$`)

// Native archive removal logs can contain a private repository path. Keep only the archive ID.
var expireArchivePath = regexp.MustCompile(`\bINFO:[ \t]+(?:\[DRY-RUN\] )?((?:repo\d+: )?remove archive path) [^\r\n]*/(` + archiveID + `)[ \t]*$`)
var expireCommandLog = regexp.MustCompile(`\bINFO:[ \t]+(?:\[DRY-RUN\] )?expire command (?:begin|end)\b`)
var expireNotice = regexp.MustCompile(`\bWARN:|\bINFO:[ \t]+(?:\[DRY-RUN\] )?(?:repo\d+: )?(?:` + archiveID + ` )?(?:remove|expire) `)

func expirePreview(out string) (string, bool) {
	var records []string
	partial := false
	for line := range strings.SplitSeq(out, "\n") {
		line = strings.TrimSuffix(line, "\r")
		if m := expireRecord.FindStringSubmatch(line); m != nil {
			records = append(records, m[1])
		} else if m := expireArchivePath.FindStringSubmatch(line); m != nil {
			records = append(records, m[1]+" "+m[2])
		} else if expireNotice.MatchString(line) && !expireCommandLog.MatchString(line) {
			partial = true
		}
	}
	return strings.Join(records, "\n"), partial
}
