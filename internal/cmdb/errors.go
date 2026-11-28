package cmdb

import "errors"

// Stable, value-free CMDB error and finding codes shared by internal/cmdb and cli/inventory.
const (
	CodeError                       = "CMDB_ERROR"
	CodeInternal                    = "CMDB_INTERNAL"
	CodeParameterInvalid            = "CMDB_PARAMETER_INVALID"
	CodeConnectionInvalid           = "CMDB_CONNECTION_INVALID"
	CodeConnectionFailed            = "CMDB_CONNECTION_FAILED"
	CodeConnectionSecret            = "CMDB_CONNECTION_SECRET"
	CodeSourceInvalid               = "CMDB_SOURCE_INVALID"
	CodeSourceChanged               = "CMDB_SOURCE_CHANGED"
	CodeDeclarationInvalid          = "CMDB_DECLARATION_INVALID"
	CodeRawConfigInvalid            = "CMDB_RAW_CONFIG_INVALID"
	CodeBaselineInvalid             = "CMDB_BASELINE_INVALID"
	CodeBaselineInspectionFailed    = "CMDB_BASELINE_INSPECTION_FAILED"
	CodeBaselineApplyFailed         = "CMDB_BASELINE_APPLY_FAILED"
	CodeBaselineVerifyFailed        = "CMDB_BASELINE_VERIFY_FAILED"
	CodeLoadFailed                  = "CMDB_LOAD_FAILED"
	CodeDefaultsFailed              = "CMDB_DEFAULTS_FAILED"
	CodeDumpFailed                  = "CMDB_DUMP_FAILED"
	CodeInventoryFailed             = "CMDB_INVENTORY_FAILED"
	CodeAnsibleConfigInvalid        = "CMDB_ANSIBLE_CONFIG_INVALID"
	CodeSwitchInvalid               = "CMDB_SWITCH_INVALID"
	CodeSwitchPermission            = "CMDB_SWITCH_PERMISSION"
	CodeSwitchFailed                = "CMDB_SWITCH_FAILED"
	CodeSwitchPartial               = "CMDB_SWITCH_PARTIAL"
	CodeInventoryScriptUnmanaged    = "CMDB_INVENTORY_SCRIPT_UNMANAGED"
	CodeInventoryDirectiveUnmanaged = "CMDB_INVENTORY_DIRECTIVE_UNMANAGED"
	CodeManagedSourceInvalid        = "CMDB_MANAGED_SOURCE_INVALID"
	CodeNestedGroupUnsupported      = "CMDB_NESTED_GROUP_UNSUPPORTED"
	CodeRootGroupUnsupported        = "CMDB_ROOT_GROUP_UNSUPPORTED"
	CodeHostsRequired               = "CMDB_HOSTS_REQUIRED"
	CodeHostVarsRequired            = "CMDB_HOST_VARS_REQUIRED"
	CodeOutputInvalid               = "CMDB_OUTPUT_INVALID"
	CodeOutputFailed                = "CMDB_OUTPUT_FAILED"
	CodeOutputExists                = "CMDB_OUTPUT_EXISTS"
	CodeConfirmationRequired        = "CMDB_CONFIRMATION_REQUIRED"
)

// Error is a value-free CMDB adapter failure. It intentionally does not wrap
// driver errors because those can contain connection strings, SQL, or values.
type Error struct {
	Code    string
	Message string
}

func (e *Error) Error() string {
	if e == nil {
		return CodeError
	}
	if e.Message == "" {
		return e.Code
	}
	return e.Code + ": " + e.Message
}

// IsCode reports whether err belongs to one stable, value-free CMDB family.
func IsCode(err error, code string) bool {
	var target *Error
	return errors.As(err, &target) && target.Code == code
}

func failure(code, message string) error {
	return &Error{Code: code, Message: message}
}
