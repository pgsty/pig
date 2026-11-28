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

// Backup creates a physical backup.
// Backup can only run on the primary instance.
// Note: pgBackRest automatically determines backup type if not specified:
//   - If no full backup exists: performs full backup
//   - Otherwise: performs incremental backup
func Backup(cfg *Config, opts *BackupOptions) error {
	if opts == nil {
		return fmt.Errorf("backup options are required")
	}
	effCfg, err := GetEffectiveConfig(cfg)
	if err != nil {
		return err
	}

	if opts.Type != "" && !validBackupTypes[opts.Type] {
		return fmt.Errorf("invalid backup type: %s (use: full, diff, incr)", opts.Type)
	}

	if !opts.Force {
		if failure := verifyPrimaryRole(effCfg); failure != nil {
			if failure.detectErr {
				logrus.Warnf("use --force to skip this check")
			}
			return failure.textErr
		}
	}

	return RunPgBackRest(effCfg, "backup", buildBackupArgs(opts), true)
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

// verifyPrimaryRole checks whether the stanza's PostgreSQL instance is primary,
// returning unified diagnostics for both text and structured backup paths.
func verifyPrimaryRole(cfg *Config) *primaryRoleFailure {
	roleResult, err := postgres.DetectRole(backupRolePostgresConfig(cfg), &postgres.RoleOptions{
		Verbose: false,
	})
	if err != nil {
		logrus.Warn("cannot detect PostgreSQL role")
		return &primaryRoleFailure{
			code:      output.CodePbBackupFailed,
			message:   "Cannot verify primary role",
			detail:    "Check the PostgreSQL instance or use --force to skip this check",
			textErr:   fmt.Errorf("cannot verify primary role: %w", err),
			detectErr: true,
		}
	}

	switch roleResult.Role {
	case postgres.RolePrimary:
		logrus.Infof("confirmed running on primary instance (source: %s)", roleResult.Source)
		return nil
	case postgres.RoleReplica:
		return &primaryRoleFailure{
			code:    output.CodePbNotPrimary,
			message: "Backup must run on primary instance",
			detail:  "Current instance is replica (source: " + roleResult.Source + ")",
			textErr: fmt.Errorf("backup should run on primary instance, current is replica (source: %s)", roleResult.Source),
		}
	default:
		if !roleResult.Alive {
			return &primaryRoleFailure{
				code:    output.CodePbPgNotRunning,
				message: "PostgreSQL is not running",
				detail:  "Start PostgreSQL before performing backup",
				textErr: fmt.Errorf("postgresql is not running, cannot perform backup"),
			}
		}
		logrus.Warnf("cannot determine instance role (source: %s)", roleResult.Source)
		return &primaryRoleFailure{
			code:    output.CodePbBackupFailed,
			message: "Cannot confirm primary role",
			detail:  "Use --force to override",
			textErr: fmt.Errorf("cannot confirm primary role, use --force to override"),
		}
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
	effCfg, err := GetEffectiveConfig(cfg)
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

type primaryRoleFailure struct {
	code      int
	message   string
	detail    string
	textErr   error
	detectErr bool
}
