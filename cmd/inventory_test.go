package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	inventorycli "pig/cli/inventory"
	"pig/internal/config"
	"pig/internal/output"

	"github.com/spf13/cobra"
)

func TestInventorySummaryModulesCLI(t *testing.T) {
	dir := t.TempDir()
	projectFile(t, dir, "pigsty.yml", `all:
  vars:
    juice_instances:
      home: {path: /home, port: 9567, meta: 'postgres://PRIVATE_SENTINEL'}
  children:
    infra: {hosts: {192.0.2.1: {infra_seq: 1, repo_enabled: false}}}
    db:
      vars: {pg_cluster: pg-sales, pg_role: replica}
      hosts:
        192.0.2.1: {pg_seq: 1, pg_role: primary, pg_admin_password: PRIVATE_SENTINEL}
        192.0.2.2: {pg_seq: 2, pg_weight: 20, pg_offline_query: true, note: PRIVATE_SENTINEL}
    other:
      hosts: {192.0.2.3: {pg_cluster: pg-sales, pg_seq: 3, pg_role: standby}}
    cache:
      vars: {redis_cluster: redis-ms}
      hosts:
        192.0.2.2:
          redis_node: 4
          redis_instances: {6379: {}, 6380: {replica_of: '192.0.2.2 6379', password: PRIVATE_SENTINEL}}
    platform:
      hosts:
        192.0.2.1: {vault_seq: 1, kafka_cluster: kf_main, kafka_seq: 2, kafka_role: broker}
        192.0.2.2: {mysql_cluster: my-data, mysql_seq: 3, node_cluster: storage}
        192.0.2.3: {juice_instances: {archive: {path: /archive, meta: PRIVATE_SENTINEL}}}
`, 0600)
	for _, pair := range [][2]string{{"st", "status"}, {"su", "summary"}, {"ls", "list"}} {
		short := projectCLI(t, dir, 0, "inv", pair[0], "-i", "pigsty.yml")
		long := projectCLI(t, dir, 0, "inventory", pair[1], "-i", "pigsty.yml")
		if short != long {
			t.Fatalf("alias %s differs from %s", pair[0], pair[1])
		}
	}
	table := strings.Join(strings.Fields(projectCLI(t, dir, 0, "inv", "su", "-i", "pigsty.yml")), " ")
	for _, row := range []string{
		"│ NODE PGSQL INFRA ETCD MINIO VAULT REDIS KAFKA MYSQL JUICE │",
		"│ 192.0.2.1 pg-sales-1 (primary) infra-1 - - vault-1 - kf_main-2 - home │",
		"│ 192.0.2.2 pg-sales-2 (replica) - - - - redis-ms-4 - my-data-3 home │",
		"│ 192.0.2.3 pg-sales-3 (standby) - - - - - - - archive │",
	} {
		if !strings.Contains(table, row) {
			t.Errorf("missing %q in %s", row, table)
		}
	}
	for _, tc := range []struct{ module, count, field string }{
		{"Node", "2 clusters · 3 instances", "storage · 1 instance"},
		{"pGsQl", "1 cluster · 3 instances", "pg_offline_query=true"},
		{"INFRA", "1 cluster · 1 instance", "repo_enabled=false"},
		{"etcd", "0 clusters · 0 instances", "ETCD"},
		{"MinIO", "0 clusters · 0 instances", "MINIO"},
		{"Vault", "1 cluster · 1 instance", "vault-1"},
		{"REDIS", "1 cluster · 2 instances", "redis-ms-4-6380"},
		{"Kafka", "1 cluster · 1 instance", "kafka_role=broker"},
		{"mySQL", "1 cluster · 1 instance", "my-data-3"},
		{"JUICE", "2 clusters · 3 instances", "path=/archive"},
	} {
		s := projectCLI(t, dir, 0, "inv", "su", tc.module, "-i", "pigsty.yml")
		if !strings.Contains(s, tc.count) || !strings.Contains(s, tc.field) || strings.Contains(s, "\x1b") {
			t.Errorf("module %s: %s", tc.module, s)
		}
	}
	for _, args := range [][]string{{""}, {"PRIVATE_SENTINEL"}, {"node", "pgsql"}} {
		out := projectCLI(t, dir, 2, append([]string{"-o", "json", "inv", "su", "-i", "missing.yml"}, args...)...)
		if !strings.Contains(out, "summary [MODULE]") {
			t.Fatal(out)
		}
	}
}

func TestInventorySummaryModuleOutput(t *testing.T) {
	dir := t.TempDir()
	projectFile(t, dir, "db.yml", `all:
  children:
    db:
      vars: {pg_cluster: pg-internal}
      hosts: {192.0.2.1: {pg_seq: 6, pg_role: primary, pg_weight: 87, custom: PRIVATE_SENTINEL}}
    empty: {vars: {pg_cluster: pg-unused}, hosts: {}}
`, 0600)
	for _, format := range []string{"json", "json-pretty", "yaml"} {
		out := projectCLI(t, dir, 0, "-o", format, "inv", "su", "PGSQL", "-i", "db.yml")
		if !strings.Contains(out, "pig.inventory.module/v1") || !strings.Contains(out, "pg_weight") ||
			strings.Contains(out, "pg-internal") || strings.Contains(out, "pg-unused") || strings.Contains(out, "pg_weight=") || strings.Contains(out, "\x1b") {
			t.Fatal(out)
		}
		if format == "yaml" {
			continue
		}
		var r struct {
			Data struct {
				Module   string
				Clusters []struct {
					Instances []json.RawMessage
				}
				ClusterCount  int `json:"cluster_count"`
				InstanceCount int `json:"instance_count"`
			}
		}
		if err := json.Unmarshal([]byte(out), &r); err != nil || r.Data.Module != "pgsql" || r.Data.ClusterCount != 2 || r.Data.InstanceCount != 1 ||
			len(r.Data.Clusters) != 2 || len(r.Data.Clusters[0].Instances) != 1 || len(r.Data.Clusters[1].Instances) != 0 {
			t.Fatal(out)
		}
	}
}

func TestInventoryRootCommandTree(t *testing.T) {
	for _, test := range []struct {
		args []string
		want *cobra.Command
	}{
		{[]string{"inventory"}, inventoryCmd},
		{[]string{"inv"}, inventoryCmd},
		{[]string{"inventory", "status"}, inventoryStatusCmd},
		{[]string{"inv", "st"}, inventoryStatusCmd},
		{[]string{"inventory", "summary"}, inventorySummaryCmd},
		{[]string{"inv", "su"}, inventorySummaryCmd},
		{[]string{"inventory", "list"}, inventoryListCmd},
		{[]string{"inv", "ls"}, inventoryListCmd},
		{[]string{"inventory", "show"}, inventoryShowCmd},
		{[]string{"inventory", "edit"}, inventoryEditCmd},
		{[]string{"inv", "e"}, inventoryEditCmd},
		{[]string{"inventory", "validate"}, inventoryValidateCmd},
		{[]string{"inv", "v"}, inventoryValidateCmd},
		{[]string{"inventory", "check"}, inventoryCheckCmd},
		{[]string{"inv", "ck"}, inventoryCheckCmd},
		{[]string{"inventory", "diff"}, inventoryDiffCmd},
		{[]string{"inventory", "cmdb"}, inventoryCMDBCmd},
		{[]string{"inv", "cmdb", "check"}, inventoryCMDBCheckCmd},
		{[]string{"inv", "cmdb", "init"}, inventoryCMDBInitCmd},
		{[]string{"inv", "cmdb", "load"}, inventoryCMDBLoadCmd},
		{[]string{"inv", "cmdb", "dump"}, inventoryCMDBDumpCmd},
		{[]string{"inv", "cmdb", "enable"}, inventoryCMDBEnableCmd},
		{[]string{"inv", "cmdb", "disable"}, inventoryCMDBDisableCmd},
		{[]string{"i"}, installCmd},
	} {
		found, _, err := rootCmd.Find(test.args)
		if err != nil || found != test.want {
			t.Fatalf("Find(%v) = %v, %v; want %v", test.args, found, err, test.want)
		}
	}
	if inventoryCmd.GroupID != "pigsty" {
		t.Fatalf("inventory GroupID = %q, want pigsty", inventoryCmd.GroupID)
	}
	if inventoryCmd.Run != nil || inventoryCmd.RunE == nil {
		t.Fatal("bare inventory must use the help-only handler")
	}
	if err := inventoryCmd.ValidateArgs([]string{"unknown"}); err == nil {
		t.Fatal("inventory accepted an unknown positional command")
	}
	for _, flag := range []string{"strict", "ansible", "timeout"} {
		if inventoryValidateCmd.Flags().Lookup(flag) == nil {
			t.Fatalf("inventory validate missing --%s", flag)
		}
	}
	if inventoryListCmd.Flags().Lookup("depth") == nil || inventoryEditCmd.Flags().Lookup("from") == nil {
		t.Fatal("inventory list/edit usability flags are missing")
	}
}

func TestInventoryCheckFlagsAndOptionMapping(t *testing.T) {
	for _, flag := range []string{"profile", "sudo", "port", "user"} {
		if inventoryCheckCmd.Flags().Lookup(flag) == nil {
			t.Fatalf("pig inventory check is missing --%s", flag)
		}
	}
	if shorthand := inventoryCheckCmd.Flags().Lookup("profile").Shorthand; shorthand != "p" {
		t.Fatalf("--profile shorthand = %q, want p", shorthand)
	}

	originalExec := inventoryCheckExec
	originalPath, originalHome := config.PigstyConfig, config.PigstyHome
	originalFormat := config.OutputFormat
	originalProfiles := append([]string(nil), inventoryCheckProfiles...)
	originalSudo, originalPort, originalUser := inventoryCheckSudo, inventoryCheckPort, inventoryCheckUser
	defer func() {
		inventoryCheckExec = originalExec
		config.PigstyConfig, config.PigstyHome = originalPath, originalHome
		config.OutputFormat = originalFormat
		inventoryCheckProfiles = originalProfiles
		inventoryCheckSudo, inventoryCheckPort, inventoryCheckUser = originalSudo, originalPort, originalUser
	}()

	config.PigstyConfig, config.PigstyHome = "/tmp/active.yml", "/tmp/pigsty"
	config.OutputFormat = config.OUTPUT_TEXT
	inventoryCheckProfiles = []string{"ansible", "ssh"}
	inventoryCheckSudo, inventoryCheckPort, inventoryCheckUser = true, 2222, "admin"
	var got inventorycli.CheckOptions
	inventoryCheckExec = func(opts inventorycli.CheckOptions) *output.Result {
		got = opts
		return output.OK("checked", &inventorycli.CheckData{Kind: inventorycli.CheckKind, Ready: true})
	}
	_ = captureStdout(t, func() {
		if err := inventoryCheckCmd.RunE(inventoryCheckCmd, nil); err != nil {
			t.Fatal(err)
		}
	})
	if got.Path != config.PigstyConfig || got.Home != config.PigstyHome || strings.Join(got.Profiles, ",") != "ansible,ssh" || !got.Sudo || got.Port != 2222 || got.User != "admin" {
		t.Fatalf("Check options = %+v", got)
	}
}

func TestV160InventoryCompatibilityFixture(t *testing.T) {
	body, err := os.ReadFile(filepath.Join("testdata", "v1.6.0-inventory-surface.txt"))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{}
	for _, line := range strings.Split(string(body), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		state, command, ok := strings.Cut(line, " ")
		if !ok || state != "present" && state != "absent" {
			t.Fatalf("invalid compatibility fixture line %q", line)
		}
		want[command] = state == "present"
	}
	for command, present := range want {
		if command == "pig sty edit" || command == "pig sty validate" {
			present = false
		}
		args := strings.Fields(strings.TrimPrefix(command, "pig "))
		found, remaining, findErr := rootCmd.Find(args)
		registered := findErr == nil && found != nil && len(remaining) == 0 && found.CommandPath() == command
		if !present && command == "pig inventory" {
			if !registered {
				t.Fatalf("canonical root Inventory introduced after v1.6.0 is not registered: found=%v remaining=%v err=%v", found, remaining, findErr)
			}
			continue
		}
		if registered != present {
			t.Fatalf("v1.6.0 compatibility %q registered=%v, want %v (found=%v remaining=%v err=%v)", command, registered, present, found, remaining, findErr)
		}
	}
}

func TestInventoryCMDBCommandOptions(t *testing.T) {
	for _, command := range []*cobra.Command{inventoryCMDBCheckCmd, inventoryCMDBInitCmd, inventoryCMDBLoadCmd, inventoryCMDBDumpCmd, inventoryCMDBEnableCmd} {
		if command.Flags().Lookup("database") == nil {
			t.Fatalf("%s missing --database", command.CommandPath())
		}
		if command.Flags().Lookup("data") != nil {
			t.Fatalf("%s retains unreleased --data", command.CommandPath())
		}
	}
	if inventoryCMDBInitCmd.Flags().Lookup("database").Shorthand != "d" {
		t.Fatal("inventory cmdb --database must use -d")
	}
	if inventoryCMDBDisableCmd.Flags().Lookup("database") != nil {
		t.Fatal("inventory cmdb disable must not expose an unused database flag")
	}
	if inventoryCMDBInitCmd.Flags().Lookup("yes") == nil {
		t.Fatal("inventory cmdb init missing --yes")
	}
	for _, item := range []struct {
		command *cobra.Command
		flags   []string
	}{
		{inventoryCMDBInitCmd, []string{"plan", "yes"}},
		{inventoryCMDBLoadCmd, []string{"plan", "yes", "strict"}},
		{inventoryCMDBDumpCmd, []string{"force"}},
		{inventoryCMDBEnableCmd, []string{"plan"}},
		{inventoryCMDBDisableCmd, []string{"plan"}},
	} {
		for _, name := range item.flags {
			if item.command.Flags().Lookup(name) == nil {
				t.Fatalf("%s missing --%s", item.command.CommandPath(), name)
			}
		}
	}
	if inventoryCMDBInitCmd.Flags().Lookup("yes").Shorthand != "y" || inventoryCMDBLoadCmd.Flags().Lookup("yes").Shorthand != "y" ||
		inventoryCMDBDumpCmd.Flags().Lookup("force").Shorthand != "f" {
		t.Fatal("CMDB confirmation/overwrite shorthands differ from the contract")
	}
	if inventoryCMDBCmd.Commands()[0].Parent() != inventoryCMDBCmd {
		t.Fatal("CMDB subcommands are not attached")
	}
}

func TestInventoryCMDBHelpExposesExperimentalSafetyBoundary(t *testing.T) {
	help := strings.Join(strings.Fields(strings.ToLower(inventoryCMDBCmd.Short+"\n"+inventoryCMDBCmd.Long)), " ")
	for _, want := range []string{"experimental", "may replace", "does not take a backup"} {
		if !strings.Contains(help, want) {
			t.Fatalf("inventory cmdb help does not disclose %q", want)
		}
	}
	if inventoryCMDBCmd.Annotations["maturity"] != "experimental" {
		t.Fatalf("inventory cmdb maturity = %q, want experimental", inventoryCMDBCmd.Annotations["maturity"])
	}
}

func TestInventoryCMDBCommandsDelegate(t *testing.T) {
	originalCheck := inventoryCMDBCheckExec
	originalInit, originalLoad := inventoryCMDBInitExec, inventoryCMDBLoadExec
	originalDump := inventoryCMDBDumpExec
	originalEnable, originalDisable := inventoryCMDBEnableExec, inventoryCMDBDisableExec
	originalHome, originalConfig, originalSource := config.PigstyHome, config.PigstyConfig, config.PigstyInventorySource
	originalOSCode, originalOSArch := config.OSCode, config.OSArch
	originalDatabase, originalYes := inventoryCMDBDatabase, inventoryCMDBInitYes
	defer func() {
		inventoryCMDBCheckExec = originalCheck
		inventoryCMDBInitExec, inventoryCMDBLoadExec = originalInit, originalLoad
		inventoryCMDBDumpExec = originalDump
		inventoryCMDBEnableExec, inventoryCMDBDisableExec = originalEnable, originalDisable
		config.PigstyHome, config.PigstyConfig, config.PigstyInventorySource = originalHome, originalConfig, originalSource
		config.OSCode, config.OSArch = originalOSCode, originalOSArch
		inventoryCMDBDatabase, inventoryCMDBInitYes = originalDatabase, originalYes
		inventoryCMDBDumpCmd.SetOut(nil)
	}()
	config.PigstyHome, config.PigstyConfig = "/tmp/pigsty", "/tmp/pigsty/pigsty.yml"
	config.PigstyInventorySource = config.InventorySourceDescriptor{Type: config.InventorySourceStaticYAML, Path: config.PigstyConfig}
	config.OSCode, config.OSArch = "el9", "amd64"
	inventoryCMDBDatabase, inventoryCMDBInitYes = "meta-test", true

	var checked inventorycli.InventoryCMDBOptions
	inventoryCMDBCheckExec = func(_ context.Context, options inventorycli.InventoryCMDBOptions) *output.Result {
		checked = options
		return output.OK("checked", nil)
	}
	_ = captureStdout(t, func() {
		if err := inventoryCMDBCheckCmd.RunE(inventoryCMDBCheckCmd, []string{"/tmp/check.yml"}); err != nil {
			t.Fatal(err)
		}
	})
	if !checked.ExplicitPath || checked.Path != "/tmp/check.yml" || checked.Database != "meta-test" {
		t.Fatalf("check options = %+v", checked)
	}

	var initialized inventorycli.InventoryCMDBOptions
	inventoryCMDBInitExec = func(_ context.Context, options inventorycli.InventoryCMDBOptions) *output.Result {
		initialized = options
		return output.OK("initialized", nil)
	}
	_ = captureStdout(t, func() {
		if err := inventoryCMDBInitCmd.RunE(inventoryCMDBInitCmd, nil); err != nil {
			t.Fatal(err)
		}
	})
	if initialized.Home != config.PigstyHome || initialized.Database != "meta-test" || !initialized.Yes {
		t.Fatalf("init options = %+v", initialized)
	}

	var loaded inventorycli.InventoryCMDBOptions
	inventoryCMDBLoadExec = func(_ context.Context, options inventorycli.InventoryCMDBOptions) *output.Result {
		loaded = options
		return output.OK("loaded", nil)
	}
	_ = captureStdout(t, func() {
		if err := inventoryCMDBLoadCmd.RunE(inventoryCMDBLoadCmd, []string{"/tmp/explicit.yml"}); err != nil {
			t.Fatal(err)
		}
	})
	if loaded.Path != "/tmp/explicit.yml" || !loaded.ExplicitPath || loaded.OSCode != "el9" || loaded.OSArch != "amd64" ||
		loaded.Source.Type != config.InventorySourceStaticYAML {
		t.Fatalf("load options = %+v", loaded)
	}

	inventoryCMDBDumpExec = func(_ context.Context, options inventorycli.InventoryCMDBOptions) ([]byte, *output.Result) {
		if options.Path != "" || options.Database != "meta-test" {
			t.Fatalf("dump options = %+v", options)
		}
		return []byte("all: {}\n"), output.OK("dumped", nil)
	}
	var dump bytes.Buffer
	inventoryCMDBDumpCmd.SetOut(&dump)
	if err := inventoryCMDBDumpCmd.RunE(inventoryCMDBDumpCmd, nil); err != nil {
		t.Fatal(err)
	}
	if dump.String() != "all: {}\n" {
		t.Fatalf("dump stdout = %q", dump.String())
	}

	var enabled, disabled inventorycli.InventoryCMDBOptions
	inventoryCMDBEnableExec = func(_ context.Context, options inventorycli.InventoryCMDBOptions) *output.Result {
		enabled = options
		return output.OK("enabled", nil)
	}
	inventoryCMDBDisableExec = func(options inventorycli.InventoryCMDBOptions) *output.Result {
		disabled = options
		return output.OK("disabled", nil)
	}
	_ = captureStdout(t, func() {
		if err := inventoryCMDBEnableCmd.RunE(inventoryCMDBEnableCmd, nil); err != nil {
			t.Fatal(err)
		}
		if err := inventoryCMDBDisableCmd.RunE(inventoryCMDBDisableCmd, nil); err != nil {
			t.Fatal(err)
		}
	})
	if enabled.Home != config.PigstyHome || disabled.Home != config.PigstyHome {
		t.Fatalf("source options: enabled=%+v disabled=%+v", enabled, disabled)
	}
}

func TestInventoryCMDBLoadConfirmationIsTTYOnlyAndRechecksPlan(t *testing.T) {
	originalExec := inventoryCMDBLoadExec
	originalTerminal := inventoryCMDBTextInputIsTerminal
	originalConfirm := highRiskTextConfirm
	originalFormat := config.OutputFormat
	defer func() {
		inventoryCMDBLoadExec = originalExec
		inventoryCMDBTextInputIsTerminal = originalTerminal
		highRiskTextConfirm = originalConfirm
		config.OutputFormat = originalFormat
	}()
	config.OutputFormat = config.OUTPUT_TEXT
	inventoryCMDBTextInputIsTerminal = func() bool { return true }
	confirmed := 0
	highRiskTextConfirm = func(warning, action string) error {
		confirmed++
		if !strings.Contains(warning, "five") || action != "pig inventory cmdb load --yes" {
			t.Fatalf("confirmation = %q / %q", warning, action)
		}
		return nil
	}
	calls := 0
	plan := &inventorycli.InventoryCMDBData{
		Operation: "load", SourceRevision: "sha256:source", TargetDigest: "sha256:target", DatabaseTargetDigest: "sha256:database",
	}
	expectedDigest := plan.ConfirmationDigest()
	inventoryCMDBLoadExec = func(_ context.Context, options inventorycli.InventoryCMDBOptions) *output.Result {
		calls++
		if !options.Yes {
			return output.Fail(output.CodeInventoryCMDBConfirmationRequired, "confirmation required").WithData(plan)
		}
		if options.ExpectedPlanDigest != expectedDigest {
			t.Fatalf("confirmation did not pin the displayed load plan: %+v", options)
		}
		return output.OK("loaded", nil)
	}
	_ = captureStdout(t, func() {
		if err := runInventoryCMDBConfirmed(inventoryCMDBLoadCmd, inventorycli.InventoryCMDBOptions{}, inventoryCMDBLoadExec,
			"This replaces all five Pigsty CMDB declaration tables.", "pig inventory cmdb load --yes"); err != nil {
			t.Fatal(err)
		}
	})
	if calls != 2 || confirmed != 1 {
		t.Fatalf("interactive calls=%d confirmations=%d", calls, confirmed)
	}

	config.OutputFormat = config.OUTPUT_JSON
	calls, confirmed = 0, 0
	_ = captureStdout(t, func() {
		if err := runInventoryCMDBConfirmed(inventoryCMDBLoadCmd, inventorycli.InventoryCMDBOptions{}, inventoryCMDBLoadExec,
			"This replaces all five Pigsty CMDB declaration tables.", "pig inventory cmdb load --yes"); err == nil {
			t.Fatal("structured changed load executed without --yes")
		}
	})
	if calls != 1 || confirmed != 0 {
		t.Fatalf("structured calls=%d confirmations=%d", calls, confirmed)
	}

	config.OutputFormat = config.OUTPUT_TEXT
	calls, confirmed = 0, 0
	_ = captureStdout(t, func() {
		if err := runInventoryCMDBConfirmed(inventoryCMDBLoadCmd, inventorycli.InventoryCMDBOptions{Plan: true}, inventoryCMDBLoadExec,
			"This replaces all five Pigsty CMDB declaration tables.", "pig inventory cmdb load --yes"); err == nil {
			t.Fatal("synthetic confirmation failure in plan mode should remain a failure")
		}
	})
	if calls != 1 || confirmed != 0 {
		t.Fatalf("plan calls=%d confirmations=%d", calls, confirmed)
	}
}

func TestPinInventoryCMDBInitConfirmation(t *testing.T) {
	options := inventorycli.InventoryCMDBOptions{}
	result := output.Fail(output.CodeInventoryCMDBConfirmationRequired, "confirmation required").WithData(&inventorycli.InventoryCMDBData{
		Operation: "init", SourceRevision: "sha256:baseline", DatabaseTargetDigest: "sha256:database", ExistingSchemas: 2,
	})
	if !pinInventoryCMDBConfirmation(result, &options) {
		t.Fatal("init confirmation plan was not pinnable")
	}
	data := result.Data.(*inventorycli.InventoryCMDBData)
	if options.ExpectedPlanDigest == "" || options.ExpectedPlanDigest != data.ConfirmationDigest() {
		t.Fatalf("pinned init options = %+v", options)
	}
}

func TestInventoryRootDelegatesToExistingUseCases(t *testing.T) {
	originalStatus := inventoryStatusExec
	originalDiff := inventoryDiffExec
	originalList, originalShow := inventoryListExec, inventoryShowExec
	originalEdit, originalValidate := inventoryEditExec, inventoryValidateExec
	originalPath, originalFormat := config.PigstyConfig, config.OutputFormat
	originalSource := config.PigstyInventorySource
	originalStrict, originalAnsible := inventoryValidateStrict, inventoryValidateAnsible
	defer func() {
		inventoryStatusExec = originalStatus
		inventoryDiffExec = originalDiff
		inventoryListExec, inventoryShowExec = originalList, originalShow
		inventoryEditExec, inventoryValidateExec = originalEdit, originalValidate
		config.PigstyConfig, config.OutputFormat = originalPath, originalFormat
		config.PigstyInventorySource = originalSource
		inventoryValidateStrict, inventoryValidateAnsible = originalStrict, originalAnsible
		inventoryShowCmd.SetOut(nil)
	}()

	config.PigstyConfig, config.OutputFormat = "/tmp/active.yml", config.OUTPUT_TEXT
	config.PigstyInventorySource = config.InventorySourceDescriptor{
		Tier: config.InventorySourceFlag, Type: config.InventorySourceStaticYAML,
		Path: config.PigstyConfig, Exists: true, Readable: true,
	}

	var inspected config.InventorySourceDescriptor
	inventoryStatusExec = func(source config.InventorySourceDescriptor) *output.Result {
		inspected = source
		return output.OK("inspected", nil)
	}
	_ = captureStdout(t, func() {
		if err := inventoryStatusCmd.RunE(inventoryStatusCmd, nil); err != nil {
			t.Fatal(err)
		}
	})
	if inspected.Path != config.PigstyConfig || inspected.Type != config.InventorySourceStaticYAML {
		t.Fatalf("status source = %+v", inspected)
	}

	var listed inventorycli.InventoryOptions
	inventoryListExec = func(options inventorycli.InventoryOptions) *output.Result {
		listed = options
		return output.OK("listed", nil)
	}
	_ = captureStdout(t, func() {
		if err := inventoryListCmd.RunE(inventoryListCmd, []string{"pg-meta"}); err != nil {
			t.Fatal(err)
		}
	})
	if listed.Path != config.PigstyConfig || listed.Selector != "pg-meta" {
		t.Fatalf("list options = %+v", listed)
	}

	var compared inventorycli.DiffOptions
	inventoryDiffExec = func(options inventorycli.DiffOptions) *output.Result {
		compared = options
		return output.OK("compared", nil)
	}
	_ = captureStdout(t, func() {
		if err := inventoryDiffCmd.RunE(inventoryDiffCmd, []string{"/tmp/other.yml"}); err != nil {
			t.Fatal(err)
		}
	})
	if compared.Path != config.PigstyConfig || compared.OtherPath != "/tmp/other.yml" {
		t.Fatalf("diff options = %+v", compared)
	}

	inventoryShowExec = func(options inventorycli.InventoryOptions) ([]byte, *output.Result) {
		if options.Path != config.PigstyConfig || options.Selector != "vars" {
			t.Fatalf("show options = %+v", options)
		}
		return []byte("secret: exact\n"), nil
	}
	var shown bytes.Buffer
	inventoryShowCmd.SetOut(&shown)
	if err := inventoryShowCmd.RunE(inventoryShowCmd, []string{"vars"}); err != nil {
		t.Fatal(err)
	}
	if shown.String() != "secret: exact\n" {
		t.Fatalf("show output = %q", shown.String())
	}

	var edited inventorycli.EditOptions
	inventoryEditExec = func(options inventorycli.EditOptions) *output.Result {
		edited = options
		return output.OK("edited", nil)
	}
	_ = captureStdout(t, func() {
		if err := inventoryEditCmd.RunE(inventoryEditCmd, []string{"vars"}); err != nil {
			t.Fatal(err)
		}
	})
	if edited.Path != config.PigstyConfig || edited.Selector != "vars" {
		t.Fatalf("edit options = %+v", edited)
	}

	inventoryValidateStrict, inventoryValidateAnsible = true, true
	var validated inventorycli.ValidateOptions
	inventoryValidateExec = func(options inventorycli.ValidateOptions) *output.Result {
		validated = options
		return output.OK("validated", nil)
	}
	_ = captureStdout(t, func() {
		if err := inventoryValidateCmd.RunE(inventoryValidateCmd, []string{"/tmp/explicit.yml"}); err != nil {
			t.Fatal(err)
		}
	})
	if validated.Path != "/tmp/explicit.yml" || !validated.Strict || !validated.Ansible || validated.Timeout <= 0 {
		t.Fatalf("validate options = %+v", validated)
	}
}

func TestInventorySummaryClusterSettingsCLI(t *testing.T) {
	dir := t.TempDir()
	projectFile(t, dir, "settings.yml", `all:
  vars:
    pg_version: 17
    pg_port: 5432
    pg_conf: tiny.yml
    pgbackrest_method: local
    pg_admin_password: PRIVATE_SENTINEL
    pg_secret_key: PRIVATE_SENTINEL
    patroni_password: !vault PRIVATE_SENTINEL
    pg_exporter_url: 'postgres://PRIVATE_SENTINEL'
    pg_users: [{name: admin, password: PRIVATE_SENTINEL}]
    pg_dbsu_password: "{{ PRIVATE_SENTINEL }}"
    pg_parameters: {secret: PRIVATE_SENTINEL}
    redis_password: PRIVATE_SENTINEL
    pg_unknown: PRIVATE_SENTINEL
    random_key: PRIVATE_SENTINEL
    node_tune: olap
  children:
    sales:
      vars: {pg_cluster: pg-sales, pg_version: 18, pgbackrest_method: minio, pgbouncer_port: 6433, patroni_enabled: false}
      hosts:
        192.0.2.1: {pg_seq: 1, pg_role: primary}
        192.0.2.2: {pg_seq: 2, pg_role: replica, pg_port: 5500}
    test:
      vars: {pg_cluster: pg-test, pg_conf: oltp.yml}
      hosts: {192.0.2.3: {pg_seq: 1, pg_role: primary}}
`, 0600)
	args := []string{"inv", "su", "pGsQl", "-i", "settings.yml"}
	out := projectCLI(t, dir, 0, args...)
	sales, test, ok := strings.Cut(out, "pg-test ·")
	if !ok || !strings.Contains(sales, "pg-sales · 2 instances") || !strings.Contains(test, "1 instance") {
		t.Fatal(out)
	}
	for _, key := range []string{"pg_version=18", "pg_conf=tiny.yml", "pgbackrest_method=minio", "pg_port=5432", "pgbouncer_port=6433", "patroni_enabled=false", "pg_admin_password=<hidden>", "pg_secret_key=<hidden>", "pg_exporter_url=<hidden>", "pg_users=[1 item]", "pg_parameters={1 key}"} {
		if strings.Count(sales, key) != 1 || strings.Index(sales, key) > strings.Index(sales, "pg-sales-1") {
			t.Errorf("expected %s once before members:\n%s", key, sales)
		}
	}
	if strings.Contains(sales, "pg_version=17") || !strings.Contains(test, "pg_version=17") ||
		!strings.Contains(test, "pgbackrest_method=local") || strings.Contains(test, "pg_conf=tiny.yml") ||
		!strings.Contains(test, "pg_conf=oltp.yml") || strings.Index(sales, "pg_port=5500") < strings.Index(sales, "pg-sales-2") {
		t.Fatal(out)
	}
	for _, key := range []string{"redis_password", "node_tune", "pg_unknown", "random_key", "pg_rm_data", "pg_default_roles"} {
		if strings.Contains(out, key) {
			t.Fatalf("unexpected setting %q in %s", key, out)
		}
	}
	for _, format := range []string{"yaml", "json", "json-pretty"} {
		s := projectCLI(t, dir, 0, append(args, "-o", format)...)
		if !strings.Contains(s, "pig.inventory.module/v1") || strings.Contains(s, "tiny.yml") || strings.Contains(s, "pg_version") || strings.Contains(s, "<hidden>") || strings.Contains(s, "pg_admin_password") {
			t.Fatal(s)
		}
	}
}
