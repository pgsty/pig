package repo

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"pig/internal/config"
)

func TestListRepoFilesIncludesAPTMainAndDeb822(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "sources.list.d")
	main := filepath.Join(root, "sources.list")
	if err := os.MkdirAll(filepath.Join(dir, "backup"), 0755); err != nil {
		t.Fatal(err)
	}
	writeRollbackFixture(t, main, "")
	for _, name := range []string{"b.list", "a.sources", "ignored.sources.save", "backup/old.list"} {
		writeRollbackFixture(t, filepath.Join(dir, name), "# disabled")
	}
	if err := os.Symlink("a.sources", filepath.Join(dir, "c.sources")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("missing", filepath.Join(dir, "dangling.sources")); err != nil {
		t.Fatal(err)
	}
	want := []string{main, filepath.Join(dir, "a.sources"), filepath.Join(dir, "b.list"), filepath.Join(dir, "c.sources")}
	got, err := listRepoFiles(config.DistroDEB, dir)
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("repo files = %v, %v; want %v", got, err, want)
	}
}
