package ext

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"pig/internal/config"
	"pig/internal/output"
)

func TestFixedKernelTargetWithActivePostgres(t *testing.T) {
	t.Cleanup(withResolveAliasTestEnv(t, config.DistroDEB, "13", "d13", "amd64", loadEmbeddedCatalogForTest(t)))
	oldActive, oldPG, oldInstalls, oldPaths, oldInited, oldSearch := Active, Postgres, Installs, PathMap, Inited, PostgresDEBSearchPath
	t.Cleanup(func() {
		Active, Postgres, Installs, PathMap, Inited, PostgresDEBSearchPath = oldActive, oldPG, oldInstalls, oldPaths, oldInited, oldSearch
	})
	PostgresDEBSearchPath = nil
	bin := t.TempDir()
	t.Setenv("PATH", bin)
	t.Setenv("PIG_NO_SUDO", "1")
	if err := os.Mkdir(filepath.Join(bin, "extension"), 0700); err != nil {
		t.Fatal(err)
	}
	writeTool := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+body+"\n"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	probe := func(opts MajorProbeOptions, names []string, want int) {
		t.Helper()
		got, err := opts.ProbePackageVersion(names)
		if err != nil || got != want {
			t.Fatalf("%+v %v => %d, %v want %d", opts, names, got, err, want)
		}
	}
	for _, active := range []int{0, 19, 18} {
		if active != 0 {
			writeTool("pg_config", fmt.Sprintf(`printf 'VERSION = PostgreSQL %d.7\nPKGLIBDIR = %%s\nSHAREDIR = %%s\n' "$PATH" "$PATH"`, active))
		}
		for _, names := range [][]string{{"mimus"}, {"mimus-extra"}, {"mimus-19-vector"}, {"mimus=1.0"}, {"mimus", "mimus-extra", "mimus-19-vector"}, {"openhalo"}, {"openhalo", "mimus"}} {
			probe(MajorProbeOptions{}, names, 19)
			if _, err := (MajorProbeOptions{Version: 18}).ProbePackageVersion(names); err == nil {
				t.Fatalf("explicit PG18 accepted for %v", names)
			}
		}
		mixed := 19
		if active == 18 {
			mixed = 18
		}
		probe(MajorProbeOptions{}, []string{"mimus", "vector"}, mixed)
	}
	if _, err := (MajorProbeOptions{PGConfig: filepath.Join(bin, "pg_config")}).ProbePackageVersion([]string{"mimus"}); err == nil {
		t.Fatal("explicit PG18 pg_config accepted")
	}
	probe(MajorProbeOptions{Version: 19}, []string{"mimus"}, 19)
	probe(MajorProbeOptions{}, []string{"mimus-19-unknown"}, 18)

	marker := filepath.Join(bin, "args")
	t.Setenv("PIG_TEST_APT_ARGS", marker)
	writeTool("apt-get", `printf '%s\n' "$@" > "$PIG_TEST_APT_ARGS"`)
	writeTool("apt-cache", "exit 0")
	for _, tc := range []struct {
		names string
		want  []string
		major int
	}{
		{"mimus", []string{"mimus-19", "mimus-19-contrib"}, 19},
		{"mimus-extra", mimusRuntimePackages[2:], 19},
		{"mimus-19-vector", []string{"mimus-19-vector"}, 19},
		{"mimus vector", []string{"mimus-19", "mimus-19-contrib", "postgresql-18-pgvector"}, 18},
	} {
		names := strings.Fields(tc.names)
		plan, err := BuildRmPlan(18, names, PackagePlanOptions{})
		if err != nil || plan.Command != fmt.Sprintf("pig ext rm -v %d %s", tc.major, tc.names) {
			t.Fatalf("removal plan: %+v, %v", plan, err)
		}
		if tc.major == 19 {
			probe(MajorProbeOptions{Version: tc.major}, names, tc.major)
		} else if !strings.Contains(strings.Join(plan.Risks, " "), "cannot be replayed") ||
			len(plan.NextActions) != 2 || plan.NextActions[0].Command != "pig ext rm --plan -v 19 mimus" ||
			plan.NextActions[1].Command != "pig ext rm --plan -v 18 vector" {
			t.Fatalf("mixed target lacks safe previews: %+v", plan)
		}
		for _, op := range []struct {
			verb string
			run  func() *output.Result
		}{
			{"install", func() *output.Result { return AddExtensions(18, names, true) }},
			{"remove", func() *output.Result { return RmExtensions(18, names, true) }},
			{"install --only-upgrade", func() *output.Result { return UpgradeExtensions(18, names, true) }},
			{"download", func() *output.Result { return ImportExtensionsResult(18, names, t.TempDir()) }},
		} {
			t.Run(op.verb+"/"+tc.names, func(t *testing.T) {
				result := op.run()
				if !result.Success {
					t.Fatalf("failed operation: %+v", result)
				}
				var data struct {
					Major    int      `json:"pg_version"`
					Packages []string `json:"packages"`
				}
				raw, err := json.Marshal(result.Data)
				if err != nil || json.Unmarshal(raw, &data) != nil || data.Major != tc.major || !slices.Equal(data.Packages, tc.want) {
					t.Fatalf("unexpected result: %s, %v", raw, err)
				}
				title := result.Data.(interface{ Text() string }).Text()
				if !strings.Contains(title, fmt.Sprintf("for PostgreSQL %d:", tc.major)) {
					t.Fatalf("wrong text: %s", title)
				}
				args, err := os.ReadFile(marker)
				want := strings.Fields(op.verb)
				if op.verb != "download" {
					want = append(want, "-y")
				}
				if err != nil || !slices.Equal(strings.Fields(string(args)), append(want, tc.want...)) {
					t.Fatalf("unexpected apt args: %q, %v", args, err)
				}
				if err := os.Remove(marker); err != nil {
					t.Fatal(err)
				}
			})
		}
	}
}
