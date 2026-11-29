package ext

import (
	"fmt"
	"pig/internal/config"
	"pig/internal/output"
	"pig/internal/utils"
	"strings"
	"time"

	"github.com/sirupsen/logrus"
)

// ValidateRemovalOperands rejects unsupported version specifiers (name=version)
// before probing or resolution so removal never diverges from OpenHalo target checks.
func ValidateRemovalOperands(names []string) error {
	for _, raw := range names {
		trimmed := strings.TrimSpace(raw)
		if strings.Contains(trimmed, "=") {
			return &invalidPackageNameError{msg: fmt.Sprintf("%s %q: extension removal does not support '=version' specifiers", ErrInvalidPackageName, trimmed)}
		}
	}
	return nil
}

// RmExtensions removes extensions and returns a structured Result
// This function is used for YAML/JSON output modes
func RmExtensions(pgVer int, names []string, yes bool) *output.Result {
	if err := ValidateRemovalOperands(names); err != nil {
		return output.Fail(output.CodeExtensionInvalidArgs, err.Error())
	}
	prep, result := prepareExtensionPkgOp(preparePkgOpOptions{
		Operation:             pkgOpRemove,
		PgVersion:             pgVer,
		Requested:             names,
		ParseVersionSpec:      false,
		MacUnsupportedMessage: "macOS brew removal not supported",
	})
	if result != nil {
		return result
	}

	allPkgNames := prep.Packages
	pkgToExt := prep.PkgToExt
	failed := prep.Failed

	if blocked := checkRemovalSafety(prep.PgVersion, prep.Resolution); len(blocked) > 0 {
		return output.Fail(output.CodeExtensionProtectedPackage, removalSafetyMessage(blocked)).WithData(&ExtensionRmData{
			PgVersion:   prep.PgVersion,
			OSCode:      config.OSCode,
			Arch:        config.OSArch,
			Requested:   names,
			Packages:    allPkgNames,
			Removed:     []string{},
			Failed:      append(failed, blocked...),
			DurationMs:  time.Since(prep.StartTime).Milliseconds(),
			AutoConfirm: yes,
		})
	}

	// If no packages to remove, return early
	if len(allPkgNames) == 0 {
		data := &ExtensionRmData{
			PgVersion:   prep.PgVersion,
			OSCode:      config.OSCode,
			Arch:        config.OSArch,
			Requested:   names,
			Packages:    []string{},
			Removed:     []string{},
			Failed:      failed,
			DurationMs:  time.Since(prep.StartTime).Milliseconds(),
			AutoConfirm: yes,
		}
		return output.Fail(output.CodeExtensionNotFound, "no packages to remove").WithData(data)
	}

	removeCmds := buildPackageManagerCommand(pkgOpRemove, yes, allPkgNames)
	logrus.Debugf("executing remove command: %v", removeCmds)

	// Execute remove command
	err := utils.SudoCommand(removeCmds)

	// Determine which packages were removed successfully
	var removed []string
	if err != nil {
		failed = appendPackageFailures(failed, allPkgNames, pkgToExt, err, output.CodeExtensionRemoveFailed)
	} else {
		// All packages removed successfully
		removed = append(removed, allPkgNames...)
	}

	data := &ExtensionRmData{
		PgVersion:   prep.PgVersion,
		OSCode:      config.OSCode,
		Arch:        config.OSArch,
		Requested:   names,
		Packages:    allPkgNames,
		Removed:     removed,
		Failed:      failed,
		DurationMs:  time.Since(prep.StartTime).Milliseconds(),
		AutoConfirm: yes,
	}

	// Determine overall result
	if len(failed) > 0 {
		message := fmt.Sprintf("removed %d packages, failed %d requests", len(removed), len(failed))
		result := output.Fail(output.CodeExtensionRemoveFailed, message).WithData(data)
		return result
	}

	message := fmt.Sprintf("Removed %d packages", len(removed))
	return output.OK(message, data)
}
