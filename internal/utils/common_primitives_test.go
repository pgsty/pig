package utils

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestShellQuoteArgAndArgs(t *testing.T) {
	if got := ShellQuoteArg(""); got != "''" {
		t.Fatalf("ShellQuoteArg(empty) = %q, want ''", got)
	}
	if got := ShellQuoteArg("/pg/data"); got != "/pg/data" {
		t.Fatalf("ShellQuoteArg(/pg/data) = %q", got)
	}
	if got := ShellQuoteArg("20250101-*"); got != "'20250101-*'" {
		t.Fatalf("ShellQuoteArg(glob) = %q", got)
	}
	if got := ShellQuoteArg("it's a dir"); got != `'it'\''s a dir'` {
		t.Fatalf("ShellQuoteArg(quote) = %q", got)
	}
	if got := ShellQuoteArgs([]string{"pg_ctl", "-D", "/pg/data dir"}); got != "pg_ctl -D '/pg/data dir'" {
		t.Fatalf("ShellQuoteArgs = %q", got)
	}
}

func TestIsPermissionErrorAndCombineCommandError(t *testing.T) {
	if !IsPermissionError(os.ErrPermission, "") {
		t.Fatal("expected os.ErrPermission to match")
	}
	if !IsPermissionError(nil, "sudo: a password is required") {
		t.Fatal("expected sudo password prompt to match")
	}
	if !IsPermissionError(errors.New("operation not permitted"), "") {
		t.Fatal("expected operation not permitted to match")
	}
	if IsPermissionError(errors.New("connection refused"), "timeout") {
		t.Fatal("did not expect non-permission error to match")
	}
	if got := CombineCommandError("stderr detail", errors.New("exit status 1")); got != "stderr detail\nexit status 1" {
		t.Fatalf("CombineCommandError = %q", got)
	}
	if got := CombineCommandError("boom", errors.New("exit status 1: boom")); got != "exit status 1: boom" {
		t.Fatalf("CombineCommandError dedup = %q", got)
	}
}

func TestFileSafetyPrimitives(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "plain.txt")
	if err := AtomicWriteFilePreserveMode(file, []byte("v1"), 0600); err != nil {
		t.Fatalf("AtomicWriteFilePreserveMode create: %v", err)
	}
	if !IsRegularFileNoFollow(file) {
		t.Fatal("expected regular file")
	}
	info1, err := os.Lstat(file)
	if err != nil {
		t.Fatal(err)
	}
	if info1.Mode().Perm() != 0600 {
		t.Fatalf("created mode = %04o, want 0600", info1.Mode().Perm())
	}
	if !SameFileRevision(info1, info1) {
		t.Fatal("SameFileRevision failed on identical stat")
	}
	if err := AtomicWriteFilePreserveMode(file, []byte("v2"), 0644); err != nil {
		t.Fatalf("AtomicWriteFilePreserveMode preserve: %v", err)
	}
	info2, err := os.Lstat(file)
	if err != nil {
		t.Fatal(err)
	}
	if info2.Mode().Perm() != 0600 {
		t.Fatalf("preserved mode = %04o, want 0600", info2.Mode().Perm())
	}

	link := filepath.Join(root, "link.txt")
	if err := os.Symlink(file, link); err != nil {
		t.Fatal(err)
	}
	if IsRegularFileNoFollow(link) {
		t.Fatal("symlink must not be treated as regular file")
	}
	if PathIsSymlinkFree(link) {
		t.Fatal("symlink path must not be symlink-free")
	}
	if err := RejectSymlinkComponents(root, filepath.Join(link, "child")); err == nil {
		t.Fatal("expected symlink component error")
	}
	if err := RejectSymlinkComponents(root, filepath.Join(root, "..", "escape")); err == nil || !strings.Contains(err.Error(), "escapes") {
		t.Fatalf("expected escape error, got %v", err)
	}
}
