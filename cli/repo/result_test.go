/*
Copyright 2018-2026 Ruohang Feng <rh@vonng.com>
*/
package repo

import (
	"os"
	"path/filepath"
	"pig/internal/config"
	"pig/internal/output"
	"reflect"
	"strings"
	"testing"
)

func TestRepositoryToSummaryAndDetail(t *testing.T) {
	var nilRepo *Repository
	if nilRepo.ToSummary() != nil {
		t.Error("ToSummary on nil should return nil")
	}
	if nilRepo.ToDetail() != nil {
		t.Error("ToDetail on nil should return nil")
	}

	repo := &Repository{
		Name:        "pigsty-pgsql",
		Description: "Pigsty PGSQL",
		Module:      "pgsql",
		Releases:    []int{7, 8, 9, 10},
		Arch:        []string{"x86_64", "aarch64"},
		BaseURL: map[string]string{
			"default": "https://repo.pigsty.io/yum/pgsql/el$releasever.$basearch",
			"china":   "https://repo.pigsty.cc/yum/pgsql/el$releasever.$basearch",
		},
		Meta:   map[string]string{"enabled": "1"},
		Minor:  true,
		Distro: "rpm",
	}

	summary := repo.ToSummary()
	if summary == nil || summary.Name != "pigsty-pgsql" || summary.Module != "pgsql" ||
		summary.BaseURL != "https://repo.pigsty.io/yum/pgsql/el$releasever.$basearch" {
		t.Fatalf("unexpected ToSummary: %+v", summary)
	}

	detail := repo.ToDetail()
	if detail == nil || detail.Name != "pigsty-pgsql" || len(detail.BaseURL) != 2 || !detail.Minor {
		t.Fatalf("unexpected ToDetail: %+v", detail)
	}
}

func TestListReposAndGetRepoInfo(t *testing.T) {
	oldType, oldCode, oldArch, oldDir := config.OSType, config.OSCode, config.OSArch, config.ConfigDir
	t.Cleanup(func() {
		config.OSType, config.OSCode, config.OSArch, config.ConfigDir = oldType, oldCode, oldArch, oldDir
	})
	config.ConfigDir = t.TempDir()

	// Linux EL9: filtered list vs showAll, plus ModuleOrder precedence.
	config.OSType, config.OSCode, config.OSArch = config.DistroEL, "el9", "x86_64"
	res := ListRepos(false)
	if res == nil || !res.Success {
		t.Fatalf("ListRepos(false) failed: %+v", res)
	}
	listData := res.Data.(*RepoListData)
	if listData.RepoCount == 0 || listData.ShowAll || len(listData.Modules["pgdg"]) == 0 {
		t.Fatalf("unexpected EL9 ListRepos(false): count=%d modules=%v", listData.RepoCount, listData.Modules)
	}
	allRes := ListRepos(true)
	if allRes == nil || !allRes.Success || allRes.Data.(*RepoListData).RepoCount <= listData.RepoCount {
		t.Fatalf("ListRepos(true) did not include unavailable repos: %+v", allRes)
	}
	allData := allRes.Data.(*RepoListData)
	// Structured repo list all returns unfiltered cross-platform repos while keeping
	// modules scoped to the current host's OS and architecture.
	if len(allData.Modules["pgdg"]) != len(listData.Modules["pgdg"]) {
		t.Fatalf("ListRepos(true) modules[pgdg] = %v, want host-scoped %v", allData.Modules["pgdg"], listData.Modules["pgdg"])
	}

	// On EL9, beta resolves to pgdg20-beta.
	betaInfo := GetRepoInfo([]string{"beta"})
	if betaInfo == nil || !betaInfo.Success {
		t.Fatalf("EL9 GetRepoInfo([beta]) = %+v, want OK", betaInfo)
	}
	if got := betaInfo.Data.(*RepoInfoData); len(got.Repos) != 1 || got.Repos[0].Name != "pgdg20-beta" {
		t.Fatalf("EL9 GetRepoInfo([beta]) repos = %+v, want [pgdg20-beta]", got.Repos)
	}

	// On EL8 (no PG20 testing repo), empty beta module returns OK with zero repos rather than an empty-list error.
	config.OSCode = "el8"
	el8BetaInfo := GetRepoInfo([]string{"beta"})
	if el8BetaInfo == nil || !el8BetaInfo.Success {
		t.Fatalf("EL8 GetRepoInfo([beta]) = %+v, want OK", el8BetaInfo)
	}
	if got := el8BetaInfo.Data.(*RepoInfoData); len(got.Repos) != 0 {
		t.Fatalf("EL8 GetRepoInfo([beta]) repos = %+v, want empty", got.Repos)
	}

	// Non-Linux host preserves catalog modules for offline inspection.
	config.OSType, config.OSCode, config.OSArch = config.DistroMAC, "a27", "arm64"
	macRes := ListRepos(false)
	if macRes == nil || !macRes.Success {
		t.Fatalf("macOS ListRepos(false) failed: %+v", macRes)
	}
	macData := macRes.Data.(*RepoListData)
	if macData.RepoCount != 0 || macData.Repos == nil || len(macData.Modules["pgdg"]) == 0 || len(macData.Modules["all"]) <= 2 {
		t.Fatalf("unexpected macOS ListRepos(false): count=%d repos=%#v modules=%v", macData.RepoCount, macData.Repos, macData.Modules)
	}
	for _, name := range macData.Modules["pgdg"] {
		if name == "pigsty-pgsql" {
			t.Fatalf("macOS modules[pgdg] unexpectedly included pigsty-pgsql: %v", macData.Modules["pgdg"])
		}
	}
	macInfo := GetRepoInfo([]string{"pgdg"})
	if macInfo == nil || !macInfo.Success || len(macInfo.Data.(*RepoInfoData).Repos) == 0 {
		t.Fatalf("macOS GetRepoInfo([pgdg]) = %+v", macInfo)
	}
}

func TestGetRepoInfoEmptyArgs(t *testing.T) {
	result := GetRepoInfo([]string{})
	if result == nil || result.Success || result.Code != output.CodeRepoInvalidArgs {
		t.Fatalf("GetRepoInfo(empty) = %+v, want CodeRepoInvalidArgs", result)
	}
}

func TestReplaceReposRejectsEmptyOnlyModuleBeforeBackup(t *testing.T) {
	oldType, oldCode, oldArch := config.OSType, config.OSCode, config.OSArch
	oldNewMgr, oldRunCmd := newAddRepoManager, runAddRepoCommand
	t.Cleanup(func() {
		config.OSType, config.OSCode, config.OSArch = oldType, oldCode, oldArch
		newAddRepoManager, runAddRepoCommand = oldNewMgr, oldRunCmd
	})

	config.OSType, config.OSCode, config.OSArch = config.DistroEL, "el8", "x86_64"
	mgr := newELManager("8")
	if err := mgr.LoadData(nil); err != nil {
		t.Fatal(err)
	}
	mgr.RepoDir = t.TempDir()
	mgr.BackupDir = filepath.Join(mgr.RepoDir, "backup")
	newAddRepoManager = func(...string) (*Manager, error) { return mgr, nil }
	runAddRepoCommand = func(args []string) error {
		t.Fatalf("unexpected system mutation during empty replacement: %v", args)
		return nil
	}

	res := AddReposWithOptions([]string{"beta"}, AddOptions{Region: "default", Remove: true})
	if res == nil || res.Success || res.Code != output.CodeRepoInvalidArgs {
		t.Fatalf("AddReposWithOptions([beta], Remove:true) = %+v, want CodeRepoInvalidArgs", res)
	}
}

func TestRepoOperationsRejectUnsupportedOS(t *testing.T) {
	oldType, oldVendor, oldVersion := config.OSType, config.OSVendor, config.OSVersionFull
	config.OSType, config.OSVendor, config.OSVersionFull = "unknown", "unknown", "0"
	t.Cleanup(func() {
		config.OSType, config.OSVendor, config.OSVersionFull = oldType, oldVendor, oldVersion
	})

	cases := map[string]*output.Result{
		"status": GetRepoStatus(),
		"rm":     RmRepos([]string{"pigsty"}, false),
		"update": UpdateCache(),
		"create": CreateReposWithResult([]string{"/www/pigsty"}),
	}
	for name, res := range cases {
		if res == nil || res.Success || res.Code != output.CodeRepoUnsupportedOS {
			t.Errorf("%s on unsupported OS = %+v, want CodeRepoUnsupportedOS", name, res)
		}
	}
}

func TestIsNumericPriority(t *testing.T) {
	tests := []struct {
		input string
		want  bool
	}{
		{"500", true},
		{"100", true},
		{"990", true},
		{"1000", true},
		{"1", true},
		{"0", true},
		{"999999", true},
		{"", false},
		{"abc", false},
		{"500abc", false},
		{"abc500", false},
		{"-100", false},
		{"5.0", false},
		{" 500", false},
		{"500 ", false},
	}
	for _, tt := range tests {
		if got := isNumericPriority(tt.input); got != tt.want {
			t.Errorf("isNumericPriority(%q) = %v, want %v", tt.input, got, tt.want)
		}
	}
}

func TestBackupInfoIsEmpty(t *testing.T) {
	var nilInfo *BackupInfo
	if !nilInfo.IsEmpty() {
		t.Error("IsEmpty on nil should return true")
	}
	if !(&BackupInfo{BackupDir: "/backup", BackedUpFiles: []string{}}).IsEmpty() {
		t.Error("IsEmpty on empty BackedUpFiles should return true")
	}
	if (&BackupInfo{BackupDir: "/backup", BackedUpFiles: []string{"/file.repo"}}).IsEmpty() {
		t.Error("IsEmpty on non-empty BackedUpFiles should return false")
	}
}

func TestBootAndCacheDefaultsAndErrors(t *testing.T) {
	defaultPkg, defaultTarget := bootDefaults("", "")
	if defaultPkg != config.DefaultOfflinePackagePath || defaultTarget != "/www" {
		t.Fatalf("bootDefaults = %q, %q", defaultPkg, defaultTarget)
	}

	missingPkg := filepath.Join(t.TempDir(), "missing.tgz")
	targetDir := filepath.Join(t.TempDir(), "target")
	bootRes := BootWithResult(missingPkg, targetDir)
	bootData, ok := bootRes.Data.(*RepoBootData)
	if bootRes.Success || bootRes.Code != output.CodeRepoPackageNotFound || !ok ||
		bootData.SourcePkg != missingPkg || bootData.TargetDir != targetDir || bootData.DurationMs < 0 {
		t.Fatalf("unexpected BootWithResult missing package: res=%+v data=%+v", bootRes, bootData)
	}

	dirPath, pkgPath, repos := cacheDefaults("", "", nil)
	if dirPath != "/www" || pkgPath != config.DefaultOfflinePackagePath || !reflect.DeepEqual(repos, []string{"pigsty"}) {
		t.Fatalf("cacheDefaults = %q, %q, %v", dirPath, pkgPath, repos)
	}

	missingDir := filepath.Join(t.TempDir(), "missing")
	targetPkg := filepath.Join(t.TempDir(), "pkg.tgz")
	cacheRes := CacheWithResult(missingDir, targetPkg, nil)
	cacheData, ok := cacheRes.Data.(*RepoCacheData)
	if cacheRes.Success || cacheRes.Code != output.CodeRepoDirNotFound || !ok ||
		cacheData.SourceDir != missingDir || cacheData.TargetPkg != targetPkg ||
		!reflect.DeepEqual(cacheData.RequestedRepos, []string{"pigsty"}) ||
		cacheData.IncludedRepos == nil || len(cacheData.IncludedRepos) != 0 {
		t.Fatalf("unexpected CacheWithResult missing dir: res=%+v data=%+v", cacheRes, cacheData)
	}
}

func TestCacheWithResultPermissionDenied(t *testing.T) {
	candidates := []string{"/var/root/Library", "/var/root/.ssh", "/root/.ssh", "/root/.bashrc"}
	deniedPath := ""
	for _, path := range candidates {
		if _, err := os.Stat(path); os.IsPermission(err) {
			deniedPath = path
			break
		}
	}
	if deniedPath == "" {
		t.Skip("no permission-denied test path found in current environment")
	}

	result := CacheWithResult(deniedPath, filepath.Join(t.TempDir(), "cache.tgz"), []string{"pigsty"})
	if result == nil || result.Success || result.Code != output.CodeRepoCacheFailed {
		t.Fatalf("CacheWithResult(permission denied) = %+v, want CodeRepoCacheFailed", result)
	}
}

/********************
 * DTO Text() Rendering Tests
 ********************/

func TestRepoResultDataTextNilSafe(t *testing.T) {
	texters := []output.Texter{
		(*RepoListData)(nil),
		(*RepoInfoData)(nil),
		(*RepoStatusData)(nil),
		(*RepoAddData)(nil),
		(*RepoRmData)(nil),
		(*RemovedRepoItem)(nil),
		(*RepoUpdateData)(nil),
		(*RepoCreateData)(nil),
		(*CreatedRepoItem)(nil),
		(*FailedRepoItem)(nil),
		(*RepoBootData)(nil),
		(*RepoCacheData)(nil),
		(*RepoReloadData)(nil),
	}
	for _, item := range texters {
		if got := item.Text(); got != "" {
			t.Errorf("%T(nil).Text() = %q, want empty", item, got)
		}
	}
}

func TestRepoListDataText(t *testing.T) {
	data := &RepoListData{
		OSEnv:     &OSEnvironment{Code: "el9", Arch: "x86_64", Type: "rpm", Major: 9},
		ShowAll:   false,
		RepoCount: 2,
		Repos: []*RepoSummary{
			{Name: "pigsty-pgsql", Description: "Pigsty PGSQL", Module: "pgsql", Releases: []int{8, 9, 10}, Arch: []string{"x86_64", "aarch64"}, BaseURL: "https://repo.pigsty.io/yum/pgsql", Available: true},
			{Name: "pgdg17", Description: "PGDG 17", Module: "pgdg", Releases: []int{9}, Arch: []string{"x86_64"}, BaseURL: "https://download.postgresql.org/pub/repos/yum", Available: true},
		},
		Modules: map[string][]string{"pgsql": {"pigsty-pgsql", "pgdg17"}, "pigsty": {"pigsty-pgsql"}},
	}
	text := data.Text()
	for _, want := range []string{"os_environment:", "el9", "repo_upstream:", "pigsty-pgsql", "repo_modules:"} {
		if !strings.Contains(text, want) {
			t.Errorf("RepoListData.Text() missing %q:\n%s", want, text)
		}
	}
	// Verify tabular column alignment across repo lines.
	archCol, urlCol := -1, -1
	for _, line := range strings.Split(text, "\n") {
		if !strings.HasPrefix(line, "  - {") {
			continue
		}
		arch, url := strings.Index(line, ",arch:"), strings.Index(line, ",baseurl:")
		if archCol == -1 {
			archCol, urlCol = arch, url
			continue
		}
		if arch != archCol || url != urlCol {
			t.Fatalf("repo columns are not aligned:\n%s", text)
		}
	}

	textAll := (&RepoListData{
		OSEnv:     &OSEnvironment{Code: "el9", Arch: "x86_64", Type: "rpm", Major: 9},
		ShowAll:   true,
		RepoCount: 2,
		Repos:     []*RepoSummary{{Name: "pigsty-pgsql", Available: true}, {Name: "some-unavailable", Available: false}},
	}).Text()
	for _, want := range []string{"repo_rawdata:", "o {", "x {"} {
		if !strings.Contains(textAll, want) {
			t.Errorf("RepoListData(showAll).Text() missing %q:\n%s", want, textAll)
		}
	}
}

func TestRepoInfoAndStatusDataText(t *testing.T) {
	infoText := (&RepoInfoData{
		Requested: []string{"pigsty"},
		Repos: []*RepoDetail{{
			Name: "pigsty-pgsql", Description: "Pigsty PGSQL Repo", Module: "pgsql",
			Releases: []int{8, 9, 10}, Arch: []string{"x86_64", "aarch64"},
			BaseURL:   map[string]string{"default": "https://repo.pigsty.io/yum/pgsql", "china": "https://repo.pigsty.cc/yum/pgsql"},
			Meta:      map[string]string{"enabled": "1", "gpgcheck": "0"},
			Available: true, Content: "[pigsty-pgsql]\nname=pigsty-pgsql\n",
		}},
	}).Text()
	for _, want := range []string{"#---------", "Name       : pigsty-pgsql", "Available  : Yes", "Module     : pgsql", "china", "# default repo content"} {
		if !strings.Contains(infoText, want) {
			t.Errorf("RepoInfoData.Text() missing %q", want)
		}
	}
	if unavail := (&RepoInfoData{Requested: []string{"test"}, Repos: []*RepoDetail{{Name: "test-repo", Available: false}}}).Text(); !strings.Contains(unavail, "Available  : No") {
		t.Errorf("expected Available : No, got %q", unavail)
	}

	statusText := (&RepoStatusData{
		OSType: "rpm", RepoDir: "/etc/yum.repos.d",
		RepoFiles:   []string{"/etc/yum.repos.d/pigsty.repo", "/etc/yum.repos.d/pgdg.repo"},
		ActiveRepos: []string{"pigsty-pgsql", "pgdg17"},
	}).Text()
	for _, want := range []string{"Repo Dir: /etc/yum.repos.d", "Repo Files:", "pigsty.repo", "Active Repos:", "pgdg17"} {
		if !strings.Contains(statusText, want) {
			t.Errorf("RepoStatusData.Text() missing %q", want)
		}
	}
	if emptyStatus := (&RepoStatusData{OSType: "deb", RepoDir: "/etc/apt/sources.list.d"}).Text(); !strings.Contains(emptyStatus, "(none)") {
		t.Errorf("expected (none) for empty repo files, got %q", emptyStatus)
	}
}

func TestRepoMutationDataText(t *testing.T) {
	addText := (&RepoAddData{
		OSEnv:            &OSEnvironment{Code: "el9", Arch: "x86_64", Type: "rpm", Major: 9},
		Region:           "default",
		RequestedModules: []string{"all"},
		ExpandedModules:  []string{"node", "pgsql"},
		AddedRepos: []*AddedRepoItem{
			{Module: "node", FilePath: "/etc/yum.repos.d/node.repo", Repos: []string{"baseos", "appstream"}},
			{Module: "pgsql", FilePath: "/etc/yum.repos.d/pgsql.repo", Repos: []string{"pigsty-pgsql", "pgdg17"}},
		},
		BackupInfo:   &BackupInfo{BackupDir: "/etc/yum.repos.d/backup", BackedUpFiles: []string{"/etc/yum.repos.d/old.repo"}},
		UpdateResult: &UpdateCacheResult{Command: "dnf makecache", Success: true},
	}).Text()
	for _, want := range []string{"Backed up 1 files", "Added module: node", "Added module: pgsql", "Cache updated: dnf makecache"} {
		if !strings.Contains(addText, want) {
			t.Errorf("RepoAddData.Text() missing %q", want)
		}
	}
	if failAdd := (&RepoAddData{Failed: []*FailedRepoItem{{Module: "nonexistent", Error: "module not found"}}}).Text(); !strings.Contains(failAdd, "Failed module: nonexistent") {
		t.Errorf("expected failed module line: %q", failAdd)
	}
	if failCache := (&RepoAddData{UpdateResult: &UpdateCacheResult{Command: "apt-get update", Success: false, Error: "network error"}}).Text(); !strings.Contains(failCache, "Cache update failed") {
		t.Errorf("expected cache update failed line: %q", failCache)
	}

	if got := (&RemovedRepoItem{Module: "pigsty", FilePath: "/etc/yum.repos.d/pigsty.repo", Success: true}).Text(); got != "/etc/yum.repos.d/pigsty.repo" {
		t.Errorf("RemovedRepoItem(ok).Text() = %q", got)
	}
	if got := (&RemovedRepoItem{Module: "pigsty", FilePath: "/etc/yum.repos.d/pigsty.repo", Success: false, Error: "permission denied"}).Text(); !strings.Contains(got, "permission denied") {
		t.Errorf("RemovedRepoItem(fail).Text() = %q", got)
	}

	rmBackupText := (&RepoRmData{
		BackupInfo: &BackupInfo{BackupDir: "/etc/yum.repos.d/backup", BackedUpFiles: []string{"a.repo", "b.repo"}},
	}).Text()
	for _, want := range []string{"2 files", "/etc/yum.repos.d/backup"} {
		if !strings.Contains(rmBackupText, want) {
			t.Errorf("RepoRmData(backup).Text() missing %q: %q", want, rmBackupText)
		}
	}
	rmReposText := (&RepoRmData{
		RemovedRepos: []*RemovedRepoItem{
			{Module: "pigsty", FilePath: "pigsty.repo", Success: true},
			{Module: "pgdg", FilePath: "pgdg.repo", Success: true},
			{Module: "failed", FilePath: "failed.repo", Success: false},
		},
	}).Text()
	if !strings.Contains(rmReposText, "2 module") {
		t.Errorf("RepoRmData(removed).Text() missing '2 module': %q", rmReposText)
	}

	if okUp := (&RepoUpdateData{Command: "dnf makecache", Success: true}).Text(); !strings.Contains(okUp, "successfully") || !strings.Contains(okUp, "dnf makecache") {
		t.Errorf("RepoUpdateData(ok).Text() = %q", okUp)
	}
	if failUp := (&RepoUpdateData{Command: "apt-get update", Success: false, Error: "network timeout"}).Text(); !strings.Contains(failUp, "failed") || !strings.Contains(failUp, "network timeout") {
		t.Errorf("RepoUpdateData(fail).Text() = %q", failUp)
	}
}

func TestRepoCreateBootCacheReloadText(t *testing.T) {
	if got := (&CreatedRepoItem{Path: "/www/pigsty", RepoType: "yum"}).Text(); got != "/www/pigsty" {
		t.Errorf("CreatedRepoItem.Text() = %q", got)
	}
	if got := (&FailedRepoItem{Module: "/www/pigsty", Error: "permission denied"}).Text(); !strings.Contains(got, "/www/pigsty") || !strings.Contains(got, "permission denied") {
		t.Errorf("FailedRepoItem(with module).Text() = %q", got)
	}
	if got := (&FailedRepoItem{Error: "generic error"}).Text(); got != "generic error" {
		t.Errorf("FailedRepoItem(no module).Text() = %q", got)
	}

	createText := (&RepoCreateData{
		CreatedRepos: []*CreatedRepoItem{{Path: "/www/pigsty"}},
		FailedRepos:  []*FailedRepoItem{{Module: "/www/mssql", Error: "error"}},
	}).Text()
	if !strings.Contains(createText, "1 repos") || !strings.Contains(createText, "failed 1") {
		t.Errorf("RepoCreateData.Text() = %q", createText)
	}

	bootLocal := (&RepoBootData{SourcePkg: "/tmp/pkg.tgz", TargetDir: "/www", LocalRepoAdded: true, LocalRepoPath: "/etc/yum.repos.d/local.repo"}).Text()
	for _, want := range []string{"/tmp/pkg.tgz", "/www", "local repo added", "/etc/yum.repos.d/local.repo"} {
		if !strings.Contains(bootLocal, want) {
			t.Errorf("RepoBootData.Text() missing %q", want)
		}
	}
	bootReused := (&RepoBootData{SourcePkg: "/tmp/not-inspected.tgz", TargetDir: "/www", Reused: true, LocalRepoAdded: true, LocalRepoPath: "/etc/yum.repos.d/local.repo"}).Text()
	if !strings.Contains(bootReused, "Reused existing repo") || strings.Contains(bootReused, "/tmp/not-inspected.tgz") {
		t.Errorf("RepoBootData(reused).Text() = %q", bootReused)
	}

	cacheText := (&RepoCacheData{TargetPkg: "/tmp/pkg.tgz", IncludedRepos: []string{"pigsty", "mssql"}, PackageSize: 1073741824}).Text()
	for _, want := range []string{"2 repos", "/tmp/pkg.tgz", "GiB"} {
		if !strings.Contains(cacheText, want) {
			t.Errorf("RepoCacheData.Text() missing %q", want)
		}
	}

	reloadPath := (&RepoReloadData{SourceURL: "https://repo.pigsty.io/ext/data/repo.yml", RepoCount: 25, CatalogPath: "/root/.pig/repo.yml"}).Text()
	for _, want := range []string{"25 repos", "repo.pigsty.io", "/root/.pig/repo.yml"} {
		if !strings.Contains(reloadPath, want) {
			t.Errorf("RepoReloadData.Text() missing %q", want)
		}
	}
	if reloadNoPath := (&RepoReloadData{SourceURL: "https://repo.pigsty.io/ext/data/repo.yml", RepoCount: 25}).Text(); strings.Contains(reloadNoPath, " to ") {
		t.Errorf("RepoReloadData(no path).Text() unexpected: %q", reloadNoPath)
	}
}

func TestFormatSlices(t *testing.T) {
	intTests := []struct {
		in   []int
		want string
	}{
		{nil, "[]"},
		{[]int{}, "[]"},
		{[]int{9}, "[9]"},
		{[]int{8, 9, 10}, "[8,9,10]"},
	}
	for _, tt := range intTests {
		if got := formatIntSlice(tt.in); got != tt.want {
			t.Errorf("formatIntSlice(%v) = %q, want %q", tt.in, got, tt.want)
		}
	}

	strTests := []struct {
		in   []string
		want string
	}{
		{nil, "[]"},
		{[]string{}, "[]"},
		{[]string{"x86_64"}, "[x86_64]"},
		{[]string{"x86_64", "aarch64"}, "[x86_64, aarch64]"},
	}
	for _, tt := range strTests {
		if got := formatStrSlice(tt.in); got != tt.want {
			t.Errorf("formatStrSlice(%v) = %q, want %q", tt.in, got, tt.want)
		}
	}
}
