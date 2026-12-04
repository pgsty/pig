/*
Copyright 2018-2026 Ruohang Feng <rh@vonng.com>
*/
package repo

import "pig/internal/config"

/********************
 * Data Transfer Objects (DTOs) for ANCS Output
 * These structures are used for structured YAML/JSON output
 ********************/

// OSEnvironment represents the operating system environment.
type OSEnvironment struct {
	Code  string `json:"code" yaml:"code"`
	Arch  string `json:"arch" yaml:"arch"`
	Type  string `json:"type" yaml:"type"`
	Major int    `json:"major" yaml:"major"`
}

func (m *Manager) osEnv() *OSEnvironment {
	return &OSEnvironment{
		Code:  m.OsDistroCode,
		Arch:  m.OsArch,
		Type:  m.OsType,
		Major: m.OsMajorVersion,
	}
}

func currentOSEnv() *OSEnvironment {
	return &OSEnvironment{
		Code:  config.OSCode,
		Arch:  config.OSArch,
		Type:  config.OSType,
		Major: config.OSMajor,
	}
}

// RepoSummary is a compact representation of a repository for list output.
type RepoSummary struct {
	Name        string   `json:"name" yaml:"name"`
	Description string   `json:"description" yaml:"description"`
	Module      string   `json:"module" yaml:"module"`
	Releases    []int    `json:"releases" yaml:"releases"`
	Arch        []string `json:"arch" yaml:"arch"`
	BaseURL     string   `json:"baseurl" yaml:"baseurl"`
	Available   bool     `json:"available" yaml:"available"`
}

// RepoListData is the DTO for repo list command.
type RepoListData struct {
	OSEnv     *OSEnvironment      `json:"os_env" yaml:"os_env"`
	ShowAll   bool                `json:"show_all,omitempty" yaml:"show_all,omitempty"`
	RepoCount int                 `json:"repo_count" yaml:"repo_count"`
	Repos     []*RepoSummary      `json:"repos" yaml:"repos"`
	Modules   map[string][]string `json:"modules" yaml:"modules"`
}

// RepoDetail contains full repository information for info output.
type RepoDetail struct {
	Name        string            `json:"name" yaml:"name"`
	Description string            `json:"description" yaml:"description"`
	Module      string            `json:"module" yaml:"module"`
	Releases    []int             `json:"releases" yaml:"releases"`
	Arch        []string          `json:"arch" yaml:"arch"`
	BaseURL     map[string]string `json:"baseurl" yaml:"baseurl"`
	Key         string            `json:"key,omitempty" yaml:"key,omitempty"`
	Meta        map[string]string `json:"meta,omitempty" yaml:"meta,omitempty"`
	Minor       bool              `json:"minor,omitempty" yaml:"minor,omitempty"`
	Available   bool              `json:"available" yaml:"available"`
	Content     string            `json:"content,omitempty" yaml:"content,omitempty"`
}

// RepoInfoData is the DTO for repo info command.
type RepoInfoData struct {
	Requested []string      `json:"requested" yaml:"requested"`
	Repos     []*RepoDetail `json:"repos" yaml:"repos"`
}

// RepoStatusData is the DTO for repo status command.
type RepoStatusData struct {
	OSType      string   `json:"os_type" yaml:"os_type"`
	RepoDir     string   `json:"repo_dir" yaml:"repo_dir"`
	RepoFiles   []string `json:"repo_files" yaml:"repo_files"`
	ActiveRepos []string `json:"active_repos,omitempty" yaml:"active_repos,omitempty"`
}

// RepoAddData is the DTO for repo add/set command.
type RepoAddData struct {
	OSEnv            *OSEnvironment     `json:"os_env" yaml:"os_env"`
	Region           string             `json:"region" yaml:"region"`
	Mirror           bool               `json:"mirror,omitempty" yaml:"mirror,omitempty"`
	RequestedModules []string           `json:"requested_modules" yaml:"requested_modules"`
	ExpandedModules  []string           `json:"expanded_modules" yaml:"expanded_modules"`
	AddedRepos       []*AddedRepoItem   `json:"added_repos" yaml:"added_repos"`
	Failed           []*FailedRepoItem  `json:"failed,omitempty" yaml:"failed,omitempty"`
	Warnings         []string           `json:"warnings,omitempty" yaml:"warnings,omitempty"`
	BackupInfo       *BackupInfo        `json:"backup_info,omitempty" yaml:"backup_info,omitempty"`
	RollbackInfo     *RollbackInfo      `json:"rollback_info,omitempty" yaml:"rollback_info,omitempty"`
	UpdateResult     *UpdateCacheResult `json:"update_result,omitempty" yaml:"update_result,omitempty"`
	DurationMs       int64              `json:"duration_ms" yaml:"duration_ms"`
}

// AddedRepoItem represents a successfully added repository.
type AddedRepoItem struct {
	Module   string   `json:"module" yaml:"module"`
	FilePath string   `json:"file_path" yaml:"file_path"`
	Repos    []string `json:"repos" yaml:"repos"`
}

// FailedRepoItem represents a failed repository add operation.
type FailedRepoItem struct {
	Module string `json:"module" yaml:"module"`
	Error  string `json:"error" yaml:"error"`
	Code   int    `json:"code" yaml:"code"`
}

// BackupInfo contains information about backed up repository files.
type BackupInfo struct {
	BackupDir     string   `json:"backup_dir" yaml:"backup_dir"`
	BackedUpFiles []string `json:"backed_up_files" yaml:"backed_up_files"`
}

// RollbackInfo records restoration after a replacement-style repository
// operation fails. RemovedFiles are definitions created by the failed attempt;
// RestoredFiles are the original paths moved back from BackupInfo.BackupDir.
type RollbackInfo struct {
	Success       bool     `json:"success" yaml:"success"`
	RemovedFiles  []string `json:"removed_files,omitempty" yaml:"removed_files,omitempty"`
	RestoredFiles []string `json:"restored_files,omitempty" yaml:"restored_files,omitempty"`
	Error         string   `json:"error,omitempty" yaml:"error,omitempty"`
}

// UpdateCacheResult contains the result of cache update operation.
type UpdateCacheResult struct {
	Command string `json:"command" yaml:"command"`
	Success bool   `json:"success" yaml:"success"`
	Error   string `json:"error,omitempty" yaml:"error,omitempty"`
}

// IsEmpty returns true if BackupInfo is nil or has no backed up files.
func (b *BackupInfo) IsEmpty() bool {
	if b == nil {
		return true
	}
	return len(b.BackedUpFiles) == 0
}

// RepoRmData is the DTO for repo rm command.
type RepoRmData struct {
	OSEnv            *OSEnvironment     `json:"os_env" yaml:"os_env"`
	RequestedModules []string           `json:"requested_modules" yaml:"requested_modules"`
	RemovedRepos     []*RemovedRepoItem `json:"removed_repos" yaml:"removed_repos"`
	Warnings         []string           `json:"warnings,omitempty" yaml:"warnings,omitempty"`
	BackupInfo       *BackupInfo        `json:"backup_info,omitempty" yaml:"backup_info,omitempty"`
	RollbackInfo     *RollbackInfo      `json:"rollback_info,omitempty" yaml:"rollback_info,omitempty"`
	UpdateResult     *UpdateCacheResult `json:"update_result,omitempty" yaml:"update_result,omitempty"`
	DurationMs       int64              `json:"duration_ms" yaml:"duration_ms"`
}

// RemovedRepoItem records a removal attempt. Success includes an already absent file.
type RemovedRepoItem struct {
	Module   string `json:"module" yaml:"module"`
	FilePath string `json:"file_path" yaml:"file_path"`
	Success  bool   `json:"success" yaml:"success"`
	Error    string `json:"error,omitempty" yaml:"error,omitempty"`
}

// RepoUpdateData is the DTO for repo update command.
type RepoUpdateData struct {
	OSEnv      *OSEnvironment `json:"os_env" yaml:"os_env"`
	Command    string         `json:"command" yaml:"command"`
	Success    bool           `json:"success" yaml:"success"`
	Error      string         `json:"error,omitempty" yaml:"error,omitempty"`
	DurationMs int64          `json:"duration_ms" yaml:"duration_ms"`
}

// RepoCreateData is the DTO for repo create command.
type RepoCreateData struct {
	OSEnv        *OSEnvironment     `json:"os_env" yaml:"os_env"`
	RepoDirs     []string           `json:"repo_dirs" yaml:"repo_dirs"`
	CreatedRepos []*CreatedRepoItem `json:"created_repos" yaml:"created_repos"`
	FailedRepos  []*FailedRepoItem  `json:"failed_repos,omitempty" yaml:"failed_repos,omitempty"`
	DurationMs   int64              `json:"duration_ms" yaml:"duration_ms"`
}

// CreatedRepoItem represents a successfully created repository.
type CreatedRepoItem struct {
	Path         string `json:"path" yaml:"path"`
	RepoType     string `json:"repo_type" yaml:"repo_type"`
	CompleteFile string `json:"complete_file" yaml:"complete_file"`
}

// RepoBootData is the DTO for repo boot command.
type RepoBootData struct {
	OSEnv          *OSEnvironment `json:"os_env" yaml:"os_env"`
	SourcePkg      string         `json:"source_pkg" yaml:"source_pkg"`
	TargetDir      string         `json:"target_dir" yaml:"target_dir"`
	ExtractedFiles []string       `json:"extracted_files,omitempty" yaml:"extracted_files,omitempty"`
	Reused         bool           `json:"reused,omitempty" yaml:"reused,omitempty"`
	LocalRepoAdded bool           `json:"local_repo_added" yaml:"local_repo_added"`
	LocalRepoPath  string         `json:"local_repo_path,omitempty" yaml:"local_repo_path,omitempty"`
	DurationMs     int64          `json:"duration_ms" yaml:"duration_ms"`
}

// RepoCacheData is the DTO for repo cache command.
type RepoCacheData struct {
	OSEnv          *OSEnvironment `json:"os_env" yaml:"os_env"`
	SourceDir      string         `json:"source_dir" yaml:"source_dir"`
	TargetPkg      string         `json:"target_pkg" yaml:"target_pkg"`
	RequestedRepos []string       `json:"requested_repos,omitempty" yaml:"requested_repos,omitempty"`
	IncludedRepos  []string       `json:"included_repos" yaml:"included_repos"`
	PackageSize    int64          `json:"package_size" yaml:"package_size"`
	PackageMD5     string         `json:"package_md5,omitempty" yaml:"package_md5,omitempty"`
	DurationMs     int64          `json:"duration_ms" yaml:"duration_ms"`
}

// RepoReloadData is the DTO for repo reload command.
type RepoReloadData struct {
	SourceURL    string `json:"source_url" yaml:"source_url"`
	RepoCount    int    `json:"repo_count" yaml:"repo_count"`
	CatalogPath  string `json:"catalog_path,omitempty" yaml:"catalog_path,omitempty"`
	DownloadedAt string `json:"downloaded_at,omitempty" yaml:"downloaded_at,omitempty"`
	DurationMs   int64  `json:"duration_ms" yaml:"duration_ms"`
}

/********************
 * Conversion Methods
 ********************/

// ToSummary converts a Repository to RepoSummary.
func (r *Repository) ToSummary() *RepoSummary {
	if r == nil {
		return nil
	}
	return &RepoSummary{
		Name:        r.Name,
		Description: r.Description,
		Module:      r.Module,
		Releases:    r.Releases,
		Arch:        r.Arch,
		BaseURL:     r.BaseURL["default"],
		Available:   r.AvailableInCurrentOS(),
	}
}

// ToDetail converts a Repository to RepoDetail.
func (r *Repository) ToDetail() *RepoDetail {
	if r == nil {
		return nil
	}
	content := ""
	if r.signingKeyErr == nil && (r.Key == "" || len(r.signingKeys) != 0) {
		content = r.Content("default")
	}
	return &RepoDetail{
		Name:        r.Name,
		Description: r.Description,
		Module:      r.Module,
		Releases:    r.Releases,
		Arch:        r.Arch,
		BaseURL:     r.BaseURL,
		Meta:        r.Meta,
		Minor:       r.Minor,
		Available:   r.AvailableInCurrentOS(),
		Key:         r.Key,
		Content:     content,
	}
}
