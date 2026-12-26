package sty

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"pig/cli/get"
	"pig/cli/license"
	"pig/internal/config"
	"pig/internal/output"
	"pig/internal/utils"
)

const SetupKind = "pig.sty.setup/v1"

type SetupOptions struct {
	Progress     string
	ExplicitHome string
	Init         InitOptions
	Conf         ConfigureOptions
	Keep         bool
	// Distinguish defaults from explicit requests, including --generate=false.
	ConfigureRequested bool
	GenerateSet        bool
}

type SetupData struct {
	Kind               string         `json:"kind" yaml:"kind"`
	Home               string         `json:"home" yaml:"home"`
	Inventory          string         `json:"inventory" yaml:"inventory"`
	Version            string         `json:"version,omitempty" yaml:"version,omitempty"`
	Mode               string         `json:"mode,omitempty" yaml:"mode,omitempty"`
	PGVersion          string         `json:"pg_version,omitempty" yaml:"pg_version,omitempty"`
	Region             string         `json:"region,omitempty" yaml:"region,omitempty"`
	Stages             []output.Check `json:"stages" yaml:"stages"`
	Changed            bool           `json:"changed" yaml:"changed"`
	Playbook           string         `json:"playbook,omitempty" yaml:"playbook,omitempty"`
	FollowUp           []string       `json:"follow_up,omitempty" yaml:"follow_up,omitempty"`
	Hosts              int            `json:"hosts" yaml:"hosts"`
	LocalReady         bool           `json:"local_ready" yaml:"local_ready"`
	RepositoryRollback string         `json:"repository_rollback,omitempty" yaml:"repository_rollback,omitempty"`
	Warnings           []string       `json:"warnings,omitempty" yaml:"warnings,omitempty"`
	next               []output.NextAction
	elapsed            string
}

func (d *SetupData) Text() string {
	var parts, lines []string
	if d.Inventory != "" {
		parts = append(parts, d.Inventory)
	}
	if d.Mode != "" {
		parts = append(parts, d.Mode)
	}
	if d.PGVersion != "" {
		parts = append(parts, "PG "+d.PGVersion)
	}
	if d.Hosts > 0 {
		parts = append(parts, hostCount(d.Hosts))
	}
	if d.elapsed != "" {
		parts = append(parts, d.elapsed)
	}
	if len(parts) > 0 {
		lines = append(lines, "  "+strings.Join(parts, "  ·  "))
	}
	if d.RepositoryRollback != "" {
		lines = append(lines, "  Repository rollback: "+d.RepositoryRollback)
	}
	for _, warning := range d.Warnings {
		lines = append(lines, "  ! "+warning)
	}
	if d.LocalReady && len(d.FollowUp) > 0 {
		lines = append(lines, "  "+followUpHint(d.FollowUp))
	}
	for i, action := range d.next {
		line := "  → " + action.Command
		if i == 0 && !action.Required {
			line += "  # optional"
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n")
}

// Setup keeps the preflight decisions across the single confirmation prompt.
type Setup struct {
	view             *setupView
	opts             SetupOptions
	data             SetupData
	existing, reuse  bool
	original         map[string]os.FileInfo
	prepared         *templateMutationResult
	templateRevision os.FileInfo
	pg               int
	ips              []string
	draft            bool
	review           string
}

var setupVersionPrefix = regexp.MustCompile(`^v?[0-9]+(\.[0-9]+)?$`)

func setupInvalid(message string) error {
	return commandFailedf(output.CodeStySetupInvalidArgs, "%s", message)
}

func setupConflict(message string) error {
	return commandFailedf(output.CodeStySetupConflict, "%s", message)
}

// PrepareSetup is fully local. It never executes a project script, starts a
// subprocess, or creates the selected Home, even for an incomplete project.
func PrepareSetup(opts SetupOptions, args []string) (*Setup, *output.Result) {
	s := &Setup{opts: opts}
	s.data.Kind, s.data.Stages = SetupKind, []output.Check{}
	if err := s.validate(args); err != nil {
		return nil, output.Fail(output.CodeStySetupInvalidArgs, err.Error())
	}
	if err := s.inspect(); err != nil {
		return nil, s.failure(err)
	}
	return s, nil
}

func (s *Setup) validate(args []string) error {
	switch s.opts.Progress {
	case "", "auto", "plain", "tui":
	default:
		return setupInvalid("--progress must be auto, tui or plain")
	}
	init := &s.opts.Init
	if strings.Contains(init.TargetPath, "://") || strings.Contains(init.DownloadDir, "://") || strings.ContainsAny(init.DownloadDir, "\r\n\x00") {
		return setupInvalid("use local directories for --path and --dir")
	}
	home, err := resolveInstallTarget(init.TargetPath)
	if err != nil || unsafeSetupHome(home) {
		return setupInvalid("choose a dedicated Pigsty project directory with --path")
	}
	if s.opts.ExplicitHome != "" && home != s.opts.ExplicitHome {
		return setupInvalid("--path and --home must select the same project")
	}
	s.data.Home, s.data.Inventory = home, filepath.Join(home, defaultConfigureOutput)
	if init.DownloadDir == "" {
		init.DownloadDir = "/tmp"
	}
	dir, err := resolveInstallTarget(init.DownloadDir)
	if err != nil || dir == home || strings.HasPrefix(dir, home+string(os.PathSeparator)) {
		return setupInvalid("choose a download directory outside the project")
	}
	init.DownloadDir = dir
	if v := init.Version; v != "" && v != "latest" && !setupVersionPrefix.MatchString(v) && !get.ValidVersion(v) {
		return setupInvalid("expected a Pigsty release, version prefix or latest")
	}
	return s.validateConfig(args)
}

func (s *Setup) validateConfig(args []string) error {
	conf := &s.opts.Conf
	var err error
	if len(args) > 0 {
		if strings.TrimSpace(args[0]) == "" || args[0] == "." {
			return setupInvalid("expected a configuration template name")
		}
		conf.Mode = args[0]
		s.opts.ConfigureRequested = true
	}
	if len(args) > 1 {
		if conf.Skip {
			return setupInvalid("IP addresses and --skip are mutually exclusive")
		}
		conf.PrimaryIP = strings.Join(args[1:], ",")
		s.ips, err = parsePrimaryIPs(conf.PrimaryIP)
		if err != nil || strings.Contains(conf.PrimaryIP, ":") {
			return setupInvalid("provide up to ten distinct IPv4 addresses after the template")
		}
	}
	conf.Mode, err = normalizeConfigureMode(conf.Mode)
	if err != nil {
		return setupInvalid("invalid template name, use setup CONF [IP...]")
	}
	conf.Domain, err = normalizeConfigureDomain(conf.Domain)
	if err != nil {
		return setupInvalid("invalid --domain")
	}
	s.pg, err = validatePGVersion(conf.PGVersion)
	if err != nil {
		return setupInvalid("invalid PostgreSQL major version for --pg")
	}
	if conf.PrimaryIP != "" && strings.HasPrefix(conf.Mode, "build/") {
		return setupInvalid("build templates do not accept IP addresses")
	}
	if err := validateTemplateMajor(conf.Mode, s.pg); err != nil {
		return setupInvalid(strings.ReplaceAll(err.Error(), "-v", "--pg"))
	}
	if conf.SSHPort != "" {
		n, err := strconv.ParseUint(conf.SSHPort, 10, 16)
		if err != nil || n == 0 {
			return setupInvalid("--port must be between 1 and 65535")
		}
	}
	if conf.PGVersion != "" || conf.Skip || conf.UseProxy || conf.SSHPort != "" || conf.Domain != DefaultConfigureDomain {
		s.opts.ConfigureRequested = true
	}
	if !s.opts.GenerateSet {
		conf.Generate = true
	}
	return nil
}

func (s *Setup) install() bool { return !s.existing || s.opts.Init.Force }

func (s *Setup) projectPlan() (action, description string) {
	source, version := "reuse", s.data.Version
	if s.install() {
		source, version = "install", s.opts.Init.Version
		if s.existing {
			source = "refresh"
		}
		if version == "" {
			version = "latest or local release"
		}
	}
	return source, strings.TrimSpace(source + " Pigsty " + version)
}

func (s *Setup) controllerPlan() (tools, repos string) {
	region, policy := "auto", "back up and replace repositories as needed"
	if s.opts.Init.Mirror {
		region = "china"
	}
	if s.opts.Keep {
		policy = "keep existing repositories"
	}
	return "prepare Ansible, locale and local SSH as root (" + region + ")", policy
}

func (s *Setup) Plan() *output.Plan {
	source, project := s.projectPlan()
	tools, repos := s.controllerPlan()
	conf := s.configurationPlan()
	plan := &output.Plan{
		ScopeFirst: true, API: output.APIVersion, Command: "pig sty setup", Boundary: "local controller and project only", Confirmation: "required",
		Actions: []output.Action{
			{Step: 1, Description: project},
			{Step: 2, Description: tools + ", " + repos},
			{Step: 3, Description: conf},
			{Step: 4, Description: "validate the inventory and local tools before publishing"},
		},
		Affects:  []output.Resource{{Type: "project", Name: s.data.Home, Impact: source}, {Type: "inventory", Name: s.data.Inventory, Impact: conf}},
		Expected: "Local checks complete. Review the inventory before a separate deployment.",
		Risks:    []string{"Packages, repositories, locale and localhost SSH changes may remain if a later step fails."},
	}
	if s.install() {
		plan.Affects = append(plan.Affects, output.Resource{Type: "download directory", Name: s.opts.Init.DownloadDir})
		plan.Preconditions = append(plan.Preconditions, output.Check{Name: "release layout and template", Status: "deferred", Detail: "checked after extraction, before bootstrap"})
	}
	if s.reuse || s.prepared != nil {
		plan.Preconditions = append(plan.Preconditions, output.Check{Name: "declared scope", Status: hostCount(s.data.Hosts), Detail: s.review})
	}
	if s.data.Playbook != "" {
		plan.Expected = "Review the inventory before deploying separately with " + s.data.Playbook + "."
	}
	if note := templateReview(s.data.Mode); note != "" {
		plan.Risks = append(plan.Risks, note)
	}
	if s.draft || s.opts.Conf.Skip {
		plan.Expected = "Draft inventory. Review placeholder addresses and credentials before deployment."
	}
	if s.install() && license.Manager.Valid && !s.opts.Init.AcceptEULA {
		plan.Preconditions = append(plan.Preconditions, output.Check{Name: "Pigsty Pro EULA", Status: "required", Detail: "review and accept separately"})
	}
	return plan
}

// Confirmation fits the shared warning and question. Leave defaults and
// the full action list to --plan.
func (s *Setup) Confirmation() (warning, action string) {
	repos := "may replace repos"
	if s.opts.Keep {
		repos = "keep repos"
	}
	warning = "Root changes · packages, SSH, locale · " + repos
	project := "Pigsty setup"
	if s.existing && s.opts.Init.Force {
		project = "replace Pigsty source"
	}
	if v := s.opts.Init.Version; v != "" {
		project += " " + v
	}
	parts := []string{project, s.data.Home}
	if s.reuse {
		parts = append(parts, "keep pigsty.yml")
	} else {
		parts = append(parts, s.data.Mode)
		if pg := s.plannedPGVersion(); pg != "" {
			parts = append(parts, "PG "+pg)
		}
		if !s.opts.Conf.Generate {
			parts = append(parts, "keep template passwords")
		}
		if s.opts.Conf.UseProxy {
			parts = append(parts, "copy proxy")
		}
	}
	if s.draft || s.opts.Conf.Skip {
		parts = append(parts, "draft")
	}
	return warning, strings.Join(parts, " · ")
}

func (s *Setup) plannedPGVersion() string {
	if s.data.PGVersion != "" {
		return s.data.PGVersion
	}
	return formatOptionalPGVersion(s.pg) // source download still pending
}

func (s *Setup) configurationPlan() string {
	if s.reuse {
		return "preserve pigsty.yml and existing credentials"
	}
	opts := s.opts.Conf
	steps := []string{"create pigsty.yml from " + s.data.Mode}
	if pg := s.plannedPGVersion(); pg != "" {
		steps = append(steps, "PG "+pg)
	}
	switch {
	case opts.Skip:
		steps = append(steps, "keep placeholder addresses (draft)")
	case strings.HasPrefix(s.data.Mode, "build/"):
		steps = append(steps, "keep build addresses")
	case len(s.ips) == 1:
		steps = append(steps, "1 IP")
	case len(s.ips) > 1:
		steps = append(steps, fmt.Sprintf("%d IPs", len(s.ips)))
	default:
		steps = append(steps, "auto IP")
	}
	if opts.Generate {
		steps = append(steps, "generate passwords")
	} else {
		steps = append(steps, "preserve template credentials")
	}
	if opts.Domain != DefaultConfigureDomain {
		steps = append(steps, "replace the placeholder domain")
	}
	if opts.UseProxy {
		steps = append(steps, "copy proxy settings")
	}
	if opts.SSHPort != "" {
		steps = append(steps, "override the SSH preflight port")
	}
	return strings.Join(steps, ", ")
}

func (s *Setup) failure(err error) *output.Result {
	code, message := output.StatusCodeOf(err, output.CodeStySetupFailed), "setup failed, check the project and filesystem permissions"
	var known *commandError
	if errors.As(err, &known) {
		message = known.Error()
	} else if errors.Is(err, os.ErrPermission) {
		code = output.CodeStyCheckPermissionDenied
	}
	if n := len(s.data.Stages); n > 0 && s.data.Stages[n-1].Status == "running" {
		s.data.Stages[n-1].Status = "failed"
	}
	return output.Fail(code, message).WithData(&s.data)
}

func (s *Setup) stage(name, status string) {
	s.data.Stages = append(s.data.Stages, output.Check{Name: name, Status: status})
}

func (s *Setup) done(status string) {
	s.data.Stages[len(s.data.Stages)-1].Status = status
}

func (s *Setup) Execute(ctx context.Context, confirmed bool) *output.Result {
	if !confirmed {
		return output.Fail(output.CodeStySetupConfirmationRequired, "review pig sty setup --plan and confirm with --yes").WithData(&s.data)
	}
	if s.install() && license.Manager.Valid && !s.opts.Init.AcceptEULA {
		if s.opts.Conf.NonInteractive || acceptProEULA(false) != nil {
			return output.Fail(output.CodeStyInitEULARequired, "Pigsty Pro requires separate acceptance with --accept-eula").WithData(&s.data)
		}
	}
	if err := s.unchanged(); err != nil {
		return s.failure(err)
	}
	now := time.Now()
	s.view = startSetupView(s.opts.Progress, s.opts.Conf.NonInteractive, now)
	s.view.show(setupProject, "Check host")
	config.DetectEnvironment()
	s.stage("init", "running")
	err := s.run(ctx)
	s.view.finish(err)
	s.data.elapsed = setupDuration(time.Since(now))
	if err != nil {
		return s.failure(err)
	}
	s.data.LocalReady = !s.draft
	name := strings.TrimSpace("Pigsty " + s.data.Version)
	message := name + " ready"
	if s.reuse {
		message += " · inventory preserved"
	}
	if s.draft {
		message = name + " · draft inventory"
	}
	s.data.next = s.nextActions()
	return output.OK(message, &s.data).WithNextActions(s.data.next...)
}

func homeSelector(home string, explicit bool) string {
	if home != "" && (explicit || home != config.ExpandHomePath(DefaultDir)) {
		return " -H " + utils.ShellQuoteArg(home)
	}
	return ""
}

func (s *Setup) nextActions() []output.NextAction {
	suffix := homeSelector(s.data.Home, s.opts.ExplicitHome != "")
	edit := "pig inv edit" + suffix
	if !s.data.LocalReady {
		return []output.NextAction{{Command: edit, Reason: "complete the draft inventory", Required: true}}
	}
	// A retained inventory has no reliable template provenance.
	return []output.NextAction{
		{Command: edit, Reason: "edit the inventory (optional)"},
		deployAction(s.data.Mode, suffix, s.reuse),
	}
}

func (s *Setup) run(ctx context.Context) error {
	init := s.opts.Init
	var network get.Network
	if s.install() || !init.Mirror {
		s.view.show(setupProject, "Check mirrors")
		network = networkProbe(get.ProbeOptions{ChinaMirror: init.Mirror})
	}
	s.data.Region = regionFromNetwork(network)
	if init.Mirror {
		s.data.Region = "china"
	}
	if !s.install() {
		s.done("reused")
		s.view.result("Existing project reused", false)
		return s.prepareController(ctx, s.data.Home)
	}
	content, err := s.source(network)
	if err != nil {
		return err
	}
	if err := s.unchanged(); err != nil {
		return err
	}
	s.view.archive()
	s.view.show(setupProject, "Extract Pigsty "+s.data.Version)
	err = installPigsty(content, s.data.Home, installOptions{
		Overwrite: s.existing, AcceptEULA: true,
		prepareProject: func(stage string) error {
			if err := s.loadProject(stage); err != nil {
				return err
			}
			s.done("staged")
			return s.prepareController(ctx, stage)
		},
	})
	if err == nil {
		s.done("published")
		s.data.Changed = true
	}
	return err
}

func (s *Setup) source(network get.Network) ([]byte, error) {
	version := s.opts.Init.Version
	if version == "" {
		version = "latest"
		// Use the embedded release fallback from init when neither a
		// release list nor a local bootstrap source is available.
		if len(network.Versions) == 0 && !license.Manager.Valid {
			local, err := findLocalPigstySource(bootRepoDir)
			if err != nil && !errors.Is(err, os.ErrPermission) {
				return nil, err
			}
			if local != nil {
				s.view.show(setupProject, "Read local archive")
				s.data.Version = local.Version
				return os.ReadFile(local.Path)
			}
		}
	}
	s.view.show(setupProject, "Fetch Pigsty")
	content, version, err := downloadPigstySource(network, version, s.opts.Init.DownloadDir, s.view.download)
	if err != nil {
		if output.StatusCodeOf(err, 0) == output.CodeStyInitInvalidArgs {
			return nil, setupInvalid("no matching Pigsty release, specify a full version or check the release list")
		}
		return nil, commandFailedf(output.CodeStySetupDownloadFailed, "could not download or verify the Pigsty release")
	}
	s.data.Version = version
	return content, nil
}
