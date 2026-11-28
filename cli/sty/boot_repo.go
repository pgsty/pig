package sty

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"pig/cli/repo"
	"pig/internal/config"
	"pig/internal/output"
	"pig/internal/utils"
	"strings"
)

func recordBootRepositoryRollback(data *BootData, result *output.Result) {
	if data == nil || result == nil {
		return
	}
	rollback := bootRepositoryRollbackInfo(result)
	if rollback == nil {
		return
	}
	recordBootRollbackInfo(data, rollback)
}

func bootRepositoryRollbackInfo(result *output.Result) *repo.RollbackInfo {
	if result == nil {
		return nil
	}
	switch data := result.Data.(type) {
	case *repo.RepoAddData:
		if data != nil {
			return data.RollbackInfo
		}
	case repo.RepoAddData:
		return data.RollbackInfo
	case *repo.RepoRmData:
		if data != nil {
			return data.RollbackInfo
		}
	case repo.RepoRmData:
		return data.RollbackInfo
	}
	return nil
}

func bootRepositoryBackupInfo(result *output.Result) *repo.BackupInfo {
	if result == nil {
		return nil
	}
	switch data := result.Data.(type) {
	case *repo.RepoRmData:
		if data != nil {
			return data.BackupInfo
		}
	case repo.RepoRmData:
		return data.BackupInfo
	}
	return nil
}

func recordBootRollbackInfo(data *BootData, rollback *repo.RollbackInfo) {
	if data == nil || rollback == nil {
		return
	}
	if rollback.Success {
		data.RepositoryRollback = "restored"
		appendBootWarningText(data, "repository configuration failed; previous repository definitions were restored")
		return
	}
	data.RepositoryRollback = "failed"
	warning := "repository configuration failed and automatic rollback was incomplete"
	if rollback.Error != "" {
		warning += ": " + rollback.Error
	}
	appendBootWarningText(data, warning)
}

func failOfflineRepositoryReplacement(data *BootData, backup *repo.BackupInfo, overwrite bool, message string) *output.Result {
	var removed []string
	if overwrite {
		removed = []string{bootLocalRepo()}
	}
	return failRepositoryReplacement(data, backup, overwrite, message, removed...)
}

// controllerBootstrapPackages mirrors the narrow responsibility of Pigsty's
// legacy bootstrap check_utils function and adds the controller-only Python and
// OpenSSH dependencies needed for verification and localhost repair.
// In particular, this must never reuse the much broader node-bootstrap alias:
// on Ubuntu that alias includes linux-tools-generic and can pull a new kernel.
func controllerBootstrapPackages() []string {
	switch config.OSType {
	case config.DistroDEB:
		packages := []string{"ansible", "python3", "python3-requests", "python3-jmespath", "python3-cryptography", "sow", "openssh-client", "sshpass", "unzip", "acl", "ca-certificates"}
		if needsDebianBootstrapLocale() {
			packages = append(packages, "locales")
		}
		return packages
	case config.DistroEL:
		switch config.OSVersion {
		case "7":
			return []string{"ansible", "python3", "python36-requests", "python36-idna", "sow", "openssh-clients", "sshpass", "unzip", "yum-utils", "ca-certificates"}
		case "8":
			return []string{"ansible", "python3.12-jmespath", "python3-cryptography", "openssh-clients", "sshpass", "unzip", "dnf-utils", "ca-certificates"}
		default:
			return []string{"ansible", "python3", "python3-requests", "python3-jmespath", "python3-cryptography", "sow", "openssh-clients", "sshpass", "unzip", "dnf-utils", "ca-certificates"}
		}
	default:
		return nil
	}
}

// bootRepoAddData unwraps the RepoAddData payload carried by a repository
// configuration Result, tolerating both pointer and value forms and typed nil.
func bootRepoAddData(result *output.Result) *repo.RepoAddData {
	if result == nil {
		return nil
	}
	switch value := result.Data.(type) {
	case *repo.RepoAddData:
		return value
	case repo.RepoAddData:
		return &value
	}
	return nil
}

// failOnlineRepositoryReplacement mirrors failOfflineRepositoryReplacement for
// the online branch: it restores the definitions bootRepos backed up and
// removes the repository files it wrote.
func failOnlineRepositoryReplacement(data *BootData, result *output.Result, overwrite bool, message string) *output.Result {
	var backup *repo.BackupInfo
	var added []string
	if overwrite {
		if repoData := bootRepoAddData(result); repoData != nil {
			backup = repoData.BackupInfo
			for _, item := range repoData.AddedRepos {
				if item != nil && item.FilePath != "" {
					added = append(added, item.FilePath)
				}
			}
		}
	}
	return failRepositoryReplacement(data, backup, overwrite, message, added...)
}

func missingBootstrapRepoModules(result *output.Result, required ...string) []string {
	data := bootRepoAddData(result)
	if data == nil {
		return append([]string(nil), required...)
	}
	added := make(map[string]bool, len(data.AddedRepos))
	for _, item := range data.AddedRepos {
		if item != nil {
			added[item.Module] = true
		}
	}
	missing := make([]string, 0, len(required))
	for _, module := range required {
		if !added[module] {
			missing = append(missing, module)
		}
	}
	return missing
}

func resolveBootPackage(requested string) (string, error) {
	requested = strings.TrimSpace(requested)
	if requested == "" {
		path, err := bootResolvePackage("")
		var info os.FileInfo
		if err == nil {
			info, err = os.Lstat(path)
		}
		if os.IsNotExist(err) {
			return "", nil
		}
		if err != nil {
			return "", fmt.Errorf("inspect automatic offline package: %w", err)
		}
		if !info.Mode().IsRegular() || !trustedAutomaticPackage(info) {
			return path, fmt.Errorf("%w: %s", errUntrustedAutomaticPackage, path)
		}
		return path, nil
	}
	u, err := url.Parse(requested)
	if err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" {
		if u.User != nil {
			return "", fmt.Errorf("offline package URL must not contain credentials")
		}
		digest := sha256.Sum256([]byte(requested))
		dst := filepath.Join("/tmp", "pigsty-pkg-"+hex.EncodeToString(digest[:6])+".tgz")
		if err := bootDownload(requested, dst); err != nil {
			return "", fmt.Errorf("download offline package: %w", err)
		}
		return dst, nil
	}
	abs, err := filepath.Abs(requested)
	if err != nil || !utils.IsRegularFileNoFollow(abs) {
		return "", fmt.Errorf("offline package not found: %s", requested)
	}
	return abs, nil
}

func trustedAutomaticPackage(info os.FileInfo) bool {
	return config.TrustedAutomaticPackage(info)
}

func failRepositoryReplacement(data *BootData, backup *repo.BackupInfo, overwrite bool, message string, removed ...string) *output.Result {
	if overwrite {
		rollback, err := bootRestoreRepos(backup, removed...)
		if rollback == nil {
			rollback = &repo.RollbackInfo{}
		}
		if err != nil && rollback.Error == "" {
			rollback.Error = err.Error()
		}
		recordBootRollbackInfo(data, rollback)
	}
	return output.Fail(output.CodeStyBootstrapFailed, message).WithData(data)
}
