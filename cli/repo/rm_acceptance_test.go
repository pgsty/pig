package repo

import (
	"fmt"
	"os"
	"path/filepath"
	"pig/internal/output"
	"slices"
	"strings"
	"testing"
)

func TestRmReposRejectsExplicitInvalidBeforeEffects(t *testing.T) {
	for _, args := range [][]string{{""}, {" "}, {","}, {"node,"}, {",node"}, {"node,,infra"}, {"node", "../evil"}, {"node", " "}} {
		t.Run(fmt.Sprint(args), func(t *testing.T) {
			manager, dir := setupAddRollbackTest(t)
			old := newRmRepoManager
			t.Cleanup(func() { newRmRepoManager = old })
			calls := 0
			newRmRepoManager = func(...string) (*Manager, error) { calls++; return manager, nil }
			t.Setenv("PIG_NO_SUDO", "1")
			manager.UpdateCmd = []string{"true"}
			writeRollbackFixture(t, filepath.Join(dir, "node.repo"), "original")
			result := RmRepos(args, true)
			if result.Success || result.Code != output.CodeRepoInvalidArgs {
				t.Errorf("invalid input result: %+v", result)
			}
			if calls != 0 {
				t.Error("invalid input initialized repository manager")
			}
			assertRollbackFixture(t, filepath.Join(dir, "node.repo"), "original")
		})
	}
}

func TestRmReposScopeAndCache(t *testing.T) {
	for _, args := range [][]string{nil, {"all"}, {"node, infra"}, {"custom"}, {"missing"}} {
		for _, update := range []bool{false, true} {
			t.Run(fmt.Sprintf("%v/update=%v", args, update), func(t *testing.T) {
				manager, dir := setupAddRollbackTest(t)
				old := newRmRepoManager
				t.Cleanup(func() { newRmRepoManager = old })
				newRmRepoManager = func(...string) (*Manager, error) { return manager, nil }
				t.Setenv("PIG_NO_SUDO", "1")
				marker := filepath.Join(t.TempDir(), "updated")
				manager.UpdateCmd = []string{"touch", marker}
				names := []string{"node", "pgsql", "infra", "custom", "backup-team"}
				for _, name := range names {
					writeRollbackFixture(t, filepath.Join(dir, name+".repo"), name)
				}
				plan, failure := PlanRmRepos(args, update)
				if failure != nil || plan == nil {
					t.Fatalf("plan error: %+v", failure)
				}
				if _, err := os.Stat(manager.BackupDir); !os.IsNotExist(err) {
					t.Fatalf("preview created the backup directory: %v", err)
				}
				if _, err := os.Stat(marker); !os.IsNotExist(err) {
					t.Fatalf("preview refreshed the cache: %v", err)
				}
				for _, name := range names {
					assertRollbackFixture(t, filepath.Join(dir, name+".repo"), name)
				}
				if strings.Contains(plan.Text(), "Refresh package metadata") != update {
					t.Fatalf("plan update mismatch: %s", plan.Text())
				}
				result := RmRepos(args, update)
				if !result.Success {
					t.Fatalf("result: %+v", result)
				}
				_, err := os.Stat(marker)
				if (err == nil) != update {
					t.Fatalf("cache update=%v err=%v", update, err)
				}
				data := result.Data.(*RepoRmData)
				if !slices.Equal(data.RequestedModules, args) {
					t.Fatalf("requested_modules=%v, want original operands %v", data.RequestedModules, args)
				}
				if len(args) == 0 {
					if data.BackupInfo == nil || len(data.BackupInfo.BackedUpFiles) != len(names) {
						t.Fatalf("backup=%+v", data.BackupInfo)
					}
					if plan.Confirmation != "none" || len(plan.Affects) != len(data.BackupInfo.BackedUpFiles) {
						t.Fatalf("backup plan: %+v", plan)
					}
					for i, src := range data.BackupInfo.BackedUpFiles {
						if plan.Affects[i].Name != src || plan.Affects[i].Detail != backupPathForRepoFile(manager, src) {
							t.Errorf("planned move differs from execution: %+v / %s", plan.Affects[i], src)
						}
					}
					for _, name := range names {
						assertRollbackFixture(t, filepath.Join(manager.BackupDir, name+".repo"), name)
					}
				} else {
					if data.BackupInfo != nil {
						t.Fatal("explicit modules triggered full backup")
					}
					if args[0] == "all" {
						assertRollbackFixture(t, filepath.Join(dir, "custom.repo"), "custom")
					}
					if args[0] == "missing" && (!strings.Contains(result.Message, "absent") || strings.Count(result.Text(), result.Message) != 1) {
						t.Fatalf("idempotent removal claims a file was deleted: %s; %s", result.Message, data.Text())
					}
					if plan.Confirmation != "required" || len(plan.Affects) != len(data.RemovedRepos) {
						t.Fatalf("named removal plan: %+v", plan)
					}
					for i, item := range data.RemovedRepos {
						if plan.Affects[i].Name != item.FilePath {
							t.Errorf("planned %s, executed %s", plan.Affects[i].Name, item.FilePath)
						}
						if _, err := os.Stat(item.FilePath); !os.IsNotExist(err) {
							t.Errorf("not removed: %s", item.FilePath)
						}
					}
				}
			})
		}
	}
}

func TestRmReposEmptyBackupSummary(t *testing.T) {
	manager, _ := setupAddRollbackTest(t)
	old := newRmRepoManager
	t.Cleanup(func() { newRmRepoManager = old })
	newRmRepoManager = func(...string) (*Manager, error) { return manager, nil }
	result := RmRepos(nil, false)
	if !result.Success {
		t.Fatalf("empty backup failed: %+v", result)
	}
	if text := result.Data.(*RepoRmData).Text(); !strings.Contains(text, "No repository files to back up") || strings.Contains(text, "module(s)") {
		t.Fatalf("empty backup described module removal: %s", text)
	}
}

func TestRmReposBackupSurvivesCacheFailure(t *testing.T) {
	manager, dir := setupAddRollbackTest(t)
	old := newRmRepoManager
	t.Cleanup(func() { newRmRepoManager = old })
	newRmRepoManager = func(...string) (*Manager, error) { return manager, nil }
	t.Setenv("PIG_NO_SUDO", "1")
	manager.UpdateCmd = []string{"sh", "-c", "exit 17"}
	writeRollbackFixture(t, filepath.Join(dir, "custom.repo"), "original")
	result := RmRepos(nil, true)
	if result.Success || result.Code != output.CodeRepoCacheUpdateFailed {
		t.Fatalf("cache failure reported success: %+v", result)
	}
	data := result.Data.(*RepoRmData)
	if data.BackupInfo == nil || data.UpdateResult == nil || data.UpdateResult.Success || data.RollbackInfo != nil {
		t.Fatalf("backup/update contract changed: %+v", data)
	}
	assertRollbackFixture(t, filepath.Join(manager.BackupDir, "custom.repo"), "original")
	if _, err := os.Stat(filepath.Join(dir, "custom.repo")); !os.IsNotExist(err) {
		t.Fatalf("completed backup was undone after cache failure: %v", err)
	}
}

func TestRmReposReportsTargetFilesAndWarnsOnRetainedDeb822(t *testing.T) {
	m := setupAPTTrustTest(t, "d13")
	old := newRmRepoManager
	t.Cleanup(func() { newRmRepoManager = old })
	newRmRepoManager = func(...string) (*Manager, error) { return m, nil }
	t.Setenv("PIG_NO_SUDO", "1")

	listFile := filepath.Join(m.RepoDir, "review-team.list")
	sourcesFile := filepath.Join(m.RepoDir, "review-team.sources")
	writeRollbackFixture(t, listFile, "deb [trusted=yes] https://review.example/apt stable main\n")
	writeRollbackFixture(t, sourcesFile, "Types: deb\nURIs: https://review.example/apt\nSuites: stable\nComponents: main\nTrusted: yes\n")

	res := RmRepos([]string{"review-team"}, false)
	if !res.Success {
		t.Fatalf("RmRepos failed: %+v", res)
	}
	data := res.Data.(*RepoRmData)
	if _, err := os.Stat(listFile); !os.IsNotExist(err) {
		t.Fatalf("expected %s removed, err=%v", listFile, err)
	}
	assertRollbackFixture(t, sourcesFile, "Types: deb\nURIs: https://review.example/apt\nSuites: stable\nComponents: main\nTrusted: yes\n")
	if len(data.Warnings) != 1 || !strings.Contains(data.Warnings[0], sourcesFile) {
		t.Fatalf("expected warning naming retained .sources file, got: %+v", data.Warnings)
	}
	text := res.Text()
	if strings.Count(text, res.Message) != 1 {
		t.Fatalf("removal summary repeated: %s", text)
	}
	for _, want := range []string{"Ensured 1 module(s) absent", listFile, sourcesFile} {
		if !strings.Contains(text, want) {
			t.Fatalf("Result.Text() missing %q:\n%s", want, text)
		}
	}
}
