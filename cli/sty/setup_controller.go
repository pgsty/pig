package sty

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"pig/cli/ext"
	invcli "pig/cli/inventory"
	"pig/internal/output"
	"pig/internal/utils"
	"pig/inventory"
)

const SetupBootWorkerCommand = "__setup-boot"

var (
	setupBootstrap = bootstrapController
	setupReexec    = reexecBootstrap
	setupCheck     = invcli.Check
)

// BootstrapSetupWorker runs in a dedicated process, with sudo only if needed.
// It has no project path, template, inventory, or deployment arguments.
func BootstrapSetupWorker(ctx context.Context, region string, keep bool) *output.Result {
	if bootEUID() != 0 {
		return output.Fail(output.CodeStyBootstrapPermissionDenied, "controller bootstrap requires root")
	}
	if err := ext.ReloadCatalog(); err != nil {
		return output.Fail(output.CodeStyBootstrapFailed, "could not load the controller package catalog")
	}
	return BootstrapNative(ctx, NativeBootstrapOptions{Region: region, Keep: keep, ControllerOnly: true,
		progress: func(step string) { fmt.Fprintln(os.Stderr, setupBootPrefix+step) },
	})
}

// The private child sends only these tokens on stderr. Neither a sudo
// diagnostic nor package output may become a board label or a result field.
const setupBootPrefix = "pig-setup:"

var setupBootLabels = map[string]string{
	"controller": "Set locale",
	"ansible":    "Check Ansible and Python",
	"repos":      "Configure signed repos",
	"offline":    "Prepare offline repo",
	"install":    "Install Ansible and dependencies",
	"verify":     "Verify Ansible",
	"ssh":        "Check local SSH",
}

type setupBootEvents struct {
	pending []byte
	step    string
	view    *setupView
}

func (events *setupBootEvents) Write(p []byte) (int, error) {
	n := len(p)
	for len(p) > 0 {
		line, rest, complete := bytes.Cut(p, []byte{'\n'})
		events.pending = append(events.pending, line[:min(len(line), 80-len(events.pending))]...)
		if !complete {
			break
		}
		if key, ok := strings.CutPrefix(string(events.pending), setupBootPrefix); ok && setupBootLabels[key] != "" {
			events.step = key
			events.view.show(setupController, setupBootLabels[key])
		}
		events.pending = events.pending[:0]
		p = rest
	}
	return n, nil
}

func bootstrapController(ctx context.Context, region string, keep, nonInteractive bool, view *setupView) *output.Result {
	args := []string{"sty", SetupBootWorkerCommand, "--region", region, "-o", "json"}
	if keep {
		args = append(args, "--keep")
	}
	events := &setupBootEvents{view: view}
	var child ReexecOutcome
	// The root caller uses the same quiet JSON worker, without sudo.
	// Package tools and legacy progress writers stay out of the parent's TTY.
	if bootEUID() == 0 {
		exe, err := os.Executable()
		if err != nil {
			return output.Fail(output.CodeStyBootstrapFailed, "cannot start the bootstrap worker")
		}
		child = runBootstrapChild(exec.CommandContext(ctx, exe, args...), events, true, true)
	} else {
		if !nonInteractive {
			// Let sudo own the terminal until the first worker event.
			view.pause()
		}
		child = setupReexec(args, events, true, nonInteractive)
		if child.Err != nil && events.step == "" && len(bytes.TrimSpace(child.Output)) == 0 {
			return output.Fail(output.CodeStyBootstrapPermissionDenied, "could not start the bootstrap worker through sudo")
		}
	}
	data := &BootData{}
	result := &output.Result{Data: data}
	if json.Unmarshal(child.Output, result) != nil || result.API != output.APIVersion || (result.Success && data.Kind != BootResultKind) ||
		result.Success != (result.Code == 0) ||
		result.Success != (child.Err == nil) {
		return output.Fail(output.CodeStyBootstrapFailed, "could not verify the controller bootstrap result").WithDetail("worker")
	}
	if !result.Success {
		result.Detail = events.step
	}
	return result
}

func (s *Setup) prepareController(ctx context.Context, dir string) error {
	if !s.reuse && len(s.ips) == 0 {
		s.view.show(setupController, "Select local address")
		ips, warnings, err := resolvePrimaryIPs(s.opts.Conf, s.data.Mode, s.view.pause)
		if err != nil {
			return setupInvalid("cannot select a local address. Specify setup CONF IP or use --skip for a draft")
		}
		if len(warnings) != 0 && !s.opts.Conf.Skip && !strings.HasPrefix(s.data.Mode, "build/") {
			return setupInvalid("could not detect a local address. Specify setup CONF IP or use --skip for a draft")
		}
		s.ips = ips
		if err := s.validateIPs(); err != nil {
			return err
		}
	}
	if err := s.unchanged(); err != nil {
		return err
	}
	s.stage("boot", "running")
	s.view.show(setupController, "Prepare controller")
	result := setupBootstrap(ctx, s.data.Region, s.opts.Keep, s.opts.Conf.NonInteractive, s.view)
	if boot, ok := result.Data.(*BootData); ok && boot != nil {
		s.recordBootstrap(boot)
		s.view.controller(boot)
	}
	if err := s.controllerResult(ctx, result); err != nil {
		return err
	}
	s.done("complete")
	if err := s.unchanged(); err != nil {
		return err
	}
	return s.verifyAndPublish(dir)
}

func (s *Setup) recordBootstrap(boot *BootData) {
	s.data.Changed = boot.Changed
	s.data.RepositoryRollback = boot.RepositoryRollback
	for _, warning := range boot.Warnings {
		switch {
		case strings.HasPrefix(warning, "localhost SSH:"):
			s.warn("Check localhost SSH access.")
		case strings.HasPrefix(warning, "locale:"):
			s.warn("Check the controller locale.")
		case strings.HasPrefix(warning, "controller helpers:"):
			s.warn("Check ssh, ssh-keygen, sshpass and sow.")
		case strings.HasPrefix(warning, "ignored unsafe automatic package:"):
			s.warn("Ignored an unsafe offline package.")
		case strings.HasPrefix(warning, "Pigsty repository cache"):
			s.warn("Repository refresh failed. Check the existing package sources.")
		case boot.RepositoryRollback == "":
			s.warn("Review the controller and its repository settings.")
		}
	}
}

func (s *Setup) controllerResult(ctx context.Context, result *output.Result) error {
	if !result.Success {
		if result.Code == output.CodeStyBootstrapPermissionDenied {
			return commandFailedf(result.Code, "Controller setup requires sudo access")
		}
		s.data.Warnings = append(s.data.Warnings, "Check the controller for partial system changes before retrying.")
		message := "Controller bootstrap failed"
		switch {
		case result.Detail == "worker":
			message = "Could not verify the controller bootstrap result"
		case result.Detail == "repos":
			message = "Repository setup failed. Check signing keys, enabled sources and mirror access"
		case result.Detail == "install":
			message = "Ansible package installation failed. Check the controller repositories"
		case setupBootLabels[result.Detail] != "":
			message = "Failed · " + setupBootLabels[result.Detail]
		}
		return commandFailedf(result.Code, "%s", message)
	}
	// sudo and the invoking user may resolve different Ansible runtimes.
	if bootEUID() != 0 {
		s.view.show(setupController, "Check user Ansible")
		probe, cancel := context.WithTimeout(ctx, 10*time.Second)
		err := bootVerifyAnsible(probe)
		cancel()
		if err != nil {
			return commandFailedf(output.CodeStyCheckDependencyMissing, "the calling user's Ansible runtime or its Python dependencies are unavailable")
		}
	}
	return nil
}

func (s *Setup) warn(message string) {
	if !slices.Contains(s.data.Warnings, message) {
		s.data.Warnings = append(s.data.Warnings, message)
	}
}

func (s *Setup) render() ([]byte, error) {
	opts := s.opts.Conf
	warnings, err := runPreflightChecks(opts, s.data.Mode, s.ips[0])
	if err != nil {
		return nil, commandFailedf(output.CodeStyConfigureFailed, "controller preflight failed")
	}
	for _, warning := range warnings {
		switch {
		case strings.HasPrefix(warning, "kernel=darwin"):
			s.warn("macOS can only serve as a controller.")
		case strings.HasPrefix(warning, "user=root"):
			s.warn("Use a non-root account for deployment.")
		case strings.HasPrefix(warning, "ssh localhost"):
			s.warn("Check localhost SSH access.")
		case strings.HasPrefix(warning, "admin ssh/sudo check skipped"):
			continue
		case strings.HasPrefix(warning, "admin ssh/"), strings.HasPrefix(warning, "sudo"), strings.HasPrefix(warning, "ssh "):
			s.warn("Check SSH and passwordless sudo before deployment.")
		default:
			s.warn("Check controller OS and package manager compatibility.")
		}
	}
	rendered, err := renderConfiguredInventory(opts, s.prepared, s.data.Mode, s.ips, opts.Domain, s.data.Region, s.pg)
	if err != nil {
		return nil, commandFailedf(output.CodeStyConfigureFailed, "could not render a valid inventory")
	}
	if inventory.HasErrors(rendered.Document.ValidateComplete()) {
		return nil, commandFailedf(output.CodeStyInventoryInvalid, "rendered inventory failed complete validation")
	}
	if len(rendered.Warnings) > 0 {
		s.data.Warnings = append(s.data.Warnings, "Review template settings and PostgreSQL version constraints.")
	}
	s.reviewDraft(rendered.Document)
	s.view.inventory(false, s.draft, len(rendered.Generated))
	return rendered.Document.Bytes(), nil
}

func (s *Setup) verifyAndPublish(dir string) error {
	path := filepath.Join(dir, "pigsty.yml")
	if s.reuse {
		s.stage("conf", "reused")
		s.view.show(setupInventory, "Reuse pigsty.yml")
		s.view.inventory(true, s.draft, 0)
	} else {
		s.stage("conf", "running")
		s.view.show(setupInventory, "Generate pigsty.yml")
		body, err := s.render()
		if err != nil {
			return err
		}
		f, err := os.CreateTemp(dir, ".pigsty-*.yml")
		if err != nil {
			return err
		}
		path = f.Name()
		defer os.Remove(path)
		if _, err = f.Write(body); err == nil {
			err = f.Sync()
		}
		closeErr := f.Close()
		if err != nil {
			return err
		}
		if closeErr != nil {
			return closeErr
		}
		s.done("generated")
	}

	s.stage("verify", "running")
	s.view.show(setupVerify, "Check inventory and local tools")
	if err := verifySetupInventory(dir, path, s.draft); err != nil {
		return err
	}
	s.done("passed")
	s.view.result("Inventory and Ansible checks passed", false)
	s.stage("publish", "running")
	s.view.show(setupVerify, "Finalize project")
	if err := s.unchanged(); err != nil {
		return err
	}
	if !s.reuse {
		// Link is create-only even if another process won the race after
		// unchanged. Both names are on the same filesystem.
		if err := os.Link(path, filepath.Join(dir, "pigsty.yml")); err != nil {
			if os.IsExist(err) {
				return setupConflict("pigsty.yml appeared during setup")
			}
			return err
		}
		if !s.install() {
			s.data.Changed = true
			if err := utils.SyncDirectory(dir); err != nil {
				return err
			}
		}
	}
	if !s.install() {
		if s.reuse {
			s.done("unchanged")
		} else {
			s.done("published")
		}
	}
	return nil
}

// Run the same complete static validation, controller tools and Ansible
// inventory parse as sty check -p ansible. Its findings can contain inventory
// paths, so only allowlisted tool names and fixed advice cross the boundary.
func verifySetupInventory(dir, path string, draft bool) error {
	before, err := os.Lstat(path)
	if err != nil {
		return err
	}
	result := setupCheck(invcli.CheckOptions{Home: dir, Path: path, Profiles: []string{"ansible"}})
	if !result.Success && !(draft && result.Code == output.CodeInventoryDraft) {
		return commandFailedf(result.Code, "%s", setupCheckHint(result))
	}
	after, err := os.Lstat(path)
	if err != nil || !utils.SameFileRevision(before, after) {
		return setupConflict("inventory changed during verification")
	}
	return nil
}

func setupCheckHint(result *output.Result) string {
	const fallback = "local verification failed. Check the inventory and controller tools"
	data, ok := result.Data.(*invcli.CheckData)
	if !ok || data == nil {
		return fallback
	}
	for _, finding := range data.Findings {
		if finding.ResultCode != result.Code {
			continue
		}
		switch finding.Code {
		case "CHECK_ANSIBLE_TIMEOUT":
			return "ansible-inventory timed out while parsing the inventory"
		case "CHECK_ANSIBLE_INVENTORY_MISSING":
			return "ansible-inventory is missing from the controller PATH"
		case "CHECK_TOOL_MISSING", "CHECK_TOOL_VERSION_FAILED", "CHECK_TOOL_VERSION_TIMEOUT":
			if finding.Path != "ansible-playbook" && finding.Path != "ssh" {
				continue
			}
			if finding.Code == "CHECK_TOOL_MISSING" {
				return finding.Path + " is missing from the controller PATH"
			}
			command := finding.Path + " --version"
			if finding.Path == "ssh" {
				command = "ssh -V"
			}
			if finding.Code == "CHECK_TOOL_VERSION_TIMEOUT" {
				return command + " timed out. Check the controller and retry"
			}
			return command + " failed. Check the controller installation"
		}
		if finding.Stage == "ansible" {
			return "ansible-inventory could not parse the inventory. Review the selected configuration"
		}
		if finding.Stage == "validate" {
			return "the inventory failed local validation. Review the selected configuration"
		}
	}
	return fallback
}
