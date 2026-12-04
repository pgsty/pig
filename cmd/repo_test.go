package cmd

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"pig/internal/config"
	"pig/internal/output"
	"pig/internal/utils"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

func TestRepoCreateDocumentsMacOSPrivilegeException(t *testing.T) {
	if got := repoCreateCmd.Annotations["os_user"]; got != "root" {
		t.Fatalf("repo create os_user = %q, want root", got)
	}
	for _, want := range []string{
		"Linux defaults to /www/pigsty and requires sudo/root",
		"macOS defaults to the current directory and runs as the current user",
	} {
		if !strings.Contains(repoCreateCmd.Example, want) {
			t.Fatalf("repo create example does not document %q:\n%s", want, repoCreateCmd.Example)
		}
	}
}

func TestRepoCacheExamplesDoNotAdvertiseUnknownForceFlag(t *testing.T) {
	if strings.Contains(repoCacheCmd.Example, " -f") && repoCacheCmd.Flags().ShorthandLookup("f") == nil {
		t.Fatalf("repo cache examples advertise an undeclared -f flag:\n%s", repoCacheCmd.Example)
	}
}

func TestRepoOfflinePackageFlagsUsePigstyDefault(t *testing.T) {
	for _, command := range []*cobra.Command{repoBootCmd, repoCacheCmd} {
		flag := command.Flags().Lookup("path")
		if flag == nil {
			t.Fatalf("%s missing --path flag", command.CommandPath())
		}
		if flag.DefValue != config.DefaultOfflinePackagePath {
			t.Fatalf("%s --path default = %q, want %q", command.CommandPath(), flag.DefValue, config.DefaultOfflinePackagePath)
		}
	}
}

func TestRepoAdminIPFlags(t *testing.T) {
	for _, command := range []*cobra.Command{repoAddCmd, repoSetCmd} {
		flag := command.Flags().ShorthandLookup("I")
		if flag == nil || flag.Name != "admin-ip" || flag.DefValue != "127.0.0.1" {
			t.Fatalf("%s: unexpected -I flag: %v", command.CommandPath(), flag)
		}
	}
}

func TestRepoBootDistinguishesExplicitDefaultPath(t *testing.T) {
	origRun, origPkg := repoBootWithResult, repoBootPkg
	flag := repoBootCmd.Flags().Lookup("path")
	origChanged := flag.Changed
	t.Cleanup(func() {
		repoBootWithResult, repoBootPkg = origRun, origPkg
		flag.Changed = origChanged
	})
	for _, tc := range []struct {
		name        string
		changed     bool
		value, want string
		invalid     bool
	}{
		{name: "automatic", value: config.DefaultOfflinePackagePath},
		{name: "explicit default", changed: true, value: config.DefaultOfflinePackagePath, want: config.DefaultOfflinePackagePath},
		{name: "explicit custom", changed: true, value: "/mnt/pkg.tgz", want: "/mnt/pkg.tgz"},
		{name: "explicit empty", changed: true, invalid: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			called := false
			repoBootWithResult = func(path, dir string) *output.Result {
				called = true
				if tc.invalid || path != tc.want || dir != repoBootDir {
					t.Fatalf("boot received path=%q dir=%q", path, dir)
				}
				return output.OK("selected input", nil)
			}
			repoBootPkg, flag.Changed = tc.value, tc.changed
			err := repoBootCmd.RunE(repoBootCmd, nil)
			if (err != nil) != tc.invalid || called == tc.invalid {
				t.Fatalf("error=%v called=%v", err, called)
			}
		})
	}
}

func TestRepoSetDoesNotMutateGlobalFlags(t *testing.T) {
	origType := config.OSType
	origVendor := config.OSVendor
	origVersion := config.OSVersionFull
	origRemove := repoAddRemove
	origUpdate := repoAddUpdate
	defer func() {
		config.OSType = origType
		config.OSVendor = origVendor
		config.OSVersionFull = origVersion
		repoAddRemove = origRemove
		repoAddUpdate = origUpdate
	}()

	config.OSType = config.DistroMAC
	config.OSVendor = "macOS"
	config.OSVersionFull = "14.0"
	repoAddRemove = false
	repoAddUpdate = false

	err := repoSetCmd.RunE(repoSetCmd, []string{"all"})
	if err == nil {
		t.Fatal("expected repo set to fail on unsupported platforms")
	}
	var exitErr *utils.ExitCodeError
	if !errors.As(err, &exitErr) {
		t.Fatalf("expected ExitCodeError, got %T: %v", err, err)
	}
	if repoAddRemove {
		t.Fatal("repo set should not mutate repo add --remove")
	}
	if repoAddUpdate {
		t.Fatal("repo set should not mutate repo add --update")
	}
}

func TestMirrorFlagVisibleOnRepoAndBuildRepo(t *testing.T) {
	for _, cmd := range []*cobra.Command{repoAddCmd, repoSetCmd, buildRepoCmd} {
		flag := cmd.Flags().Lookup("mirror")
		if flag == nil {
			t.Fatalf("%s missing --mirror flag", cmd.CommandPath())
		}
		if flag.Shorthand != "m" {
			t.Fatalf("%s --mirror shorthand = %q, want m", cmd.CommandPath(), flag.Shorthand)
		}
		if flag.Hidden {
			t.Fatalf("%s --mirror should be visible", cmd.CommandPath())
		}
		if oldFlag := cmd.Flags().Lookup("pgdg-proxy"); oldFlag != nil {
			t.Fatalf("%s should not keep old --pgdg-proxy flag", cmd.CommandPath())
		}
	}
}

func TestSiblingFlagStateIsIsolated(t *testing.T) {
	tests := []struct {
		name     string
		flagName string
		commands []*cobra.Command
		values   []string
	}{
		{name: "repo region", flagName: "region", commands: []*cobra.Command{repoAddCmd, repoSetCmd}, values: []string{"cn", "us"}},
		{name: "repo admin IP", flagName: "admin-ip", commands: []*cobra.Command{repoAddCmd, repoSetCmd}, values: []string{"192.0.2.1", "192.0.2.2"}},
		{name: "repo mirror", flagName: "mirror", commands: []*cobra.Command{repoAddCmd, repoSetCmd, buildRepoCmd}, values: []string{"true", "false", "true"}},
		{name: "repo update", flagName: "update", commands: []*cobra.Command{repoAddCmd, repoRmCmd}, values: []string{"true", "false"}},
		{name: "build mirror", flagName: "mirror", commands: []*cobra.Command{buildSpecCmd, buildGetCmd, buildPkgCmd}, values: []string{"true", "false", "true"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			flags := make([]*pflag.Flag, len(tt.commands))
			expected := make([]string, len(tt.commands))
			for i, command := range tt.commands {
				flag := command.Flags().Lookup(tt.flagName)
				if flag == nil {
					t.Fatalf("%s missing --%s flag", command.CommandPath(), tt.flagName)
				}
				flags[i] = flag
				expected[i] = flag.DefValue
				oldValue, oldChanged := flag.Value.String(), flag.Changed
				t.Cleanup(func() {
					if err := flag.Value.Set(oldValue); err != nil {
						t.Errorf("restore %s --%s: %v", command.CommandPath(), tt.flagName, err)
					}
					flag.Changed = oldChanged
				})
				if err := flag.Value.Set(flag.DefValue); err != nil {
					t.Fatalf("reset %s --%s: %v", command.CommandPath(), tt.flagName, err)
				}
				flag.Changed = false
			}

			for i, command := range tt.commands {
				if err := command.Flags().Set(tt.flagName, tt.values[i]); err != nil {
					t.Fatalf("set %s --%s: %v", command.CommandPath(), tt.flagName, err)
				}
				expected[i] = tt.values[i]
				for j, flag := range flags {
					if got := flag.Value.String(); got != expected[j] {
						t.Fatalf("after %s --%s=%s, sibling %s value = %s, want %s", command.CommandPath(), tt.flagName, tt.values[i], tt.commands[j].CommandPath(), got, expected[j])
					}
				}
			}
		})
	}
}

func TestRepoRmRejectsEmptyAndUnsafeOperands(t *testing.T) {
	for _, args := range [][]string{{""}, {" "}, {","}, {"node,"}, {",node"}, {"node,,infra"}, {"node", "../evil"}} {
		if err := repoRmCmd.ValidateArgs(args); err == nil {
			t.Errorf("accepted invalid operands %q", args)
		}
	}
	for _, args := range [][]string{nil, {"all"}, {"node, infra"}, {"custom.repo"}} {
		if err := repoRmCmd.ValidateArgs(args); err != nil {
			t.Errorf("rejected valid operands %q: %v", args, err)
		}
	}
}

func TestNamedRepoRmConfirmationKeepsUpdateAndOperands(t *testing.T) {
	saveCmdConfigState(t)
	yes, plan, update := repoRmYes, repoRmPlan, repoRmUpdate
	t.Cleanup(func() { repoRmYes, repoRmPlan, repoRmUpdate = yes, plan, update })
	repoRmYes, repoRmPlan, repoRmUpdate = false, false, true
	config.OutputFormat, config.OSType = config.OUTPUT_JSON, "test"
	if !commandAvoidsPersistentConfig(repoRmCmd) {
		t.Fatal("confirmation must not create a config file")
	}
	for _, module := range []string{"all", "-testing", "node, infra"} {
		var runErr error
		raw := captureStdout(t, func() { runErr = repoRmCmd.RunE(repoRmCmd, []string{module}) })
		var result output.Result
		if err := json.Unmarshal([]byte(raw), &result); err != nil {
			t.Fatal(err)
		}
		if utils.ExitCode(runErr) != 7 || result.Code != output.CodeRepoConfirmationRequired || len(result.NextActions) != 2 {
			t.Fatalf("confirmation for %q: err=%v result=%+v", module, runErr, result)
		}
		for i, flag := range []string{"--yes", "--plan"} {
			want := "pig repo rm " + flag + " --update -- " + utils.ShellQuoteArg(module)
			if result.NextActions[i].Command != want {
				t.Errorf("action %d = %q, want %q", i, result.NextActions[i].Command, want)
			}
		}
	}
}
