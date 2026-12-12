package get

import (
	"crypto/md5"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"pig/internal/archive"
	"pig/internal/config"
	"pig/internal/utils"
	"strings"
	"sync"

	"github.com/sirupsen/logrus"
)

// A nil override follows os.Stderr at download time. Progress is diagnostic
// output; binding a file during package initialization bypasses later redirects.
var (
	downloadProgressOut io.Writer
	downloadProgressMu  sync.RWMutex
)

// SetDownloadProgressWriter overrides progress for a serialized legacy command
// and returns a function that restores the previous writer. Structured wrappers
// use io.Discard while temporarily rendering legacy output as text. A nil writer
// restores the default runtime stderr destination. Each download takes a snapshot
// of the writer when it starts.
func SetDownloadProgressWriter(writer io.Writer) func() {
	downloadProgressMu.Lock()
	previous := downloadProgressOut
	downloadProgressOut = writer
	downloadProgressMu.Unlock()
	return func() {
		downloadProgressMu.Lock()
		downloadProgressOut = previous
		downloadProgressMu.Unlock()
	}
}

func downloadProgressWriter() io.Writer {
	downloadProgressMu.RLock()
	defer downloadProgressMu.RUnlock()
	if downloadProgressOut != nil {
		return downloadProgressOut
	}
	return os.Stderr
}

const downloadProgressWidth = 16

type progressReader struct {
	r        io.Reader
	total    int64
	filename string
	sizeMiB  float64

	readBytes   int64
	lastBytes   int64
	lastPercent int
	lastWidth   int
	printed     bool
	out         io.Writer
	report      func(read, total int64)
}

func (p *progressReader) Read(buf []byte) (int, error) {
	n, err := p.r.Read(buf)
	if n <= 0 {
		return n, err
	}

	p.readBytes += int64(n)
	if p.report != nil {
		p.report(p.readBytes, p.total)
		return n, err
	}
	if p.out == nil || config.IsStructuredOutput() {
		return n, err
	}
	if p.total > 0 {
		percent := int(float64(p.readBytes) / float64(p.total) * 100)
		percent = min(percent, 100)
		if percent != p.lastPercent || !p.printed {
			p.renderDeterminate(percent)
			p.lastPercent = percent
		}
	} else if !p.printed || p.readBytes-p.lastBytes >= 256*1024 {
		p.renderIndeterminate()
		p.lastBytes = p.readBytes
	}
	return n, err
}

func (p *progressReader) renderDeterminate(percent int) {
	filled := percent * downloadProgressWidth / 100
	bar := strings.Repeat("=", filled)
	if filled < downloadProgressWidth {
		bar += ">" + strings.Repeat(" ", downloadProgressWidth-filled-1)
	}
	readMiB := float64(p.readBytes) / 1024 / 1024
	p.render(fmt.Sprintf("download %s [%s] %3d%% %5.1f/%5.1f MiB", p.filename, bar, percent, readMiB, p.sizeMiB))
}

func (p *progressReader) renderIndeterminate() {
	position := int((p.readBytes / (256 * 1024)) % downloadProgressWidth)
	bar := strings.Repeat(" ", position) + ">" + strings.Repeat(" ", downloadProgressWidth-position-1)
	readMiB := float64(p.readBytes) / 1024 / 1024
	p.render(fmt.Sprintf("download %s [%s] %5.1f MiB", p.filename, bar, readMiB))
}

func (p *progressReader) render(line string) {
	width := len([]rune(line))
	padding := ""
	if width < p.lastWidth {
		padding = strings.Repeat(" ", p.lastWidth-width)
	}
	_, _ = io.WriteString(p.out, "\r"+line+padding)
	p.lastWidth = width
	p.printed = true
}

func (p *progressReader) finish() {
	if !p.printed || p.out == nil {
		return
	}
	_, _ = io.WriteString(p.out, "\r"+strings.Repeat(" ", p.lastWidth)+"\r")
	p.printed = false
	p.lastWidth = 0
}

func ensureTargetDir(targetDir string) (string, error) {
	if targetDir == "" {
		var err error
		targetDir, err = os.Getwd()
		if err != nil {
			return "", fmt.Errorf("failed to get current directory: %w", err)
		}
	}
	if err := os.MkdirAll(targetDir, 0755); err != nil {
		return "", fmt.Errorf("failed to create target directory: %w", err)
	}
	return targetDir, nil
}

func md5sumFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()

	h := md5.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func shouldSkipExistingFile(targetPath string, expectedChecksum string, quiet bool) (bool, error) {
	info, err := os.Stat(targetPath)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("failed to inspect existing file: %w", err)
	}
	if !info.Mode().IsRegular() {
		return false, fmt.Errorf("download target is not a regular file: %s", targetPath)
	}

	if expectedChecksum != "" {
		existingChecksum, err := md5sumFile(targetPath)
		if err != nil {
			return false, fmt.Errorf("failed to checksum existing file: %w", err)
		}
		if strings.EqualFold(existingChecksum, expectedChecksum) {
			if !quiet {
				logrus.Infof("file exists with matching checksum, skipping: %s", targetPath)
			}
			return true, nil
		}
		if !quiet {
			logrus.Warnf("existing file checksum differs; preserving it until replacement is verified: %s", targetPath)
		}
		return false, nil
	}

	if err := archive.ValidateTarGz(targetPath); err == nil {
		if !quiet {
			logrus.Infof("complete source archive exists, skipping download: %s", targetPath)
		}
		return true, nil
	}
	if !quiet {
		logrus.Warnf("existing source archive is incomplete or invalid; preserving it until replacement is verified: %s", targetPath)
	}
	return false, nil
}

func downloadToTemp(url, targetDir, filename string, report func(int64, int64)) (tempPath, checksum string, sizeMiB float64, err error) {
	resp, err := utils.DefaultClient().Get(url)
	if err != nil {
		return "", "", 0, fmt.Errorf("failed to download file: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", "", 0, fmt.Errorf("download failed: %s", resp.Status)
	}

	out, err := os.CreateTemp(targetDir, "."+filename+".part-*")
	if err != nil {
		return "", "", 0, fmt.Errorf("failed to create temporary output file: %w", err)
	}
	tempPath = out.Name()
	committed := false
	defer func() {
		_ = out.Close()
		if !committed {
			_ = os.Remove(tempPath)
		}
	}()

	size := resp.ContentLength
	sizeMiB = float64(size) / 1024 / 1024

	h := md5.New()
	reader := &progressReader{
		r:        resp.Body,
		total:    size,
		filename: filename,
		sizeMiB:  sizeMiB,
		out:      downloadProgressWriter(),
		report:   report,
	}

	n, err := io.CopyBuffer(io.MultiWriter(out, h), reader, make([]byte, 32*1024))
	reader.finish()
	if err != nil {
		return "", "", sizeMiB, fmt.Errorf("download error: %w", err)
	}
	if size <= 0 {
		sizeMiB = float64(n) / 1024 / 1024
	}
	if err := out.Sync(); err != nil {
		return "", "", sizeMiB, fmt.Errorf("failed to sync temporary download: %w", err)
	}
	if err := out.Close(); err != nil {
		return "", "", sizeMiB, fmt.Errorf("failed to close temporary download: %w", err)
	}
	committed = true
	return tempPath, hex.EncodeToString(h.Sum(nil)), sizeMiB, nil
}

func commitDownload(tempPath, targetPath string) error {
	if err := os.Chmod(tempPath, 0644); err != nil {
		return fmt.Errorf("failed to set download permissions: %w", err)
	}
	if err := os.Rename(tempPath, targetPath); err != nil {
		return fmt.Errorf("failed to commit download: %w", err)
	}
	dir, err := os.Open(filepath.Dir(targetPath))
	if err != nil {
		return fmt.Errorf("failed to open download directory for sync: %w", err)
	}
	defer dir.Close()
	if err := dir.Sync(); err != nil {
		return fmt.Errorf("failed to sync download directory: %w", err)
	}
	return nil
}

// DownloadTo validates and atomically installs this release archive under targetDir.
func (v VersionInfo) DownloadTo(targetDir string) error {
	return v.DownloadToWithProgress(targetDir, nil)
}

// DownloadToWithProgress lets the caller own progress display. A non-nil
// callback receives byte counts (total can be unknown) instead of terminal
// text. The normal download, checksum and archive checks still apply.
func (v VersionInfo) DownloadToWithProgress(targetDir string, report func(read, total int64)) error {
	if !releaseVersion.MatchString(v.Version) {
		return fmt.Errorf("invalid version: %s", v.Version)
	}
	var err error
	targetDir, err = ensureTargetDir(targetDir)
	if err != nil {
		return err
	}

	filename := fmt.Sprintf("pigsty-%s.tgz", v.Version)
	targetPath := filepath.Join(targetDir, filename)

	skip, err := shouldSkipExistingFile(targetPath, v.Checksum, report != nil)
	if err != nil {
		return err
	}
	if skip {
		return nil
	}

	// Start download
	if report == nil {
		logrus.Infof("downloading: %s", v.DownloadURL)
	}
	tempPath, downloadedChecksum, sizeMiB, err := downloadToTemp(v.DownloadURL, targetDir, filename, report)
	if err != nil {
		return err
	}
	committed := false
	defer func() {
		if !committed {
			_ = os.Remove(tempPath)
		}
	}()

	// Verify checksum if available
	if v.Checksum != "" {
		if !strings.EqualFold(downloadedChecksum, v.Checksum) {
			return fmt.Errorf("checksum mismatch: expected %s, got %s", v.Checksum, downloadedChecksum)
		}
	}
	if err := archive.ValidateTarGz(tempPath); err != nil {
		return fmt.Errorf("downloaded source archive is invalid: %w", err)
	}
	if err := commitDownload(tempPath, targetPath); err != nil {
		return err
	}
	committed = true

	if report == nil {
		logrus.Infof("downloaded: %s (%.1f MiB, %s)", targetPath, sizeMiB, downloadedChecksum)
	}
	return nil
}

// LookupVersion retains checksums from the selected list. A full version that
// is absent from the list can still be downloaded from the selected mirror.
func (n Network) LookupVersion(version string) *VersionInfo {
	version = "v" + strings.TrimPrefix(version, "v")
	if !releaseVersion.MatchString(version) {
		return nil
	}
	for _, v := range n.Versions {
		if v.Version == version {
			return &v
		}
	}
	baseURL := config.RepoPigstyIO
	if n.Source == ViaCC || n.Region == "china" {
		baseURL = config.RepoPigstyCC
	}
	return &VersionInfo{Version: version, DownloadURL: releaseURL(baseURL, version)}
}
