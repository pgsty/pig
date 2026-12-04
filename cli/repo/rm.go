package repo

import (
	"fmt"
	"os"
	"path/filepath"
	"pig/internal/config"
	"pig/internal/output"
	"pig/internal/utils"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/sirupsen/logrus"
)

var rmModuleNamePattern = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

var newRmRepoManager = NewManager

func resolveModulePathForRm(m *Manager, module string) (string, error) {
	module = strings.TrimSpace(module)
	if module == "" {
		return "", fmt.Errorf("empty module name")
	}
	if strings.Contains(module, "..") || strings.Contains(module, "/") || strings.Contains(module, `\`) {
		return "", fmt.Errorf("unsafe module name: %s", module)
	}
	if !rmModuleNamePattern.MatchString(module) {
		return "", fmt.Errorf("invalid module name: %s", module)
	}

	suffix := ""
	switch config.OSType {
	case config.DistroEL:
		suffix = ".repo"
	case config.DistroDEB:
		suffix = ".list"
	default:
		return "", fmt.Errorf("unsupported os type: %s", config.OSType)
	}

	filePath := filepath.Join(m.RepoDir, module+suffix)
	if !isPathWithinBase(m.RepoDir, filePath) {
		return "", fmt.Errorf("module path escapes repo dir")
	}
	return filePath, nil
}

func prepareRmModules(requested []string) (*Manager, []string, *output.Result) {
	modules, err := ParseRmModules(requested)
	if err != nil {
		return nil, nil, output.Fail(output.CodeRepoInvalidArgs, err.Error())
	}
	if config.OSType != config.DistroEL && config.OSType != config.DistroDEB {
		return nil, nil, output.Fail(output.CodeRepoUnsupportedOS,
			fmt.Sprintf("unsupported platform: %s %s", config.OSVendor, config.OSVersionFull))
	}
	manager, err := newRmRepoManager()
	if err != nil {
		return nil, nil, output.Fail(output.CodeRepoManagerError, fmt.Sprintf("failed to get repo manager: %v", err))
	}
	return manager, modules, nil
}

// RmCommand builds a retry using the original operands, even for names beginning with a dash.
func RmCommand(requested []string, update bool, flag string) string {
	args := []string{"pig", "repo", "rm"}
	if flag != "" {
		args = append(args, flag)
	}
	if update {
		args = append(args, "--update")
	}
	if len(requested) > 0 {
		args = append(args, "--")
		args = append(args, requested...)
	}
	return utils.ShellQuoteArgs(args)
}

// PlanRmRepos reads the same module targets or backup inventory used by RmRepos.
func PlanRmRepos(requested []string, update bool) (*output.Plan, *output.Result) {
	manager, modules, failure := prepareRmModules(requested)
	if failure != nil {
		return nil, failure
	}
	plan := &output.Plan{Command: RmCommand(requested, update, ""), Boundary: "repo:definitions",
		Confirmation: "required", Affects: []output.Resource{}, Expected: "Named module files are absent."}
	if len(modules) == 0 {
		files, err := backupSources(manager)
		if err != nil {
			return nil, output.Fail(output.CodeRepoBackupFailed, err.Error())
		}
		plan.Confirmation = "none"
		plan.Expected = "Current repository definitions are moved to " + manager.BackupDir
		plan.Actions = []output.Action{{Step: 1, Description: "Create the backup directory and move current definitions to " + manager.BackupDir}}
		for _, file := range files {
			plan.Affects = append(plan.Affects, output.Resource{Type: "file", Name: file, Impact: "move", Detail: backupPathForRepoFile(manager, file)})
			if file == debMainSources {
				plan.Actions = append(plan.Actions, output.Action{Step: 2, Description: "Recreate an empty " + file})
			}
		}
		plan.Risks = []string{"An existing backup with the same name is overwritten."}
	} else {
		plan.Actions = []output.Action{{Step: 1, Description: "Delete the named module files without a backup"}}
		for _, module := range modules {
			path, err := resolveModulePathForRm(manager, module)
			if err != nil {
				return nil, output.Fail(output.CodeRepoInvalidArgs, err.Error())
			}
			plan.Affects = append(plan.Affects, output.Resource{Type: "file", Name: path, Impact: "remove"})
			if warning := retainedDeb822Warning(manager, module); warning != "" && !slices.Contains(plan.Risks, warning) {
				plan.Risks = append(plan.Risks, warning)
			}
		}
	}
	if update {
		plan.Actions = append(plan.Actions, output.Action{Step: len(plan.Actions) + 1, Description: "Refresh package metadata from the remaining repositories"})
	}
	return plan, nil
}

// RmRepos backs up all definitions when called without operands, or deletes named module files.
func RmRepos(requestedModules []string, doUpdate bool) *output.Result {
	startTime := time.Now()
	manager, modules, failure := prepareRmModules(requestedModules)
	if failure != nil {
		return failure
	}

	// Prepare data structure
	data := &RepoRmData{
		OSEnv:            manager.osEnv(),
		RequestedModules: requestedModules,
		RemovedRepos:     []*RemovedRepoItem{},
	}

	// If no modules specified, backup all repos
	if len(modules) == 0 {
		return backupAllReposResult(manager, data, doUpdate, startTime)
	}

	// Remove specified modules
	for _, module := range modules {
		filePath, pathErr := resolveModulePathForRm(manager, module)
		if pathErr != nil {
			data.RemovedRepos = append(data.RemovedRepos, &RemovedRepoItem{
				Module:   module,
				FilePath: "",
				Success:  false,
				Error:    fmt.Sprintf("failed to determine module path: %v", pathErr),
			})
			continue
		}

		// Execute rm command
		rmCmd := []string{"rm", "-f", filePath}
		logrus.Debugf("removing repo with: %s", strings.Join(rmCmd, " "))
		err := utils.SudoCommand(rmCmd)
		if err != nil {
			data.RemovedRepos = append(data.RemovedRepos, &RemovedRepoItem{
				Module:   module,
				FilePath: filePath,
				Success:  false,
				Error:    err.Error(),
			})
		} else {
			data.RemovedRepos = append(data.RemovedRepos, &RemovedRepoItem{
				Module:   module,
				FilePath: filePath,
				Success:  true,
			})
			if warning := retainedDeb822Warning(manager, module); warning != "" && !slices.Contains(data.Warnings, warning) {
				data.Warnings = append(data.Warnings, warning)
			}
		}
	}

	// Handle cache update if doUpdate is true
	if doUpdate {
		data.UpdateResult = updateRepoCache(manager, false)
	}

	data.DurationMs = time.Since(startTime).Milliseconds()
	return buildRmReposResult(data, len(modules))
}

func retainedDeb822Warning(m *Manager, module string) string {
	if config.OSType != config.DistroDEB || m == nil || m.RepoDir == "" {
		return ""
	}
	candidate := module + ".sources"
	if strings.HasSuffix(module, ".sources") {
		candidate = module
	}
	deb822Path := filepath.Join(m.RepoDir, candidate)
	if !isPathWithinBase(m.RepoDir, deb822Path) {
		return ""
	}
	info, err := os.Stat(deb822Path)
	if err != nil || !info.Mode().IsRegular() {
		return ""
	}
	return fmt.Sprintf("%s remains present; named repo rm only removes .list module files", deb822Path)
}

// ParseRmModules preserves the distinction between no operands (backup all)
// and explicit empty operands. Validate the entire request before any changes.
func ParseRmModules(modules []string) ([]string, error) {
	var expanded []string
	for _, arg := range modules {
		for _, part := range strings.Split(arg, ",") {
			mod := strings.TrimSpace(part)
			if mod == "" || strings.Contains(mod, "..") || !rmModuleNamePattern.MatchString(mod) {
				return nil, fmt.Errorf("invalid repository module %q", part)
			}
			if mod == "all" {
				expanded = append(expanded, "node", "pgsql", "infra")
			} else {
				expanded = append(expanded, mod)
			}
		}
	}
	return expanded, nil
}

func backupAllReposResult(manager *Manager, data *RepoRmData, doUpdate bool, startTime time.Time) *output.Result {
	backupInfo, err := backupReposStructured(manager)
	data.BackupInfo = backupInfo
	if err != nil {
		data.DurationMs = time.Since(startTime).Milliseconds()
		result := output.Fail(output.CodeRepoBackupFailed,
			fmt.Sprintf("failed to backup repos: %v", err)).WithData(data)
		if backupInfo != nil {
			rollback, rollbackErr := restoreReposStructured(manager, backupInfo, nil)
			data.RollbackInfo = rollback
			if rollbackErr != nil {
				result.Detail = fmt.Sprintf("repository rollback failed: %v", rollbackErr)
			} else {
				result.Detail = "previous repository definitions restored"
			}
		}
		return result
	}
	if doUpdate {
		data.UpdateResult = updateRepoCache(manager, false)
		if !data.UpdateResult.Success {
			data.DurationMs = time.Since(startTime).Milliseconds()
			return output.Fail(output.CodeRepoCacheUpdateFailed,
				"backed up all repositories, but cache update failed: "+data.UpdateResult.Error).
				WithData(data).
				WithDetail("command: " + data.UpdateResult.Command)
		}
	}
	data.DurationMs = time.Since(startTime).Milliseconds()

	message := "Backed up all repositories"
	if backupInfo != nil && len(backupInfo.BackedUpFiles) > 0 {
		message = fmt.Sprintf("Backed up %d repository files to %s", len(backupInfo.BackedUpFiles), backupInfo.BackupDir)
	}
	return output.OK(message, data)
}

// buildRmReposResult computes the final RmRepos result from collected operation data.
func buildRmReposResult(data *RepoRmData, _ int) *output.Result {
	successCount := 0
	failCount := 0
	for _, item := range data.RemovedRepos {
		if item != nil && item.Success {
			successCount++
		} else {
			failCount++
		}
	}

	if failCount > 0 {
		return output.Fail(output.CodeRepoRemoveFailed,
			fmt.Sprintf("ensured %d module(s) absent, but %d requested module(s) failed", successCount, failCount)).
			WithData(data).
			WithDetail("partial repository changes were applied; inspect failed entries before retrying")
	}

	// Keep update failure as a hard failure for automation safety.
	if data.UpdateResult != nil && !data.UpdateResult.Success {
		msg := "cache update failed"
		if data.UpdateResult.Error != "" {
			msg = fmt.Sprintf("cache update failed: %s", data.UpdateResult.Error)
		}
		return output.Fail(output.CodeRepoCacheUpdateFailed, msg).WithData(data)
	}

	message := fmt.Sprintf("Ensured %d module(s) absent", successCount)
	return output.OK(message, data)
}

// UpdateCache updates the package manager cache and returns a structured Result
// This function is used for YAML/JSON output modes
func UpdateCache() *output.Result {
	startTime := time.Now()

	// Check OS support
	if config.OSType != config.DistroEL && config.OSType != config.DistroDEB {
		return output.Fail(output.CodeRepoUnsupportedOS,
			fmt.Sprintf("unsupported platform: %s %s", config.OSVendor, config.OSVersionFull))
	}

	// Initialize manager
	manager, err := NewManager()
	if err != nil {
		return output.Fail(output.CodeRepoManagerError, fmt.Sprintf("failed to get repo manager: %v", err))
	}

	update := updateRepoCache(manager, false)
	data := &RepoUpdateData{
		OSEnv:      manager.osEnv(),
		Command:    update.Command,
		DurationMs: time.Since(startTime).Milliseconds(),
	}
	if !update.Success {
		data.Error = update.Error
		return output.Fail(output.CodeRepoCacheUpdateFailed, "failed to update cache: "+update.Error).WithData(data)
	}
	data.Success = true
	return output.OK("Cache updated successfully", data)
}
