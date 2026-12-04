package repo

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"pig/internal/output"
)

func setupAddRollbackTest(t *testing.T) (*Manager, string) {
	t.Helper()
	withELConfig(t, 9, "9", "9.6")
	isolateSigningKeys(t)
	manager, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	repoDir := t.TempDir()
	manager.RepoDir = repoDir
	manager.BackupDir = filepath.Join(repoDir, "backup")
	manager.UpdateCmd = []string{"cache-update"}

	origManager, origRun, origSummary, origAdd := newAddRepoManager, runAddRepoCommand, runAddRepoCommandSummary, addRepoModule
	t.Cleanup(func() {
		newAddRepoManager, runAddRepoCommand, runAddRepoCommandSummary, addRepoModule = origManager, origRun, origSummary, origAdd
	})
	newAddRepoManager = func(...string) (*Manager, error) { return manager, nil }
	runAddRepoCommand = runRepoTestCommand
	addRepoModule = func(manager *Manager, module string) error { return manager.AddModule(module) }
	return manager, repoDir
}

func TestAddReposQuietUsesSummaryRunnerForCacheUpdate(t *testing.T) {
	setupAddRollbackTest(t)
	runAddRepoCommand = func([]string) error {
		t.Fatal("quiet cache update used streaming command runner")
		return nil
	}
	var call []string
	runAddRepoCommandSummary = func(args []string) error {
		call = append([]string(nil), args...)
		return nil
	}

	result := AddReposWithOptions([]string{"node"}, AddOptions{Region: "default", Update: true, Quiet: true})
	if !result.Success || len(call) != 1 || call[0] != "cache-update" {
		t.Fatalf("quiet cache update result = %+v call=%v", result, call)
	}
}

func TestAddRepoModulesDoesNotRetryFailedDuplicate(t *testing.T) {
	manager, _ := setupAddRollbackTest(t)
	calls := 0
	addRepoModule = func(*Manager, string) error {
		calls++
		return errors.New("write failed")
	}
	data := &RepoAddData{}
	addRepoModules(manager, []string{"node", "node"}, data, false)
	if calls != 1 {
		t.Fatalf("failed duplicate module executed %d times, want 1", calls)
	}
	if len(data.Failed) != 1 || data.Failed[0].Module != "node" {
		t.Fatalf("failed modules = %+v, want one node failure", data.Failed)
	}
}

func TestNormalizeModulesDeduplicatesNonAdjacentInputs(t *testing.T) {
	manager, _ := setupAddRollbackTest(t)
	got := manager.normalizeModules("node", "pigsty", "node")
	want := []string{"node", "pigsty"}
	if !slices.Equal(got, want) {
		t.Fatalf("normalizeModules() = %v, want %v", got, want)
	}
}

func TestConfigureReposRejectsEmptyNamesBeforeEffects(t *testing.T) {
	for _, args := range [][]string{{""}, {" "}, {","}, {"node,"}, {",node"}, {"node,,infra"}, {"node", ""}, {"node", " "}} {
		for _, replace := range []bool{false, true} {
			t.Run(fmt.Sprintf("%q/replace=%v", args, replace), func(t *testing.T) {
				_, dir := setupAddRollbackTest(t)
				writeRollbackFixture(t, filepath.Join(dir, "custom.repo"), "original")
				newAddRepoManager = func(...string) (*Manager, error) {
					t.Fatal("invalid operands reached repository manager")
					return nil, nil
				}
				result := ConfigureRepos(args, AddOptions{Remove: replace, Update: true})
				if result.Success || result.Code != output.CodeRepoInvalidArgs {
					t.Fatalf("invalid input result: %+v", result)
				}
				assertRollbackFixture(t, filepath.Join(dir, "custom.repo"), "original")
				if result := GetRepoInfo(args); result.Success || result.Code != output.CodeRepoInvalidArgs {
					t.Fatalf("repo info ignored empty name: %+v", result)
				}
			})
		}
	}
}

func TestConfigureReposPreservesDefaultAndCommaOperands(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want []string
	}{
		{nil, []string{"infra", "node", "pgsql"}},
		{[]string{" node,infra ", "node"}, []string{"infra", "node"}},
	} {
		t.Run(fmt.Sprintf("%q", tc.args), func(t *testing.T) {
			setupAddRollbackTest(t)
			result := ConfigureRepos(tc.args, AddOptions{Region: "europe"})
			if !result.Success {
				t.Fatalf("valid operands failed: %+v", result)
			}
			if got := result.Data.(*RepoAddData).ExpandedModules; !slices.Equal(got, tc.want) {
				t.Fatalf("expanded modules = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestConfigureReposRejectsUnsafeNamesBeforeEffects(t *testing.T) {
	for _, args := range [][]string{
		{"pgsql", "../escape"}, {"/tmp/escape", "pgsql"}, {"pgsql,../escape"},
		{"pgsql", `node\escape`}, {"pgsql", "node;infra"}, {"pgsql", "node infra"},
	} {
		for _, replace := range []bool{false, true} {
			t.Run(fmt.Sprintf("%q/replace=%v", args, replace), func(t *testing.T) {
				_, dir := setupAddRollbackTest(t)
				writeRollbackFixture(t, filepath.Join(dir, "custom.repo"), "original")
				newAddRepoManager = func(...string) (*Manager, error) {
					t.Fatal("unsafe operands reached repository manager")
					return nil, nil
				}
				result := ConfigureRepos(args, AddOptions{Remove: replace, Update: true})
				if result.Success || result.Code != output.CodeRepoInvalidArgs {
					t.Fatalf("unsafe input result: %+v", result)
				}
				assertRollbackFixture(t, filepath.Join(dir, "custom.repo"), "original")
			})
		}
	}
}

func TestConfigureReposPreservesPartialAddForUnknownModule(t *testing.T) {
	_, dir := setupAddRollbackTest(t)
	result := ConfigureRepos([]string{"node", "unknown-module"}, AddOptions{Region: "europe"})
	if result.Success {
		t.Fatal("unknown module reported success")
	}
	data := result.Data.(*RepoAddData)
	if len(data.AddedRepos) != 1 || data.AddedRepos[0].Module != "node" ||
		len(data.Failed) != 1 || data.Failed[0].Module != "unknown-module" {
		t.Fatalf("partial add result = %+v", data)
	}
	if _, err := os.Stat(filepath.Join(dir, "node.repo")); err != nil {
		t.Fatalf("valid module was not added: %v", err)
	}
}

func runRepoTestCommand(args []string) error {
	if len(args) == 0 {
		return errors.New("empty command")
	}
	return exec.Command(args[0], args[1:]...).Run()
}

func writeRollbackFixture(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func assertRollbackFixture(t *testing.T, path, content string) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read restored repository %s: %v", path, err)
	}
	if string(got) != content {
		t.Fatalf("restored repository %s = %q, want %q", path, got, content)
	}
}

func TestReplaceReposRollsBackAfterCacheFailure(t *testing.T) {
	manager, repoDir := setupAddRollbackTest(t)
	legacyNode := "legacy node repository\n"
	legacyCustom := "legacy custom repository\n"
	writeRollbackFixture(t, filepath.Join(repoDir, "node.repo"), legacyNode)
	writeRollbackFixture(t, filepath.Join(repoDir, "custom.repo"), legacyCustom)
	current := filepath.Join(repoDir, "backup-team.repo")
	if err := os.Mkdir(manager.BackupDir, 0755); err != nil {
		t.Fatal(err)
	}
	writeRollbackFixture(t, filepath.Join(manager.BackupDir, "backup-team.repo"), "older")
	writeRollbackFixture(t, current, "current")

	runAddRepoCommand = func(args []string) error {
		if len(args) > 0 && args[0] == "cache-update" {
			return errors.New("repository is unreachable")
		}
		return runRepoTestCommand(args)
	}
	result := AddReposWithOptions([]string{"node", "pigsty"}, AddOptions{Region: "default", Remove: true, Update: true})
	if result.Success || result.Code != output.CodeRepoCacheUpdateFailed {
		t.Fatalf("cache failure result = %+v", result)
	}
	data := result.Data.(*RepoAddData)
	if data.RollbackInfo == nil || !data.RollbackInfo.Success {
		t.Fatalf("cache failure rollback = %+v", data.RollbackInfo)
	}
	if !strings.Contains(result.Detail, "previous repository definitions restored") {
		t.Fatalf("cache failure detail = %q", result.Detail)
	}
	assertRollbackFixture(t, filepath.Join(repoDir, "node.repo"), legacyNode)
	assertRollbackFixture(t, filepath.Join(repoDir, "custom.repo"), legacyCustom)
	if !slices.Contains(data.RollbackInfo.RestoredFiles, current) {
		t.Fatalf("missing current source in rollback: %v", data.RollbackInfo.RestoredFiles)
	}
	assertRollbackFixture(t, current, "current")
	if _, err := os.Stat(filepath.Join(repoDir, "pigsty.repo")); !os.IsNotExist(err) {
		t.Fatalf("failed replacement repository remains after rollback: %v", err)
	}
}

func TestReplaceReposResolvesRouteBeforeMovingDefinitions(t *testing.T) {
	manager, repoDir := setupAddRollbackTest(t)
	writeRollbackFixture(t, filepath.Join(repoDir, "legacy.repo"), "legacy\n")
	runAddRepoCommand = func(args []string) error {
		if len(args) > 0 && args[0] == "mv" && manager.Region != "europe" {
			t.Fatalf("repository definition moved before route resolution: region=%q args=%v", manager.Region, args)
		}
		return runRepoTestCommand(args)
	}

	result := AddReposWithOptions([]string{"node"}, AddOptions{Region: "europe", Remove: true})
	if !result.Success || manager.Region != "europe" {
		t.Fatalf("route-first replacement result = %+v region=%q", result, manager.Region)
	}
}

func TestReplaceReposRollsBackAfterModuleFailure(t *testing.T) {
	manager, repoDir := setupAddRollbackTest(t)
	legacy := "legacy repository\n"
	writeRollbackFixture(t, filepath.Join(repoDir, "legacy.repo"), legacy)
	updateCalls := 0
	runAddRepoCommand = func(args []string) error {
		if len(args) > 0 && args[0] == "cache-update" {
			updateCalls++
			return nil
		}
		return runRepoTestCommand(args)
	}
	addRepoModule = func(got *Manager, module string) error {
		if module == "pigsty" {
			return errors.New("write failed")
		}
		return got.AddModule(module)
	}

	result := AddReposWithOptions([]string{"node", "pigsty"}, AddOptions{Region: "default", Remove: true, Update: true})
	if result.Success || result.Code != output.CodeRepoAddFailed {
		t.Fatalf("module failure result = %+v", result)
	}
	data := result.Data.(*RepoAddData)
	if data.RollbackInfo == nil || !data.RollbackInfo.Success || updateCalls != 0 {
		t.Fatalf("module failure rollback = %+v update_calls=%d", data.RollbackInfo, updateCalls)
	}
	assertRollbackFixture(t, filepath.Join(repoDir, "legacy.repo"), legacy)
	for _, name := range []string{"node.repo", "pigsty.repo"} {
		if _, err := os.Stat(filepath.Join(repoDir, name)); !os.IsNotExist(err) {
			t.Fatalf("failed replacement %s remains after rollback: %v", name, err)
		}
	}
	_ = manager
}

func TestReplaceReposRestoresPartialBackupFailure(t *testing.T) {
	_, repoDir := setupAddRollbackTest(t)
	first := filepath.Join(repoDir, "a.repo")
	second := filepath.Join(repoDir, "b.repo")
	writeRollbackFixture(t, first, "a\n")
	writeRollbackFixture(t, second, "b\n")
	runAddRepoCommand = func(args []string) error {
		if len(args) >= 3 && args[0] == "mv" && args[2] == second {
			return errors.New("move failed")
		}
		return runRepoTestCommand(args)
	}

	result := AddReposWithOptions([]string{"node"}, AddOptions{Region: "default", Remove: true})
	if result.Success || result.Code != output.CodeRepoBackupFailed {
		t.Fatalf("partial backup result = %+v", result)
	}
	data := result.Data.(*RepoAddData)
	if data.RollbackInfo == nil || !data.RollbackInfo.Success {
		t.Fatalf("partial backup rollback = %+v", data.RollbackInfo)
	}
	assertRollbackFixture(t, first, "a\n")
	assertRollbackFixture(t, second, "b\n")
}

func TestReplaceReposReportsIncompleteRollback(t *testing.T) {
	_, repoDir := setupAddRollbackTest(t)
	writeRollbackFixture(t, filepath.Join(repoDir, "node.repo"), "legacy node\n")
	runAddRepoCommand = func(args []string) error {
		if len(args) > 0 && args[0] == "cache-update" {
			return errors.New("repository is unreachable")
		}
		if len(args) >= 3 && args[0] == "rm" && strings.HasSuffix(args[2], "pigsty.repo") {
			return errors.New("remove denied")
		}
		return runRepoTestCommand(args)
	}

	result := AddReposWithOptions([]string{"node", "pigsty"}, AddOptions{Region: "default", Remove: true, Update: true})
	data := result.Data.(*RepoAddData)
	if result.Success || data.RollbackInfo == nil || data.RollbackInfo.Success {
		t.Fatalf("incomplete rollback result = %+v data=%+v", result, data)
	}
	if !strings.Contains(data.RollbackInfo.Error, "remove denied") ||
		!strings.Contains(result.Detail, "repository rollback failed") {
		t.Fatalf("incomplete rollback diagnostics = %+v detail=%q", data.RollbackInfo, result.Detail)
	}
}

func TestRemoveAllReposRestoresPartialBackupFailure(t *testing.T) {
	manager, repoDir := setupAddRollbackTest(t)
	origRmManager := newRmRepoManager
	t.Cleanup(func() { newRmRepoManager = origRmManager })
	newRmRepoManager = func(...string) (*Manager, error) { return manager, nil }

	first := filepath.Join(repoDir, "a.repo")
	second := filepath.Join(repoDir, "b.repo")
	writeRollbackFixture(t, first, "a\n")
	writeRollbackFixture(t, second, "b\n")
	runAddRepoCommand = func(args []string) error {
		if len(args) >= 3 && args[0] == "mv" && args[2] == second {
			return errors.New("move failed")
		}
		return runRepoTestCommand(args)
	}

	result := RmRepos(nil, false)
	if result.Success || result.Code != output.CodeRepoBackupFailed {
		t.Fatalf("remove-all partial backup result = %+v", result)
	}
	data := result.Data.(*RepoRmData)
	if data.RollbackInfo == nil || !data.RollbackInfo.Success {
		t.Fatalf("remove-all partial backup rollback = %+v", data.RollbackInfo)
	}
	assertRollbackFixture(t, first, "a\n")
	assertRollbackFixture(t, second, "b\n")
}

func TestBetaModuleWritesPG20OnEL9AndSkipsEmptyOnEL8(t *testing.T) {
	// EL9 writes beta.repo containing the PG20 testing repository.
	_, el9RepoDir := setupAddRollbackTest(t)
	el9Res := ConfigureRepos([]string{"beta"}, AddOptions{Region: "default"})
	if !el9Res.Success {
		t.Fatalf("expected EL9 beta module add to succeed, got %+v", el9Res)
	}
	el9Data := el9Res.Data.(*RepoAddData)
	if len(el9Data.AddedRepos) != 1 || el9Data.AddedRepos[0].Module != "beta" || !slices.Equal(el9Data.AddedRepos[0].Repos, []string{"pgdg20-beta"}) {
		t.Fatalf("unexpected EL9 beta AddedRepos entry: %+v", el9Data.AddedRepos)
	}
	betaBody, err := os.ReadFile(filepath.Join(el9RepoDir, "beta.repo"))
	if err != nil || !strings.Contains(string(betaBody), "/yum/testing/20/") {
		t.Fatalf("expected EL9 beta.repo to contain testing/20, err=%v body=%q", err, string(betaBody))
	}

	// EL8 has no PG20 testing repository, so beta resolves to an empty module.
	withELConfig(t, 8, "8", "8.10")
	isolateSigningKeys(t)
	manager, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	repoDir := t.TempDir()
	manager.RepoDir = repoDir
	manager.BackupDir = filepath.Join(repoDir, "backup")
	manager.UpdateCmd = []string{"cache-update"}

	origManager, origRun, origSummary, origAdd := newAddRepoManager, runAddRepoCommand, runAddRepoCommandSummary, addRepoModule
	t.Cleanup(func() {
		newAddRepoManager, runAddRepoCommand, runAddRepoCommandSummary, addRepoModule = origManager, origRun, origSummary, origAdd
	})
	newAddRepoManager = func(...string) (*Manager, error) { return manager, nil }
	runAddRepoCommand = runRepoTestCommand
	addRepoModule = func(manager *Manager, module string) error { return manager.AddModule(module) }

	// Adding beta alone succeeds without creating a beta.repo file.
	res := ConfigureRepos([]string{"beta"}, AddOptions{Region: "default"})
	if !res.Success {
		t.Fatalf("expected empty beta module add to succeed, got %+v", res)
	}
	data := res.Data.(*RepoAddData)
	if len(data.AddedRepos) != 1 || data.AddedRepos[0].Module != "beta" || data.AddedRepos[0].FilePath != "" || len(data.AddedRepos[0].Repos) != 0 {
		t.Fatalf("unexpected beta AddedRepos entry: %+v", data.AddedRepos)
	}
	if _, err := os.Stat(filepath.Join(repoDir, "beta.repo")); !os.IsNotExist(err) {
		t.Fatalf("empty beta module must not write beta.repo, stat err=%v", err)
	}
	if text := data.Text(); !strings.Contains(text, "Skipped empty module: beta") {
		t.Fatalf("unexpected empty beta Text() output: %q", text)
	}

	// Replacement rollback with beta + node skips unwritten beta path cleanly.
	legacy := "legacy node\n"
	writeRollbackFixture(t, filepath.Join(repoDir, "legacy.repo"), legacy)
	var rmTargets []string
	runAddRepoCommand = func(args []string) error {
		if len(args) > 0 && args[0] == "cache-update" {
			return errors.New("cache error")
		}
		if len(args) >= 3 && args[0] == "rm" {
			rmTargets = append(rmTargets, args[2])
		}
		return runRepoTestCommand(args)
	}
	replaceRes := AddReposWithOptions([]string{"beta", "node"}, AddOptions{Region: "default", Remove: true, Update: true})
	if replaceRes.Success || replaceRes.Code != output.CodeRepoCacheUpdateFailed {
		t.Fatalf("expected cache failure, got %+v", replaceRes)
	}
	replaceData := replaceRes.Data.(*RepoAddData)
	if replaceData.RollbackInfo == nil || !replaceData.RollbackInfo.Success {
		t.Fatalf("rollback failed with empty beta module: %+v", replaceData.RollbackInfo)
	}
	for _, target := range rmTargets {
		if strings.HasSuffix(target, "beta.repo") || target == "." {
			t.Fatalf("rollback tried to remove unwritten beta path: %v", rmTargets)
		}
	}
	assertRollbackFixture(t, filepath.Join(repoDir, "legacy.repo"), legacy)
}
