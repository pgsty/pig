package inventorycli

import (
	"context"
	"path/filepath"
	"strings"

	"pig/internal/cmdb"
	"pig/internal/config"
	"pig/internal/output"
	"pig/internal/utils"
)

func openPigstyCMDB(ctx context.Context, database string) (*cmdb.Store, *output.Result) {
	resolved, err := cmdb.ResolvePigstyConnection(cmdb.PigstyConnectionOptions{Database: database})
	if err != nil {
		return nil, cmdbFailureResult("CMDB connection source is invalid", err)
	}
	store, err := cmdb.Open(ctx, resolved, cmdb.OpenOptions{})
	if err != nil {
		return nil, cmdbFailureResult("CMDB connection failed", err)
	}
	return store, nil
}

func InventoryCMDBCheck(ctx context.Context, options InventoryCMDBOptions) *output.Result {
	store, failure := openPigstyCMDB(ctx, options.Database)
	if failure != nil {
		return failure
	}
	defer store.Close()
	data := &InventoryCMDBData{
		home: options.Home,
		Kind: InventoryCMDBCheckKind, Operation: "check", ConnectionSource: store.Source(), DatabaseTargetDigest: store.TargetFingerprint(),
	}
	inspection, err := store.InspectPigstyCMDB(ctx)
	if err != nil {
		return inventoryCMDBFailure("Pigsty CMDB health check failed", err, data)
	}
	populateCMDBInspection(data, inspection)
	data.TargetDigest = contentDigest(inspection.CanonicalRaw)
	data.Findings = append(data.Findings,
		CMDBFinding{Code: "CMDB_REQUIRED_OBJECTS_OK", Status: "pass"},
		CMDBFinding{Code: "CMDB_RAW_CONFIG_OK", Status: "pass"},
		CMDBFinding{Code: "CMDB_DYNAMIC_INVENTORY_OK", Status: "pass"},
	)
	if options.Source.Type == config.InventorySourceManagedCMDB {
		finding, err := checkManagedLocalSource(options.Home, options.Source)
		if err != nil {
			data.Findings = append(data.Findings, finding)
			return inventoryCMDBFailure("managed CMDB Inventory source is inconsistent", err, data)
		}
		data.Findings = append(data.Findings, finding)
	}
	if strings.TrimSpace(options.Path) != "" {
		data.SourcePath = strings.TrimSpace(options.Path)
		prepared, validationFailure := preparePigstyInventory(options.Path, false)
		if validationFailure != nil {
			copyCMDBValidation(data, validationFailure)
			return output.Fail(validationFailure.Code, validationFailure.Message).WithData(data)
		}
		equivalent := populateCMDBComparison(data, prepared, inspection.CanonicalRaw)
		if equivalent {
			data.Findings = append(data.Findings, CMDBFinding{Code: "CMDB_DECLARATIONS_EQUIVALENT", Status: "pass", Path: prepared.Path})
		} else {
			data.Findings = append(data.Findings, CMDBFinding{Code: "CMDB_DECLARATIONS_DIFFER", Status: "warn", Path: prepared.Path})
			return output.OK("Pigsty CMDB health check passed, inventory declarations differ", data)
		}
	}
	return output.OK("Pigsty CMDB check passed", data)
}

func InventoryCMDBInit(ctx context.Context, options InventoryCMDBOptions) *output.Result {
	if options.Plan && options.Yes {
		return cmdbFailureResult("--plan and --yes are mutually exclusive", &cmdb.Error{Code: cmdb.CodeParameterInvalid})
	}
	home := strings.TrimSpace(options.Home)
	if home == "" {
		return cmdbFailureResult("Pigsty home is required for CMDB init", &cmdb.Error{Code: cmdb.CodeSourceInvalid})
	}
	snapshot, err := readCMDBSourceSnapshot(filepath.Join(home, "files", "cmdb.sql"))
	if err != nil {
		return cmdbFailureResult("Pigsty cmdb.sql baseline is unavailable", err)
	}
	store, failure := openPigstyCMDB(ctx, options.Database)
	if failure != nil {
		return failure
	}
	defer store.Close()
	data := &InventoryCMDBData{
		home: options.Home,
		Kind: InventoryCMDBInitKind, Operation: "init", ConnectionSource: store.Source(),
		DatabaseTargetDigest: store.TargetFingerprint(), SourcePath: snapshot.Path,
		SourceDigest: snapshot.Digest, SourceRevision: snapshot.Digest, Changed: true,
	}
	inspection, err := store.InspectPigstyBaseline(ctx)
	if err != nil {
		return inventoryCMDBFailure("CMDB target could not be inspected", err, data)
	}
	data.ExistingSchemas = inspection.ExistingSchemas
	data.RequiresConfirmation = inspection.ExistingSchemas > 0
	data.Plan = buildCMDBInitPlan(data, inspection.ExistingSchemas)
	if options.ExpectedPlanDigest != "" && options.ExpectedPlanDigest != data.ConfirmationDigest() {
		return inventoryCMDBFailure("CMDB init plan changed after confirmation", &cmdb.Error{Code: cmdb.CodeSourceChanged}, data)
	}
	if options.Plan {
		data.Planned = true
		return output.OK("Pigsty CMDB init plan ready", data)
	}
	if data.RequiresConfirmation && !options.Yes {
		next := safeCMDBNextAction(data, "pig inventory cmdb init --yes", "confirm replacement of existing Pigsty schemas", true)
		if data.Plan != nil && len(data.Plan.NextActions) > 0 {
			next = data.Plan.NextActions[0]
		}
		return output.Fail(output.CodeInventoryCMDBConfirmationRequired, "CMDB init will replace existing pigsty/pglog schemas").
			WithData(data).
			WithNextActions(next)
	}
	if !cmdbSourceSnapshotCurrent(snapshot) {
		return inventoryCMDBFailure("Pigsty cmdb.sql changed after planning", &cmdb.Error{Code: cmdb.CodeSourceChanged}, data)
	}
	result, err := store.ApplyPigstyBaseline(ctx, snapshot.Body)
	if err != nil {
		return inventoryCMDBFailure("Pigsty cmdb.sql baseline could not be applied", err, data)
	}
	data.Objects, data.Statements = result.VerifiedObjects, result.StatementResults
	return output.OK("Pigsty CMDB initialized", data)
}

func InventoryCMDBLoad(ctx context.Context, options InventoryCMDBOptions) *output.Result {
	if options.Plan && options.Yes {
		return cmdbFailureResult("--plan and --yes are mutually exclusive", &cmdb.Error{Code: cmdb.CodeParameterInvalid})
	}
	if !options.ExplicitPath && options.Source.Type != "" && options.Source.Type != config.InventorySourceStaticYAML {
		next := output.NextAction{Command: "pig inventory cmdb load <file>" + inventoryHomeFlag(options.Home), Reason: "provide an explicit static Inventory file", Required: true}
		if options.Database != "" {
			next.Command = ""
			next.Reason = "provide an explicit static Inventory file with the same explicit -d target"
		}
		return output.Fail(output.CodeInventoryCMDBConfigInvalid, "active Inventory source is not one static YAML file").
			WithData(&CMDBFailureData{Kind: CMDBFailureKind, CMDBCode: cmdb.CodeSourceInvalid}).
			WithNextActions(next)
	}
	prepared, failure := preparePigstyInventory(options.Path, options.Strict)
	if failure != nil {
		return failure
	}
	store, failure := openPigstyCMDB(ctx, options.Database)
	if failure != nil {
		return failure
	}
	defer store.Close()
	inspection, err := store.InspectPigstyCMDB(ctx)
	if err != nil {
		return inventoryCMDBFailure("CMDB target could not be inspected", err, nil)
	}
	data := &InventoryCMDBData{
		home: options.Home,
		Kind: InventoryCMDBLoadKind, Operation: "load", ConnectionSource: store.Source(),
		DatabaseTargetDigest: store.TargetFingerprint(), Strict: options.Strict,
	}
	populateCMDBComparison(data, prepared, inspection.CanonicalRaw)
	populateDeclarationCounts(data, prepared.Declarations)
	data.RequiresConfirmation = data.Changed
	preflightPigstyOSDefaults(data, options.Home, options.OSCode, options.OSArch)
	data.Plan = buildCMDBLoadPlan(data)
	if options.ExpectedPlanDigest != "" && options.ExpectedPlanDigest != data.ConfirmationDigest() {
		return inventoryCMDBFailure("CMDB load plan changed after confirmation", &cmdb.Error{Code: cmdb.CodeSourceChanged}, data)
	}
	if options.Plan {
		data.Planned = true
		return output.OK("Pigsty CMDB load plan ready", data)
	}
	if data.Noop {
		return output.OK("Pigsty CMDB already matches the Inventory", data)
	}
	if !options.Yes {
		next := output.NextAction{Command: "pig inventory cmdb load --yes", Reason: "confirm replacement of CMDB declaration rows", Required: true}
		if data.Plan != nil && len(data.Plan.NextActions) > 0 {
			next = data.Plan.NextActions[0]
		}
		return output.Fail(output.CodeInventoryCMDBConfirmationRequired, "CMDB load will replace all declaration rows").
			WithData(data).
			WithNextActions(next)
	}
	if !preparedSourceCurrent(prepared) {
		return inventoryCMDBFailure("Inventory source changed after planning", &cmdb.Error{Code: cmdb.CodeSourceChanged}, data)
	}
	loaded, err := store.ReplaceDeclarationsIfCurrent(ctx, prepared.Declarations, inspection.CanonicalRaw)
	if err != nil {
		return inventoryCMDBFailure("Pigsty Inventory could not be loaded", err, data)
	}
	data.Globals, data.Groups, data.Hosts = loaded.Globals, loaded.Groups, loaded.Hosts
	data.GroupVars, data.HostVars = loaded.GroupVar, loaded.HostVar

	defaults, warning := readPigstyOSDefaults(options.Home, options.OSCode, options.OSArch)
	if warning != "" {
		appendCMDBWarning(data, warning)
	} else if len(defaults.Values) > 0 || len(defaults.Packages) > 0 {
		updated, err := store.ApplyOSDefaults(ctx, defaults)
		if err != nil {
			appendCMDBWarning(data, cmdb.CodeDefaultsFailed)
		} else {
			data.DefaultVars, data.Packages = updated.Values, updated.Packages
		}
	}
	return output.OK("Pigsty Inventory loaded into CMDB", data)
}

// InventoryCMDBDump returns secret-bearing YAML separately from safe Result
// metadata. With a destination, the returned body is nil.
func InventoryCMDBDump(ctx context.Context, options InventoryCMDBOptions) ([]byte, *output.Result) {
	if strings.TrimSpace(options.Path) == "" && options.Force {
		return nil, output.Fail(output.CodeInventoryCMDBInvalidArgs, "--force requires a CMDB dump destination file")
	}
	if strings.TrimSpace(options.Path) == "" && config.IsStructuredOutput() {
		return nil, output.Fail(output.CodeInventoryCMDBInvalidArgs, "structured CMDB dump requires a destination file")
	}
	store, failure := openPigstyCMDB(ctx, options.Database)
	if failure != nil {
		return nil, failure
	}
	defer store.Close()
	raw, err := store.RawConfig(ctx)
	data := &InventoryCMDBData{
		home: options.Home,
		Kind: InventoryCMDBDumpKind, Operation: "dump", ConnectionSource: store.Source(), DatabaseTargetDigest: store.TargetFingerprint(),
	}
	if err != nil {
		return nil, inventoryCMDBFailure("Pigsty raw_config could not be exported", err, data)
	}
	body, canonical, err := prepareCMDBDump(raw)
	if err != nil {
		return nil, inventoryCMDBFailure("CMDB dump declaration equivalence could not be verified", err, data)
	}
	data.SourceDigest = contentDigest(canonical)
	if strings.TrimSpace(options.Path) == "" {
		return body, output.OK("Pigsty CMDB dumped", data)
	}
	committed, err := commitCMDBDumpDestination(options.Path, body, options.Force)
	if err != nil {
		if cmdb.IsCode(err, cmdb.CodeOutputExists) {
			path, _ := filepath.Abs(strings.TrimSpace(options.Path))
			data.OutputPath = filepath.Clean(path)
			return nil, output.Fail(output.CodeInventoryCMDBOutputFailed, "CMDB dump destination already contains different bytes").
				WithData(data).
				WithNextActions(safeCMDBNextAction(data, "pig inventory cmdb dump "+utils.ShellQuoteArg(data.OutputPath)+" --force", "replace the differing destination", true))
		}
		return nil, inventoryCMDBFailure("CMDB dump destination could not be committed", err, data)
	}
	data.OutputPath, data.Changed, data.Noop = committed.Path, committed.Changed, committed.Noop
	if committed.Warning != "" {
		data.Warnings = append(data.Warnings, committed.Warning)
	}
	if data.Noop {
		return nil, output.OK("Pigsty CMDB dump is unchanged", data)
	}
	return nil, output.OK("Pigsty CMDB dumped", data)
}

func InventoryCMDBEnable(ctx context.Context, options InventoryCMDBOptions) *output.Result {
	store, failure := openPigstyCMDB(ctx, options.Database)
	if failure != nil {
		return failure
	}
	defer store.Close()
	data := &InventoryCMDBData{
		home: options.Home,
		Kind: InventoryCMDBEnableKind, Operation: "enable", ConnectionSource: store.Source(), DatabaseTargetDigest: store.TargetFingerprint(),
	}
	plan, err := store.PlanEnablePigstyInventory(ctx, options.Home)
	if err != nil {
		return cmdbSourceGuardFailure("dynamic Pigsty Inventory could not be enabled", err, data, options.Home, "enable")
	}
	populateCMDBSourcePlan(data, plan)
	data.Plan = buildCMDBSourcePlan(data, "enable")
	if options.Plan {
		data.Planned = true
		return output.OK("dynamic Pigsty Inventory enable plan ready", data)
	}
	result, err := plan.Apply()
	if err != nil {
		return cmdbSourceGuardFailure("dynamic Pigsty Inventory could not be enabled", err, data, options.Home, "enable")
	}
	data.ConfigPath, data.InventoryPath, data.Changed = result.ConfigPath, result.InventoryPath, result.Changed
	data.ScriptChanged, data.ConfigChanged = result.ScriptChanged, result.ConfigChanged
	data.Noop = !data.Changed
	return output.OK("dynamic Pigsty Inventory enabled", data)
}

func InventoryCMDBDisable(options InventoryCMDBOptions) *output.Result {
	data := &InventoryCMDBData{home: options.Home, Kind: InventoryCMDBDisableKind, Operation: "disable"}
	plan, err := cmdb.PlanDisablePigstyInventory(options.Home)
	if err != nil {
		return cmdbSourceGuardFailure("static Pigsty Inventory could not be restored", err, data, options.Home, "disable")
	}
	populateCMDBSourcePlan(data, plan)
	data.Plan = buildCMDBSourcePlan(data, "disable")
	if options.Plan {
		data.Planned = true
		return output.OK("static Pigsty Inventory restore plan ready", data)
	}
	result, err := plan.Apply()
	if err != nil {
		return cmdbSourceGuardFailure("static Pigsty Inventory could not be restored", err, data, options.Home, "disable")
	}
	data.ConfigPath, data.InventoryPath, data.Changed = result.ConfigPath, result.InventoryPath, result.Changed
	data.ScriptChanged, data.ConfigChanged = result.ScriptChanged, result.ConfigChanged
	data.Noop = !data.Changed
	return output.OK("static Pigsty Inventory restored", data)
}
