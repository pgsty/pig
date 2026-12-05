/*
Copyright 2018-2026 Ruohang Feng <rh@vonng.com>

pb stanza structured output result and DTO.
*/
package pgbackrest

import (
	"errors"
	"strings"

	"pig/internal/output"
	"pig/internal/utils"
)

// PbStanzaResultData contains stanza operation result in a simplified, agent-friendly format.
// This struct is used as the Data field in output.Result for structured output of
// pb create, pb upgrade, and pb delete commands.
type PbStanzaResultData struct {
	Stanza    string `json:"stanza" yaml:"stanza"`                           // Stanza name
	Operation string `json:"operation" yaml:"operation"`                     // Operation type: create, upgrade, delete
	NoOnline  bool   `json:"no_online,omitempty" yaml:"no_online,omitempty"` // Offline mode (create/upgrade only)
	Force     bool   `json:"force,omitempty" yaml:"force,omitempty"`         // Force flag (create/delete only)
	Deleted   bool   `json:"deleted,omitempty" yaml:"deleted,omitempty"`     // Whether stanza was deleted (delete only)
}

func CreateResult(cfg *Config, opts *CreateOptions) *output.Result {
	if opts == nil {
		return output.Fail(output.GenericParamError(output.MODULE_PB), "create options are required")
	}
	data := PbStanzaResultData{Operation: "create", NoOnline: opts.NoOnline, Force: opts.Force}
	return runStanzaResult(cfg, data, stanzaCreateArgs(opts), output.CodePbStanzaCreateFailed, "Stanza created successfully")
}

func UpgradeResult(cfg *Config, opts *UpgradeOptions) *output.Result {
	if opts == nil {
		return output.Fail(output.GenericParamError(output.MODULE_PB), "upgrade options are required")
	}
	data := PbStanzaResultData{Operation: "upgrade", NoOnline: opts.NoOnline}
	return runStanzaResult(cfg, data, stanzaUpgradeArgs(opts), output.CodePbStanzaUpgradeFailed, "Stanza upgraded successfully")
}

func DeleteResult(cfg *Config, opts *DeleteOptions) *output.Result {
	target, stanzas, err := ConfirmationConfig(cfg)
	if err != nil {
		return AmbiguousStanzaResult(cfg, stanzas, err)
	}
	if opts == nil || !opts.Yes {
		return output.Fail(output.CodePbConfirmationRequired, "Stanza delete requires --yes flag").
			WithDetail("Use --yes to confirm deletion of stanza and ALL its backups. This operation is IRREVERSIBLE.")
	}
	data := PbStanzaResultData{Operation: "delete", Force: true, Deleted: true}
	return runStanzaResult(target, data, []string{"--force"}, output.CodePbStanzaDeleteFailed, "Stanza deleted successfully")
}

// pbConfigErrorResult classifies configuration-resolution failures via the
// package sentinel errors (errors.Is) instead of matching message substrings.
func pbConfigErrorResult(err error, fallbackCode int, fallbackMessage string) *output.Result {
	if err == nil {
		return output.Fail(fallbackCode, fallbackMessage)
	}
	if errors.Is(err, ErrConfigNotFound) {
		return output.Fail(output.CodePbConfigNotFound, "pgBackRest configuration not found").
			WithDetail(err.Error())
	}
	if _, ok := errors.AsType[ambiguousStanzas](err); ok {
		return output.Fail(output.CodePbAmbiguousStanza, "Multiple stanzas configured, explicit --stanza required").WithDetail(err.Error())
	}
	if errors.Is(err, ErrStanzaNotFound) {
		return output.Fail(output.CodePbStanzaNotFound, "pgBackRest stanza not found").
			WithDetail(err.Error())
	}
	return output.Fail(fallbackCode, fallbackMessage).
		WithDetail(err.Error())
}

// AmbiguousStanzaResult refuses stanza deletion when multiple stanzas are
// configured and none was named explicitly, listing per-stanza plan commands
// (with the caller's --config/--repo/--dbsu preserved) so agents pick a
// target deliberately instead of replaying an auto-detected one.
func AmbiguousStanzaResult(cfg *Config, stanzas []string, err error) *output.Result {
	return output.Fail(output.CodePbAmbiguousStanza, "Multiple stanzas configured, explicit --stanza required").
		WithDetail(err.Error()).
		WithNextActions(deletePlanPreviewActions(cfg, stanzas)...)
}

func isStanzaExistsMessage(message string) bool {
	lower := strings.ToLower(message)
	return strings.Contains(lower, "stanza") && strings.Contains(lower, "exists") && !isStanzaNotFoundMessage(lower)
}

func runStanzaResult(cfg *Config, data PbStanzaResultData, args []string, failCode int, success string) *output.Result {
	effCfg, err := getEffectiveConfig(cfg, data.Operation == "delete")
	if err != nil {
		return pbConfigErrorResult(err, failCode, "Failed to get pgBackRest configuration")
	}
	action := data.Operation
	command := "stanza-" + action
	out, err := RunPgBackRestOutput(effCfg, command, args)
	if err != nil {
		message := utils.CombineCommandError(out, err)
		switch {
		case action == "create" && !data.Force && isStanzaExistsMessage(message):
			return output.Fail(output.CodePbStanzaExists, "Stanza already exists").WithDetail("Use --force to recreate the stanza")
		case action == "upgrade" && isStanzaNotFoundMessage(message):
			return output.Fail(output.CodePbStanzaNotFound, "Stanza does not exist").WithDetail("Create stanza first with: pig pb create")
		case action == "delete" && isStanzaNotFoundMessage(message):
			return output.Fail(output.CodePbStanzaNotFound, "Stanza does not exist").WithDetail("Cannot delete non-existent stanza")
		case containsAny(message, "permission denied", "Permission denied"):
			return output.Fail(output.CodePbPermissionDenied, "Permission denied during stanza "+action).WithDetail(commandFailure(command, err).Error())
		default:
			return output.Fail(failCode, "Stanza "+action+" failed").WithDetail(commandFailure(command, err).Error())
		}
	}
	data.Stanza = effCfg.Stanza
	return output.OK(success, &data)
}
