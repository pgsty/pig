package inventorycli

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"pig/internal/cmdb"
	"pig/internal/config"
	"pig/internal/output"
)

const (
	InventoryCMDBCheckKind   = "pig.inventory.cmdb.check/v1"
	InventoryCMDBInitKind    = "pig.inventory.cmdb.init/v1"
	InventoryCMDBLoadKind    = "pig.inventory.cmdb.load/v1"
	InventoryCMDBDumpKind    = "pig.inventory.cmdb.dump/v1"
	InventoryCMDBEnableKind  = "pig.inventory.cmdb.enable/v1"
	InventoryCMDBDisableKind = "pig.inventory.cmdb.disable/v1"
	CMDBFailureKind          = "pig.inventory.cmdb.failure/v1"
	CMDBValidationKind       = "pig.inventory.cmdb.validation/v1"
)

// CMDBFailureData exposes one stable redacted finding code, never a driver
// error, DSN, SQL statement, Inventory value, or body.
type CMDBFailureData struct {
	Kind     string `json:"kind" yaml:"kind"`
	CMDBCode string `json:"cmdb_code" yaml:"cmdb_code"`
}

func (d *CMDBFailureData) Text() string {
	if d == nil || d.CMDBCode == "" {
		return ""
	}
	return "  finding: " + d.CMDBCode
}

type CMDBValidationData struct {
	Kind        string                `json:"kind" yaml:"kind"`
	Path        string                `json:"path" yaml:"path"`
	Diagnostics []InventoryDiagnostic `json:"diagnostics,omitempty" yaml:"diagnostics,omitempty"`
}

func (d *CMDBValidationData) Text() string {
	if d == nil || len(d.Diagnostics) == 0 {
		return ""
	}
	rows := make([][]string, 0, len(d.Diagnostics))
	for _, diagnostic := range d.Diagnostics {
		rows = append(rows, []string{diagnostic.Code, diagnostic.Path, string(diagnostic.Severity)})
	}
	return strings.TrimSuffix(output.RenderTable([]string{"CODE", "PATH", "STATUS"}, rows), "\n")
}

// InventoryCMDBData is the shared value-free result metadata for the six
// thin operations. It never contains SQL, a DSN, or Inventory values.
type InventoryCMDBData struct {
	home                 string                // selected project for follow-up commands only
	Kind                 string                `json:"kind" yaml:"kind"`
	Operation            string                `json:"operation" yaml:"operation"`
	CMDBCode             string                `json:"cmdb_code,omitempty" yaml:"cmdb_code,omitempty"`
	ConnectionSource     cmdb.ConnectionSource `json:"connection_source,omitempty" yaml:"connection_source,omitempty"`
	DatabaseTargetDigest string                `json:"database_target_digest,omitempty" yaml:"database_target_digest,omitempty"`
	SourcePath           string                `json:"source_path,omitempty" yaml:"source_path,omitempty"`
	OutputPath           string                `json:"output_path,omitempty" yaml:"output_path,omitempty"`
	ConfigPath           string                `json:"config_path,omitempty" yaml:"config_path,omitempty"`
	InventoryPath        string                `json:"inventory_path,omitempty" yaml:"inventory_path,omitempty"`
	Objects              int                   `json:"objects,omitempty" yaml:"objects,omitempty"`
	ExistingSchemas      int                   `json:"existing_schemas,omitempty" yaml:"existing_schemas,omitempty"`
	Statements           int                   `json:"statements,omitempty" yaml:"statements,omitempty"`
	Globals              int                   `json:"globals,omitempty" yaml:"globals,omitempty"`
	Groups               int                   `json:"groups,omitempty" yaml:"groups,omitempty"`
	Hosts                int                   `json:"hosts,omitempty" yaml:"hosts,omitempty"`
	GroupVars            int                   `json:"group_vars,omitempty" yaml:"group_vars,omitempty"`
	HostVars             int                   `json:"host_vars,omitempty" yaml:"host_vars,omitempty"`
	DefaultVars          int                   `json:"default_vars,omitempty" yaml:"default_vars,omitempty"`
	Packages             int                   `json:"packages,omitempty" yaml:"packages,omitempty"`
	Changed              bool                  `json:"changed,omitempty" yaml:"changed,omitempty"`
	Noop                 bool                  `json:"noop,omitempty" yaml:"noop,omitempty"`
	Planned              bool                  `json:"planned,omitempty" yaml:"planned,omitempty"`
	Strict               bool                  `json:"strict,omitempty" yaml:"strict,omitempty"`
	Compared             bool                  `json:"compared,omitempty" yaml:"compared,omitempty"`
	Equivalent           *bool                 `json:"equivalent,omitempty" yaml:"equivalent,omitempty"`
	ScriptChanged        bool                  `json:"script_changed,omitempty" yaml:"script_changed,omitempty"`
	ConfigChanged        bool                  `json:"config_changed,omitempty" yaml:"config_changed,omitempty"`
	SourceDigest         string                `json:"source_digest,omitempty" yaml:"source_digest,omitempty"`
	SourceRevision       string                `json:"source_revision,omitempty" yaml:"source_revision,omitempty"`
	TargetDigest         string                `json:"target_digest,omitempty" yaml:"target_digest,omitempty"`
	RequiresConfirmation bool                  `json:"requires_confirmation,omitempty" yaml:"requires_confirmation,omitempty"`
	Warnings             []string              `json:"warnings,omitempty" yaml:"warnings,omitempty"`
	Findings             []CMDBFinding         `json:"findings,omitempty" yaml:"findings,omitempty"`
	Diagnostics          []InventoryDiagnostic `json:"diagnostics,omitempty" yaml:"diagnostics,omitempty"`
	Changes              []InventoryDiffItem   `json:"changes,omitempty" yaml:"changes,omitempty"`
	Plan                 *output.Plan          `json:"plan,omitempty" yaml:"plan,omitempty"`
}

type CMDBFinding struct {
	Code   string `json:"code" yaml:"code"`
	Status string `json:"status" yaml:"status"`
	Path   string `json:"path,omitempty" yaml:"path,omitempty"`
}

func (d *InventoryCMDBData) Text() string {
	if d == nil {
		return ""
	}
	rows := [][]string{{"operation", d.Operation}}
	if d.CMDBCode != "" {
		rows = append(rows, []string{"finding", d.CMDBCode})
	}
	if d.ConnectionSource != "" {
		rows = append(rows, []string{"connection", string(d.ConnectionSource)})
	}
	for _, item := range []struct {
		name  string
		value string
	}{
		{"source", d.SourcePath}, {"output", d.OutputPath}, {"config", d.ConfigPath}, {"inventory", d.InventoryPath},
	} {
		if item.value != "" {
			rows = append(rows, []string{item.name, item.value})
		}
	}
	for _, item := range []struct {
		name  string
		value int
	}{
		{"objects", d.Objects}, {"existing schemas", d.ExistingSchemas}, {"statements", d.Statements}, {"globals", d.Globals}, {"groups", d.Groups},
		{"hosts", d.Hosts}, {"group vars", d.GroupVars}, {"host vars", d.HostVars},
		{"default vars", d.DefaultVars}, {"packages", d.Packages},
	} {
		if item.value != 0 {
			rows = append(rows, []string{item.name, fmt.Sprint(item.value)})
		}
	}
	for _, warning := range d.Warnings {
		rows = append(rows, []string{"warning", warning})
	}
	for _, finding := range d.Findings {
		rows = append(rows, []string{finding.Status, finding.Code})
	}
	if d.SourceDigest != "" {
		rows = append(rows, []string{"source digest", d.SourceDigest})
	}
	if d.TargetDigest != "" {
		rows = append(rows, []string{"target digest", d.TargetDigest})
	}
	if d.DatabaseTargetDigest != "" {
		rows = append(rows, []string{"database target", d.DatabaseTargetDigest})
	}
	text := strings.TrimSuffix(output.RenderTable([]string{"FIELD", "VALUE"}, rows), "\n")
	if d.Planned && d.Plan != nil {
		text += "\n\n" + d.Plan.Text()
	}
	return text
}

type InventoryCMDBOptions struct {
	Home         string
	Database     string
	Path         string
	ExplicitPath bool
	Yes          bool
	Plan         bool
	Force        bool
	Strict       bool
	OSCode       string
	OSArch       string
	Source       config.InventorySourceDescriptor
	// ExpectedPlanDigest pins an interactive confirmation to the plan shown
	// before the prompt. Direct --yes execution leaves it empty.
	ExpectedPlanDigest string
}

// ConfirmationDigest identifies the mutation inputs shown before an
// interactive confirmation without exposing Inventory values or database
// connection details.
func (d *InventoryCMDBData) ConfirmationDigest() string {
	if d == nil || d.SourceRevision == "" || d.DatabaseTargetDigest == "" {
		return ""
	}
	switch d.Operation {
	case "init":
	case "load":
		if d.TargetDigest == "" {
			return ""
		}
	default:
		return ""
	}
	projection := struct {
		Operation      string
		SourceRevision string
		DatabaseTarget string
		TargetDigest   string
		ExistingSchema int
	}{d.Operation, d.SourceRevision, d.DatabaseTargetDigest, d.TargetDigest, d.ExistingSchemas}
	raw, _ := json.Marshal(projection)
	return contentDigest(raw)
}

func inventoryCMDBFailure(message string, err error, data *InventoryCMDBData) *output.Result {
	result := cmdbFailureResult(message, err)
	if data != nil {
		code, _ := cmdbFailureCode(err)
		data.CMDBCode = code
		result.Data = data
	}
	return result
}

func cmdbFailureResult(message string, err error) *output.Result {
	code, status := cmdbFailureCode(err)
	result := output.Fail(status, message).WithData(&CMDBFailureData{Kind: CMDBFailureKind, CMDBCode: code})
	if code == cmdb.CodeInventoryFailed {
		result.WithDetail("Check the target database views pigsty.raw_config and pigsty.inventory, including empty groups and host memberships.")
	}
	return result
}

func cmdbFailureCode(err error) (string, int) {
	var failure *cmdb.Error
	if !errors.As(err, &failure) || failure == nil || failure.Code == "" {
		return cmdb.CodeInternal, output.CodeInventoryCMDBOperationFailed
	}
	switch failure.Code {
	case cmdb.CodeParameterInvalid, cmdb.CodeDeclarationInvalid:
		return failure.Code, output.CodeInventoryCMDBInvalidArgs
	case cmdb.CodeSwitchPermission:
		return failure.Code, output.CodeInventoryCMDBPermissionDenied
	case cmdb.CodeConnectionFailed:
		return failure.Code, output.CodeInventoryCMDBConnectionFailed
	case cmdb.CodeConnectionInvalid, cmdb.CodeSourceInvalid, cmdb.CodeConnectionSecret, cmdb.CodeAnsibleConfigInvalid, cmdb.CodeSwitchInvalid,
		cmdb.CodeInventoryScriptUnmanaged, cmdb.CodeInventoryDirectiveUnmanaged, cmdb.CodeManagedSourceInvalid, cmdb.CodeRawConfigInvalid:
		return failure.Code, output.CodeInventoryCMDBConfigInvalid
	case cmdb.CodeNestedGroupUnsupported, cmdb.CodeHostsRequired, cmdb.CodeHostVarsRequired:
		return failure.Code, output.CodeInventoryCMDBUnrepresentable
	case cmdb.CodeBaselineInvalid, cmdb.CodeBaselineVerifyFailed:
		return failure.Code, output.CodeInventoryCMDBSchemaInvalid
	case cmdb.CodeOutputInvalid, cmdb.CodeOutputFailed, cmdb.CodeSwitchPartial:
		return failure.Code, output.CodeInventoryCMDBOutputFailed
	case cmdb.CodeSourceChanged:
		return failure.Code, output.CodeInventoryCMDBSourceChanged
	case cmdb.CodeConfirmationRequired:
		return failure.Code, output.CodeInventoryCMDBConfirmationRequired
	default:
		return failure.Code, output.CodeInventoryCMDBOperationFailed
	}
}
