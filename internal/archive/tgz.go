// Package archive contains the tar/gzip functionality Pig needs so bootstrap
// never depends on host tar or gzip executables.
package archive

import (
	"archive/tar"
	"compress/gzip"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const (
	maxEntries = 100_000
	maxFile    = int64(16 << 30)
	maxTotal   = int64(256 << 30)
	maxStream  = int64(300 << 30)
)

// ExtractTarGz extracts a repository bundle below dst without invoking a host
// tar or gzip binary. One or more safe top-level entries are accepted; callers
// validate required content before committing the staged tree.
func ExtractTarGz(filename, dst string) error {
	return extractTarGzFile(filename, dst, extractionPolicy{label: "offline package"})
}

// ExtractTarGzRoot extracts a source archive whose directories and regular
// files must all live below requiredRoot.
func ExtractTarGzRoot(filename, dst, requiredRoot string) error {
	if requiredRoot != strings.TrimSpace(requiredRoot) || requiredRoot == "" || requiredRoot == "." || requiredRoot == ".." || filepath.Base(requiredRoot) != requiredRoot {
		return fmt.Errorf("invalid archive root: %q", requiredRoot)
	}
	return extractTarGzFile(filename, dst, extractionPolicy{label: "archive", requiredRoot: requiredRoot, preserveTimes: true})
}

// ValidateTarGz consumes the complete gzip+tar stream (bounded against
// decompression bombs), requires at least one tar entry, and validates the
// gzip trailer checksum.
func ValidateTarGz(filename string) error {
	f, err := os.Open(filename)
	if err != nil {
		return err
	}
	defer f.Close()

	gz, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("invalid gzip stream: %w", err)
	}
	limited := &io.LimitedReader{R: gz, N: maxStream + 1}
	entries := 0
	reader := tar.NewReader(limited)
	for {
		header, err := reader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			_ = gz.Close()
			return fmt.Errorf("invalid tar stream: %w", err)
		}
		if header.Typeflag == tar.TypeXGlobalHeader {
			continue
		}
		entries++
		if entries > maxEntries {
			_ = gz.Close()
			return fmt.Errorf("archive has more than %d entries", maxEntries)
		}
	}
	if entries == 0 {
		_ = gz.Close()
		return fmt.Errorf("empty tar archive")
	}
	if _, err := io.Copy(io.Discard, limited); err != nil {
		_ = gz.Close()
		return fmt.Errorf("invalid gzip trailer: %w", err)
	}
	if limited.N == 0 {
		_ = gz.Close()
		return fmt.Errorf("archive expands beyond %d bytes", maxStream)
	}
	if err := gz.Close(); err != nil {
		return fmt.Errorf("invalid gzip trailer: %w", err)
	}
	return nil
}

// ExtractTarGzOverlay extracts a release tarball into dst while stripping the
// archive's single top-level directory component. Protected paths may be skipped
// via skip(relPath). Regular files, directories, and validated intra-root
// symlinks are supported under the same decompression-bomb limits as ExtractTarGz.
func ExtractTarGzOverlay(r io.Reader, dst string, skip func(relPath string) bool) error {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return fmt.Errorf("failed to create gzip reader: %w", err)
	}
	dstAbs, err := filepath.Abs(dst)
	if err != nil {
		_ = gz.Close()
		return fmt.Errorf("failed to resolve destination path: %w", err)
	}
	limited := &io.LimitedReader{R: gz, N: maxStream + 1}
	directories, err := extractOverlayEntries(tar.NewReader(limited), dstAbs, skip)
	if err != nil {
		_ = gz.Close()
		return err
	}
	if _, err := io.Copy(io.Discard, limited); err != nil {
		_ = gz.Close()
		return fmt.Errorf("failed to validate gzip trailer: %w", err)
	}
	if limited.N == 0 {
		_ = gz.Close()
		return fmt.Errorf("archive expands beyond %d bytes", maxStream)
	}
	if err := gz.Close(); err != nil {
		return fmt.Errorf("failed to validate gzip trailer: %w", err)
	}
	return directories.restoreModes()
}

func extractOverlayEntries(tr *tar.Reader, dstAbs string, skip func(string) bool) (overlayDirectories, error) {
	entries := 0
	hasContent := false
	directories := make(overlayDirectories)
	var total int64
	for {
		header, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("failed to read tar entry: %w", err)
		}
		if header == nil || header.Typeflag == tar.TypeXGlobalHeader {
			continue
		}
		entries++
		if entries > maxEntries {
			return nil, fmt.Errorf("archive has more than %d entries", maxEntries)
		}
		relPath, target, err := resolveOverlayTargetPath(dstAbs, header.Name)
		if err != nil {
			return nil, err
		}
		if relPath == "" {
			continue
		}
		if skip != nil && skip(relPath) {
			// A protected-only upgrade can retain an existing payload. Skipping
			// an absent path cannot turn an empty first install into a success.
			if !hasContent && rejectSymlinkParents(dstAbs, target) == nil {
				_, err := os.Lstat(target)
				hasContent = err == nil
			}
			continue
		}
		if err := rejectSymlinkParents(dstAbs, target); err != nil {
			return nil, err
		}
		if err := extractOverlayEntry(header, target, dstAbs, tr, &total, directories); err != nil {
			return nil, fmt.Errorf("failed to extract %s: %w", target, err)
		}
		hasContent = true
	}
	if !hasContent {
		return nil, fmt.Errorf("archive has no content beneath its top-level directory")
	}
	return directories, nil
}

func resolveOverlayTargetPath(dstAbs, archivePath string) (string, string, error) {
	normalized := strings.TrimPrefix(strings.ReplaceAll(archivePath, "\\", "/"), "/")
	parts := strings.SplitN(normalized, "/", 2)
	if len(parts) <= 1 {
		return "", "", nil
	}
	relPath := filepath.Clean(strings.TrimLeft(parts[1], "/"))
	if relPath == "." || relPath == "" {
		return "", "", nil
	}
	if filepath.IsAbs(relPath) || relPath == ".." || strings.HasPrefix(relPath, ".."+string(os.PathSeparator)) {
		return "", "", fmt.Errorf("invalid archive entry path: %s", archivePath)
	}
	targetAbs, err := filepath.Abs(filepath.Join(dstAbs, relPath))
	if err != nil {
		return "", "", fmt.Errorf("failed to resolve target path: %w", err)
	}
	if !pathWithin(dstAbs, targetAbs) {
		return "", "", fmt.Errorf("archive entry escapes destination: %s", archivePath)
	}
	return relPath, targetAbs, nil
}

// Track implicit parents too: a tar directory header may follow its children.
// ModeDir marks a new directory without an explicit archive mode.
type overlayDirectories map[string]os.FileMode

func (dirs overlayDirectories) ensure(root, path string, mode os.FileMode) error {
	if path == root {
		return os.MkdirAll(root, 0o755)
	}
	if _, created := dirs[path]; created {
		return nil
	}
	info, err := os.Lstat(path)
	if err == nil {
		if !info.IsDir() {
			return fmt.Errorf("archive directory conflicts with existing path: %s", path)
		}
		return nil
	}
	if !os.IsNotExist(err) {
		return err
	}
	if err := dirs.ensure(root, filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if err := os.Mkdir(path, mode); err != nil {
		return err
	}
	dirs[path] = os.ModeDir
	return nil
}

func (dirs overlayDirectories) restoreModes() error {
	// Descendants sort after their parents regardless of tar entry order.
	for _, path := range slices.Backward(slices.Sorted(maps.Keys(dirs))) {
		if mode := dirs[path]; mode != os.ModeDir {
			if err := os.Chmod(path, mode); err != nil {
				return fmt.Errorf("restore directory mode for %s: %w", path, err)
			}
		}
	}
	return nil
}

func extractOverlayEntry(header *tar.Header, target, dstAbs string, reader *tar.Reader, total *int64, dirs overlayDirectories) error {
	switch header.Typeflag {
	case tar.TypeDir:
		if err := dirs.ensure(dstAbs, target, os.FileMode(header.Mode).Perm()|0o700); err != nil {
			return err
		}
		if _, created := dirs[target]; created {
			dirs[target] = os.FileMode(header.Mode).Perm()
		}
		return nil
	case tar.TypeReg, 0:
		if header.Size < 0 || header.Size > maxFile || *total > maxTotal-header.Size {
			return fmt.Errorf("archive entry is too large: %s", header.Name)
		}
		*total += header.Size
		if err := dirs.ensure(dstAbs, filepath.Dir(target), 0o755); err != nil {
			return fmt.Errorf("failed to create parent directory: %w", err)
		}
		if err := ensureOverlayRegularTarget(target); err != nil {
			return err
		}
		f, err := os.OpenFile(target, os.O_CREATE|os.O_RDWR|os.O_TRUNC, os.FileMode(header.Mode))
		if err != nil {
			return fmt.Errorf("failed to create file: %w", err)
		}
		if _, err := io.CopyN(f, reader, header.Size); err != nil {
			_ = f.Close()
			return fmt.Errorf("failed to write file: %w", err)
		}
		if err := f.Sync(); err != nil {
			_ = f.Close()
			return fmt.Errorf("failed to sync file: %w", err)
		}
		if err := f.Close(); err != nil {
			return fmt.Errorf("failed to close file: %w", err)
		}
	case tar.TypeSymlink:
		if err := dirs.ensure(dstAbs, filepath.Dir(target), 0o755); err != nil {
			return fmt.Errorf("failed to create parent directory for symlink: %w", err)
		}
		if err := validateOverlaySymlink(dstAbs, target, header.Linkname); err != nil {
			return err
		}
		if err := ensureOverlaySymlinkTarget(target); err != nil {
			return err
		}
		_ = os.Remove(target)
		if err := os.Symlink(header.Linkname, target); err != nil {
			return fmt.Errorf("failed to create symlink: %w", err)
		}
	default:
		return fmt.Errorf("unsupported archive entry type %q: %s", header.Typeflag, header.Name)
	}
	return nil
}

func validateOverlaySymlink(base, linkPath, linkname string) error {
	if linkname == "" || filepath.IsAbs(linkname) {
		return fmt.Errorf("invalid symlink target: %s", linkname)
	}
	resolved := filepath.Clean(filepath.Join(filepath.Dir(linkPath), linkname))
	if !pathWithin(base, resolved) {
		return fmt.Errorf("symlink target escapes destination: %s -> %s", linkPath, linkname)
	}
	return nil
}

func ensureOverlayRegularTarget(target string) error {
	info, err := os.Lstat(target)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("failed to inspect target file %s: %w", target, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("refusing to overwrite symlink target: %s", target)
	}
	if info.IsDir() {
		return fmt.Errorf("refusing to overwrite directory with file: %s", target)
	}
	return nil
}

func ensureOverlaySymlinkTarget(target string) error {
	info, err := os.Lstat(target)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("failed to inspect symlink target path %s: %w", target, err)
	}
	if info.IsDir() {
		return fmt.Errorf("refusing to replace directory with symlink: %s", target)
	}
	return nil
}

type extractionPolicy struct {
	label         string
	requiredRoot  string
	preserveTimes bool
}

type extractedDirectory struct {
	path    string
	name    string
	modTime time.Time
}

type extractionResult struct {
	entries     int
	directories []extractedDirectory
}

func extractTarGzFile(filename, dst string, policy extractionPolicy) error {
	info, err := os.Lstat(filename)
	if err != nil {
		return fmt.Errorf("inspect %s: %w", policy.label, err)
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%s is not a regular file: %s", policy.label, filename)
	}
	root, err := filepath.Abs(dst)
	if err != nil {
		return fmt.Errorf("resolve extraction directory: %w", err)
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		return fmt.Errorf("create extraction directory: %w", err)
	}

	f, err := os.Open(filename)
	if err != nil {
		return fmt.Errorf("open %s: %w", policy.label, err)
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("open gzip stream: %w", err)
	}
	limited := &io.LimitedReader{R: gz, N: maxStream + 1}
	tr := tar.NewReader(limited)
	result, err := extractTarEntries(tr, root, policy)
	if err != nil {
		_ = gz.Close()
		return err
	}
	if _, err := io.Copy(io.Discard, limited); err != nil {
		_ = gz.Close()
		return fmt.Errorf("validate gzip stream: %w", err)
	}
	if limited.N == 0 {
		_ = gz.Close()
		return fmt.Errorf("%s expands beyond %d bytes", policy.label, maxStream)
	}
	if err := gz.Close(); err != nil {
		return fmt.Errorf("validate gzip trailer: %w", err)
	}
	if result.entries == 0 {
		return fmt.Errorf("%s is empty", policy.label)
	}
	if err := restoreDirectoryTimes(result.directories); err != nil {
		return err
	}
	return nil
}

func extractTarEntries(reader *tar.Reader, root string, policy extractionPolicy) (extractionResult, error) {
	var result extractionResult
	var total int64
	for {
		header, err := reader.Next()
		if err == io.EOF {
			return result, nil
		}
		if err != nil {
			return result, fmt.Errorf("read tar stream: %w", err)
		}
		if header.Typeflag == tar.TypeXGlobalHeader {
			continue
		}
		result.entries++
		if result.entries > maxEntries {
			return result, fmt.Errorf("%s has more than %d entries", policy.label, maxEntries)
		}
		target, err := archiveTarget(root, header.Name, policy)
		if err != nil {
			return result, err
		}
		if err := extractTarEntry(reader, root, target, header, policy, &total); err != nil {
			return result, err
		}
		if policy.preserveTimes && header.Typeflag == tar.TypeDir && !header.ModTime.IsZero() {
			result.directories = append(result.directories, extractedDirectory{path: target, name: header.Name, modTime: header.ModTime})
		}
	}
}

func restoreDirectoryTimes(directories []extractedDirectory) error {
	for _, directory := range directories {
		if err := os.Chtimes(directory.path, directory.modTime, directory.modTime); err != nil {
			return fmt.Errorf("restore modification time for %s: %w", directory.name, err)
		}
	}
	return nil
}

func extractTarEntry(reader *tar.Reader, root, target string, header *tar.Header, policy extractionPolicy, total *int64) error {
	if err := rejectSymlinkParents(root, target); err != nil {
		return err
	}
	mode := os.FileMode(header.Mode) & 0o777
	switch header.Typeflag {
	case tar.TypeDir:
		return extractTarDirectory(target, header.Name, mode)
	case tar.TypeReg, 0:
		return extractTarRegular(reader, target, header, mode, policy, total)
	default:
		return fmt.Errorf("unsupported tar entry type %d: %s", header.Typeflag, header.Name)
	}
}

func extractTarDirectory(target, name string, mode os.FileMode) error {
	if info, err := os.Lstat(target); err == nil && !info.IsDir() {
		return fmt.Errorf("archive directory conflicts with existing path: %s", name)
	} else if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("inspect %s: %w", name, err)
	}
	if err := os.MkdirAll(target, mode|0o700); err != nil {
		return fmt.Errorf("create %s: %w", name, err)
	}
	return nil
}

func extractTarRegular(reader *tar.Reader, target string, header *tar.Header, mode os.FileMode, policy extractionPolicy, total *int64) error {
	if header.Size < 0 || header.Size > maxFile || *total > maxTotal-header.Size {
		return fmt.Errorf("%s entry is too large: %s", policy.label, header.Name)
	}
	*total += header.Size
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	out, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return fmt.Errorf("create %s: %w", header.Name, err)
	}
	_, copyErr := io.CopyN(out, reader, header.Size)
	closeErr := out.Close()
	if copyErr != nil {
		return fmt.Errorf("extract %s: %w", header.Name, copyErr)
	}
	if closeErr != nil {
		return fmt.Errorf("close %s: %w", header.Name, closeErr)
	}
	if policy.preserveTimes && !header.ModTime.IsZero() {
		if err := os.Chtimes(target, header.ModTime, header.ModTime); err != nil {
			return fmt.Errorf("restore modification time for %s: %w", header.Name, err)
		}
	}
	return nil
}

func rejectSymlinkParents(root, target string) error {
	relative, err := filepath.Rel(root, filepath.Dir(target))
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(os.PathSeparator)) {
		return fmt.Errorf("archive path escapes destination: %s", target)
	}
	current := root
	for _, part := range strings.Split(relative, string(os.PathSeparator)) {
		if part == "" || part == "." {
			continue
		}
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("refusing to extract through symlink path component: %s", current)
		}
	}
	return nil
}

func archiveTarget(root, name string, policy extractionPolicy) (string, error) {
	name = strings.ReplaceAll(strings.TrimSpace(name), "\\", "/")
	clean := filepath.Clean(filepath.FromSlash(name))
	if clean == "." || filepath.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, ".."+string(os.PathSeparator)) {
		return "", fmt.Errorf("unsafe tar path: %q", name)
	}
	parts := strings.SplitN(filepath.ToSlash(clean), "/", 2)
	if policy.requiredRoot != "" && parts[0] != policy.requiredRoot {
		return "", fmt.Errorf("%s must use a single %s/ root: %s", policy.label, policy.requiredRoot, name)
	}
	target := filepath.Join(root, clean)
	if !pathWithin(root, target) {
		return "", fmt.Errorf("tar path escapes destination: %s", name)
	}
	return target, nil
}

func pathWithin(root, target string) bool {
	relative, err := filepath.Rel(root, target)
	return err == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(os.PathSeparator)) && !filepath.IsAbs(relative)
}
