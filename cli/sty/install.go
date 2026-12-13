package sty

import (
	"bufio"
	"bytes"
	_ "embed"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"pig/cli/license"
	"pig/internal/archive"
	"pig/internal/config"
	"pig/internal/output"
	"pig/internal/utils"
	"strings"

	"github.com/sirupsen/logrus"
)

//go:embed assets/EULA.md
var embeddedEULA []byte

const DefaultDir = "~/pigsty"

type installOptions struct {
	Overwrite  bool
	AcceptEULA bool
	// Setup validates the private project and provisions the controller
	// before publishing it. Standalone init only extracts the release.
	prepareProject func(stage string) error
}

// installPigsty stages a complete final tree beside the target and
// commits it only after extraction succeeds. Existing --force installations
// are cloned into staging first so protected and user-created files retain the
// historical overlay semantics.
func installPigsty(srcTarball []byte, targetDir string, options installOptions) error {
	if srcTarball == nil {
		return commandFailedf(output.CodeStyInitInvalidArgs, "source tarball not provided")
	}
	resolvedTarget, existing, targetExists, err := inspectInstallTarget(targetDir, options.Overwrite)
	if err != nil {
		return err
	}
	if targetExists && options.prepareProject == nil {
		logrus.Warnf("overwriting existing directory transactionally: %s", resolvedTarget)
	}

	// Consent is resolved before creating a target, staging directory, or any
	// parent directory. --accept-eula is the only non-interactive acceptance.
	if license.Manager.Valid {
		if err := acceptProEULA(options.AcceptEULA); err != nil {
			return err
		}
	}

	parent := filepath.Dir(resolvedTarget)
	if err := os.MkdirAll(parent, 0755); err != nil {
		return fmt.Errorf("failed to create install parent %s: %w", parent, err)
	}
	stage, err := os.MkdirTemp(parent, "."+filepath.Base(resolvedTarget)+".install-*")
	if err != nil {
		return fmt.Errorf("failed to create install staging directory: %w", err)
	}
	stageOwned := true
	defer func() {
		if stageOwned {
			_ = os.RemoveAll(stage)
		}
	}()

	rootMode := os.FileMode(0755)
	var preservedDirectoryModes []directoryMode
	if targetExists {
		rootMode = existing.Mode().Perm()
		preservedDirectoryModes, err = copyDirectoryContents(resolvedTarget, stage)
		if err != nil {
			return fmt.Errorf("failed to stage existing installation: %w", err)
		}
	}
	if options.prepareProject == nil {
		err = extractPigsty(srcTarball, stage)
	} else {
		err = extractPigstyProject(srcTarball, stage, true)
	}
	if err != nil {
		return fmt.Errorf("failed to stage pigsty archive: %w", err)
	}
	for i := len(preservedDirectoryModes) - 1; i >= 0; i-- {
		item := preservedDirectoryModes[i]
		if err := os.Chmod(item.path, item.mode); err != nil {
			return fmt.Errorf("failed to restore staged directory mode: %w", err)
		}
	}
	if license.Manager.Valid {
		licensePath := filepath.Join(stage, "EULA.md")
		if err := utils.AtomicWriteFile(licensePath, embeddedEULA, 0644); err != nil {
			return fmt.Errorf("failed to stage EULA: %w", err)
		}
	}
	if options.prepareProject != nil {
		if err := options.prepareProject(stage); err != nil {
			return err
		}
	}
	if err := os.Chmod(stage, rootMode); err != nil {
		return fmt.Errorf("failed to preserve install directory mode: %w", err)
	}
	if err := utils.SyncDirectory(stage); err != nil {
		return fmt.Errorf("failed to sync staged installation: %w", err)
	}
	if err := commitStagedInstall(stage, resolvedTarget, targetExists); err != nil {
		return err
	}
	stageOwned = false
	if options.prepareProject != nil {
		return nil
	}

	logrus.Infof("pigsty installed: %s", resolvedTarget)
	logrus.Infof("  → %s", InitNextActions(resolvedTarget)[0].Command)

	return nil
}

// InitTarget rejects conflicting explicit selectors before a download or
// consent prompt. An omitted -p retains the historical ~/pigsty default.
func InitTarget(path, explicitHome string) (string, error) {
	if err := config.CheckProjectPaths(path, explicitHome); err != nil {
		return "", err
	}
	if explicitHome != "" && path == "" {
		path = explicitHome
	}
	target, err := resolveInstallTarget(path)
	if err != nil || unsafeSetupHome(target) {
		return "", fmt.Errorf("choose a dedicated Pigsty project directory")
	}
	if explicitHome != "" && target != explicitHome {
		return "", fmt.Errorf("--path and --home must select the same project")
	}
	return target, nil
}

func InitNextActions(target string) []output.NextAction {
	return []output.NextAction{{Command: "pig sty boot" + homeSelector(target, true), Reason: "prepare the controller for this project"}}
}

func resolveInstallTarget(targetDir string) (string, error) {
	if targetDir == "" {
		targetDir = DefaultDir
	} else if strings.TrimSpace(targetDir) == "" {
		return "", commandFailedf(output.CodeStyInitInvalidArgs, "install target must not consist entirely of whitespace")
	}
	expanded, err := config.ExpandHomePathE(targetDir)
	if err != nil {
		return "", fmt.Errorf("failed to get user home directory: %w", err)
	}
	abs, err := filepath.Abs(expanded)
	if err != nil {
		return "", fmt.Errorf("failed to resolve install target: %w", err)
	}
	return abs, nil
}

func inspectInstallTarget(targetDir string, overwrite bool) (string, os.FileInfo, bool, error) {
	resolved, err := resolveInstallTarget(targetDir)
	if err != nil {
		return "", nil, false, err
	}
	info, err := os.Lstat(resolved)
	if os.IsNotExist(err) {
		return resolved, nil, false, nil
	}
	if err != nil {
		return resolved, nil, false, fmt.Errorf("failed to inspect target %s: %w", resolved, err)
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return resolved, info, true, commandFailedf(output.CodeStyInitTargetExists, "install target is not a directory: %s", resolved)
	}
	if !overwrite {
		return resolved, info, true, commandFailedf(output.CodeStyInitTargetExists, "directory already exists: %s (use -f to overwrite)", resolved)
	}
	return resolved, info, true, nil
}

func acceptProEULA(accepted bool) error {
	if accepted {
		return nil
	}
	if os.Getenv("PIG_NON_INTERACTIVE") != "" || !utils.StdinIsTerminal() {
		return commandFailedf(output.CodeStyInitEULARequired, "Pigsty Pro EULA acceptance required; review the EULA and rerun with --accept-eula")
	}

	fmt.Println("##############################################################################")
	fmt.Println(string(embeddedEULA))
	fmt.Println("##############################################################################")
	logrus.Warnf("to proceed with Pigsty Pro installation, you must accept the EULA")
	logrus.Infof("do you accept the terms of the EULA? (yes/no)")
	fmt.Printf("> ")
	response, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil && err != io.EOF {
		return fmt.Errorf("failed to read EULA response: %w", err)
	}
	switch strings.ToLower(strings.TrimSpace(response)) {
	case "yes", "y", "ok", "true":
		logrus.Infof("EULA accepted, proceeding with installation")
		return nil
	case "no", "n", "nay", "off", "false":
		return commandFailedf(output.CodeStyInitEULARequired, "EULA not accepted")
	default:
		return commandFailedf(output.CodeStyInitEULARequired, "invalid EULA response")
	}
}

type directoryMode struct {
	path string
	mode os.FileMode
}

func copyDirectoryContents(src, dst string) ([]directoryMode, error) {
	var directories []directoryMode
	err := filepath.WalkDir(src, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(src, path)
		if err != nil || rel == "." {
			return err
		}
		target := filepath.Join(dst, rel)
		info, err := entry.Info()
		if err != nil {
			return err
		}
		switch {
		case entry.IsDir():
			if err := os.MkdirAll(target, 0700); err != nil {
				return err
			}
			directories = append(directories, directoryMode{path: target, mode: info.Mode().Perm()})
			return nil
		case entry.Type()&os.ModeSymlink != 0:
			link, err := os.Readlink(path)
			if err != nil {
				return err
			}
			return os.Symlink(link, target)
		case info.Mode().IsRegular():
			return copyRegularFile(path, target, info.Mode().Perm())
		default:
			return fmt.Errorf("unsupported existing file type: %s", path)
		}
	})
	if err != nil {
		return nil, err
	}
	return directories, nil
}

func copyRegularFile(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	if err := out.Sync(); err != nil {
		_ = out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	return os.Chmod(dst, mode)
}

func commitStagedInstall(stage, target string, replacing bool) error {
	parent := filepath.Dir(target)
	if !replacing {
		if err := os.Rename(stage, target); err != nil {
			return fmt.Errorf("failed to commit installation: %w", err)
		}
		return utils.SyncDirectory(parent)
	}

	backup, err := unusedSiblingPath(parent, "."+filepath.Base(target)+".backup-*")
	if err != nil {
		return fmt.Errorf("failed to reserve install rollback path: %w", err)
	}
	if err := os.Rename(target, backup); err != nil {
		return fmt.Errorf("failed to stage current installation for rollback: %w", err)
	}
	if err := os.Rename(stage, target); err != nil {
		if restoreErr := os.Rename(backup, target); restoreErr != nil {
			return fmt.Errorf("failed to commit installation: %v (rollback also failed: %v)", err, restoreErr)
		}
		return fmt.Errorf("failed to commit installation: %w", err)
	}
	if err := utils.SyncDirectory(parent); err != nil {
		return fmt.Errorf("installation committed but parent sync failed: %w", err)
	}
	if err := os.RemoveAll(backup); err != nil {
		logrus.Warnf("installation committed; failed to remove rollback directory %s: %v", backup, err)
	}
	return nil
}

func unusedSiblingPath(parent, pattern string) (string, error) {
	path, err := os.MkdirTemp(parent, pattern)
	if err != nil {
		return "", err
	}
	if err := os.Remove(path); err != nil {
		return "", err
	}
	return path, nil
}

// extractPigsty extracts pigsty source from embedded tarball to destination directory.
// It strips the release archive's top-level directory and preserves protected
// files (pigsty.yml and files/pki/*) from an existing installation under
// internal/archive's decompression-bomb and symlink safety limits.
func extractPigsty(data []byte, dst string) error {
	return extractPigstyProject(data, dst, false)
}

func extractPigstyProject(data []byte, dst string, setup bool) error {
	return archive.ExtractTarGzOverlay(bytes.NewReader(data), dst, func(relPath string) bool {
		if setup && setupProtectedFile(relPath, dst) {
			return true
		}
		if isProtectedFile(relPath, dst) {
			logrus.Debugf("skipping protected file: %s", relPath)
			return true
		}
		return false
	})
}

// isProtectedFile checks if a file should be protected from overwriting.
func isProtectedFile(relPath string, dst string) bool {
	switch {
	case relPath == "ansible.cfg" && regularFileExists(filepath.Join(dst, "ansible.cfg")):
		return true
	case filepath.Base(relPath) == "pigsty.yml" && regularFileExists(filepath.Join(dst, "pigsty.yml")):
		return true
	case strings.HasPrefix(relPath, "files/pki") && !strings.HasSuffix(relPath, "/"):
		return true
	default:
		return false
	}
}

// regularFileExists checks if a path exists and is a regular file.
func regularFileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}
