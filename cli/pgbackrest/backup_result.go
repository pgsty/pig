/*
Copyright 2018-2026 Ruohang Feng <rh@vonng.com>

pb backup structured output result and DTO.
*/
package pgbackrest

import (
	"fmt"
	"regexp"
	"time"

	"pig/internal/output"
	"pig/internal/utils"
)

// PbBackupResultData contains backup operation result in a simplified, agent-friendly format.
// This struct is used as the Data field in output.Result for structured output of pb backup.
type PbBackupResultData struct {
	Label           string `json:"label" yaml:"label"`                       // Backup label (e.g., "20250204-120000F")
	Type            string `json:"type" yaml:"type"`                         // Backup type: full, diff, incr
	StartTime       int64  `json:"start_time" yaml:"start_time"`             // Start time (Unix timestamp)
	StopTime        int64  `json:"stop_time" yaml:"stop_time"`               // Stop time (Unix timestamp)
	Size            int64  `json:"size" yaml:"size"`                         // Original size (bytes)
	SizeRepo        int64  `json:"size_repo" yaml:"size_repo"`               // Repository size after compression (bytes)
	DurationSeconds int64  `json:"duration_seconds" yaml:"duration_seconds"` // Duration in seconds
	Stanza          string `json:"stanza" yaml:"stanza"`                     // Stanza name
	LSNStart        string `json:"lsn_start" yaml:"lsn_start"`               // Start LSN
	LSNStop         string `json:"lsn_stop" yaml:"lsn_stop"`                 // Stop LSN
	WALStart        string `json:"wal_start" yaml:"wal_start"`               // Start WAL segment
	WALStop         string `json:"wal_stop" yaml:"wal_stop"`                 // Stop WAL segment
	Prior           string `json:"prior,omitempty" yaml:"prior,omitempty"`   // Prior backup label (for diff/incr backups)
}

var newBackupLabelRegex = regexp.MustCompile(`(?i)new backup label\s*[:=]\s*([0-9]{8}-[0-9]{6}[A-Za-z](?:_[0-9]{8}-[0-9]{6}[A-Za-z])?)`)

// BackupResult creates a structured result for pb backup command.
// It validates preconditions, executes the backup, and returns the result.
// Returns nil-safe Result on all paths.
func BackupResult(cfg *Config, opts *BackupOptions) *output.Result {
	if failure := validateBackupOptions(opts); failure != nil {
		return failure
	}
	effCfg, err := GetEffectiveConfig(cfg)
	if err != nil {
		return pbConfigErrorResult(err, output.CodePbBackupFailed, "Failed to get pgBackRest configuration")
	}
	if failure := checkBackupRole(effCfg, opts); failure != nil {
		return failure
	}

	// Execute backup command
	startTime := time.Now()
	backupOutput, err := RunPgBackRestOutput(effCfg, "backup", buildBackupArgs(opts))
	stopTime := time.Now()
	if err != nil {
		errMsg := utils.CombineCommandError(backupOutput, err)
		// Check for specific error conditions
		if containsAny(errMsg, "no prior backup exists", "unable to find backup") {
			return output.Fail(output.CodePbNoBaseBackup, "No base backup exists for incremental backup").
				WithDetail("Run a full backup first: pig pb backup full")
		}
		if containsAny(errMsg, "permission denied", "Permission denied") {
			return output.Fail(output.CodePbPermissionDenied, "Permission denied during backup").
				WithDetail(commandFailure("backup", err).Error())
		}
		return output.Fail(output.CodePbBackupFailed, "Backup failed").
			WithDetail(commandFailure("backup", err).Error())
	}

	// Get backup info to retrieve details of the just-completed backup
	labelHint := parseBackupLabel(backupOutput)
	backupData, err := verifyBackupInfo(effCfg, startTime, stopTime, labelHint)
	if err != nil {
		// Do not recommend rerunning a backup that already completed.
		return output.Fail(output.CodePbBackupFailed, "Backup completed but failed to retrieve backup info").
			WithDetail("Check the backup with pig pb info before retrying. " + err.Error()).
			WithData(map[string]bool{"backup_completed": true, "info_verified": false}).
			WithNextActions(output.NextAction{Command: infoCommand(commandConfig(cfg, effCfg)), Reason: "Check the completed backup before retrying"})
	}

	return output.OK("Backup completed successfully", backupData)
}

// Match only this invocation. The latest entry can belong to an older backup
// or another stanza if the new backup is not visible yet.
func verifyBackupInfo(cfg *Config, start, stop time.Time, label string) (*PbBackupResultData, error) {
	_, infos, err := fetchInfoJSON(cfg, "")
	if err != nil {
		return nil, err
	}
	for _, info := range infos {
		if info.Name != cfg.Stanza {
			continue
		}
		if info.Status.Code != 0 {
			return nil, fmt.Errorf("stanza status %d", info.Status.Code)
		}
		return matchBackup(info, start, stop, label)
	}
	return nil, fmt.Errorf("no information for the selected stanza")
}

func matchBackup(info PgBackRestInfo, start, stop time.Time, label string) (*PbBackupResultData, error) {
	// Native timestamps have second precision. Widening the window can
	// mistake a previous backup for one not yet visible in the repository.
	first, last := start.Unix(), stop.Unix()
	var match *BackupInfo
	for i := range info.Backup {
		b := &info.Backup[i]
		if b.Error {
			continue
		}
		if label != "" {
			if b.Label == label {
				return buildBackupResultData(info.Name, b), nil
			}
			continue
		}
		if b.Label == "" || b.Timestamp.Start < first ||
			b.Timestamp.Stop < b.Timestamp.Start || b.Timestamp.Stop > last {
			continue
		}
		if match != nil {
			return nil, fmt.Errorf("multiple backups in the execution window")
		}
		match = b
	}
	if match == nil {
		return nil, fmt.Errorf("no matching backup in the selected stanza")
	}
	return buildBackupResultData(info.Name, match), nil
}

func buildBackupResultData(stanza string, latest *BackupInfo) *PbBackupResultData {
	if latest == nil {
		return nil
	}
	data := &PbBackupResultData{
		Label:           latest.Label,
		Type:            latest.Type,
		StartTime:       latest.Timestamp.Start,
		StopTime:        latest.Timestamp.Stop,
		Size:            latest.Info.Size,
		SizeRepo:        latest.Info.Repository.Size,
		DurationSeconds: latest.Timestamp.Stop - latest.Timestamp.Start,
		Stanza:          stanza,
		LSNStart:        latest.LSN.Start,
		LSNStop:         latest.LSN.Stop,
		WALStart:        latest.Archive.Start,
		WALStop:         latest.Archive.Stop,
	}
	if latest.Prior != nil {
		data.Prior = *latest.Prior
	}
	return data
}

func parseBackupLabel(output string) string {
	if matches := newBackupLabelRegex.FindStringSubmatch(output); len(matches) > 1 {
		return matches[1]
	}
	return ""
}
