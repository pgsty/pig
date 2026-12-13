package get

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/md5"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"pig/internal/config"
)

func TestLookupVersion_NormalizesNumericPrefix(t *testing.T) {
	info := (Network{}).LookupVersion("1.2.3")
	if info == nil {
		t.Fatal("expected non-nil VersionInfo")
	}
	if info.Version != "v1.2.3" {
		t.Fatalf("Version=%q, want %q", info.Version, "v1.2.3")
	}
	if !strings.HasPrefix(info.DownloadURL, config.RepoPigstyIO) {
		t.Fatalf("DownloadURL=%q, want prefix %q", info.DownloadURL, config.RepoPigstyIO)
	}
	if !strings.Contains(info.DownloadURL, "/src/pigsty-v1.2.3.tgz") {
		t.Fatalf("DownloadURL=%q, want to contain %q", info.DownloadURL, "/src/pigsty-v1.2.3.tgz")
	}
}

func TestLookupVersion_Invalid(t *testing.T) {
	if info := (Network{}).LookupVersion("v1"); info != nil {
		t.Fatalf("expected nil for invalid version, got %+v", info)
	}
	if info := (Network{}).LookupVersion("bad"); info != nil {
		t.Fatalf("expected nil for invalid version, got %+v", info)
	}
}

func TestProgressReaderRendersAndClearsDownloadBar(t *testing.T) {
	payload := bytes.Repeat([]byte("x"), 1024*1024)
	var display bytes.Buffer
	reader := &progressReader{
		r:        bytes.NewReader(payload),
		total:    int64(len(payload)),
		filename: "pigsty-v4.0.0.tgz",
		sizeMiB:  1,
		out:      &display,
	}
	if _, err := io.Copy(io.Discard, reader); err != nil {
		t.Fatal(err)
	}
	reader.finish()
	got := display.String()
	if strings.Contains(got, "\n") || !strings.Contains(got, "[================] 100%") ||
		!strings.Contains(got, "1.0/  1.0 MiB") || !strings.HasSuffix(got, "\r") {
		t.Fatalf("download progress = %q", got)
	}
}

func TestProgressReaderSuppressesStructuredOutput(t *testing.T) {
	origFormat := config.OutputFormat
	t.Cleanup(func() { config.OutputFormat = origFormat })
	config.OutputFormat = config.OUTPUT_JSON
	var display bytes.Buffer
	reader := &progressReader{
		r:        strings.NewReader("payload"),
		total:    7,
		filename: "pigsty-v4.0.0.tgz",
		sizeMiB:  7.0 / 1024 / 1024,
		out:      &display,
	}
	if _, err := io.Copy(io.Discard, reader); err != nil {
		t.Fatal(err)
	}
	reader.finish()
	if display.Len() != 0 {
		t.Fatalf("structured download emitted progress: %q", display.String())
	}
}

func TestDownloadToTempUsesCurrentStderrForProgress(t *testing.T) {
	payload := bytes.Repeat([]byte("x"), 1024*1024)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
		_, _ = w.Write(payload)
	}))
	defer server.Close()

	origStdout, origStderr := os.Stdout, os.Stderr
	origFormat := config.OutputFormat
	t.Cleanup(func() {
		os.Stdout, os.Stderr = origStdout, origStderr
		config.OutputFormat = origFormat
	})
	t.Cleanup(SetDownloadProgressWriter(nil))

	config.OutputFormat = config.OUTPUT_TEXT
	stdout, err := os.CreateTemp(t.TempDir(), "stdout")
	if err != nil {
		t.Fatal(err)
	}
	defer stdout.Close()
	os.Stdout = stdout
	stderr, err := os.CreateTemp(t.TempDir(), "stderr")
	if err != nil {
		t.Fatal(err)
	}
	defer stderr.Close()
	os.Stderr = stderr
	tempPath, _, _, err := downloadToTemp(server.URL, t.TempDir(), "pigsty-v1.2.3.tgz", nil)
	os.Stdout, os.Stderr = origStdout, origStderr
	progress, readErr := os.ReadFile(stderr.Name())
	if err != nil {
		t.Fatalf("downloadToTemp: %v", err)
	}
	if readErr != nil {
		t.Fatalf("read progress: %v", readErr)
	}
	if tempPath != "" {
		_ = os.Remove(tempPath)
	}
	if !strings.Contains(string(progress), "download pigsty-v1.2.3.tgz") {
		t.Fatalf("download progress did not follow current stderr: %q", progress)
	}
	if raw, err := os.ReadFile(stdout.Name()); err != nil || len(raw) != 0 {
		t.Fatalf("download wrote stdout: %q, %v", raw, err)
	}
}

func TestDownloadSrcAtomicallyReplacesInvalidArchive(t *testing.T) {
	archive := testSourceArchive(t, "new")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(archive)
	}))
	defer server.Close()
	version := VersionInfo{Version: "v1.2.3", DownloadURL: server.URL}

	dir := t.TempDir()
	target := filepath.Join(dir, "pigsty-v1.2.3.tgz")
	if err := os.WriteFile(target, []byte("partial"), 0600); err != nil {
		t.Fatal(err)
	}

	if err := version.DownloadTo(dir); err != nil {
		t.Fatalf("DownloadSrc: %v", err)
	}
	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, archive) {
		t.Fatal("final archive differs from validated response")
	}
	if info, err := os.Stat(target); err != nil || info.Mode().Perm() != 0644 {
		t.Fatalf("target mode = %v, %v; want 0644", info, err)
	}
	assertNoDownloadParts(t, dir)
}

func TestDownloadSrcPreservesExistingFileWhenCandidateChecksumDiffers(t *testing.T) {
	old := []byte("keep-this-existing-file")
	bad := []byte("not-a-tarball")
	checksum := md5.Sum(testSourceArchive(t, "expected"))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(bad)
	}))
	defer server.Close()
	version := VersionInfo{
		Version: "v1.2.3", DownloadURL: server.URL, Checksum: hex.EncodeToString(checksum[:]),
	}

	dir := t.TempDir()
	target := filepath.Join(dir, "pigsty-v1.2.3.tgz")
	if err := os.WriteFile(target, old, 0644); err != nil {
		t.Fatal(err)
	}
	if err := version.DownloadTo(dir); err == nil {
		t.Fatal("DownloadSrc unexpectedly accepted a checksum-mismatched candidate")
	}
	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, old) {
		t.Fatalf("existing file changed after failed download: %q", got)
	}
	assertNoDownloadParts(t, dir)
}

func TestDownloadSrcPreservesExistingFileWhenUncheckedCandidateIsInvalid(t *testing.T) {
	old := []byte("keep-partial-placeholder-until-valid-replacement")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("truncated-or-invalid-response"))
	}))
	defer server.Close()
	version := VersionInfo{Version: "v1.2.3", DownloadURL: server.URL}

	dir := t.TempDir()
	target := filepath.Join(dir, "pigsty-v1.2.3.tgz")
	if err := os.WriteFile(target, old, 0644); err != nil {
		t.Fatal(err)
	}
	if err := version.DownloadTo(dir); err == nil || !strings.Contains(err.Error(), "archive is invalid") {
		t.Fatalf("DownloadSrc error = %v, want archive validation failure", err)
	}
	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, old) {
		t.Fatalf("existing file changed after invalid unchecked candidate: %q", got)
	}
	assertNoDownloadParts(t, dir)
}

func TestDownloadSrcSkipsValidatedArchiveWithoutChecksum(t *testing.T) {
	archive := testSourceArchive(t, "existing")
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests++
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()
	version := VersionInfo{Version: "v1.2.3", DownloadURL: server.URL}

	dir := t.TempDir()
	target := filepath.Join(dir, "pigsty-v1.2.3.tgz")
	if err := os.WriteFile(target, archive, 0644); err != nil {
		t.Fatal(err)
	}
	if err := version.DownloadTo(dir); err != nil {
		t.Fatalf("DownloadSrc: %v", err)
	}
	if requests != 0 {
		t.Fatalf("validated existing archive triggered %d requests", requests)
	}
}

func TestConcurrentDownloadsLeaveOneCompleteArchive(t *testing.T) {
	archive := testSourceArchive(t, strings.Repeat("payload", 1024))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(archive)
	}))
	defer server.Close()
	version := VersionInfo{Version: "v1.2.3", DownloadURL: server.URL}

	dir := t.TempDir()
	start := make(chan struct{})
	done := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() {
			<-start
			done <- version.DownloadTo(dir)
		}()
	}
	close(start)
	for i := 0; i < 2; i++ {
		if err := <-done; err != nil {
			t.Fatalf("concurrent DownloadSrc: %v", err)
		}
	}
	got, err := os.ReadFile(filepath.Join(dir, "pigsty-v1.2.3.tgz"))
	if err != nil || !bytes.Equal(got, archive) {
		t.Fatalf("final concurrent archive is incomplete: bytes=%d err=%v", len(got), err)
	}
	assertNoDownloadParts(t, dir)
}

func testSourceArchive(t *testing.T, content string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	body := []byte(content)
	if err := tw.WriteHeader(&tar.Header{Name: "pigsty/README.md", Mode: 0644, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(body); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func assertNoDownloadParts(t *testing.T, dir string) {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(dir, ".*.part-*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(matches) != 0 {
		t.Fatalf("temporary downloads left behind: %v", matches)
	}
}

func TestDownloadToWithProgressOwnsDisplay(t *testing.T) {
	archive := testSourceArchive(t, "project")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(len(archive)))
		_, _ = w.Write(archive)
	}))
	defer server.Close()
	var display bytes.Buffer
	defer SetDownloadProgressWriter(&display)()
	v := VersionInfo{Version: "v4.7.0", DownloadURL: server.URL}
	var last, size int64
	err := v.DownloadToWithProgress(t.TempDir(), func(read, total int64) { last, size = read, total })
	if err != nil || last != int64(len(archive)) || size != last || display.Len() != 0 {
		t.Fatalf("reported %d/%d, display %q, err %v", last, size, display.String(), err)
	}
}
