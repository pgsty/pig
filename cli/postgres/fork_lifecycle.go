package postgres

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"pig/internal/output"
	"pig/internal/utils"

	"github.com/sirupsen/logrus"
)

func BuildForkInfo(opts *Options, state *State) ForkInfo {
	inst := opts.Instance
	info := ForkInfo{
		Kind:      "pg_fork",
		Version:   1,
		Name:      inst.Name,
		Managed:   inst.Managed,
		CreatedAt: time.Now().Format(time.RFC3339),
		Source:    ForkEndpoint{Data: inst.SourceData, Port: inst.SourcePort},
		Target:    ForkEndpoint{Data: inst.DestData, Port: inst.DestPort, Started: opts.Start || opts.Run},
		Copy:      ForkCopyInfo{Method: "reflink_auto", Actual: string(CloneModeUnknown)},
		Backup:    ForkBackupInfo{Mode: string(BackupModeUnknown)},
		Commands: ForkCommands{
			Connect: forkConnectCommand(inst.DestPort),
			Stop:    forkTargetCommand(opts.DbSU, inst, "stop"),
			Remove:  forkRemoveCommand(opts.DbSU, inst),
		},
		Pig: currentPigBuildInfo(),
	}
	if state != nil {
		info.Copy.Actual = string(state.CloneMode)
		info.Copy.Filesystem = state.FS
		info.Backup.Mode = string(state.BackupMode)
		info.Target.Started = state.Started
	}
	return info
}

func WriteForkInfoAs(dbsu, dataDir string, info ForkInfo) error {
	payload, err := marshalForkInfo(info)
	if err != nil {
		return err
	}
	return forkWriteFileAsDBSU(filepath.Join(dataDir, "fork.json"), string(payload), dbsu)
}

func writeForkMetadata(dbsu, dataDir string, info ForkInfo) error {
	if err := WriteForkInfoAs(dbsu, dataDir, info); err != nil {
		return &ForkError{Code: output.CodeForkConfigFailed, Err: err}
	}
	return nil
}

func marshalForkInfo(info ForkInfo) ([]byte, error) {
	payload, err := json.MarshalIndent(info, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(payload, '\n'), nil
}

// ScanForksAs enumerates managed forks under root (the data-* directories) as the
// database superuser, reading each fork.json. Directories without valid metadata
// are returned as orphan entries. The result is sorted by fork name.
func ScanForksAs(dbsu, root string) ([]ForkInfo, error) {
	dbsu = utils.GetDBSU(dbsu)
	out, err := forkDBSUCommandOutput(dbsu, []string{"find", "-H", root, "-mindepth", "1", "-maxdepth", "1", "-type", "d", "-name", "data-*", "-print"})
	if err != nil {
		if strings.Contains(out, "No such file") || strings.Contains(out, "no such file") {
			return []ForkInfo{}, nil
		}
		return nil, err
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	forks := make([]ForkInfo, 0, len(lines))
	for _, line := range lines {
		dataDir := strings.TrimSpace(line)
		if dataDir == "" {
			continue
		}
		info, err := ReadForkInfoAs(dbsu, dataDir)
		if err != nil {
			info = ForkInfo{
				Kind:    "pg_fork",
				Version: 1,
				Name:    strings.TrimPrefix(filepath.Base(dataDir), "data-"),
				Managed: true,
				Target:  ForkEndpoint{Data: dataDir},
				Orphan:  true,
			}
		}
		forks = append(forks, info)
	}
	sort.Slice(forks, func(i, j int) bool { return forks[i].Name < forks[j].Name })
	return forks, nil
}

func scanManagedForks(dbsu, contextLabel string) []ForkInfo {
	if _, err := forkLstat("/pg"); err != nil {
		return nil
	}
	forks, err := ScanForksAs(dbsu, "/pg")
	if err != nil {
		logrus.Debugf("scan managed forks for %s failed: %v", contextLabel, err)
		return nil
	}
	return forks
}

func ManagedForkDataDir(name string) (string, error) {
	name = strings.TrimSpace(name)
	if err := ValidateForkName(name); err != nil {
		return "", err
	}
	return "/pg/data-" + name, nil
}

func ResolveForkTarget(opts ForkTargetOptions) (string, error) {
	name := strings.TrimSpace(opts.Name)
	dest := strings.TrimSpace(opts.DestData)
	if name == "" && dest == "" {
		return "", fmt.Errorf("fork name or --dst-data is required")
	}
	if name != "" && dest != "" {
		return "", fmt.Errorf("fork name and --dst-data are mutually exclusive")
	}
	if dest != "" {
		return cleanAbsPath(dest)
	}
	return ManagedForkDataDir(name)
}

func ReadForkInfoAs(dbsu, dataDir string) (ForkInfo, error) {
	payload, err := forkReadFileAsDBSU(filepath.Join(dataDir, "fork.json"), dbsu)
	if err != nil {
		return ForkInfo{}, err
	}
	var info ForkInfo
	if err := json.Unmarshal([]byte(payload), &info); err != nil {
		return ForkInfo{}, err
	}
	if strings.TrimSpace(info.Target.Data) == "" {
		return ForkInfo{}, fmt.Errorf("fork metadata has no recorded target data directory")
	}
	completeForkInfoDefaults(&info, dataDir)
	return info, nil
}

func completeForkInfoDefaults(info *ForkInfo, dataDir string) {
	if info.Name == "" {
		info.Name = strings.TrimPrefix(filepath.Base(dataDir), "data-")
	}
	if !info.Managed {
		if managedDataDir, err := ManagedForkDataDir(info.Name); err == nil && filepath.Clean(info.Target.Data) == managedDataDir {
			info.Managed = true
		}
	}
}

func checkForkRunningState(dbsu, dataDir string) (bool, int, error) {
	running, pid := forkCheckPostgresRunning(dbsu, dataDir)
	if running && pid <= 0 {
		return false, 0, &ForkError{Code: output.CodeForkPrecheckFailed, Err: fmt.Errorf("cannot determine PostgreSQL running state: %s", dataDir)}
	}
	return running, pid, nil
}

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
	if opts.DestPort != 0 {
		if err := configureInstance(dbsu, dataDir, port); err != nil {
			return ResultData{}, &ForkError{Code: output.CodeForkConfigFailed, Err: err}
		}
	}
	cfg := &Config{PgData: dataDir, DbSU: dbsu}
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
	cfg := &Config{PgData: dataDir, DbSU: dbsu}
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
		cfg := &Config{PgData: dataDir, DbSU: dbsu}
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

func requireForkInfo(dbsu, dataDir string) (ForkInfo, error) {
	if err := validateForkRemovalPath(dataDir); err != nil {
		return ForkInfo{}, &ForkError{Code: output.CodeForkInvalidArgs, Err: err}
	}
	exists, initialized := forkCheckDataDir(dbsu, dataDir)
	if !exists || !initialized {
		return ForkInfo{}, &ForkError{Code: output.CodeForkSourceNotFound, Err: fmt.Errorf("fork data directory is not initialized: %s", dataDir)}
	}
	info, err := ReadForkInfoAs(dbsu, dataDir)
	if err != nil {
		return ForkInfo{}, &ForkError{Code: output.CodeForkPrecheckFailed, Err: fmt.Errorf("cannot read valid fork metadata: %s/fork.json: %w", dataDir, err)}
	}
	if info.Kind != "pg_fork" {
		return ForkInfo{}, &ForkError{Code: output.CodeForkPrecheckFailed, Err: fmt.Errorf("invalid fork kind %q in %s/fork.json", info.Kind, dataDir)}
	}
	if !forkDataDirMatches(dbsu, info.Target.Data, dataDir) {
		return ForkInfo{}, &ForkError{Code: output.CodeForkPrecheckFailed, Err: fmt.Errorf("fork metadata target %s does not match data directory %s", info.Target.Data, dataDir)}
	}
	return info, nil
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

func forkDataDirMatches(dbsu, metadataDataDir, dataDir string) bool {
	if metadataDataDir == "" || dataDir == "" {
		return false
	}
	if filepath.Clean(metadataDataDir) == filepath.Clean(dataDir) {
		return true
	}
	left, leftErr := resolvePathAsDBSU(dbsu, metadataDataDir)
	right, rightErr := resolvePathAsDBSU(dbsu, dataDir)
	if leftErr != nil || rightErr != nil || left == "" || right == "" {
		return false
	}
	return filepath.Clean(left) == filepath.Clean(right)
}

func forcedManagedOrphanInfo(dbsu string, opts ForkTargetOptions, dataDir string) (ForkInfo, bool) {
	if !opts.Force || opts.Name == "" || opts.DestData != "" {
		return ForkInfo{}, false
	}
	managedDataDir, err := ManagedForkDataDir(opts.Name)
	if err != nil || managedDataDir != dataDir {
		return ForkInfo{}, false
	}
	if exists, _ := forkCheckDataDir(dbsu, dataDir); !exists {
		return ForkInfo{}, false
	}
	return ForkInfo{
		Kind:    "pg_fork",
		Version: 1,
		Name:    opts.Name,
		Managed: true,
		Target:  ForkEndpoint{Data: dataDir},
		Orphan:  true,
	}, true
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

func firstFreePortAvoiding(start int, reserved map[int]bool) (int, error) {
	if !validPort(start) {
		return 0, fmt.Errorf("invalid destination port search start %d (must be 1-65535)", start)
	}
	end := min(start+999, 65535)
	for port := start; port <= end; port++ {
		if !reserved[port] && forkPortFree(port) {
			return port, nil
		}
	}
	return 0, fmt.Errorf("no free destination port available in range %d-%d", start, end)
}

func reservedManagedForkPorts(dbsu, excludeDataDir string) map[int]bool {
	forks := scanManagedForks(dbsu, "port reservation")
	if forks == nil {
		return nil
	}
	return reservedForkPortsAs(dbsu, forks, excludeDataDir)
}

func reservedForkPortsAs(dbsu string, forks []ForkInfo, excludeDataDir string) map[int]bool {
	reserved := make(map[int]bool)
	exclude := ""
	if excludeDataDir != "" {
		exclude = filepath.Clean(excludeDataDir)
	}
	for _, fork := range forks {
		port := fork.Target.Port
		if !validPort(port) {
			continue
		}
		if exclude != "" && forkDataDirMatches(dbsu, fork.Target.Data, exclude) {
			continue
		}
		reserved[port] = true
	}
	return reserved
}

func managedForkPortOwner(dbsu string, port int, excludeDataDir string) (ForkInfo, bool) {
	if !validPort(port) {
		return ForkInfo{}, false
	}
	for _, fork := range scanManagedForks(dbsu, "port owner") {
		if fork.Target.Port != port {
			continue
		}
		if excludeDataDir != "" && forkDataDirMatches(dbsu, fork.Target.Data, excludeDataDir) {
			continue
		}
		return fork, true
	}
	return ForkInfo{}, false
}

func forkPortReservedError(port int, owner ForkInfo) error {
	name := owner.Name
	if name == "" {
		name = "unknown"
	}
	data := owner.Target.Data
	if data == "" {
		data = "unknown data directory"
	}
	return fmt.Errorf("destination port %d is reserved by managed fork %s (%s)\nHint: run `pig pg fork list`, or choose another destination port with --dst-port", port, name, data)
}

func isPortFree(port int) bool {
	if !validPort(port) {
		return false
	}
	listener, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return false
	}
	_ = listener.Close()
	return true
}

// RefreshForkRuntimeStates updates persisted fork metadata with live process
// state before list output is rendered or serialized.
func RefreshForkRuntimeStates(forks []ForkInfo, dbsu string) {
	dbsu = utils.GetDBSU(dbsu)
	for i := range forks {
		if forks[i].Orphan || forks[i].Target.Data == "" {
			continue
		}
		running, pid := forkCheckPostgresRunning(dbsu, forks[i].Target.Data)
		forks[i].RuntimeUnknown = running && pid <= 0
		forks[i].Target.Started = running && pid > 0
		if forks[i].Target.Started {
			forks[i].Target.PID = pid
		} else {
			forks[i].Target.PID = 0
		}
	}
}

// RenderForkList formats managed forks for the text command surface.
func RenderForkList(forks []ForkInfo, now time.Time) string {
	var rendered strings.Builder
	tw := tabwriter.NewWriter(&rendered, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tPORT\tSTATE\tPID\tAGE\tSOURCE\tCOPY\tDATA")
	for _, fork := range forks {
		row := formatForkListRow(fork, now)
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
			row.name, row.port, row.state, row.pid, row.age, row.source, row.copy, row.data)
	}
	_ = tw.Flush()
	return rendered.String()
}

func forkListStatus(fork ForkInfo) string {
	if fork.Orphan {
		return "orphan"
	}
	if fork.RuntimeUnknown {
		return "unknown"
	}
	if fork.Target.Started {
		return "running"
	}
	return "stopped"
}

func formatForkListAge(createdAt string, now time.Time) string {
	if createdAt == "" {
		return "-"
	}
	created, err := time.Parse(time.RFC3339, createdAt)
	if err != nil {
		return "-"
	}
	age := max(now.Sub(created), 0)
	switch {
	case age < time.Minute:
		return "<1m"
	case age < time.Hour:
		return fmt.Sprintf("%dm", int(age.Minutes()))
	case age < 24*time.Hour:
		return fmt.Sprintf("%dh", int(age.Hours()))
	default:
		return fmt.Sprintf("%dd", int(age.Hours()/24))
	}
}

type forkListRow struct {
	name   string
	port   string
	state  string
	pid    string
	age    string
	source string
	copy   string
	data   string
}

func formatForkListRow(fork ForkInfo, now time.Time) forkListRow {
	row := forkListRow{
		name: fork.Name, port: "-", state: forkListStatus(fork), pid: "-",
		age: formatForkListAge(fork.CreatedAt, now), source: "-", copy: "-", data: fork.Target.Data,
	}
	if fork.Target.Port > 0 {
		row.port = strconv.Itoa(fork.Target.Port)
	}
	if fork.Target.Started && fork.Target.PID > 0 {
		row.pid = strconv.Itoa(fork.Target.PID)
	}
	switch {
	case fork.Source.Data != "" && fork.Source.Port > 0:
		row.source = fmt.Sprintf("%s:%d", fork.Source.Data, fork.Source.Port)
	case fork.Source.Data != "":
		row.source = fork.Source.Data
	case fork.Source.Port > 0:
		row.source = fmt.Sprintf(":%d", fork.Source.Port)
	}
	if fork.Copy.Actual != "" && fork.Copy.Actual != string(CloneModeUnknown) {
		row.copy = fork.Copy.Actual
	}
	return row
}
