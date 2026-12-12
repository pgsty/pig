package sty

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"pig/cli/install"
	"pig/cli/repo"
	"pig/internal/config"
	"pig/internal/output"
	"pig/internal/utils"
	"strings"
)

const BootResultKind = "pig.sty.boot/v2"

type NativeBootstrapOptions struct {
	Region         string
	PackagePath    string
	Keep           bool
	ProjectHome    string // Caller-selected project. Never initialize another Home.
	ControllerOnly bool   // setup owns project installation and the follow-up commands
	progress       func(string)
}

func (opts NativeBootstrapOptions) report(step string) {
	if opts.progress != nil {
		opts.progress(step)
	}
}

type BootData struct {
	Kind               string   `json:"kind" yaml:"kind"`
	Ansible            string   `json:"ansible" yaml:"ansible"`
	Mode               string   `json:"mode" yaml:"mode"`
	PackageManager     string   `json:"package_manager" yaml:"package_manager"`
	RepositoryPolicy   string   `json:"repository_policy" yaml:"repository_policy"`
	RepositoryRollback string   `json:"repository_rollback,omitempty" yaml:"repository_rollback,omitempty"`
	PackagePath        string   `json:"package_path,omitempty" yaml:"package_path,omitempty"`
	RepositoryDir      string   `json:"repository_dir,omitempty" yaml:"repository_dir,omitempty"`
	LocalSSH           string   `json:"local_ssh,omitempty" yaml:"local_ssh,omitempty"`
	Locale             string   `json:"locale,omitempty" yaml:"locale,omitempty"`
	PigstyHome         string   `json:"pigsty_home,omitempty" yaml:"pigsty_home,omitempty"`
	PigstyInit         string   `json:"pigsty_init,omitempty" yaml:"pigsty_init,omitempty"`
	Changed            bool     `json:"changed" yaml:"changed"`
	Warnings           []string `json:"warnings,omitempty" yaml:"warnings,omitempty"`
	next               []output.NextAction
}

func (d *BootData) Text() string {
	if d == nil {
		return ""
	}
	style := configureTextStyle{color: output.IsColorEnabled()}
	lines := make([]string, 0, len(d.Warnings)+len(d.next)+1)
	for _, warning := range d.Warnings {
		lines = append(lines, style.warn(warning))
	}
	if len(d.next) > 0 {
		lines = append(lines, style.hint("proceed with:"))
		commandWidth := 0
		for _, action := range d.next {
			commandWidth = max(commandWidth, len(action.Command))
		}
		commandWidth += 2
		for _, action := range d.next {
			hint := fmt.Sprintf("%-*s # %s", commandWidth, action.Command, action.Reason)
			lines = append(lines, "    "+style.hint(hint))
		}
	}
	return strings.Join(lines, "\n")
}

var (
	bootInstall                   = install.InstallPackagesWithOptions
	bootRepos                     = repo.ConfigureRepos
	bootResetRepos                = repo.RmRepos
	bootRepo                      = repo.ExtractOfflineWithResult
	bootAddLocal                  = repo.AddLocalRepo
	bootRestoreRepos              = repo.RestoreRepos
	bootLocalRepo                 = repo.LocalRepoPath
	bootLookPath                  = exec.LookPath
	bootEUID                      = os.Geteuid
	bootDownload                  = utils.DownloadFile
	bootRepairLocale              = repairDebianBootstrapLocale
	bootVerifyAnsible             = verifyAnsible
	bootVerifyHelpers             = verifyControllerHelpers
	bootStdinIsTerminal           = utils.StdinIsTerminal
	bootEnsureSSH                 = ensureLocalSSH
	bootEnsurePigsty              = ensureDefaultPigsty
	bootResolvePackage            = config.ResolveOfflinePackagePath
	bootRepoDir                   = "/www/pigsty"
	bootProgressOut     io.Writer = os.Stderr
)

var errUntrustedAutomaticPackage = errors.New("untrusted automatic offline package")

// BootstrapNative is deliberately a small coordinator. Repository rendering,
// package alias resolution, sudo command execution, and package installation
// remain owned by their existing packages.
func BootstrapNative(ctx context.Context, opts NativeBootstrapOptions) *output.Result {
	// Match the legacy bootstrap contract: existing repositories are backed up
	// and replaced unless the caller explicitly asks to keep them.
	overwrite := !opts.Keep
	policy := "overwrite"
	if !overwrite {
		policy = "keep"
	}
	// Region flows into repository routing, mirror selection, and the child
	// pig sty init invocation; normalize once so "China" and "china" behave
	// identically on every path.
	opts.Region = strings.ToLower(strings.TrimSpace(opts.Region))
	data := &BootData{Kind: BootResultKind, RepositoryPolicy: policy}
	if bootEUID() != 0 {
		return output.Fail(output.CodeStyBootstrapPermissionDenied, "native bootstrap requires root privileges").WithData(data)
	}
	opts.report("controller")
	prepareBootstrapLocale(ctx, data)

	opts.report("ansible")
	ansibleErr := bootVerifyAnsible(ctx)
	if ansibleErr != nil {
		data.Ansible = "missing"
	} else {
		data.Ansible = "ready"
	}
	pkg, hasLocalRepo, sourceFailure := resolveBootstrapOfflineSource(opts.PackagePath, data)
	if sourceFailure != nil {
		return sourceFailure
	}

	if ansibleErr != nil {
		if failure := bootstrapAnsible(opts, data, pkg, hasLocalRepo); failure != nil {
			return failure
		}
		// The locales package may only have arrived with the controller
		// package set, so a repair that failed before installation gets one
		// retry before Ansible is verified again.
		opts.report("verify")
		retryBootstrapLocale(ctx, data)
		if err := bootVerifyAnsible(ctx); err != nil {
			data.Ansible = "failed"
			return output.Fail(output.CodeStyBootstrapFailed, "ansible bootstrap verification failed").
				WithDetail(conciseBootMessage(err)).WithData(data)
		}
		data.Ansible = "bootstrapped"
		data.Changed = true
	} else if pkg != "" || hasLocalRepo {
		if failure := prepareOfflineBootstrap(opts, data, pkg, hasLocalRepo, false); failure != nil {
			return failure
		}
	} else {
		data.Mode = "ready"
	}
	writeBootStatus("ansible", "ready")

	// Advisory only: deploy needs these helpers, but an otherwise usable
	// controller is not failed solely because one of them is absent.
	if err := bootVerifyHelpers(ctx); err != nil {
		appendBootWarning(data, "controller helpers", err)
	}

	opts.report("ssh")
	sshStatus, sshErr := bootEnsureSSH(ctx)
	data.LocalSSH = sshStatus
	if sshErr != nil {
		data.LocalSSH = "warning"
		appendBootWarning(data, "localhost SSH", sshErr)
	} else {
		if sshStatus == "repaired" {
			data.Changed = true
		}
		writeBootStatus("ssh", "ok")
	}

	if opts.ControllerOnly {
		writeBootOK("bootstrap complete")
		return output.OK("Pigsty controller bootstrap complete", data)
	}

	pigsty, pigstyErr := opts.project(ctx)
	data.PigstyHome = pigsty.Path
	data.PigstyInit = pigsty.Status
	if pigsty.Warning != "" {
		appendBootWarningText(data, pigsty.Warning)
	}
	if pigstyErr != nil {
		if data.PigstyInit == "" {
			data.PigstyInit = pigstyInitFailed
		}
		appendBootWarning(data, "Pigsty init", pigstyErr)
	} else if pigsty.Status == pigstyInitInitialized || pigsty.Status == pigstyInitLocal {
		data.Changed = true
	}
	if pigstyErr == nil && pigsty.Warning == "" {
		writeBootStatus("pigsty", displayPigstyStatus(pigsty.Status))
	}

	data.next = bootNextActions(data, opts.ProjectHome)
	writeBootOK("bootstrap complete")
	result := output.OK("Pigsty bootstrap complete", data)
	result.WithNextActions(data.next...)
	return result
}

func (opts NativeBootstrapOptions) project(ctx context.Context) (pigstyInitOutcome, error) {
	if opts.ProjectHome == "" {
		return bootEnsurePigsty(ctx, opts.Region)
	}
	result := pigstyInitOutcome{Path: opts.ProjectHome, Status: pigstyInitExisting}
	info, err := os.Stat(opts.ProjectHome)
	if os.IsNotExist(err) {
		result.Status = pigstyInitUnavailable
		result.Warning = "Selected project is missing. Controller setup did not create a project."
		return result, nil
	}
	if err != nil || !info.IsDir() {
		result.Status = pigstyInitFailed
		return result, errors.New("selected project directory is unavailable")
	}
	return result, nil
}

func bootNextActions(data *BootData, selected string) []output.NextAction {
	suffix := homeSelector(selected, true)
	switch {
	case data.PigstyInit == pigstyInitFailed || data.PigstyInit == pigstyInitUnavailable:
		return []output.NextAction{{Command: "pig sty init" + suffix, Reason: "install the project before configuring it", Required: true}}
	case data.PigstyInit == pigstyInitExisting && data.PigstyHome != "" && regularFileExists(filepath.Join(data.PigstyHome, "pigsty.yml")):
		return []output.NextAction{{Command: "pig inv summary" + suffix, Reason: "review the inventory. For a stock sample, use pig sty conf -g" + suffix}}
	default:
		return []output.NextAction{{Command: "pig sty conf -g" + suffix, Reason: "generate config with random passwords"}}
	}
}

func resolveBootstrapOfflineSource(requested string, data *BootData) (string, bool, *output.Result) {
	requested = strings.TrimSpace(requested)
	hasLocalRepo := utils.IsRegularFileNoFollow(filepath.Join(bootRepoDir, "repo_complete"))
	if hasLocalRepo && requested != "" {
		return requested, true, nil
	}
	pkg, err := resolveBootPackage(requested)
	if err != nil {
		if errors.Is(err, errUntrustedAutomaticPackage) {
			appendBootWarningText(data, "ignored unsafe automatic package: "+pkg)
			pkg = ""
		} else {
			return "", false, output.Fail(output.CodeStyBootstrapResourceMissing, err.Error()).WithData(data)
		}
	}
	return pkg, hasLocalRepo, nil
}

// prepareBootstrapLocale runs before even probing Ansible. A broken inherited
// locale can make ansible-playbook fail during process initialization, which
// otherwise looks indistinguishable from a missing Ansible installation.
func prepareBootstrapLocale(ctx context.Context, data *BootData) {
	if !needsDebianBootstrapLocale() {
		return
	}
	repaired, err := bootRepairLocale(ctx)
	if err != nil {
		data.Locale = "warning"
		appendBootWarning(data, "locale", err)
		return
	}
	if !repaired {
		data.Locale = "ready"
		writeBootStatus("locale", "ready")
		return
	}
	data.Locale = "repaired"
	data.Changed = true
	writeBootStatus("locale", "ready")
}

// retryBootstrapLocale re-attempts a locale repair that failed before package
// installation: on minimal Debian images /etc/locale.gen and locale-gen only
// exist after the locales package from the controller set is installed.
func retryBootstrapLocale(ctx context.Context, data *BootData) {
	if data.Locale != "warning" || !needsDebianBootstrapLocale() {
		return
	}
	repaired, err := bootRepairLocale(ctx)
	if err != nil {
		return // the first attempt already recorded the warning
	}
	filtered := data.Warnings[:0]
	for _, warning := range data.Warnings {
		if !strings.HasPrefix(warning, "locale: ") {
			filtered = append(filtered, warning)
		}
	}
	data.Warnings = filtered
	if repaired {
		data.Locale = "repaired"
		data.Changed = true
	} else {
		data.Locale = "ready"
	}
	writeBootStatus("locale", "ready")
}

// bootstrapAnsible installs the controller package set when the Ansible hard
// precheck fails. Offline repository preparation is shared with the ready fast
// path so an explicit or committed local repository is never ignored.
func bootstrapAnsible(opts NativeBootstrapOptions, data *BootData, pkg string, hasLocalRepo bool) *output.Result {
	overwrite := !opts.Keep
	manager := config.PackageManagerCmd()
	if manager == "" {
		return output.Fail(output.CodeStyBootstrapResourceMissing, "native bootstrap supports dnf, yum on EL7, and apt-get").WithData(data)
	}
	if _, err := bootLookPath(manager); err != nil {
		return output.Fail(output.CodeStyBootstrapResourceMissing, fmt.Sprintf("package manager not found: %s", manager)).WithData(data)
	}
	data.PackageManager = manager
	if manager == "apt-get" {
		previous, existed := os.LookupEnv("DEBIAN_FRONTEND")
		_ = os.Setenv("DEBIAN_FRONTEND", "noninteractive")
		defer func() {
			if existed {
				_ = os.Setenv("DEBIAN_FRONTEND", previous)
			} else {
				_ = os.Unsetenv("DEBIAN_FRONTEND")
			}
		}()
	}

	if pkg != "" || hasLocalRepo {
		return prepareOfflineBootstrap(opts, data, pkg, hasLocalRepo, true)
	}
	region := strings.TrimSpace(opts.Region)
	opts.report("repos")
	result := bootRepos([]string{"node", "pigsty"}, repo.AddOptions{
		Region:        region,
		Mirror:        region == "china",
		Remove:        overwrite,
		Update:        true,
		Quiet:         true,
		RequireSigned: true,
	})
	recordBootRepositoryRollback(data, result)
	if result == nil {
		return output.Fail(output.CodeStyBootstrapFailed, "failed to configure Pigsty bootstrap repositories").WithData(data)
	}
	if repoData := bootRepoAddData(result); repoData != nil {
		for _, warning := range repoData.Warnings {
			appendBootWarningText(data, warning)
		}
	}
	if !result.Success && (overwrite || result.Code != output.CodeRepoCacheUpdateFailed) {
		message := "failed to configure Pigsty bootstrap repositories"
		if result.Message != "" {
			message += ": " + result.Message
		}
		return output.Fail(output.CodeStyBootstrapFailed, message).WithDetail(result.Detail).WithData(data)
	}
	if missing := missingBootstrapRepoModules(result, "node", "pigsty"); len(missing) > 0 {
		return output.Fail(output.CodeStyBootstrapFailed,
			fmt.Sprintf("failed to configure required bootstrap repository modules: %s", strings.Join(missing, ", "))).WithData(data)
	}
	if !result.Success {
		data.Mode = "existing"
		appendBootWarningText(data, "Pigsty repository cache refresh failed; package installation will retry with all configured repositories")
	} else {
		data.Mode = "online"
	}
	opts.report("install")
	if err := bootInstall(0, controllerBootstrapPackages(), install.PackageOptions{Yes: true, NoTranslation: true, Quiet: true}); err != nil {
		return failOnlineRepositoryReplacement(data, result, overwrite,
			fmt.Sprintf("failed to install controller packages: %v", err))
	}
	return nil
}

func prepareOfflineBootstrap(opts NativeBootstrapOptions, data *BootData, pkg string, hasLocalRepo, installController bool) *output.Result {
	overwrite := !opts.Keep
	repoDir := bootRepoDir
	opts.report("offline")
	data.Mode, data.RepositoryDir = "offline", repoDir
	if !hasLocalRepo {
		data.PackagePath = pkg
		result := bootRepo(pkg, filepath.Dir(repoDir))
		if result == nil || !result.Success {
			message := "failed to unpack offline repository"
			if result != nil && result.Message != "" {
				message = result.Message
			}
			return output.Fail(output.CodeStyBootstrapFailed, message).WithData(data)
		}
		data.Changed = true
	} else if pkg != "" {
		appendBootWarningText(data, "committed local repository was reused; the selected offline package was not unpacked")
	}

	var backupInfo *repo.BackupInfo
	if overwrite {
		result := bootResetRepos(nil, false)
		recordBootRepositoryRollback(data, result)
		if result == nil || !result.Success {
			return output.Fail(output.CodeStyBootstrapFailed, "failed to back up existing repositories before configuring the local repository").WithData(data)
		}
		backupInfo = bootRepositoryBackupInfo(result)
		if backupInfo == nil {
			data.RepositoryRollback = "failed"
			appendBootWarningText(data, "repository backup completed without restoration metadata")
			return output.Fail(output.CodeStyBootstrapFailed, "repository backup metadata is unavailable").WithData(data)
		}
	}
	if err := bootAddLocal(repoDir); err != nil {
		return failOfflineRepositoryReplacement(data, backupInfo, overwrite,
			fmt.Sprintf("failed to configure local repository: %v", err))
	}
	data.Changed = true
	if installController {
		opts.report("install")
		if err := bootInstall(0, controllerBootstrapPackages(), install.PackageOptions{Yes: true, NoTranslation: true, LocalOnly: true, Quiet: true}); err != nil {
			return failOfflineRepositoryReplacement(data, backupInfo, overwrite,
				fmt.Sprintf("failed to install controller packages from local repository: %v", err))
		}
	}
	return nil
}

func appendBootWarning(data *BootData, label string, err error) {
	if err == nil {
		return
	}
	appendBootWarningText(data, label+": "+conciseBootMessage(err))
}

func appendBootWarningText(data *BootData, warning string) {
	warning = conciseBootText(warning)
	if data == nil || warning == "" {
		return
	}
	data.Warnings = append(data.Warnings, warning)
}

func conciseBootMessage(err error) string {
	if err == nil {
		return ""
	}
	return conciseBootText(err.Error())
}

func conciseBootText(value string) string {
	value = strings.Join(strings.Fields(value), " ")
	const limit = 240
	if runes := []rune(value); len(runes) > limit {
		return string(runes[:limit-3]) + "..."
	}
	return value
}

func writeBootOK(message string) {
	if config.IsStructuredOutput() || bootProgressOut == nil {
		return
	}
	style := configureTextStyle{color: output.IsColorEnabled()}
	fmt.Fprintln(bootProgressOut, style.ok(message))
}

func writeBootStatus(label, value string) {
	writeBootOK(fmt.Sprintf("%-7s = %s", label, value))
}

func displayPigstyStatus(status string) string {
	switch status {
	case pigstyInitExisting:
		return "exists"
	case pigstyInitInitialized, pigstyInitLocal:
		return "initialized"
	default:
		return status
	}
}
