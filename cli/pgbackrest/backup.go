package pgbackrest

import (
	"fmt"

	"pig/cli/postgres"
	"pig/internal/output"

	"github.com/sirupsen/logrus"
)

// Valid backup types
var validBackupTypes = map[string]bool{
	"full": true,
	"diff": true,
	"incr": true,
}

// BackupOptions holds options for backup command.
type BackupOptions struct {
	Type  string // Backup type: full, diff, incr (empty = auto)
	Force bool   // Skip primary role check
}

// Backup streams the native command. A backup can take hours. Do not buffer
// its progress or make its success depend on a second repository request.
func Backup(cfg *Config, opts *BackupOptions) error {
	if failure := validateBackupOptions(opts); failure != nil {
		return backupCheckError(failure)
	}
	effCfg, err := GetEffectiveConfig(cfg)
	if err != nil {
		return err
	}
	if failure := checkBackupRole(effCfg, opts); failure != nil {
		return backupCheckError(failure)
	}
	return RunPgBackRest(effCfg, "backup", buildBackupArgs(opts), true)
}

func backupCheckError(failure *output.Result) error {
	if failure.Detail != "" {
		return fmt.Errorf("%s: %s", failure.Message, failure.Detail)
	}
	return fmt.Errorf("%s", failure.Message)
}

func validateBackupOptions(opts *BackupOptions) *output.Result {
	if opts == nil {
		return output.Fail(output.GenericParamError(output.MODULE_PB), "backup options are required")
	}
	if opts.Type != "" && !validBackupTypes[opts.Type] {
		return output.Fail(output.CodePbInvalidBackupType, "Invalid backup type: "+opts.Type).
			WithDetail("Valid types: full, diff, incr")
	}
	return nil
}

// backupRolePostgresConfig derives the postgres role-detection config from the
// pgBackRest stanza: pg1-path when configured, and the pb-level DBSU. This
// keeps the role probe pointed at the instance the backup actually targets on
// hosts with non-default data directories.
// NOTE: pg1-port is not wired through (postgres.Config has no port field);
// SQL-based detection still probes the default port.
func backupRolePostgresConfig(cfg *Config) *postgres.Config {
	pgConfig := postgres.DefaultConfig()
	if cfg == nil {
		return pgConfig
	}
	if cfg.DbSU != "" {
		pgConfig.DbSU = cfg.DbSU
	}
	if pgPath := GetPgPathFromConfig(cfg.ConfigPath, cfg.Stanza, cfg.DbSU); pgPath != "" {
		pgConfig.PgData = pgPath
	}
	return pgConfig
}

// checkBackupRole checks the instance selected by the stanza unless explicitly bypassed.
func checkBackupRole(cfg *Config, opts *BackupOptions) *output.Result {
	if opts.Force {
		return nil
	}
	role, err := postgres.DetectRole(backupRolePostgresConfig(cfg), &postgres.RoleOptions{})
	if err != nil {
		return output.Fail(output.CodePbBackupFailed, "Cannot verify primary role").
			WithDetail("Check the PostgreSQL instance or use --force to skip this check")
	}
	switch role.Role {
	case postgres.RolePrimary:
		logrus.Infof("confirmed running on primary instance (source: %s)", role.Source)
		return nil
	case postgres.RoleReplica:
		return output.Fail(output.CodePbNotPrimary, "Backup must run on primary instance").
			WithDetail("Current instance is replica (source: " + role.Source + ")")
	default:
		if !role.Alive {
			return output.Fail(output.CodePbPgNotRunning, "PostgreSQL is not running").
				WithDetail("Start PostgreSQL before performing backup")
		}
		return output.Fail(output.CodePbBackupFailed, "Cannot confirm primary role").WithDetail("Use --force to override")
	}
}

// ExpireOptions holds options for expire command.
type ExpireOptions struct {
	Set  string // Specific backup set to delete
	Plan bool   // Preview cleanup plan without deleting backups
}

// Expire cleans up expired backups according to retention policy.
func Expire(cfg *Config, opts *ExpireOptions) error {
	if opts == nil {
		return fmt.Errorf("expire options are required")
	}
	effCfg, err := GetTargetConfig(cfg)
	if err != nil {
		return err
	}

	var args []string
	if opts.Set != "" {
		args = append(args, "--set="+opts.Set)
	}
	if opts.Plan {
		args = append(args, "--dry-run") // pgbackrest native flag
	}

	return RunPgBackRest(effCfg, "expire", args, true)
}

func buildBackupArgs(opts *BackupOptions) []string {
	if opts != nil && opts.Type != "" {
		return []string{"--type=" + opts.Type}
	}
	return nil
}
