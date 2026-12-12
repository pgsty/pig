package pitr

import (
	"fmt"
	"path/filepath"
	"strconv"
	"strings"

	"pig/cli/pgbackrest"
	"pig/cli/postgres"
	"pig/internal/output"
	"pig/internal/utils"
)

func preCheck(opts *Options) (*SystemState, error) {
	if err := ValidateOptions(opts); err != nil {
		return nil, &PITRError{Code: output.CodePITRInvalidArgs, Err: err}
	}

	// Determine DBSU, pgBackRest config, and data directory.
	dbsu := utils.GetDBSU(opts.DbSU)
	pbConfig, err := effectivePgBackRestConfigFromPITR(opts, dbsu)
	if err != nil {
		return nil, &PITRError{Code: output.CodePITRPrecheckFailed, Err: err}
	}
	managedDataDir := pgbackrest.ResolveDataDir(pbConfig, "")
	dataDir := pgbackrest.ResolveDataDir(pbConfig, opts.DataDir)
	sideRestore, err := classifyPITRSideRestore(dataDir, managedDataDir, func(path string) (string, error) {
		return pitrResolvePathAsDBSU(dbsu, path)
	})
	if err != nil {
		return nil, &PITRError{Code: output.CodePITRPrecheckFailed, Err: err}
	}
	if !sideRestore {
		dataDir = managedDataDir
	}
	if err := validateSideRestorePolicy(sideRestore, opts.NoRestart); err != nil {
		return nil, &PITRError{Code: output.CodePITRPrecheckFailed, Err: err}
	}

	// Check data directory exists and is usable as a restore target.
	exists, initialized := pitrCheckDataDirAsDBSU(dbsu, dataDir)
	if err := validatePITRRestoreTarget(dbsu, dataDir, sideRestore, exists, initialized); err != nil {
		return nil, &PITRError{Code: output.CodePITRPrecheckFailed, Err: err}
	}
	if sideRestore {
		owner, err := pitrDataDirOwnerAsDBSU(dbsu, dataDir)
		if err != nil {
			return nil, &PITRError{Code: output.CodePITRPrecheckFailed, Err: err}
		}
		if err := validatePITRDataDirOwner(dataDir, dbsu, owner); err != nil {
			return nil, &PITRError{Code: output.CodePITRPrecheckFailed, Err: err}
		}
	}

	infos, err := pitrLoadPgBackRestInfo(pbConfig, opts.Set)
	if err != nil {
		return nil, &PITRError{Code: output.CodePITRPrecheckFailed, Err: fmt.Errorf("check available backups: %w", err)}
	}
	if err := validatePgBackRestPreflight(infos, opts); err != nil {
		return nil, &PITRError{Code: output.CodePITRPrecheckFailed, Err: err}
	}

	// Check current state
	patroniActive := utils.IsServiceActive("patroni")
	pgRunning, pgPID := pitrCheckPostgresRunningAsDBSU(dbsu, dataDir)
	if pgRunning && pgPID <= 0 {
		return nil, &PITRError{Code: output.CodePITRPrecheckFailed, Err: fmt.Errorf("cannot verify PostgreSQL running state before restore")}
	}
	server := postgres.Config{PgData: dataDir, DbSU: dbsu}
	if pgRunning || !opts.NoRestart {
		if err := bindRestoreServer(&server, initialized, infos[0], opts); err != nil {
			return nil, &PITRError{Code: output.CodePITRPrecheckFailed, Err: err}
		}
	}

	return &SystemState{
		server:         server,
		PatroniActive:  patroniActive,
		SideRestore:    sideRestore,
		PGRunning:      pgRunning,
		PGPID:          pgPID,
		DataDir:        dataDir,
		ManagedDataDir: managedDataDir,
		DbSU:           dbsu,
		PBConfig:       pbConfig,
	}, nil
}

func bindRestoreServer(cfg *postgres.Config, initialized bool, info pgbackrest.PgBackRestInfo, opts *Options) error {
	emptyMajor := 0
	if !opts.NoRestart {
		major, err := restoreMajor(info, opts.Set)
		if err != nil {
			return err
		}
		if !initialized {
			emptyMajor = major
		}
		cfg.PgVersion = major
	}
	if err := postgres.BindServer(cfg, emptyMajor, !opts.NoRestart); err != nil {
		return fmt.Errorf("check restore target before stopping services: %w. Verify the owning installation or stop the instance manually and use --no-restart", err)
	}
	if !opts.NoRestart && shouldWaitForRecoveryComplete(opts) {
		if _, err := postgres.GetPgClient(cfg); err != nil {
			return fmt.Errorf("cannot verify recovery after restart: %w", err)
		}
	}
	return nil
}

// pgBackRest can choose an older set for a recovery target. Match both IDs
// and never guess a major from the last stanza history entry.
func restoreMajor(info pgbackrest.PgBackRestInfo, set string) (int, error) {
	versions := make(map[pgbackrest.DBRef]int)
	for _, db := range info.DB {
		major, _ := strconv.Atoi(db.Version)
		versions[pgbackrest.DBRef{ID: db.ID, RepoKey: db.RepoKey}] = major
	}
	selected := 0
	for _, backup := range info.Backup {
		if set != "" && backup.Label != set {
			continue
		}
		major := versions[backup.Database]
		if major <= 0 {
			return 0, fmt.Errorf("cannot determine backup PostgreSQL major; verify the backup or use --no-restart")
		}
		if selected != 0 && selected != major {
			return 0, fmt.Errorf("backups span PostgreSQL majors; select a backup set or use --no-restart")
		}
		selected = major
	}
	if selected == 0 {
		return 0, fmt.Errorf("cannot identify the selected backup")
	}
	return selected, nil
}

func effectivePgBackRestConfigFromPITR(opts *Options, dbsu string) (*pgbackrest.Config, error) {
	pbConfig := pgbackrestConfigFromPITR(opts)
	pbConfig.DbSU = dbsu
	return pgbackrest.GetTargetConfig(pbConfig)
}

func pgbackrestConfigFromPITR(opts *Options) *pgbackrest.Config {
	pbConfig := pgbackrest.DefaultConfig()
	if opts == nil {
		return pbConfig
	}
	if opts.Stanza != "" {
		pbConfig.Stanza = opts.Stanza
	}
	if opts.ConfigPath != "" {
		pbConfig.ConfigPath = opts.ConfigPath
	}
	if opts.Repo != "" {
		pbConfig.Repo = opts.Repo
	}
	if opts.DbSU != "" {
		pbConfig.DbSU = opts.DbSU
	}
	return pbConfig
}

func classifyPITRSideRestore(dataDir string, managedDataDir string, resolver func(string) (string, error)) (bool, error) {
	if dataDir == "" {
		return false, nil
	}
	if managedDataDir == "" {
		managedDataDir = postgres.DefaultPgData
	}

	if filepath.Clean(dataDir) == filepath.Clean(managedDataDir) {
		return false, nil
	}
	if resolver == nil {
		return true, nil
	}

	resolvedDataDir, dataErr := resolver(dataDir)
	resolvedManagedDataDir, managedErr := resolver(managedDataDir)
	if dataErr != nil || resolvedDataDir == "" {
		return true, nil
	}
	if filepath.Clean(resolvedDataDir) == filepath.Clean(managedDataDir) {
		return false, nil
	}
	if managedErr != nil || resolvedManagedDataDir == "" {
		return true, nil
	}
	if filepath.Clean(resolvedDataDir) == filepath.Clean(resolvedManagedDataDir) {
		return false, nil
	}
	return true, nil
}

func validatePITRDataDir(dataDir string, explicitCustom bool, exists bool, initialized bool) error {
	if !exists {
		return fmt.Errorf("data directory %s does not exist", dataDir)
	}
	if !explicitCustom && !initialized {
		return fmt.Errorf("data directory %s is not initialized (no PG_VERSION)", dataDir)
	}
	return nil
}

func validatePITRRestoreTarget(dbsu string, dataDir string, sideRestore bool, exists bool, initialized bool) error {
	if err := validatePITRDataDir(dataDir, sideRestore, exists, initialized); err == nil {
		return nil
	} else if sideRestore {
		if !exists {
			return fmt.Errorf("%w\nHint: Pig does not create side-restore directories automatically; run: %s", err, sideRestorePrepareCommand(dbsu, dataDir))
		}
		return err
	} else if !exists {
		return err
	}

	empty, err := pitrDataDirEmptyAsDBSU(dbsu, dataDir)
	if err != nil {
		return fmt.Errorf("check whether managed data directory %s is empty: %w", dataDir, err)
	}
	if !empty {
		return fmt.Errorf("data directory %s is not initialized (no PG_VERSION) and is not empty", dataDir)
	}
	owner, err := pitrDataDirOwnerAsDBSU(dbsu, dataDir)
	if err != nil {
		return err
	}
	return validatePITRDataDirOwnerFor(dataDir, dbsu, owner, "managed")
}

func dataDirOwnerAsDBSU(dbsu string, dataDir string) (string, error) {
	out, err := utils.DBSUCommandStdout(dbsu, []string{"stat", "-L", "-c", "%U", dataDir})
	if err != nil {
		return "", fmt.Errorf("check data directory owner: %w", err)
	}
	return strings.TrimSpace(out), nil
}

func dataDirEmptyAsDBSU(dbsu string, dataDir string) (bool, error) {
	empty, err := utils.IsDirEmptyAsDBSU(dbsu, dataDir)
	if err != nil {
		return false, fmt.Errorf("check data directory empty: %w", err)
	}
	return empty, nil
}

func validatePITRDataDirOwner(dataDir string, dbsu string, owner string) error {
	return validatePITRDataDirOwnerFor(dataDir, dbsu, owner, "custom")
}

func validatePITRDataDirOwnerFor(dataDir string, dbsu string, owner string, kind string) error {
	if owner != dbsu {
		quotedDataDir := utils.ShellQuoteArg(dataDir)
		return fmt.Errorf("%s data directory %s is owned by %s; run: chown %s %s && chmod 700 %s", kind, dataDir, owner, dbsu, quotedDataDir, quotedDataDir)
	}
	return nil
}

func sideRestorePrepareCommand(dbsu string, dataDir string) string {
	quotedDataDir := utils.ShellQuoteArg(dataDir)
	return fmt.Sprintf("install -d -m 700 -o %s -g %s %s", dbsu, dbsu, quotedDataDir)
}

func validateSideRestorePolicy(sideRestore bool, noRestart bool) error {
	if sideRestore && !noRestart {
		return fmt.Errorf("custom data directory PITR requires --no-restart because restored config keeps the original port; start it manually with pg_ctl -D <dir> -o \"-p <free-port>\" start")
	}
	return nil
}

func validatePITRTargetActionPolicy(opts *Options) error {
	if opts == nil {
		return nil
	}
	if opts.TargetAction == "shutdown" && !opts.NoRestart {
		return fmt.Errorf("pitr --target-action=shutdown requires --no-restart because PostgreSQL exits after reaching the recovery target")
	}
	return nil
}

func validatePgBackRestPreflight(infos []pgbackrest.PgBackRestInfo, opts *Options) error {
	if len(infos) == 0 {
		return fmt.Errorf("pgbackrest info returned no stanza")
	}

	info := infos[0]
	if info.Status.Code != 0 {
		return fmt.Errorf("pgbackrest stanza %s status is not ok: %s", info.Name, info.Status.Message)
	}
	if len(info.Backup) == 0 {
		return fmt.Errorf("pgbackrest stanza %s has no backups", info.Name)
	}
	if opts != nil && opts.Set != "" {
		for _, backup := range info.Backup {
			if backup.Label == opts.Set {
				return nil
			}
		}
		return fmt.Errorf("pgbackrest backup set %s not found", opts.Set)
	}
	return nil
}

func shouldManagePatroni(patroniActive bool, sideRestore bool) bool {
	return patroniActive && !sideRestore
}

func ValidateOptions(opts *Options) error {
	if opts == nil {
		return fmt.Errorf("pitr options cannot be nil")
	}
	if err := pgbackrest.ValidateRestoreOptions(restoreOptionsFromPITR(opts)); err != nil {
		return err
	}
	return validatePITRTargetActionPolicy(opts)
}
