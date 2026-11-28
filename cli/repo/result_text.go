/*
Copyright 2018-2026 Ruohang Feng <rh@vonng.com>
*/
package repo

import (
	"fmt"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// Text returns a human-readable representation of RepoListData.
func (r *RepoListData) Text() string {
	if r == nil {
		return ""
	}
	var sb strings.Builder

	if r.OSEnv != nil {
		sb.WriteString(fmt.Sprintf("os_environment: {code: %s, arch: %s, type: %s, major: %d}\n",
			r.OSEnv.Code, r.OSEnv.Arch, r.OSEnv.Type, r.OSEnv.Major))
	}

	if r.ShowAll {
		sb.WriteString(fmt.Sprintf("repo_rawdata:  # {total: %d}\n", r.RepoCount))
		for _, repo := range r.Repos {
			if repo == nil {
				continue
			}
			marker := "o"
			if !repo.Available {
				marker = "x"
			}
			sb.WriteString(fmt.Sprintf("  %s { name: %-14s ,description: %-20s ,module: %-8s ,releases: %-19s ,arch: %-17s ,baseurl: '%s' }\n",
				marker, repo.Name, fmt.Sprintf("'%s'", repo.Description), repo.Module,
				formatIntSlice(repo.Releases), formatStrSlice(repo.Arch), repo.BaseURL))
		}
	} else {
		sb.WriteString(fmt.Sprintf("repo_upstream:  # Available Repo: %d\n", r.RepoCount))
		for _, repo := range r.Repos {
			if repo == nil {
				continue
			}
			sb.WriteString(fmt.Sprintf("  - { name: %-14s ,description: %-20s ,module: %-8s ,releases: %-19s ,arch: %-17s ,baseurl: '%s' }\n",
				repo.Name, fmt.Sprintf("'%s'", repo.Description), repo.Module,
				formatIntSlice(repo.Releases), formatStrSlice(repo.Arch), repo.BaseURL))
		}

		if len(r.Modules) > 0 {
			moduleNames := make([]string, 0, len(r.Modules))
			for name := range r.Modules {
				moduleNames = append(moduleNames, name)
			}
			sort.Strings(moduleNames)
			sb.WriteString(fmt.Sprintf("repo_modules:   # Available Modules: %d\n", len(r.Modules)))
			for _, name := range moduleNames {
				sb.WriteString(fmt.Sprintf("  - %-10s: %s\n", name, strings.Join(r.Modules[name], ", ")))
			}
		}
	}
	return strings.TrimRight(sb.String(), "\n")
}

// Text returns a human-readable representation of RepoInfoData.
func (r *RepoInfoData) Text() string {
	if r == nil {
		return ""
	}
	var sb strings.Builder
	for i, repo := range r.Repos {
		if repo == nil {
			continue
		}
		if i > 0 {
			sb.WriteString("\n")
		}
		sb.WriteString("#-------------------------------------------------\n")
		sb.WriteString(fmt.Sprintf("Name       : %s\n", repo.Name))
		sb.WriteString(fmt.Sprintf("Summary    : %s\n", repo.Description))
		avail := "No"
		if repo.Available {
			avail = "Yes"
		}
		sb.WriteString(fmt.Sprintf("Available  : %s\n", avail))
		sb.WriteString(fmt.Sprintf("Module     : %s\n", repo.Module))
		sb.WriteString(fmt.Sprintf("OS Arch    : %s\n", formatStrSlice(repo.Arch)))
		sb.WriteString(fmt.Sprintf("OS Distro  : %s\n", formatIntSlice(repo.Releases)))

		metaStr := ""
		if len(repo.Meta) > 0 {
			parts := make([]string, 0, len(repo.Meta))
			for k, v := range repo.Meta {
				parts = append(parts, fmt.Sprintf("%s=%s", k, v))
			}
			metaStr = strings.Join(parts, " ")
		}
		sb.WriteString(fmt.Sprintf("Meta       : %s\n", metaStr))

		defaultURL := ""
		if repo.BaseURL != nil {
			defaultURL = repo.BaseURL["default"]
		}
		sb.WriteString(fmt.Sprintf("Base URL   : %s\n", defaultURL))
		if len(repo.BaseURL) > 1 {
			for key, value := range repo.BaseURL {
				if key != "default" {
					sb.WriteString(fmt.Sprintf("%10s : %s\n", key, value))
				}
			}
		}
		if repo.Content != "" {
			sb.WriteString(fmt.Sprintf("\n# default repo content\n%s\n", repo.Content))
		}
	}
	return strings.TrimRight(sb.String(), "\n")
}

// Text returns a human-readable representation of RepoStatusData.
func (r *RepoStatusData) Text() string {
	if r == nil {
		return ""
	}
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("Repo Dir: %s\n", r.RepoDir))
	if len(r.RepoFiles) > 0 {
		sb.WriteString("Repo Files:\n")
		for _, f := range r.RepoFiles {
			sb.WriteString(fmt.Sprintf("  %s\n", f))
		}
	} else {
		sb.WriteString("Repo Files: (none)\n")
	}
	if len(r.ActiveRepos) > 0 {
		sb.WriteString("Active Repos:\n")
		for _, repo := range r.ActiveRepos {
			sb.WriteString(fmt.Sprintf("  %s\n", repo))
		}
	}
	return strings.TrimRight(sb.String(), "\n")
}

// Text returns a human-readable representation of RepoAddData.
func (r *RepoAddData) Text() string {
	if r == nil {
		return ""
	}
	var sb strings.Builder
	if r.BackupInfo != nil && len(r.BackupInfo.BackedUpFiles) > 0 {
		sb.WriteString(fmt.Sprintf("Backed up %d files to %s\n", len(r.BackupInfo.BackedUpFiles), r.BackupInfo.BackupDir))
	}
	if r.RollbackInfo != nil {
		if r.RollbackInfo.Success {
			sb.WriteString(fmt.Sprintf("Restored %d original repository files after failure\n", len(r.RollbackInfo.RestoredFiles)))
		} else {
			sb.WriteString(fmt.Sprintf("Repository rollback failed: %s\n", r.RollbackInfo.Error))
		}
	}
	for _, item := range r.AddedRepos {
		if item == nil {
			continue
		}
		if item.FilePath == "" && len(item.Repos) == 0 {
			sb.WriteString(fmt.Sprintf("Skipped empty module: %s (no repositories configured)\n", item.Module))
			continue
		}
		sb.WriteString(fmt.Sprintf("Added module: %s -> %s  repos: %s\n", item.Module, item.FilePath, strings.Join(item.Repos, ", ")))
	}
	for _, item := range r.Failed {
		if item == nil {
			continue
		}
		sb.WriteString(fmt.Sprintf("Failed module: %s -> %s\n", item.Module, item.Error))
	}
	if r.UpdateResult != nil {
		if r.UpdateResult.Success {
			sb.WriteString(fmt.Sprintf("Cache updated: %s\n", r.UpdateResult.Command))
		} else {
			sb.WriteString(fmt.Sprintf("Cache update failed: %s (%s)\n", r.UpdateResult.Error, r.UpdateResult.Command))
		}
	}
	return strings.TrimRight(sb.String(), "\n")
}

// Text returns a human-readable representation of RemovedRepoItem.
func (r *RemovedRepoItem) Text() string {
	if r == nil {
		return ""
	}
	if r.Success {
		return r.FilePath
	}
	return fmt.Sprintf("%s (error: %s)", r.FilePath, r.Error)
}

// Text returns a human-readable representation of RepoRmData.
func (r *RepoRmData) Text() string {
	if r == nil {
		return ""
	}
	if r.RollbackInfo != nil {
		if r.RollbackInfo.Success {
			return fmt.Sprintf("Restored %d original repository files after backup failure", len(r.RollbackInfo.RestoredFiles))
		}
		return fmt.Sprintf("Repository rollback failed: %s", r.RollbackInfo.Error)
	}
	var msg string
	if r.BackupInfo != nil {
		msg = "No repository files to back up"
		if len(r.BackupInfo.BackedUpFiles) > 0 {
			msg = fmt.Sprintf("Backed up %d files to %s", len(r.BackupInfo.BackedUpFiles), r.BackupInfo.BackupDir)
		}
	} else {
		successCount := 0
		for _, item := range r.RemovedRepos {
			if item != nil && item.Success {
				successCount++
			}
		}
		msg = fmt.Sprintf("Ensured %d module(s) absent", successCount)
	}
	if r.UpdateResult != nil {
		if r.UpdateResult.Success {
			msg += fmt.Sprintf("\nCache updated successfully (command: %s)", r.UpdateResult.Command)
		} else {
			msg += fmt.Sprintf("\nCache update failed: %s (command: %s)", r.UpdateResult.Error, r.UpdateResult.Command)
		}
	}
	return msg
}

// Text returns a human-readable representation of RepoUpdateData.
func (r *RepoUpdateData) Text() string {
	if r == nil {
		return ""
	}
	if r.Success {
		return fmt.Sprintf("Cache updated successfully (command: %s)", r.Command)
	}
	return fmt.Sprintf("Cache update failed: %s (command: %s)", r.Error, r.Command)
}

// Text returns a human-readable representation of CreatedRepoItem.
func (c *CreatedRepoItem) Text() string {
	if c == nil {
		return ""
	}
	return c.Path
}

// Text returns a human-readable representation of FailedRepoItem.
func (f *FailedRepoItem) Text() string {
	if f == nil {
		return ""
	}
	if f.Module != "" {
		return fmt.Sprintf("%s (error: %s)", f.Module, f.Error)
	}
	return f.Error
}

// Text returns a human-readable representation of RepoCreateData.
func (r *RepoCreateData) Text() string {
	if r == nil {
		return ""
	}
	successCount := len(r.CreatedRepos)
	failCount := len(r.FailedRepos)
	if failCount > 0 {
		return fmt.Sprintf("Created %d repos, failed %d", successCount, failCount)
	}
	return fmt.Sprintf("Created %d repos", successCount)
}

// Text returns a human-readable representation of RepoBootData.
func (r *RepoBootData) Text() string {
	if r == nil {
		return ""
	}
	if r.Reused {
		message := fmt.Sprintf("Reused existing repo at %s", filepath.Join(r.TargetDir, "pigsty"))
		if r.LocalRepoAdded {
			message += fmt.Sprintf(", local repo added: %s", r.LocalRepoPath)
		}
		return message
	}
	if r.LocalRepoAdded {
		return fmt.Sprintf("Bootstrapped from %s to %s, local repo added: %s", r.SourcePkg, r.TargetDir, r.LocalRepoPath)
	}
	return fmt.Sprintf("Bootstrapped from %s to %s", r.SourcePkg, r.TargetDir)
}

// Text returns a human-readable representation of RepoCacheData.
func (r *RepoCacheData) Text() string {
	if r == nil {
		return ""
	}
	return fmt.Sprintf("Cached %d repos to %s (%.2f GiB)", len(r.IncludedRepos), r.TargetPkg, float64(r.PackageSize)/(1024.0*1024.0*1024.0))
}

// Text returns a human-readable representation of RepoReloadData.
func (r *RepoReloadData) Text() string {
	if r == nil {
		return ""
	}
	if r.CatalogPath != "" {
		return fmt.Sprintf("Reloaded %d repos from %s to %s", r.RepoCount, r.SourceURL, r.CatalogPath)
	}
	return fmt.Sprintf("Reloaded %d repos from %s", r.RepoCount, r.SourceURL)
}

// formatIntSlice formats an int slice to a compact inline string like [7,8,9].
func formatIntSlice(rs []int) string {
	if len(rs) == 0 {
		return "[]"
	}
	parts := make([]string, len(rs))
	for i, v := range rs {
		parts[i] = strconv.Itoa(v)
	}
	return "[" + strings.Join(parts, ",") + "]"
}

// formatStrSlice formats a string slice to a compact inline string like [x86_64, aarch64].
func formatStrSlice(a []string) string {
	if len(a) == 0 {
		return "[]"
	}
	return "[" + strings.Join(a, ", ") + "]"
}
