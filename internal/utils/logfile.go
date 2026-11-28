/*
Copyright 2018-2026 Ruohang Feng <rh@vonng.com>

Safe lexical resolution for user-selected log files.
*/
package utils

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// ResolveLogFilePath resolves a basename inside logDir without allowing an
// absolute path, a subdirectory, or lexical traversal. It does not inspect the
// filesystem or follow symlinks; callers retain command-specific suffix and
// file-type checks.
func ResolveLogFilePath(logDir, file string) (string, error) {
	if file == "" {
		return "", fmt.Errorf("invalid log file name: empty")
	}
	if file == "." || file == ".." {
		return "", fmt.Errorf("invalid log file name: %s", file)
	}
	if strings.ContainsAny(file, "\x00\r\n") {
		return "", fmt.Errorf("invalid log file name: control characters are not allowed")
	}
	if file != filepath.Base(file) || strings.Contains(file, string(os.PathSeparator)) || strings.Contains(file, "\\") {
		return "", fmt.Errorf("invalid log file name: only file basename is allowed")
	}

	cleanDir := filepath.Clean(logDir)
	logPath := filepath.Clean(filepath.Join(cleanDir, file))
	rel, err := filepath.Rel(cleanDir, logPath)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("invalid log file path")
	}
	return logPath, nil
}

// RequireRegularFileAsDBSU rejects links and non-regular files. When the caller
// cannot inspect the path directly, the same check is performed as the database
// OS user without following symlinks.
func RequireRegularFileAsDBSU(path, dbsu string) error {
	info, err := os.Lstat(path)
	if err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return fmt.Errorf("path is not a regular file: %s", path)
		}
		return nil
	}
	if !os.IsPermission(err) {
		return fmt.Errorf("inspect file %s: %w", path, err)
	}
	absPath, absErr := filepath.Abs(path)
	if absErr != nil {
		return fmt.Errorf("inspect file %s: %w", path, absErr)
	}
	output, dbsuErr := DBSUCommandStdout(dbsu, []string{
		"sh", "-c", `test ! -L "$1" && test -f "$1" && printf '%s\n' "$1"`, "sh", absPath,
	})
	if dbsuErr != nil {
		return fmt.Errorf("inspect file %s as %s: %w", path, dbsu, dbsuErr)
	}
	if strings.TrimSpace(output) != absPath {
		return fmt.Errorf("path is not a regular file: %s", path)
	}
	return nil
}

// LogDirHooks overrides filesystem and DBSU operations for log discovery tests.
// Nil fields fall back to os.ReadDir, DBSUCommandStdout, and RequireRegularFileAsDBSU.
type LogDirHooks struct {
	ReadDir        func(string) ([]os.DirEntry, error)
	DBSUStdout     func(string, []string) (string, error)
	RequireRegular func(string, string) error
}

func (h LogDirHooks) normalized() LogDirHooks {
	if h.ReadDir == nil {
		h.ReadDir = os.ReadDir
	}
	if h.DBSUStdout == nil {
		h.DBSUStdout = DBSUCommandStdout
	}
	if h.RequireRegular == nil {
		h.RequireRegular = RequireRegularFileAsDBSU
	}
	return h
}

// ListRegularLogFiles returns basenames of non-symlink regular files in logDir
// ending with suffix (when non-empty), sorted newest-first by mtime with
// reverse-lexicographical tie-break. Falls back to DBSU `ls -1t --` on
// permission errors.
func ListRegularLogFiles(logDir, suffix, dbsu string, hooks LogDirHooks) ([]string, error) {
	return scanRegularLogFiles(logDir, suffix, dbsu, false, hooks)
}

// FindLatestRegularLogFile returns the newest regular non-symlink log file
// basename in logDir matching suffix. On DBSU fallback it stops at the first
// matching regular file rather than stat-checking every entry in the directory.
func FindLatestRegularLogFile(logDir, suffix, dbsu string, hooks LogDirHooks) (string, error) {
	files, err := scanRegularLogFiles(logDir, suffix, dbsu, true, hooks)
	if err != nil {
		return "", err
	}
	if len(files) == 0 {
		return "", os.ErrNotExist
	}
	return files[0], nil
}

func scanRegularLogFiles(logDir, suffix, dbsu string, firstOnly bool, hooks LogDirHooks) ([]string, error) {
	h := hooks.normalized()
	entries, err := h.ReadDir(logDir)
	if err == nil {
		return scanRegularLogFilesDirect(entries, suffix, firstOnly), nil
	}
	if !os.IsPermission(err) {
		return nil, fmt.Errorf("cannot read log directory %s: %w", logDir, err)
	}
	return scanRegularLogFilesDBSU(logDir, suffix, GetDBSU(dbsu), firstOnly, h)
}

func scanRegularLogFilesDirect(entries []os.DirEntry, suffix string, firstOnly bool) []string {
	var infos []os.FileInfo
	for _, entry := range entries {
		if entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
			continue
		}
		if suffix != "" && !strings.HasSuffix(entry.Name(), suffix) {
			continue
		}
		if info, err := entry.Info(); err == nil {
			infos = append(infos, info)
		}
	}
	sort.Slice(infos, func(i, j int) bool {
		if infos[i].ModTime().Equal(infos[j].ModTime()) {
			return infos[i].Name() > infos[j].Name()
		}
		return infos[i].ModTime().After(infos[j].ModTime())
	})
	files := make([]string, 0, len(infos))
	for _, info := range infos {
		files = append(files, info.Name())
		if firstOnly {
			break
		}
	}
	return files
}

func scanRegularLogFilesDBSU(logDir, suffix, dbsu string, firstOnly bool, h LogDirHooks) ([]string, error) {
	out, err := h.DBSUStdout(dbsu, []string{"ls", "-1t", "--", logDir})
	if err != nil {
		return nil, fmt.Errorf("cannot read log directory %s: %w", logDir, err)
	}
	var files []string
	for _, line := range strings.Split(out, "\n") {
		name := strings.TrimSpace(line)
		if name == "" || (suffix != "" && !strings.HasSuffix(name, suffix)) {
			continue
		}
		path, pathErr := ResolveLogFilePath(logDir, name)
		if pathErr != nil || h.RequireRegular(path, dbsu) != nil {
			continue
		}
		files = append(files, name)
		if firstOnly {
			break
		}
	}
	return files, nil
}
