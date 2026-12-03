package sty

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"pig/cli/license"
	"pig/internal/config"
	"pig/internal/output"
	"strings"
	"testing"
)

func TestInstallTargetPreservesPathWhitespace(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	home := config.HomeDir
	config.HomeDir = cwd
	t.Cleanup(func() { config.HomeDir = home })
	for _, name := range []string{"project ", " project", "~/project ", ""} {
		want := filepath.Join(cwd, strings.TrimPrefix(name, "~/"))
		if name == "" {
			want = filepath.Join(cwd, "pigsty")
		}
		got, err := resolveInstallTarget(name)
		if err != nil || got != want {
			t.Errorf("resolveInstallTarget(%q) = %q, %v; want %q", name, got, err, want)
		}
	}
	_, _, _, err = inspectInstallTarget(" \t ", true)
	if code := output.StatusCodeOf(err, 0); code != output.CodeStyInitInvalidArgs {
		t.Fatalf("blank overwrite target: error=%v code=%d", err, code)
	}
}

func TestInstallPigsty(t *testing.T) {
	// Create a temporary directory for testing
	tmpDir, err := os.MkdirTemp("", "pigsty-test-*")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	tests := []struct {
		name       string
		targetDir  string
		overwrite  bool
		setup      func(string) error // setup function to prepare test environment
		wantErr    bool
		checkFiles []string // files that should exist after installation
		skipFiles  []string // files that should not be overwritten
	}{
		{
			name:      "basic installation to empty directory",
			targetDir: filepath.Join(tmpDir, "basic"),
			overwrite: false,
			checkFiles: []string{
				"pigsty.yml",
			},
		},
		{
			name:      "installation to existing directory without overwrite",
			targetDir: filepath.Join(tmpDir, "no-overwrite"),
			overwrite: false,
			setup: func(dir string) error {
				return os.MkdirAll(dir, 0755)
			},
			wantErr: true,
		},
		{
			name:      "installation to existing directory with overwrite",
			targetDir: filepath.Join(tmpDir, "with-overwrite"),
			overwrite: true,
			setup: func(dir string) error {
				if err := os.MkdirAll(dir, 0755); err != nil {
					return err
				}
				// Create some existing files
				return os.WriteFile(filepath.Join(dir, "existing.txt"), []byte("test"), 0644)
			},
			checkFiles: []string{
				"pigsty.yml",
				"existing.txt", // Should coexist with new files
			},
		},
		{
			name:      "protect existing pigsty.yml",
			targetDir: filepath.Join(tmpDir, "protect-config"),
			overwrite: true,
			setup: func(dir string) error {
				if err := os.MkdirAll(dir, 0755); err != nil {
					return err
				}
				// Create existing protected files
				return os.WriteFile(filepath.Join(dir, "pigsty.yml"), []byte("original"), 0644)
			},
			checkFiles: []string{"pigsty.yml"},
			skipFiles:  []string{"pigsty.yml"}, // Should not be overwritten
		},
		{
			name:      "protect existing pki directory",
			targetDir: filepath.Join(tmpDir, "protect-pki"),
			overwrite: true,
			setup: func(dir string) error {
				if err := os.MkdirAll(filepath.Join(dir, "files/pki"), 0755); err != nil {
					return err
				}
				return os.WriteFile(filepath.Join(dir, "files/pki/ca.key"), []byte("original"), 0644)
			},
			checkFiles: []string{"files/pki/ca.key"},
			skipFiles:  []string{"files/pki/ca.key"}, // Should not be overwritten
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Setup test environment if needed
			if tt.setup != nil {
				if err := tt.setup(tt.targetDir); err != nil {
					t.Fatalf("Setup failed: %v", err)
				}
			}

			// Store original content of protected files
			originalContent := make(map[string][]byte)
			for _, f := range tt.skipFiles {
				path := filepath.Join(tt.targetDir, f)
				content, err := os.ReadFile(path)
				if err == nil {
					originalContent[f] = content
				}
			}

			// Run installation
			srcTarball := createTestPigstyTarball(t)
			err := installPigsty(srcTarball, tt.targetDir, installOptions{Overwrite: tt.overwrite})

			// Check error expectation
			if (err != nil) != tt.wantErr {
				t.Errorf("installPigsty() error = %v, wantErr %v", err, tt.wantErr)
				return
			}

			if err != nil {
				return // Skip further checks if we expected an error
			}

			// Verify expected files exist
			targetDir := tt.targetDir
			if targetDir == "" {
				targetDir = DefaultDir
			}
			for _, f := range tt.checkFiles {
				path := filepath.Join(targetDir, f)
				if _, err := os.Stat(path); os.IsNotExist(err) {
					t.Errorf("Expected file %s does not exist", path)
				}
			}

			// Verify protected files were not modified
			for _, f := range tt.skipFiles {
				path := filepath.Join(targetDir, f)
				content, err := os.ReadFile(path)
				if err != nil {
					t.Errorf("Failed to read protected file %s: %v", path, err)
					continue
				}
				if orig, exists := originalContent[f]; exists {
					if !bytes.Equal(content, orig) {
						t.Errorf("Protected file %s was modified", path)
					}
				}
			}
		})
	}
}

func TestRegularFileExistsHandlesStatErrors(t *testing.T) {
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0644); err != nil {
		t.Fatal(err)
	}
	if regularFileExists(filepath.Join(file, "child")) {
		t.Fatal("path below a regular file reported as existing")
	}
}

func TestProInstallRequiresExplicitNonInteractiveEULAAcceptanceBeforeMutation(t *testing.T) {
	original := license.Manager
	license.Manager = &license.LicenseManager{Valid: true}
	t.Cleanup(func() { license.Manager = original })
	t.Setenv("PIG_NON_INTERACTIVE", "1")

	target := filepath.Join(t.TempDir(), "pigsty")
	err := installPigsty(createTestPigstyTarball(t), target, installOptions{})
	if err == nil || !strings.Contains(err.Error(), "--accept-eula") {
		t.Fatalf("installPigsty error = %v, want actionable EULA failure", err)
	}
	var coded interface{ StatusCode() int }
	if !errors.As(err, &coded) || coded.StatusCode() != output.CodeStyInitEULARequired {
		t.Fatalf("EULA error code = %v, want %d", coded, output.CodeStyInitEULARequired)
	}
	if _, statErr := os.Lstat(target); !os.IsNotExist(statErr) {
		t.Fatalf("rejected Pro install mutated target: %v", statErr)
	}
}

func TestProInstallAcceptEULAStagesAndCommits(t *testing.T) {
	original := license.Manager
	license.Manager = &license.LicenseManager{Valid: true}
	t.Cleanup(func() { license.Manager = original })
	t.Setenv("PIG_NON_INTERACTIVE", "1")

	target := filepath.Join(t.TempDir(), "pigsty")
	err := installPigsty(createTestPigstyTarball(t), target, installOptions{AcceptEULA: true})
	if err != nil {
		t.Fatalf("installPigsty: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(target, "EULA.md"))
	if err != nil {
		t.Fatalf("read installed EULA: %v", err)
	}
	if !bytes.Equal(got, embeddedEULA) {
		t.Fatal("installed EULA differs from embedded contract")
	}
}

func TestInstallExtractionFailureLeavesNewTargetAbsent(t *testing.T) {
	target := filepath.Join(t.TempDir(), "pigsty")
	err := installPigsty([]byte("not a gzip archive"), target, installOptions{})
	if err == nil {
		t.Fatal("installPigsty unexpectedly accepted invalid archive")
	}
	if _, statErr := os.Lstat(target); !os.IsNotExist(statErr) {
		t.Fatalf("failed install left target behind: %v", statErr)
	}
	if matches, _ := filepath.Glob(filepath.Join(filepath.Dir(target), ".pigsty.install-*")); len(matches) != 0 {
		t.Fatalf("failed install left staging directories: %v", matches)
	}
}

func TestForcedInstallStagesBeforeChangingExistingTarget(t *testing.T) {
	target := filepath.Join(t.TempDir(), "pigsty")
	if err := os.MkdirAll(target, 0755); err != nil {
		t.Fatal(err)
	}
	existing := filepath.Join(target, "existing.txt")
	if err := os.WriteFile(existing, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}

	err := installPigsty([]byte("broken"), target, installOptions{Overwrite: true})
	if err == nil {
		t.Fatal("installPigsty unexpectedly accepted invalid archive")
	}
	got, readErr := os.ReadFile(existing)
	if readErr != nil || string(got) != "original" {
		t.Fatalf("existing target changed after staging failure: %q, %v", got, readErr)
	}
	if info, statErr := os.Stat(existing); statErr != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("existing file mode changed after staging failure: %v, %v", info, statErr)
	}
}

func TestCommitStagedInstallRollsBackFailedReplacement(t *testing.T) {
	parent := t.TempDir()
	target := filepath.Join(parent, "pigsty")
	if err := os.Mkdir(target, 0755); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(target, "old.txt")
	if err := os.WriteFile(marker, []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	missingStage := filepath.Join(parent, "missing-stage")
	if err := commitStagedInstall(missingStage, target, true); err == nil {
		t.Fatal("commitStagedInstall unexpectedly succeeded with a missing candidate")
	}
	got, err := os.ReadFile(marker)
	if err != nil || string(got) != "old" {
		t.Fatalf("rollback did not restore the old target: %q, %v", got, err)
	}
	if backups, _ := filepath.Glob(filepath.Join(parent, ".pigsty.backup-*")); len(backups) != 0 {
		t.Fatalf("rollback left backup directories: %v", backups)
	}
}

func TestExtractPigstyRejectsPathTraversal(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "pigsty-traversal-*")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	dst := filepath.Join(tmpDir, "install")
	if err := os.MkdirAll(dst, 0755); err != nil {
		t.Fatalf("Failed to create install dir: %v", err)
	}

	payload := createCustomTarball(t, "pigsty/../../escape.txt", []byte("pwned"))
	err = extractPigsty(payload, dst)
	if err == nil {
		t.Fatalf("extractPigsty() expected path traversal error, got nil")
	}

	outsidePath := filepath.Join(tmpDir, "escape.txt")
	if _, statErr := os.Stat(outsidePath); !os.IsNotExist(statErr) {
		t.Fatalf("path traversal file should not be created outside destination: %s", outsidePath)
	}
}

func TestExtractPigstyAcceptsDoubleSlash(t *testing.T) {
	dst := t.TempDir()
	payload := createCustomTarball(t, "pigsty//files/readme.txt", []byte("hello"))
	if err := extractPigsty(payload, dst); err != nil {
		t.Fatalf("extractPigsty returned error: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(dst, "files", "readme.txt"))
	if err != nil || string(got) != "hello" {
		t.Fatalf("extracted double-slash file = %q, err = %v", got, err)
	}
}

func TestExtractPigstyRejectsExistingSymlinkPathComponent(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "pigsty-existing-link-*")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	dst := filepath.Join(tmpDir, "install")
	outside := filepath.Join(tmpDir, "outside")
	if err := os.MkdirAll(dst, 0755); err != nil {
		t.Fatalf("Failed to create install dir: %v", err)
	}
	if err := os.MkdirAll(outside, 0755); err != nil {
		t.Fatalf("Failed to create outside dir: %v", err)
	}
	if err := os.Symlink(outside, filepath.Join(dst, "link")); err != nil {
		t.Fatalf("Failed to create symlink in install dir: %v", err)
	}

	payload := createCustomTarball(t, "pigsty/link/escape.txt", []byte("pwned"))
	err = extractPigsty(payload, dst)
	if err == nil {
		t.Fatalf("extractPigsty() expected symlink path component error, got nil")
	}

	if _, statErr := os.Stat(filepath.Join(outside, "escape.txt")); !os.IsNotExist(statErr) {
		t.Fatalf("file should not be created outside destination via symlink path")
	}
}

func TestExtractPigstyRejectsExistingSymlinkTargetFile(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "pigsty-existing-target-*")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	dst := filepath.Join(tmpDir, "install")
	outside := filepath.Join(tmpDir, "outside")
	if err := os.MkdirAll(dst, 0755); err != nil {
		t.Fatalf("Failed to create install dir: %v", err)
	}
	if err := os.MkdirAll(outside, 0755); err != nil {
		t.Fatalf("Failed to create outside dir: %v", err)
	}
	outsideFile := filepath.Join(outside, "victim.txt")
	if err := os.WriteFile(outsideFile, []byte("old"), 0644); err != nil {
		t.Fatalf("Failed to create outside file: %v", err)
	}
	if err := os.Symlink(outsideFile, filepath.Join(dst, "victim.txt")); err != nil {
		t.Fatalf("Failed to create target symlink: %v", err)
	}

	payload := createCustomTarball(t, "pigsty/victim.txt", []byte("new-content"))
	err = extractPigsty(payload, dst)
	if err == nil {
		t.Fatalf("extractPigsty() expected symlink target file error, got nil")
	}

	content, readErr := os.ReadFile(outsideFile)
	if readErr != nil {
		t.Fatalf("Failed to read outside file: %v", readErr)
	}
	if string(content) != "old" {
		t.Fatalf("outside file should remain unchanged, got: %s", string(content))
	}
}

func TestExtractPigstyAllowsSafeRelativeSymlinkTarget(t *testing.T) {
	dst := t.TempDir()
	payload := createSymlinkTarball(t,
		"pigsty/templates/olap.yml",
		"../roles/pgsql/templates/olap.yml",
		map[string][]byte{
			"pigsty/roles/pgsql/templates/olap.yml": []byte("shared-template"),
		},
	)

	if err := extractPigsty(payload, dst); err != nil {
		t.Fatalf("extractPigsty() unexpected error: %v", err)
	}

	linkPath := filepath.Join(dst, "templates", "olap.yml")
	linkInfo, err := os.Lstat(linkPath)
	if err != nil {
		t.Fatalf("failed to stat symlink: %v", err)
	}
	if linkInfo.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("expected symlink at %s", linkPath)
	}
	linkTarget, err := os.Readlink(linkPath)
	if err != nil {
		t.Fatalf("failed to read symlink target: %v", err)
	}
	if linkTarget != "../roles/pgsql/templates/olap.yml" {
		t.Fatalf("unexpected symlink target: %s", linkTarget)
	}
}

func TestExtractPigstyRejectsEscapingRelativeSymlinkTarget(t *testing.T) {
	dst := t.TempDir()
	payload := createSymlinkTarball(t, "pigsty/templates/bad", "../../../etc/passwd", nil)

	err := extractPigsty(payload, dst)
	if err == nil {
		t.Fatalf("extractPigsty() expected symlink escape error, got nil")
	}
}

func TestExtractPigstyRejectsAbsoluteSymlinkTarget(t *testing.T) {
	dst := t.TempDir()
	payload := createSymlinkTarball(t, "pigsty/templates/bad", "/etc/passwd", nil)

	err := extractPigsty(payload, dst)
	if err == nil {
		t.Fatalf("extractPigsty() expected absolute symlink target error, got nil")
	}
}

func createTestPigstyTarball(t *testing.T) []byte {
	t.Helper()

	buf := new(bytes.Buffer)
	gw := gzip.NewWriter(buf)
	tw := tar.NewWriter(gw)

	addDir := func(name string) {
		hdr := &tar.Header{
			Name:     name,
			Mode:     0755,
			Typeflag: tar.TypeDir,
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatalf("failed to write dir header %s: %v", name, err)
		}
	}

	addFile := func(name string, data []byte, mode int64) {
		hdr := &tar.Header{
			Name:     name,
			Mode:     mode,
			Size:     int64(len(data)),
			Typeflag: tar.TypeReg,
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatalf("failed to write file header %s: %v", name, err)
		}
		if _, err := tw.Write(data); err != nil {
			t.Fatalf("failed to write file body %s: %v", name, err)
		}
	}

	addDir("pigsty")
	addDir("pigsty/files")
	addDir("pigsty/files/pki")
	addFile("pigsty/pigsty.yml", []byte("all:\n  children:\n    pg-meta:\n"), 0644)
	addFile("pigsty/files/pki/ca.key", []byte("new-key"), 0600)

	if err := tw.Close(); err != nil {
		t.Fatalf("failed to close tar writer: %v", err)
	}
	if err := gw.Close(); err != nil {
		t.Fatalf("failed to close gzip writer: %v", err)
	}

	return buf.Bytes()
}

func createCustomTarball(t *testing.T, filePath string, content []byte) []byte {
	t.Helper()

	buf := new(bytes.Buffer)
	gw := gzip.NewWriter(buf)
	tw := tar.NewWriter(gw)

	root := &tar.Header{
		Name:     "pigsty",
		Mode:     0755,
		Typeflag: tar.TypeDir,
	}
	if err := tw.WriteHeader(root); err != nil {
		t.Fatalf("failed to write root dir header: %v", err)
	}

	if filePath != "" {
		hdr := &tar.Header{
			Name:     filePath,
			Mode:     0644,
			Size:     int64(len(content)),
			Typeflag: tar.TypeReg,
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatalf("failed to write custom file header %s: %v", filePath, err)
		}
		if _, err := tw.Write(content); err != nil {
			t.Fatalf("failed to write custom file content %s: %v", filePath, err)
		}
	}

	if err := tw.Close(); err != nil {
		t.Fatalf("failed to close tar writer: %v", err)
	}
	if err := gw.Close(); err != nil {
		t.Fatalf("failed to close gzip writer: %v", err)
	}
	return buf.Bytes()
}

func createSymlinkTarball(t *testing.T, linkPath, linkTarget string, files map[string][]byte) []byte {
	t.Helper()

	buf := new(bytes.Buffer)
	gw := gzip.NewWriter(buf)
	tw := tar.NewWriter(gw)

	root := &tar.Header{
		Name:     "pigsty",
		Mode:     0755,
		Typeflag: tar.TypeDir,
	}
	if err := tw.WriteHeader(root); err != nil {
		t.Fatalf("failed to write root dir header: %v", err)
	}

	for filePath, content := range files {
		hdr := &tar.Header{
			Name:     filePath,
			Mode:     0644,
			Size:     int64(len(content)),
			Typeflag: tar.TypeReg,
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatalf("failed to write file header %s: %v", filePath, err)
		}
		if _, err := tw.Write(content); err != nil {
			t.Fatalf("failed to write file content %s: %v", filePath, err)
		}
	}

	linkHeader := &tar.Header{
		Name:     linkPath,
		Mode:     0777,
		Typeflag: tar.TypeSymlink,
		Linkname: linkTarget,
	}
	if err := tw.WriteHeader(linkHeader); err != nil {
		t.Fatalf("failed to write symlink header %s -> %s: %v", linkPath, linkTarget, err)
	}

	if err := tw.Close(); err != nil {
		t.Fatalf("failed to close tar writer: %v", err)
	}
	if err := gw.Close(); err != nil {
		t.Fatalf("failed to close gzip writer: %v", err)
	}
	return buf.Bytes()
}

func TestStyInitRequiresOverlayContent(t *testing.T) {
	originalTransport := http.DefaultTransport
	http.DefaultTransport = &versionListTransport{}
	t.Cleanup(func() { http.DefaultTransport = originalTransport })
	for _, tc := range []struct {
		name, entry       string
		existing, success bool
	}{
		{"bare root", "", false, false},
		{"root over installation", "", true, false},
		{"only filtered PKI", "pigsty/files/pki/ca.key", false, false},
		{"only protected inventory", "pigsty/pigsty.yml", true, true},
		{"first inventory", "pigsty/pigsty.yml", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			target := filepath.Join(t.TempDir(), "pigsty")
			inventoryPath := filepath.Join(target, "pigsty.yml")
			if tc.existing {
				if err := os.Mkdir(target, 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(inventoryPath, []byte("original"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			downloads := t.TempDir()
			archive := filepath.Join(downloads, "pigsty-v4.6.0.tgz")
			if err := os.WriteFile(archive, createCustomTarball(t, tc.entry, []byte("archive")), 0600); err != nil {
				t.Fatal(err)
			}
			err := Init(InitOptions{Version: "v4.6.0", DownloadDir: downloads, TargetPath: target, Force: tc.existing, AcceptEULA: true})
			if (err == nil) != tc.success {
				t.Fatalf("install=%v want success=%v", err, tc.success)
			}
			if !tc.success && !tc.existing {
				if _, err := os.Lstat(target); !os.IsNotExist(err) {
					t.Fatalf("target created: %v", err)
				}
				return
			}
			want := "archive"
			if tc.existing {
				want = "original"
			}
			body, err := os.ReadFile(inventoryPath)
			if err != nil || string(body) != want {
				t.Fatalf("inventory=%q err=%v", body, err)
			}
		})
	}
}
