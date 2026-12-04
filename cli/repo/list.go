/*
Copyright 2018-2026 Ruohang Feng <rh@vonng.com>
*/
package repo

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"pig/internal/config"
	"pig/internal/output"
	"strings"
)

// ListRepos returns a structured Result for the repo list command.
func ListRepos(showAll bool) *output.Result {
	rm, err := NewManager()
	if err != nil {
		return output.Fail(output.CodeRepoManagerError, fmt.Sprintf("failed to get repo manager: %v", err))
	}

	repos := make([]*RepoSummary, 0)
	if showAll {
		for _, r := range rm.Data {
			if r == nil {
				continue
			}
			repos = append(repos, r.ToSummary())
		}
	} else {
		for _, r := range rm.List {
			if r == nil {
				continue
			}
			repos = append(repos, r.ToSummary())
		}
	}

	modules := make(map[string][]string)
	for _, module := range rm.ModuleOrder() {
		modules[module] = rm.Module[module]
	}

	data := &RepoListData{
		OSEnv:     rm.osEnv(),
		ShowAll:   showAll,
		RepoCount: len(repos),
		Repos:     repos,
		Modules:   modules,
	}

	message := fmt.Sprintf("Found %d repositories", data.RepoCount)
	if showAll {
		message = fmt.Sprintf("Found %d repositories (all, including unavailable)", data.RepoCount)
	}

	return output.OK(message, data)
}

// GetRepoInfo returns a structured Result for the repo info command.
func GetRepoInfo(args []string) *output.Result {
	if len(args) == 0 {
		return output.Fail(output.CodeRepoInvalidArgs, "repo or module name is required")
	}
	args, err := ExpandModuleArgs(args)
	if err != nil {
		return output.Fail(output.CodeRepoInvalidArgs, err.Error())
	}

	rm, err := NewManager()
	if err != nil {
		return output.Fail(output.CodeRepoManagerError, fmt.Sprintf("failed to get repo manager: %v", err))
	}

	repoList, matchedModule := expandRepoInfoTargets(rm, args)
	for _, name := range repoList {
		if _, err := rm.lookupRepository(name); err != nil {
			return output.Fail(output.CodeRepoManagerError, err.Error())
		}
	}
	repos, notFound := lookupRepoDetails(rm, repoList)

	if len(repos) == 0 {
		if len(notFound) == 0 && matchedModule {
			return output.OK("No repositories configured for requested module(s)", &RepoInfoData{
				Requested: args,
				Repos:     []*RepoDetail{},
			})
		}
		return output.Fail(output.CodeRepoNotFound, fmt.Sprintf("repositories not found: %v", notFound))
	}

	data := &RepoInfoData{
		Requested: args,
		Repos:     repos,
	}

	message := fmt.Sprintf("Found %d repositories", len(repos))
	result := output.OK(message, data)
	if len(notFound) > 0 {
		result.Detail = fmt.Sprintf("not found: %v", notFound)
	}
	return result
}

func expandRepoInfoTargets(rm *Manager, args []string) ([]string, bool) {
	var repoList []string
	seen := make(map[string]bool)
	matchedModule := false
	addUnique := func(name string) {
		if !seen[name] {
			repoList = append(repoList, name)
			seen[name] = true
		}
	}
	for _, arg := range args {
		if modRepos := rm.Module[arg]; modRepos != nil {
			matchedModule = true
			for _, repoName := range modRepos {
				addUnique(repoName)
			}
		} else {
			addUnique(arg)
		}
	}
	return repoList, matchedModule
}

func lookupRepoDetails(rm *Manager, repoList []string) ([]*RepoDetail, []string) {
	var repos []*RepoDetail
	var notFound []string
	for _, name := range repoList {
		if r := findRepoByName(rm, name); r != nil {
			repos = append(repos, r.ToDetail())
		} else {
			notFound = append(notFound, name)
		}
	}
	return repos, notFound
}

func findRepoByName(rm *Manager, name string) *Repository {
	if r, ok := rm.Map[name]; ok && r != nil {
		return r
	}
	for _, r := range rm.Data {
		if r.Name == name {
			return r
		}
	}
	return nil
}

// GetRepoStatus returns a structured Result for the repo status command.
func GetRepoStatus() *output.Result {
	osType := config.OSType

	if osType != config.DistroEL && osType != config.DistroDEB {
		return output.Fail(output.CodeRepoUnsupportedOS, fmt.Sprintf("unsupported platform: %s %s", config.OSVendor, config.OSVersionFull))
	}

	repoDir := "/etc/yum.repos.d"
	if osType == config.DistroDEB {
		repoDir = "/etc/apt/sources.list.d"
	}

	repoFiles, err := listRepoFiles(osType, repoDir)
	if err != nil {
		return output.Fail(output.CodeRepoManagerError, fmt.Sprintf("failed to list repo files: %v", err))
	}

	activeRepos, _ := getActiveRepos(osType)

	data := &RepoStatusData{
		OSType:      osType,
		RepoDir:     repoDir,
		RepoFiles:   repoFiles,
		ActiveRepos: activeRepos,
	}

	message := fmt.Sprintf("Repository status: %s", osType)
	return output.OK(message, data)
}

func listRepoFiles(osType, repoDir string) ([]string, error) {
	if osType == config.DistroEL {
		return filepath.Glob(filepath.Join(repoDir, "*.repo"))
	}
	paths, err := aptSourceCandidates(repoDir)
	if err != nil {
		return nil, err
	}
	var files []string
	for _, path := range paths {
		info, err := os.Stat(path)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if info.Mode().IsRegular() {
			files = append(files, path)
		}
	}
	return files, nil
}

func getActiveRepos(osType string) ([]string, error) {
	switch osType {
	case config.DistroEL:
		return getActiveReposEL()
	case config.DistroDEB:
		return getActiveReposDEB()
	default:
		return []string{}, nil
	}
}

func getActiveReposEL() ([]string, error) {
	manager := "dnf"
	if config.OSMajor == 7 {
		manager = "yum"
	}
	cmd := exec.Command(manager, "repolist", "-q")
	out, err := cmd.Output()
	if err != nil {
		return []string{}, err
	}

	var repos []string
	scanner := bufio.NewScanner(strings.NewReader(string(out)))
	lineNum := 0
	for scanner.Scan() {
		lineNum++
		line := scanner.Text()
		if lineNum == 1 && strings.Contains(strings.ToLower(line), "repo") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) > 0 {
			repos = append(repos, fields[0])
		}
	}
	return repos, nil
}

func getActiveReposDEB() ([]string, error) {
	cmd := exec.Command("apt-cache", "policy")
	out, err := cmd.Output()
	if err != nil {
		return []string{}, err
	}

	repoSet := make(map[string]bool)
	scanner := bufio.NewScanner(strings.NewReader(string(out)))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		fields := strings.Fields(line)
		if len(fields) >= 2 && isNumericPriority(fields[0]) && strings.Contains(fields[1], "://") {
			repoSet[fields[1]] = true
		}
	}

	repos := make([]string, 0, len(repoSet))
	for repo := range repoSet {
		repos = append(repos, repo)
	}
	return repos, nil
}

func isNumericPriority(s string) bool {
	if len(s) == 0 {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}
