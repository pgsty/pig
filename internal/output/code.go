package output

// Status code structure follows the 222 pattern: MMCCNN
// MM: Module code (00-99)
// CC: Category code (00-99)
// NN: Specific error code (00-99)

// Module codes (MM) - identifies which subsystem generated the result
// Module codes start from 10 to avoid octal literal issues (no leading zeros)
const (
	MODULE_EXT    = 100000 // Extension management (MM=10)
	MODULE_REPO   = 110000 // Repository management (MM=11)
	MODULE_BUILD  = 120000 // Build system (MM=12)
	MODULE_PG     = 130000 // PostgreSQL control (MM=13)
	MODULE_PB     = 140000 // pgBackRest (MM=14)
	MODULE_PT     = 150000 // Patroni (MM=15)
	MODULE_PITR   = 160000 // PITR recovery (MM=16)
	MODULE_PE     = 170000 // pg_exporter (MM=17)
	MODULE_CTX    = 180000 // Context (MM=18)
	MODULE_FORK   = 190000 // PostgreSQL fork/clone operations (MM=19)
	MODULE_STY    = 200000 // Pigsty management (MM=20)
	MODULE_DO     = 210000 // Task orchestration (MM=21)
	MODULE_PGSQL  = 220000 // Pigsty cluster operations
	MODULE_NODE   = 230000
	MODULE_INFRA  = 240000
	MODULE_ETCD   = 250000
	MODULE_REDIS  = 260000
	MODULE_CONFIG = 900000 // Configuration system (MM=90)
	MODULE_SYSTEM = 990000 // System-level errors (MM=99)
)

// Category codes (CC) - classifies the type of result/error
const (
	CAT_SUCCESS   = 0    // Success/informational
	CAT_PARAM     = 100  // Parameter/usage errors
	CAT_PERM      = 200  // Permission errors
	CAT_DEPEND    = 300  // Dependency errors
	CAT_NETWORK   = 400  // Network errors
	CAT_RESOURCE  = 500  // Resource errors
	CAT_STATE     = 600  // State errors
	CAT_CONFIG    = 700  // Configuration errors
	CAT_OPERATION = 800  // Operation errors
	CAT_INTERNAL  = 900  // Internal errors
	CAT_CONFIRM   = 1000 // Confirmation required (destructive op, fail-closed)
)

// Generic fallback codes: NN=99 is reserved in CAT_PARAM and CAT_OPERATION of
// every module for cmd-layer envelope errors that carry no more specific
// classification. Named Code* constants must never allocate NN=99, so these
// derived codes cannot collide with them. (The envelope helpers previously
// minted NN=1, which collided with codes like CodePgStartFailed and
// CodePtListFailed, and reused retired values.)

// GenericParamError returns the module's reserved generic parameter-error code (MM_01_99).
func GenericParamError(module int) int { return module + CAT_PARAM + 99 }

// GenericOpFailed returns the module's reserved generic operation-failure code (MM_08_99).
func GenericOpFailed(module int) int { return module + CAT_OPERATION + 99 }

// Confirmation-required codes (CAT_CONFIRM, CC=10): a destructive command was
// invoked in structured output mode without --yes/--force. Mapped to exit code 7,
// distinct from parameter errors (exit 2), so automation can tell "retry the
// identical command with --yes" apart from "arguments invalid, do not retry".
const (
	CodeDoConfirmationRequired   = MODULE_DO + CAT_CONFIRM + 1   // 211001
	CodeRepoConfirmationRequired = MODULE_REPO + CAT_CONFIRM + 1 // 111001
	CodePgConfirmationRequired   = MODULE_PG + CAT_CONFIRM + 1   // 131001
	CodePbConfirmationRequired   = MODULE_PB + CAT_CONFIRM + 1   // 141001
	CodePtConfirmationRequired   = MODULE_PT + CAT_CONFIRM + 1   // 151001
	CodePITRConfirmationRequired = MODULE_PITR + CAT_CONFIRM + 1 // 161001
	CodeForkConfirmationRequired = MODULE_FORK + CAT_CONFIRM + 1 // 191001
)

// Extension module specific codes (MODULE_EXT = 100000)
const (
	CodeExtensionNotFound         = MODULE_EXT + CAT_RESOURCE + 1  // Extension not found in catalog
	CodeExtensionNoPackage        = MODULE_EXT + CAT_RESOURCE + 2  // Extension has no package for current OS/PG
	CodeExtensionCatalogError     = MODULE_EXT + CAT_CONFIG + 1    // Catalog loading/parsing error
	CodeExtensionNoPG             = MODULE_EXT + CAT_STATE + 1     // No PostgreSQL installation found
	CodeExtensionUnsupportedOS    = MODULE_EXT + CAT_STATE + 2     // Operating system not supported
	CodeExtensionPgConfigError    = MODULE_EXT + CAT_STATE + 3     // pg_config detection/validation error
	CodeExtensionInvalidArgs      = MODULE_EXT + CAT_PARAM + 1     // Invalid or missing arguments
	CodeExtensionProtectedPackage = MODULE_EXT + CAT_PARAM + 2     // Removal requires an explicit kernel/package-group alias
	CodeExtensionInstallFailed    = MODULE_EXT + CAT_OPERATION + 1 // Package manager installation failed
	CodeExtensionRemoveFailed     = MODULE_EXT + CAT_OPERATION + 2 // Package manager removal failed
	CodeExtensionUpdateFailed     = MODULE_EXT + CAT_OPERATION + 3 // Package manager update failed
	CodeExtensionImportFailed     = MODULE_EXT + CAT_OPERATION + 4 // Package download/import failed
	CodeExtensionLinkFailed       = MODULE_EXT + CAT_OPERATION + 5 // PostgreSQL link/unlink failed
	CodeExtensionReloadFailed     = MODULE_EXT + CAT_OPERATION + 6 // Catalog reload failed
)

// Repository module specific codes (MODULE_REPO = 110000)
const (
	CodeRepoInvalidArgs       = MODULE_REPO + CAT_PARAM + 1     // Invalid or missing arguments
	CodeRepoNotFound          = MODULE_REPO + CAT_RESOURCE + 1  // Repository not found
	CodeRepoModuleNotFound    = MODULE_REPO + CAT_RESOURCE + 2  // Module not found
	CodeRepoPackageNotFound   = MODULE_REPO + CAT_RESOURCE + 3  // Offline package not found
	CodeRepoDirNotFound       = MODULE_REPO + CAT_RESOURCE + 4  // Directory not found
	CodeRepoManagerError      = MODULE_REPO + CAT_CONFIG + 1    // Repository manager initialization error
	CodeRepoUnsupportedOS     = MODULE_REPO + CAT_STATE + 1     // Operating system not supported for repo operations
	CodeRepoAddFailed         = MODULE_REPO + CAT_OPERATION + 1 // Add repository failed
	CodeRepoBackupFailed      = MODULE_REPO + CAT_OPERATION + 2 // Backup repository failed
	CodeRepoUpdateFailed      = MODULE_REPO + CAT_OPERATION + 3 // Update cache failed
	CodeRepoRemoveFailed      = MODULE_REPO + CAT_OPERATION + 4 // Remove repository failed
	CodeRepoCacheUpdateFailed = MODULE_REPO + CAT_OPERATION + 5 // Cache update failed
	CodeRepoCreateFailed      = MODULE_REPO + CAT_OPERATION + 6 // Create local repository failed
	CodeRepoBootFailed        = MODULE_REPO + CAT_OPERATION + 7 // Boot from offline package failed
	CodeRepoCacheFailed       = MODULE_REPO + CAT_OPERATION + 8 // Cache/pack operation failed
	CodeRepoReloadFailed      = MODULE_REPO + CAT_OPERATION + 9 // Reload catalog failed
)

// PostgreSQL module specific codes (MODULE_PG = 130000)
const (
	// Status command codes (13_06_xx - State category)
	CodePgStatusNotRunning       = MODULE_PG + CAT_STATE + 1    // PostgreSQL is not running
	CodePgStatusNotInitialized   = MODULE_PG + CAT_STATE + 2    // Data directory not initialized
	CodePgStatusDataDirNotFound  = MODULE_PG + CAT_RESOURCE + 1 // Data directory not found
	CodePgInitDirExists          = MODULE_PG + CAT_RESOURCE + 2 // Data directory already initialized
	CodePgStatusPermissionDenied = MODULE_PG + CAT_PERM + 1     // Permission denied reading status

	// Control operation state errors (13_06_xx - State category)
	CodePgAlreadyRunning      = MODULE_PG + CAT_STATE + 3 // retired: start already-running is OK with already=true; value reserved, do not reuse
	CodePgAlreadyStopped      = MODULE_PG + CAT_STATE + 4 // retired: stop already-stopped is OK with already=true; value reserved, do not reuse
	CodePgNotRunning          = MODULE_PG + CAT_STATE + 5 // PostgreSQL not running (reload/restart failed)
	CodePgInitRunningConflict = MODULE_PG + CAT_STATE + 6 // PostgreSQL running, cannot init with --force

	// Control operation errors (13_08_xx - Operation category)
	CodePgStartFailed       = MODULE_PG + CAT_OPERATION + 1 // pg_ctl start failed
	CodePgStopFailed        = MODULE_PG + CAT_OPERATION + 2 // pg_ctl stop failed
	CodePgRestartFailed     = MODULE_PG + CAT_OPERATION + 3 // pg_ctl restart failed
	CodePgReloadFailed      = MODULE_PG + CAT_OPERATION + 4 // pg_ctl reload failed
	CodePgTimeout           = MODULE_PG + CAT_OPERATION + 5 // Operation timed out
	CodePgInitFailed        = MODULE_PG + CAT_OPERATION + 6 // initdb failed
	CodePgPromoteFailed     = MODULE_PG + CAT_OPERATION + 7 // pg_ctl promote failed
	CodePgStatusProbeFailed = MODULE_PG + CAT_OPERATION + 8 // Status metadata or process probe failed

	// Permission errors (13_02_xx - Permission category)
	CodePgPermissionDenied = MODULE_PG + CAT_PERM + 2 // Permission denied executing pg_ctl

	// Dependency errors (13_03_xx - Dependency category)
	CodePgNotFound = MODULE_PG + CAT_DEPEND + 1 // PostgreSQL installation not found

	// Promote-specific state errors (13_06_xx - State category)
	CodePgAlreadyPrimary           = MODULE_PG + CAT_STATE + 7  // Instance is already primary (promote unnecessary)
	CodePgReplicationNotConfigured = MODULE_PG + CAT_CONFIG + 1 // Replication not configured (cannot determine role)

	// Tune command codes (13_01_1x - Param, 13_05_1x - Resource, 13_08_1x - Operation)
	CodePgTuneInvalidProfile = MODULE_PG + CAT_PARAM + 10    // Invalid tune profile
	CodePgTuneInvalidRatio   = MODULE_PG + CAT_PARAM + 11    // Invalid shmem-ratio value
	CodePgTuneDetectFailed   = MODULE_PG + CAT_RESOURCE + 10 // Hardware detection failed
)

// pgBackRest module specific codes (MODULE_PB = 140000)
const (
	// Parameter errors (14_01_xx - Param category)
	CodePbInvalidBackupType    = MODULE_PB + CAT_PARAM + 1 // Invalid backup type specified
	CodePbInvalidRestoreParams = MODULE_PB + CAT_PARAM + 2 // Invalid restore parameters
	// NOTE: NN=3 was CodePbStanzaDeleteRequiresForce (pre-release), folded into
	// CodePbConfirmationRequired (CAT_CONFIRM); value retired, do not reuse.
	CodePbInvalidInfoParams = MODULE_PB + CAT_PARAM + 4 // Invalid info command parameters
	CodePbAmbiguousStanza   = MODULE_PB + CAT_PARAM + 5 // Multiple stanzas configured, explicit --stanza required

	// Permission errors (14_02_xx - Permission category)
	CodePbPermissionDenied = MODULE_PB + CAT_PERM + 1 // Permission denied accessing pgBackRest

	// Dependency errors (14_03_xx - Depend category)
	CodePbNoBaseBackup = MODULE_PB + CAT_DEPEND + 1 // No base backup exists for incremental backup

	// Resource errors (14_05_xx - Resource category)
	CodePbStanzaNotFound = MODULE_PB + CAT_RESOURCE + 1 // Stanza not found or not configured
	CodePbBackupNotFound = MODULE_PB + CAT_RESOURCE + 2 // Specified backup not found

	// State errors (14_06_xx - State category)
	CodePbNotPrimary    = MODULE_PB + CAT_STATE + 1 // Instance is not primary, backup requires primary
	CodePbPgNotRunning  = MODULE_PB + CAT_STATE + 2 // PostgreSQL is not running
	CodePbPgRunning     = MODULE_PB + CAT_STATE + 3 // PostgreSQL is running (cannot restore)
	CodePbStanzaExists  = MODULE_PB + CAT_STATE + 4 // Stanza already exists (use --force)
	CodePbPatroniActive = MODULE_PB + CAT_STATE + 5 // Patroni is active for managed PGDATA (use pig pitr)

	// Configuration errors (14_07_xx - Config category)
	CodePbConfigNotFound = MODULE_PB + CAT_CONFIG + 1 // pgBackRest configuration file not found

	// Operation errors (14_08_xx - Operation category)
	CodePbInfoFailed          = MODULE_PB + CAT_OPERATION + 1 // Info command execution failed
	CodePbBackupFailed        = MODULE_PB + CAT_OPERATION + 2 // Backup command execution failed
	CodePbRestoreFailed       = MODULE_PB + CAT_OPERATION + 3 // Restore command execution failed
	CodePbStanzaCreateFailed  = MODULE_PB + CAT_OPERATION + 4 // Stanza create failed
	CodePbStanzaUpgradeFailed = MODULE_PB + CAT_OPERATION + 5 // Stanza upgrade failed
	CodePbStanzaDeleteFailed  = MODULE_PB + CAT_OPERATION + 6 // Stanza delete failed
)

// Patroni module specific codes (MODULE_PT = 150000)
const (
	// Dependency errors (15_03_xx - Depend category)
	CodePtNotFound = MODULE_PT + CAT_DEPEND + 1 // patronictl not found in PATH

	// Permission errors (15_02_xx - Permission category)
	CodePtPermDenied = MODULE_PT + CAT_PERM + 1 // Permission denied accessing patronictl

	// State errors (15_06_xx - State category)
	CodePtNotRunning = MODULE_PT + CAT_STATE + 1 // Patroni is not running

	// Configuration errors (15_07_xx - Config category)
	CodePtConfigNotFound      = MODULE_PT + CAT_CONFIG + 1 // Patroni config file not found
	CodePtScopeMissing        = MODULE_PT + CAT_CONFIG + 2 // Patroni cluster scope missing from config
	CodePtConfigResolveFailed = MODULE_PT + CAT_CONFIG + 3 // Patroni cluster scope resolution failed
	CodePtConfigReadFailed    = MODULE_PT + CAT_CONFIG + 4 // Patroni config read failed

	// Operation errors (15_08_xx - Operation category)
	CodePtListFailed       = MODULE_PT + CAT_OPERATION + 1 // patronictl list execution failed
	CodePtParseFailed      = MODULE_PT + CAT_OPERATION + 2 // patronictl output parse failed
	CodePtStatusFailed     = MODULE_PT + CAT_OPERATION + 3 // patronictl status command failed
	CodePtConfigShowFailed = MODULE_PT + CAT_OPERATION + 4 // patronictl show-config execution failed
	CodePtSwitchoverFailed = MODULE_PT + CAT_OPERATION + 5 // patronictl switchover execution failed
	CodePtFailoverFailed   = MODULE_PT + CAT_OPERATION + 6 // patronictl failover execution failed

	// Parameter errors (15_01_xx - Param category)
	// NOTE: NN=1,2,5,6 were the pre-release *NeedForce codes, folded into
	// CodePtConfirmationRequired (CAT_CONFIRM); values retired, do not reuse.
	CodePtInvalidConfigAction  = MODULE_PT + CAT_PARAM + 3 // invalid pt config action
	CodePtWatchModeUnsupported = MODULE_PT + CAT_PARAM + 4 // watch mode is unsupported in structured output
)

// PITR module specific codes (MODULE_PITR = 160000)
const (
	CodePITRInvalidArgs    = MODULE_PITR + CAT_PARAM + 1     // Invalid or missing arguments (160101)
	CodePITRNoBackup       = MODULE_PITR + CAT_DEPEND + 1    // Backup not found or unavailable (160301)
	CodePITRPrecheckFailed = MODULE_PITR + CAT_STATE + 1     // Pre-check/validation failed (160601)
	CodePITRPgRunning      = MODULE_PITR + CAT_STATE + 2     // PostgreSQL cannot be stopped (160602)
	CodePITRStopFailed     = MODULE_PITR + CAT_OPERATION + 1 // Stop services failed (160801)
	CodePITRRestoreFailed  = MODULE_PITR + CAT_OPERATION + 2 // Restore failed (160802)
	CodePITRStartFailed    = MODULE_PITR + CAT_OPERATION + 3 // Start PostgreSQL failed (160803)
	CodePITRPostFailed     = MODULE_PITR + CAT_OPERATION + 4 // Post-restore steps failed (160804)
)

// Fork module specific codes (MODULE_FORK = 190000)
const (
	CodeForkInvalidArgs       = MODULE_FORK + CAT_PARAM + 1     // Invalid or missing arguments
	CodeForkPermissionDenied  = MODULE_FORK + CAT_PERM + 1      // Permission denied
	CodeForkDependencyMissing = MODULE_FORK + CAT_DEPEND + 1    // Required tool or capability missing
	CodeForkSourceNotFound    = MODULE_FORK + CAT_RESOURCE + 1  // Source data directory or database not found
	CodeForkDestExists        = MODULE_FORK + CAT_RESOURCE + 2  // Destination already exists
	CodeForkPortInUse         = MODULE_FORK + CAT_STATE + 1     // Destination port is already in use
	CodeForkPrecheckFailed    = MODULE_FORK + CAT_STATE + 2     // Pre-check failed
	CodeForkBackupFailed      = MODULE_FORK + CAT_OPERATION + 1 // Backup API phase failed
	CodeForkCopyFailed        = MODULE_FORK + CAT_OPERATION + 2 // Data copy failed
	CodeForkConfigFailed      = MODULE_FORK + CAT_OPERATION + 3 // Fork configuration failed
	CodeForkStartFailed       = MODULE_FORK + CAT_OPERATION + 4 // Forked instance start failed
	CodeForkVerifyFailed      = MODULE_FORK + CAT_OPERATION + 5 // Post-fork verification failed
	CodeForkDatabaseFailed    = MODULE_FORK + CAT_OPERATION + 6 // Database-level clone failed
	CodeForkStopFailed        = MODULE_FORK + CAT_OPERATION + 7 // Forked instance stop failed
	CodeForkRemoveFailed      = MODULE_FORK + CAT_OPERATION + 8 // Forked instance removal failed
)

// Context module specific codes (MODULE_CTX = 180000)
const (
	CodeCtxInvalidModule    = MODULE_CTX + CAT_PARAM + 1     // Invalid module name
	CodeCtxPermissionDenied = MODULE_CTX + CAT_PERM + 1      // Permission denied accessing resources
	CodeCtxCollectionFailed = MODULE_CTX + CAT_OPERATION + 1 // Information collection failed
)

// Pigsty module specific codes (MODULE_STY = 200000)
const (
	CodeStyConfigureInvalidArgs        = MODULE_STY + CAT_PARAM + 1      // Invalid configure arguments
	CodeStyEditInvalidArgs             = MODULE_STY + CAT_PARAM + 2      // Invalid inventory edit arguments
	CodeStyValidateInvalidArgs         = MODULE_STY + CAT_PARAM + 3      // Invalid inventory validation arguments
	CodeStyInventoryListInvalidArgs    = MODULE_STY + CAT_PARAM + 4      // Invalid inventory list arguments
	CodeStyInventoryShowInvalidArgs    = MODULE_STY + CAT_PARAM + 5      // Invalid inventory show arguments
	CodeStyCheckInvalidArgs            = MODULE_STY + CAT_PARAM + 6      // Invalid Check profile or probe arguments
	CodeStyGrafanaInvalidArgs          = MODULE_STY + CAT_PARAM + 7      // Invalid Grafana connection, scope, or dump arguments
	CodeStyCMDBInvalidArgs             = MODULE_STY + CAT_PARAM + 8      // Invalid CMDB source or operation arguments
	CodeStyInitInvalidArgs             = MODULE_STY + CAT_PARAM + 9      // Invalid Pigsty init version or option combination
	CodeStyReleaseInvalidArgs          = MODULE_STY + CAT_PARAM + 10     // Invalid Pigsty release selector or version
	CodeStySetupInvalidArgs            = MODULE_STY + CAT_PARAM + 11     // Invalid setup options or template inputs
	CodeInventorySummaryInvalidArgs    = MODULE_STY + CAT_PARAM + 12     // Inventory summary requires a static source
	CodeStyDeployInvalidArgs           = MODULE_STY + CAT_PARAM + 13     // Invalid playbook or project selector
	CodeStyVerifyInvalidArgs           = MODULE_STY + CAT_PARAM + 14     // Invalid verification source
	CodeStyCheckPermissionDenied       = MODULE_STY + CAT_PERM + 1       // Check observed a permission or privilege failure
	CodeStyGrafanaPermissionDenied     = MODULE_STY + CAT_PERM + 2       // Grafana rejected credentials or authorization
	CodeStyCMDBPermissionDenied        = MODULE_STY + CAT_PERM + 3       // CMDB connection or private file permissions are insufficient
	CodeStyBootstrapPermissionDenied   = MODULE_STY + CAT_PERM + 4       // Bootstrap could not obtain or retain root privileges
	CodeStyCheckDependencyMissing      = MODULE_STY + CAT_DEPEND + 1     // A required local Check executable is unavailable
	CodeStyDeployDependencyMissing     = MODULE_STY + CAT_DEPEND + 2     // ansible-playbook is unavailable
	CodeStyCheckNetworkFailed          = MODULE_STY + CAT_NETWORK + 1    // A selected target failed its TCP reachability probe
	CodeStyGrafanaNetworkFailed        = MODULE_STY + CAT_NETWORK + 2    // Grafana endpoint could not be reached within bounds
	CodeStyCMDBConnectionFailed        = MODULE_STY + CAT_NETWORK + 3    // Native PostgreSQL CMDB could not be reached within bounds
	CodeStyReleaseMetadataUnavailable  = MODULE_STY + CAT_NETWORK + 4    // Release metadata endpoints are unavailable
	CodeStySetupDownloadFailed         = MODULE_STY + CAT_NETWORK + 5    // Could not retrieve the selected source
	CodeStyConfigureTemplateNotFound   = MODULE_STY + CAT_RESOURCE + 1   // Configure template file not found
	CodeStyInventoryNotFound           = MODULE_STY + CAT_RESOURCE + 2   // Inventory file not found
	CodeStyCheckResourceMissing        = MODULE_STY + CAT_RESOURCE + 3   // Pigsty home or required project layout is unavailable
	CodeStyGrafanaResourceMissing      = MODULE_STY + CAT_RESOURCE + 4   // Grafana dashboard path or dump destination is unavailable
	CodeStyBootstrapResourceMissing    = MODULE_STY + CAT_RESOURCE + 5   // A native Bootstrap package-manager or source resource is unavailable
	CodeStyConfigureResourceMissing    = MODULE_STY + CAT_RESOURCE + 6   // Pigsty home or configure template is unavailable
	CodeStyDeployResourceMissing       = MODULE_STY + CAT_RESOURCE + 7   // Pigsty home, inventory, or playbook is unavailable
	CodeStyInventoryInvalid            = MODULE_STY + CAT_CONFIG + 1     // Inventory YAML or semantics are invalid
	CodeStyValidationFailed            = MODULE_STY + CAT_CONFIG + 2     // Inventory validation reported diagnostics
	CodeStyCheckValidationFailed       = MODULE_STY + CAT_CONFIG + 3     // Check found an invalid active Inventory
	CodeStyGrafanaConfigInvalid        = MODULE_STY + CAT_CONFIG + 4     // Grafana dashboard or connection configuration is invalid
	CodeStyCMDBConfigInvalid           = MODULE_STY + CAT_CONFIG + 5     // CMDB source or connection configuration is invalid
	CodeStyCMDBUnrepresentable         = MODULE_STY + CAT_CONFIG + 6     // Inventory cannot be represented by the existing CMDB
	CodeStyCMDBSchemaInvalid           = MODULE_STY + CAT_CONFIG + 7     // Existing Pigsty CMDB baseline is invalid
	CodeInventoryDraft                 = MODULE_STY + CAT_CONFIG + 8     // Valid declarations still require review
	CodeStyEditConflict                = MODULE_STY + CAT_STATE + 1      // Inventory changed during an edit session
	CodeStyGrafanaPlanChanged          = MODULE_STY + CAT_STATE + 2      // Grafana clean plan changed before interactive application
	CodeStyInitTargetExists            = MODULE_STY + CAT_STATE + 3      // Pigsty init target already exists without --force
	CodeStyCMDBSourceChanged           = MODULE_STY + CAT_STATE + 6      // Static source bytes changed during a planned operation
	CodeStySetupConflict               = MODULE_STY + CAT_STATE + 7      // Unsafe target or changed project
	CodeStyConfigureConflict           = MODULE_STY + CAT_STATE + 8      // Output changed during configuration
	CodeStyVerifyIncomplete            = MODULE_STY + CAT_STATE + 9      // No conclusive service observations
	CodeStyConfigureFailed             = MODULE_STY + CAT_OPERATION + 1  // Configure generation failed
	CodeStyConfigureWriteFailed        = MODULE_STY + CAT_OPERATION + 2  // Configure output write failed
	CodeStyEditFailed                  = MODULE_STY + CAT_OPERATION + 3  // Editor or fragment replacement failed
	CodeStyEditWriteFailed             = MODULE_STY + CAT_OPERATION + 4  // Edited inventory could not be written
	CodeStyInventoryReadFailed         = MODULE_STY + CAT_OPERATION + 5  // Inventory could not be read
	CodeStyCheckProbeFailed            = MODULE_STY + CAT_OPERATION + 6  // A bounded local or Ansible Check probe failed
	CodeStyCheckSSHFailed              = MODULE_STY + CAT_OPERATION + 7  // An allowlisted SSH observation failed
	CodeStyGrafanaPartialFailure       = MODULE_STY + CAT_OPERATION + 8  // Grafana batch completed with per-object failures
	CodeStyGrafanaDumpFailed           = MODULE_STY + CAT_OPERATION + 9  // Grafana dashboard export failed
	CodeStyCMDBOperationFailed         = MODULE_STY + CAT_OPERATION + 10 // Native CMDB transaction or verification failed
	CodeStyCMDBOutputFailed            = MODULE_STY + CAT_OPERATION + 11 // Private CMDB output could not be committed
	CodeStyInitFailed                  = MODULE_STY + CAT_OPERATION + 12 // Pigsty source download, staging, or commit failed
	CodeStyBootstrapFailed             = MODULE_STY + CAT_OPERATION + 13 // Pigsty bootstrap execution failed
	CodeStyReleaseDownloadFailed       = MODULE_STY + CAT_OPERATION + 15 // Pigsty release download failed
	CodeStyDeployFailed                = MODULE_STY + CAT_OPERATION + 16 // ansible-playbook execution failed
	CodeStyDeployNoHosts               = MODULE_STY + CAT_OPERATION + 18 // Completed recap reports zero hosts
	CodeStyVerifyFailed                = MODULE_STY + CAT_OPERATION + 19 // A service observation failed
	CodeStySetupFailed                 = MODULE_STY + CAT_OPERATION + 17 // Setup stage failed
	CodeStyGrafanaConfirmationRequired = MODULE_STY + CAT_CONFIRM + 1    // Grafana deletion requires explicit confirmation
	CodeStyCMDBConfirmationRequired    = MODULE_STY + CAT_CONFIRM + 2    // CMDB mutation requires explicit consent
	CodeStyConfConfirmationRequired    = MODULE_STY + CAT_CONFIRM + 5    // Replacing an existing inventory
	CodeStySetupConfirmationRequired   = MODULE_STY + CAT_CONFIRM + 4    // Controller changes require consent
	CodeStyInitEULARequired            = MODULE_STY + CAT_CONFIRM + 3    // Pigsty Pro init requires explicit EULA acceptance
)

// Inventory is a top-level command domain but retains the frozen MODULE_STY
// wire range for compatibility. New Inventory code should use these canonical
// names; CodeSty* aliases remain available to existing consumers.
const (
	MODULE_INVENTORY = MODULE_STY

	CodeInventoryEditInvalidArgs          = CodeStyEditInvalidArgs
	CodeInventoryValidateInvalidArgs      = CodeStyValidateInvalidArgs
	CodeInventoryListInvalidArgs          = CodeStyInventoryListInvalidArgs
	CodeInventoryShowInvalidArgs          = CodeStyInventoryShowInvalidArgs
	CodeInventoryCheckInvalidArgs         = CodeStyCheckInvalidArgs
	CodeInventoryCMDBInvalidArgs          = CodeStyCMDBInvalidArgs
	CodeInventoryCheckPermissionDenied    = CodeStyCheckPermissionDenied
	CodeInventoryCMDBPermissionDenied     = CodeStyCMDBPermissionDenied
	CodeInventoryCheckDependencyMissing   = CodeStyCheckDependencyMissing
	CodeInventoryCheckNetworkFailed       = CodeStyCheckNetworkFailed
	CodeInventoryCMDBConnectionFailed     = CodeStyCMDBConnectionFailed
	CodeInventoryNotFound                 = CodeStyInventoryNotFound
	CodeInventoryCheckResourceMissing     = CodeStyCheckResourceMissing
	CodeInventoryInvalid                  = CodeStyInventoryInvalid
	CodeInventoryValidationFailed         = CodeStyValidationFailed
	CodeInventoryCheckValidationFailed    = CodeStyCheckValidationFailed
	CodeInventoryCMDBConfigInvalid        = CodeStyCMDBConfigInvalid
	CodeInventoryCMDBUnrepresentable      = CodeStyCMDBUnrepresentable
	CodeInventoryCMDBSchemaInvalid        = CodeStyCMDBSchemaInvalid
	CodeInventoryEditConflict             = CodeStyEditConflict
	CodeInventoryCMDBSourceChanged        = CodeStyCMDBSourceChanged
	CodeInventoryEditFailed               = CodeStyEditFailed
	CodeInventoryEditWriteFailed          = CodeStyEditWriteFailed
	CodeInventoryReadFailed               = CodeStyInventoryReadFailed
	CodeInventoryCheckProbeFailed         = CodeStyCheckProbeFailed
	CodeInventoryCheckSSHFailed           = CodeStyCheckSSHFailed
	CodeInventoryCMDBOperationFailed      = CodeStyCMDBOperationFailed
	CodeInventoryCMDBOutputFailed         = CodeStyCMDBOutputFailed
	CodeInventoryCMDBConfirmationRequired = CodeStyCMDBConfirmationRequired
)

// System module specific codes (MODULE_SYSTEM = 990000)
const (
	CodeSystemInvalidArgs   = MODULE_SYSTEM + CAT_PARAM + 1     // Invalid command/flag/arguments
	CodeSystemConfigInvalid = MODULE_SYSTEM + CAT_CONFIG + 1    // PIG configuration initialization failed
	CodeSystemCommandFailed = MODULE_SYSTEM + CAT_OPERATION + 1 // Unclassified command execution failure
)

// ExitCode converts a status code to a shell exit code.
// It extracts the category (CC) from the 222 structure (MMCCNN) and maps it to exit codes.
//
// Exit code mapping:
//   - CC=00 (success/info) → Exit 0
//   - CC=01 (param/usage) → Exit 2
//   - CC=02 (permission) → Exit 3
//   - CC=03 (dependency) → Exit 4
//   - CC=04 (network) → Exit 5
//   - CC=05 (resource) → Exit 6
//   - CC=06 (state) → Exit 9
//   - CC=07 (config) → Exit 8
//   - CC=08 (operation) → Exit 1
//   - CC=09 (internal) → Exit 1
func ExitCode(code int) int {
	if code == 0 {
		return 0
	}

	// Handle invalid negative codes
	if code < 0 {
		return 1
	}

	// Extract category (CC) from MMCCNN structure
	// CC is the hundreds digit of the last 4 digits
	category := (code % 10000) / 100

	switch category {
	case 0: // Success/informational
		return 0
	case 1: // Parameter/usage errors
		return 2
	case 2: // Permission errors
		return 3
	case 3: // Dependency errors
		return 4
	case 4: // Network errors
		return 5
	case 5: // Resource errors
		return 6
	case 6: // State errors
		return 9
	case 7: // Configuration errors
		return 8
	case 8, 9: // Operation/Internal errors
		return 1
	case 10: // Confirmation required (fail-closed destructive gate)
		return 7
	default:
		return 1
	}
}
