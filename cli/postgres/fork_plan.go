package postgres

import (
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"pig/internal/config"
	"pig/internal/output"
	"pig/internal/utils"
)

func ForkConnectionHint(data ResultData) string {
	if !data.Started || data.DestinationPort == 0 {
		return ""
	}
	connect := data.ConnectCommand
	if connect == "" {
		connect = forkConnectCommand(data.DestinationPort)
	}
	return fmt.Sprintf("Fork is running on port %d\nConnect: %s\n", data.DestinationPort, connect)
}

func ForkCreateHint(data ResultData) string {
	if data.Destination == "" {
		return ForkConnectionHint(data)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Created: %s (%s)\n", forkResultName(data), data.Destination)
	if data.DestinationPort != 0 {
		fmt.Fprintf(&b, "Port: %d\n", data.DestinationPort)
	}
	if data.Started {
		fmt.Fprintln(&b, "State: running")
		if connect := forkResultConnectCommand(data); connect != "" {
			fmt.Fprintf(&b, "Connect: %s\n", connect)
		}
		if data.StopCommand != "" {
			fmt.Fprintf(&b, "Stop: %s\n", data.StopCommand)
		}
	} else {
		fmt.Fprintln(&b, "State: stopped")
		if data.StartCommand != "" {
			fmt.Fprintf(&b, "Start: %s\n", data.StartCommand)
		}
	}
	if data.CleanupCommand != "" {
		fmt.Fprintf(&b, "Remove: %s\n", data.CleanupCommand)
	}
	return b.String()
}

func ForkActionHint(action string, data ResultData) string {
	switch action {
	case "fork start":
		status := "Started"
		if data.Already {
			status = "Already running"
		}
		var b strings.Builder
		fmt.Fprintf(&b, "%s: %s (%s)\n", status, forkResultName(data), data.Destination)
		if data.DestinationPort != 0 {
			fmt.Fprintf(&b, "Port: %d\n", data.DestinationPort)
		}
		if connect := forkResultConnectCommand(data); connect != "" {
			fmt.Fprintf(&b, "Connect: %s\n", connect)
		}
		return b.String()
	case "fork stop":
		status := "Stopped"
		if data.Already {
			status = "Already stopped"
		}
		return fmt.Sprintf("%s: %s (%s)\n", status, forkResultName(data), data.Destination)
	case "fork remove":
		return fmt.Sprintf("Removed: %s (%s)\n", forkResultName(data), data.Destination)
	default:
		return ForkConnectionHint(data)
	}
}

func forkResultConnectCommand(data ResultData) string {
	if !data.Started || data.DestinationPort == 0 {
		return ""
	}
	if data.ConnectCommand != "" {
		return data.ConnectCommand
	}
	return forkConnectCommand(data.DestinationPort)
}

func forkResultName(data ResultData) string {
	if data.Name != "" {
		return data.Name
	}
	if data.Destination != "" {
		return strings.TrimPrefix(filepath.Base(data.Destination), "data-")
	}
	return "fork"
}

func forkConnectCommand(port int) string {
	return utils.ShellQuoteArgs([]string{"psql", "-p", strconv.Itoa(port), "-d", "postgres"})
}

func forkStopCommand(inst InstanceOptions) string {
	if inst.Managed {
		return utils.ShellQuoteArgs([]string{"pig", "pg", "fork", "stop", inst.Name})
	}
	return utils.ShellQuoteArgs([]string{"pig", "pg", "fork", "stop", "--dst-data", inst.DestData})
}

func forkStartCommand(inst InstanceOptions) string {
	if inst.Managed {
		return utils.ShellQuoteArgs([]string{"pig", "pg", "fork", "start", inst.Name})
	}
	return utils.ShellQuoteArgs([]string{"pig", "pg", "fork", "start", "--dst-data", inst.DestData})
}

func forkRemoveCommand(inst InstanceOptions) string {
	if inst.Managed {
		return utils.ShellQuoteArgs([]string{"pig", "pg", "fork", "rm", inst.Name, "--stop"})
	}
	return utils.ShellQuoteArgs([]string{"pig", "pg", "fork", "rm", "--dst-data", inst.DestData, "--stop"})
}

func currentPigBuildInfo() PigBuildInfo {
	return PigBuildInfo{
		Version:  config.PigVersion,
		Branch:   config.Branch,
		Revision: config.Revision,
		BuiltAt:  config.BuildDate,
	}
}

func forkExecutionSummary(opts *Options, state *State) string {
	if opts == nil || opts.Kind != KindInstance {
		return ""
	}
	inst := opts.Instance
	backup := BackupModeUnknown
	clone := CloneModeUnknown
	fs := ""
	if state != nil {
		if state.BackupMode != "" {
			backup = state.BackupMode
		}
		if state.CloneMode != "" {
			clone = state.CloneMode
		}
		fs = state.FS
	}
	var b strings.Builder
	fmt.Fprintln(&b, "PostgreSQL fork summary")
	fmt.Fprintln(&b, "Precheck: OK")
	sourceStatus := "not running"
	if backup == BackupModeHot {
		sourceStatus = "verified"
	}
	targetStatus := "unmanaged"
	if inst.Managed {
		targetStatus = "managed"
	}
	startRequested := opts.Start || opts.Run
	afterCopy := "leave stopped"
	if startRequested {
		afterCopy = "start fork"
	}
	backupLabel := string(backup)
	switch backup {
	case BackupModeHot:
		backupLabel = "hot backup"
	case BackupModeCold:
		backupLabel = "cold copy"
	}
	copyLabel := string(clone)
	switch clone {
	case CloneModeCOW:
		copyLabel = "CoW clone"
	case CloneModeCopy:
		copyLabel = "regular copy"
	}
	if fs != "" {
		copyLabel = fmt.Sprintf("%s (%s)", copyLabel, fs)
	}
	if clone == CloneModeCopy {
		copyLabel += "; may use full data directory space"
	}
	fmt.Fprintf(&b, "Source: %s @ %d (%s)\n", inst.SourceData, inst.SourcePort, sourceStatus)
	fmt.Fprintf(&b, "Target: %s @ %d (%s)\n", inst.DestData, inst.DestPort, targetStatus)
	fmt.Fprintf(&b, "After copy: %s\n", afterCopy)
	fmt.Fprintf(&b, "Backup: %s\n", backupLabel)
	fmt.Fprintf(&b, "Copy: %s\n", copyLabel)
	fmt.Fprintf(&b, "Pig: %s %s/%s %s %s %s\n", config.PigVersion, config.GOOS, config.GOARCH, config.Branch, config.Revision, config.BuildDate)
	fmt.Fprintf(&b, "Command: %s\n", BuildCommand(opts))
	return b.String()
}

func BuildPlan(opts *Options, state *State) *output.Plan {
	if opts == nil {
		return &output.Plan{Command: "pig pg fork"}
	}
	if opts.Kind != KindInstance {
		return &output.Plan{Command: BuildCommand(opts)}
	}
	return buildInstancePlan(opts, state)
}

func buildInstancePlan(opts *Options, state *State) *output.Plan {
	inst := opts.Instance
	startRequested := opts.Start || opts.Run
	backupMode := BackupModeHot
	cloneMode := CloneModeCopy
	if state != nil {
		if state.BackupMode != "" && state.BackupMode != BackupModeUnknown {
			backupMode = state.BackupMode
		}
		if state.CloneMode != "" && state.CloneMode != CloneModeUnknown {
			cloneMode = state.CloneMode
		}
	}

	actions := []output.Action{}
	step := 1
	if backupMode == BackupModeHot {
		actions = append(actions, output.Action{Step: step, Description: "Start PostgreSQL backup mode"})
		step++
	} else {
		actions = append(actions, output.Action{Step: step, Description: "Use cold copy mode"})
		step++
	}
	copyDesc := "Clone data directory"
	if cloneMode == CloneModeCOW {
		copyDesc = "Clone data directory with CoW"
	}
	actions = append(actions,
		output.Action{Step: step, Description: copyDesc},
		output.Action{Step: step + 1, Description: "Prepare forked instance configuration"},
	)
	step += 2
	if startRequested {
		actions = append(actions, output.Action{Step: step, Description: "Start forked PostgreSQL instance"})
		step++
		actions = append(actions, output.Action{Step: step, Description: "Verify forked instance is reachable"})
	}

	risks := []string{"Destination data directory will be removed when --force is used"}
	if cloneMode == CloneModeCOW {
		risks = append(risks, "Copy-on-write forks share physical blocks until either side writes")
	} else {
		risks = append(risks, "Regular copy fallback may consume full data directory space")
	}
	if backupMode == BackupModeCold {
		risks = append(risks, "Cold copy requires the source instance to be stopped")
	}

	return &output.Plan{
		Command: BuildCommand(opts),
		Actions: actions,
		Affects: []output.Resource{
			{Type: "instance", Name: inst.SourceData, Impact: "read", Detail: fmt.Sprintf("port %d", inst.SourcePort)},
			{Type: "instance", Name: inst.DestData, Impact: "create", Detail: fmt.Sprintf("port %d", inst.DestPort)},
		},
		Expected: fmt.Sprintf("PostgreSQL instance forked from %s to %s on port %d", inst.SourceData, inst.DestData, inst.DestPort),
		Risks:    risks,
	}
}

func BuildCommand(opts *Options) string {
	if opts == nil {
		return "pig pg fork"
	}
	args := []string{"pig", "pg"}
	if opts.Kind == KindInstance {
		args = append(args, "fork", "init", opts.Instance.Name)
		if opts.Instance.SourceData != "" && opts.Instance.SourceData != "/pg/data" {
			args = append(args, "-D", utils.ShellQuoteArg(opts.Instance.SourceData))
		}
		if opts.Instance.SourcePort != 0 && opts.Instance.SourcePort != 5432 {
			args = append(args, "--src-port", fmt.Sprintf("%d", opts.Instance.SourcePort))
		}
		if opts.Instance.DestData != "" && !opts.Instance.Managed {
			args = append(args, "--dst-data", utils.ShellQuoteArg(opts.Instance.DestData))
		}
		if opts.Instance.DestPort != 0 && opts.Instance.DestPort != 15432 {
			args = append(args, "--dst-port", fmt.Sprintf("%d", opts.Instance.DestPort))
		}
		if opts.Start || opts.Run {
			args = append(args, "--start")
		}
		if opts.Replace {
			args = append(args, "-f")
		}
	}
	if opts.Yes {
		args = append(args, "-y")
	}
	if opts.Plan {
		args = append(args, "--plan")
	}
	return strings.Join(args, " ")
}

// BuildForkConfirmationCommand builds the replayable confirmation or plan
// command shown when structured `pig pg fork init` requires --yes.
func BuildForkConfirmationCommand(opts *Options, includeYes bool, includePlan bool) string {
	if opts == nil {
		args := []string{"pig", "pg", "fork", "init"}
		if includeYes {
			args = append(args, "--yes")
		}
		if includePlan {
			args = append(args, "--plan")
		}
		return strings.Join(args, " ")
	}
	n := *opts
	n.Yes = false
	n.Plan = includePlan
	command := BuildCommand(&n)
	if includeYes {
		command += " --yes"
	}
	return command
}

// BuildForkTargetCommand renders the replayable CLI command for fork target
// lifecycle actions (start, stop, rm).
func BuildForkTargetCommand(verb string, opts ForkTargetOptions) string {
	args := []string{"pig", "pg", "fork", verb}
	if opts.DestData != "" {
		args = append(args, "--dst-data", opts.DestData)
	} else {
		args = append(args, opts.Name)
	}
	switch verb {
	case "start":
		if opts.DestPort != 0 {
			args = append(args, "--dst-port", fmt.Sprintf("%d", opts.DestPort))
		}
	case "stop":
		appendForkTargetStopFlags(&args, opts)
	case "rm":
		if opts.StopBefore {
			args = append(args, "--stop")
		}
		if opts.Force {
			args = append(args, "-f")
		}
		appendForkTargetStopFlags(&args, opts)
	}
	return utils.ShellQuoteArgs(args)
}

func appendForkTargetStopFlags(args *[]string, opts ForkTargetOptions) {
	if opts.StopMode != "" {
		*args = append(*args, "-m", opts.StopMode)
	}
	if opts.Timeout != 0 {
		*args = append(*args, "-t", fmt.Sprintf("%d", opts.Timeout))
	}
}

// BuildForkTargetPlan constructs the structured preview plan for fork start,
// stop, and rm actions.
func BuildForkTargetPlan(verb string, opts ForkTargetOptions, description string) *output.Plan {
	command := BuildForkTargetCommand(verb, opts)
	target := opts.Name
	if opts.DestData != "" {
		target = opts.DestData
	}
	impact := verb
	if verb == "rm" {
		impact = "remove"
	}
	return &output.Plan{
		Command: command,
		Actions: []output.Action{
			{Step: 1, Description: fmt.Sprintf("Run %s", command)},
		},
		Affects: []output.Resource{
			{Type: "fork", Name: target, Impact: impact},
		},
		Expected: description,
	}
}

func instanceResult(opts *Options, state *State, elapsed time.Duration) ResultData {
	inst := opts.Instance
	return ResultData{
		Kind:            KindInstance,
		Name:            inst.Name,
		Source:          inst.SourceData,
		Destination:     inst.DestData,
		SourcePort:      inst.SourcePort,
		DestinationPort: inst.DestPort,
		BackupMode:      string(state.BackupMode),
		CloneMode:       string(state.CloneMode),
		Started:         state.Started,
		ConnectCommand:  forkConnectCommand(inst.DestPort),
		StartCommand:    forkStartCommand(inst),
		StopCommand:     forkStopCommand(inst),
		CleanupCommand:  forkRemoveCommand(inst),
		PigVersion:      config.PigVersion,
		PigRevision:     config.Revision,
		Duration:        elapsed.Seconds(),
	}
}
