package postgres

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"pig/internal/output"
	"pig/internal/utils"
)

// StartFork starts a previously created fork resolved by name or --dst-data. It is
// idempotent: an already-running fork returns success without restarting.
func StartFork(opts ForkTargetOptions) (ResultData, error) {
	dbsu := utils.GetDBSU(opts.DbSU)
	dataDir, err := ResolveForkTarget(opts)
	if err != nil {
		return ResultData{}, &ForkError{Code: output.CodeForkInvalidArgs, Err: err}
	}
	info, err := requireForkInfo(dbsu, dataDir)
	if err != nil {
		return ResultData{}, err
	}
	port := opts.DestPort
	if port == 0 {
		port = info.Target.Port
	}
	if port == 0 {
		port, err = firstFreePortAvoiding(15432, reservedManagedForkPorts(dbsu, dataDir))
		if err != nil {
			return ResultData{}, &ForkError{Code: output.CodeForkPortInUse, Err: err}
		}
	}
	if !validPort(port) {
		return ResultData{}, &ForkError{Code: output.CodeForkInvalidArgs, Err: fmt.Errorf("invalid destination port %d (must be 1-65535)", port)}
	}
	running, _, err := checkForkRunningState(dbsu, dataDir)
	if err != nil {
		return ResultData{}, err
	}
	if running {
		if opts.DestPort != 0 && info.Target.Port != 0 && opts.DestPort != info.Target.Port {
			return ResultData{}, &ForkError{Code: output.CodeForkPortInUse, Err: fmt.Errorf("fork is already running on port %d; stop it before changing destination port to %d", info.Target.Port, opts.DestPort)}
		}
		if info.Target.Port != 0 {
			port = info.Target.Port
		}
		info.Target.Started = true
		if err := writeForkMetadata(dbsu, dataDir, info); err != nil {
			return ResultData{}, err
		}
		return ResultData{Kind: KindInstance, Name: info.Name, Destination: dataDir, DestinationPort: port, Started: true, Already: true, ConnectCommand: forkConnectCommand(port)}, nil
	}
	if owner, ok := managedForkPortOwner(dbsu, port, dataDir); ok {
		return ResultData{}, &ForkError{Code: output.CodeForkPortInUse, Err: forkPortReservedError(port, owner)}
	}
	if !forkPortFree(port) {
		return ResultData{}, &ForkError{Code: output.CodeForkPortInUse, Err: fmt.Errorf("destination port is in use: %d\nHint: choose another destination port with --dst-port", port)}
	}
	cfg := &Config{PgData: dataDir, DbSU: dbsu, ServerPath: info.Target.ServerPath}
	if err := BindServer(cfg, 0, true); err != nil {
		return ResultData{}, &ForkError{Code: output.CodeForkPrecheckFailed, Err: err}
	}
	// Pin a legacy fork before a port change clears its original options.
	if info.Target.ServerPath == "" {
		info.Target.ServerPath = cfg.ServerPath
		if err := writeForkMetadata(dbsu, dataDir, info); err != nil {
			return ResultData{}, err
		}
	}
	if opts.DestPort != 0 {
		if err := configureInstance(dbsu, dataDir, port); err != nil {
			return ResultData{}, &ForkError{Code: output.CodeForkConfigFailed, Err: err}
		}
	}
	if err := Start(cfg, &StartOptions{Timeout: opts.Timeout, LogFile: filepath.Join(dataDir, "log", "fork.log")}); err != nil {
		return ResultData{}, forkSubprocessError(output.CodeForkStartFailed, err)
	}
	info.Target.Port = port
	info.Target.Started = true
	if err := writeForkMetadata(dbsu, dataDir, info); err != nil {
		return ResultData{}, err
	}
	if err := verifyInstance(dbsu, port); err != nil {
		return ResultData{}, &ForkError{Code: output.CodeForkVerifyFailed, Err: err}
	}
	return ResultData{Kind: KindInstance, Name: info.Name, Destination: dataDir, DestinationPort: port, Started: true, ConnectCommand: forkConnectCommand(port)}, nil
}

// StopFork stops a running fork resolved by name or --dst-data. It is idempotent:
// an already-stopped fork returns success.
func StopFork(opts ForkTargetOptions) (ResultData, error) {
	dbsu := utils.GetDBSU(opts.DbSU)
	dataDir, err := ResolveForkTarget(opts)
	if err != nil {
		return ResultData{}, &ForkError{Code: output.CodeForkInvalidArgs, Err: err}
	}
	info, err := requireForkInfo(dbsu, dataDir)
	if err != nil {
		return ResultData{}, err
	}
	running, _, err := checkForkRunningState(dbsu, dataDir)
	if err != nil {
		return ResultData{}, err
	}
	if !running {
		info.Target.Started = false
		if err := writeForkMetadata(dbsu, dataDir, info); err != nil {
			return ResultData{}, err
		}
		return ResultData{Kind: KindInstance, Name: info.Name, Destination: dataDir, DestinationPort: info.Target.Port, Started: false, Already: true}, nil
	}
	cfg := &Config{PgData: dataDir, DbSU: dbsu, ServerPath: info.Target.ServerPath}
	if err := forkStopPostgres(cfg, &StopOptions{Mode: opts.StopMode, Timeout: opts.Timeout}); err != nil {
		return ResultData{}, forkSubprocessError(output.CodeForkStopFailed, err)
	}
	info.Target.Started = false
	if err := writeForkMetadata(dbsu, dataDir, info); err != nil {
		return ResultData{}, err
	}
	return ResultData{Kind: KindInstance, Name: info.Name, Destination: dataDir, DestinationPort: info.Target.Port, Started: false}, nil
}

// RemoveFork removes a fork's data directory, resolved by name (managed) or
// --dst-data (unmanaged). A running fork is refused unless StopBefore is set, and
// removal waits out a confirmation countdown unless Yes or Force is set.
func RemoveFork(opts ForkTargetOptions) (ResultData, error) {
	dbsu := utils.GetDBSU(opts.DbSU)
	dataDir, err := ResolveForkTarget(opts)
	if err != nil {
		return ResultData{}, &ForkError{Code: output.CodeForkInvalidArgs, Err: err}
	}
	info, err := requireForkInfo(dbsu, dataDir)
	if err != nil {
		orphan, ok := forcedManagedOrphanInfo(dbsu, opts, dataDir)
		if !ok {
			return ResultData{}, err
		}
		info = orphan
	}
	if err := validateForkRemovalRoute(dbsu, opts, dataDir, info); err != nil {
		return ResultData{}, &ForkError{Code: output.CodeForkInvalidArgs, Err: err}
	}
	running, pid, err := checkForkRunningState(dbsu, dataDir)
	if err != nil {
		return ResultData{}, err
	}
	if running && !opts.StopBefore {
		return ResultData{}, &ForkError{Code: output.CodeForkPrecheckFailed, Err: fmt.Errorf("fork is running (PID: %d): %s\nHint: use --stop to stop and remove it; add -f or -y only to skip the confirmation wait", pid, dataDir)}
	}
	if !opts.Yes && !opts.Force {
		if err := forkConfirmCountdown(fmt.Sprintf("This will remove PostgreSQL fork %s", dataDir), "REMOVE"); err != nil {
			return ResultData{}, &ForkError{Code: output.CodeForkInvalidArgs, Err: err}
		}
	}
	if running {
		cfg := &Config{PgData: dataDir, DbSU: dbsu, ServerPath: info.Target.ServerPath}
		if err := forkStopPostgres(cfg, &StopOptions{Mode: opts.StopMode, Timeout: opts.Timeout}); err != nil {
			return ResultData{}, forkSubprocessError(output.CodeForkStopFailed, err)
		}
	}
	if opts.Progress {
		fmt.Fprintf(os.Stderr, "%s$ %s%s\n", utils.ColorBlue, forkRemoveCommand(dbsu, InstanceOptions{Name: info.Name, DestData: dataDir, Managed: info.Managed}), utils.ColorReset)
	}
	if err := removeForkDataDir(dbsu, dataDir); err != nil {
		return ResultData{}, &ForkError{Code: output.CodeForkRemoveFailed, Err: err}
	}
	return ResultData{Kind: KindInstance, Name: info.Name, Destination: dataDir, DestinationPort: info.Target.Port, Started: false}, nil
}

func validateForkRemovalRoute(dbsu string, opts ForkTargetOptions, dataDir string, info ForkInfo) error {
	if opts.DestData != "" {
		if info.Managed {
			name := info.Name
			if name == "" {
				name = filepath.Base(dataDir)
			}
			return fmt.Errorf("managed fork %q must be removed by name, not --dst-data", name)
		}
		return validateUnmanagedForkRemovalPath(dbsu, dataDir)
	}
	if opts.Name == "" {
		return nil
	}
	if !info.Managed {
		return fmt.Errorf("fork %q is unmanaged; use --dst-data to remove it", opts.Name)
	}
	if info.Name != "" && info.Name != opts.Name {
		return fmt.Errorf("fork metadata name %q does not match requested fork %q", info.Name, opts.Name)
	}
	managedDataDir, err := ManagedForkDataDir(opts.Name)
	if err != nil {
		return err
	}
	if filepath.Clean(dataDir) != managedDataDir {
		return fmt.Errorf("managed fork path invariant violated: %s", dataDir)
	}
	return nil
}

func validateUnmanagedForkRemovalPath(dbsu, dataDir string) error {
	info, err := forkLstat(dataDir)
	if err != nil {
		if errors.Is(err, os.ErrPermission) && dbsu != "" && !utils.IsDBSU(dbsu) {
			if checkErr := forkDBSUCommand(dbsu, []string{"sh", "-c", `test -d "$1" && ! test -L "$1"`, "fork-rm-check", dataDir}); checkErr != nil {
				return fmt.Errorf("cannot verify fork data directory is a real directory as %s: %w", dbsu, checkErr)
			}
			return nil
		}
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("refusing to remove symlink fork data directory: %s", dataDir)
	}
	return nil
}

func validateUnmanagedForkReplacement(dbsu, dataDir string) error {
	entry, err := forkDBSUCommandOutput(dbsu, []string{"find", dataDir, "-mindepth", "1", "-maxdepth", "1", "-print", "-quit"})
	if err != nil {
		return &ForkError{Code: output.CodeForkPrecheckFailed, Err: fmt.Errorf("cannot inspect fork destination: %w", err)}
	}
	if strings.TrimSpace(entry) == "" {
		return nil
	}
	info, err := requireForkInfo(dbsu, dataDir)
	if err != nil {
		return err
	}
	if info.Managed {
		return &ForkError{Code: output.CodeForkInvalidArgs, Err: fmt.Errorf("managed fork %q must be replaced by name, not --dst-data", info.Name)}
	}
	return nil
}

func removeForkDataDir(dbsu, dataDir string) error {
	if err := validateForkRemovalPath(dataDir); err != nil {
		return err
	}
	return forkDBSUCommand(dbsu, []string{"rm", "-rf", "--", dataDir})
}

func validateForkRemovalPath(dataDir string) error {
	path, err := cleanAbsPath(dataDir)
	if err != nil {
		return err
	}
	if path == "/" || path == "/pg" || path == "/var" || path == "/tmp" {
		return fmt.Errorf("unsafe fork data directory: %s", dataDir)
	}
	return nil
}

func checkForkRunningState(dbsu, dataDir string) (bool, int, error) {
	running, pid := forkCheckPostgresRunning(dbsu, dataDir)
	if running && pid <= 0 {
		return false, 0, &ForkError{Code: output.CodeForkPrecheckFailed, Err: fmt.Errorf("cannot determine PostgreSQL running state: %s", dataDir)}
	}
	return running, pid, nil
}
