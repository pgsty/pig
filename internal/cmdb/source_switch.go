package cmdb

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"pig/internal/config"
	"pig/internal/utils"
)

type PigstySourceResult struct {
	ConfigPath    string
	InventoryPath string
	Changed       bool
	ScriptChanged bool
	ConfigChanged bool
}

// PigstySourcePlan retains private candidate bytes and source revisions inside
// the adapter while exposing only safe file/change metadata to callers.
type PigstySourcePlan struct {
	ConfigPath    string
	InventoryPath string
	Changed       bool
	ScriptChanged bool
	ConfigChanged bool

	scriptBody        []byte
	inventoryBefore   []byte
	inventoryMode     os.FileMode
	inventoryOwnerUID uint32
	inventoryOwnerGID uint32
	inventoryExists   bool
	configPatch       *ansibleConfigPatch
	commitConfig      func(*ansibleConfigPatch) error
}

// PlanEnablePigstyInventory performs database and local-file preflights without
// writing either inventory.sh or ansible.cfg.
func (s *Store) PlanEnablePigstyInventory(ctx context.Context, home string) (*PigstySourcePlan, error) {
	if _, err := s.InspectPigstyCMDB(ctx); err != nil {
		return nil, err
	}
	home, err := normalizedPigstyHome(home)
	if err != nil {
		return nil, err
	}
	inventoryPath := filepath.Join(home, "inventory.sh")
	configPath := filepath.Join(home, "ansible.cfg")
	body, err := renderPigstyInventoryScript(s.connection)
	if err != nil {
		return nil, err
	}
	document, err := readAnsibleConfig(configPath)
	if err != nil {
		return nil, err
	}
	patch, configChanged, err := planGuardedInventoryLiteral(document, home, "inventory.sh")
	if err != nil {
		return nil, err
	}
	plan := &PigstySourcePlan{
		ConfigPath: configPath, InventoryPath: inventoryPath, scriptBody: bytes.Clone(body),
		ConfigChanged: configChanged, configPatch: patch,
	}
	if err := inspectManagedInventoryScript(plan); err != nil {
		return nil, err
	}
	plan.Changed = plan.ScriptChanged || plan.ConfigChanged
	return plan, nil
}

func renderPigstyInventoryScript(connection string) ([]byte, error) {
	if literalConnectionHasPassword(connection) {
		return nil, failure(CodeConnectionSecret, "inventory.sh cannot contain a password-bearing connection literal")
	}
	body := []byte("#!/bin/bash\nexec psql " + shellQuote(connection) + " -AXtwc 'SELECT text FROM pigsty.inventory;'\n")
	if kind, managed := config.ManagedInventoryScriptShape(body); !managed || kind != config.ManagedInventoryScriptPig {
		return nil, failure(CodeConnectionInvalid, "selected connection cannot be rendered as the managed query adapter")
	}
	return body, nil
}

func inspectManagedInventoryScript(plan *PigstySourcePlan) error {
	if plan == nil || plan.InventoryPath == "" || len(plan.scriptBody) == 0 {
		return failure(CodeSwitchInvalid, "Inventory source plan is incomplete")
	}
	info, err := os.Lstat(plan.InventoryPath)
	switch {
	case errors.Is(err, os.ErrNotExist):
		plan.ScriptChanged = true
	case err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular():
		return failure(CodeInventoryScriptUnmanaged, "inventory.sh is not an owned regular file")
	default:
		ownerUID, ownerGID, owned := fileOwner(info)
		if !owned || ownerUID != uint32(os.Geteuid()) || ownerGID != uint32(os.Getegid()) {
			return failure(CodeSwitchPermission, "inventory.sh is not owner-controlled")
		}
		if info.Mode()&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0 {
			return failure(CodeInventoryScriptUnmanaged, "inventory.sh has unsupported special mode bits")
		}
		before, readErr := os.ReadFile(plan.InventoryPath)
		if readErr != nil {
			return failure(CodeInventoryScriptUnmanaged, "inventory.sh could not be inspected")
		}
		if _, managed := config.ManagedInventoryScriptShape(before); !managed {
			return failure(CodeInventoryScriptUnmanaged, "inventory.sh does not match a supported managed shape")
		}
		plan.inventoryExists = true
		plan.inventoryBefore = bytes.Clone(before)
		plan.inventoryMode = info.Mode()
		plan.inventoryOwnerUID = ownerUID
		plan.inventoryOwnerGID = ownerGID
		plan.ScriptChanged = !bytes.Equal(before, plan.scriptBody) || !exactManagedScriptMode(info.Mode())
	}
	return nil
}

// PlanDisablePigstyInventory validates the exact supported directive and
// static target without changing local files.
func PlanDisablePigstyInventory(home string) (*PigstySourcePlan, error) {
	home, err := normalizedPigstyHome(home)
	if err != nil {
		return nil, err
	}
	configPath := filepath.Join(home, "ansible.cfg")
	inventoryPath := filepath.Join(home, "pigsty.yml")
	info, err := os.Lstat(inventoryPath)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 != 0 {
		return nil, failure(CodeSourceInvalid, "pigsty.yml is not one static regular Inventory")
	}
	ownerUID, ownerGID, owned := fileOwner(info)
	if !owned || ownerUID != uint32(os.Geteuid()) || ownerGID != uint32(os.Getegid()) {
		return nil, failure(CodeSwitchPermission, "pigsty.yml is not owner-controlled")
	}
	inventoryBefore, err := os.ReadFile(inventoryPath)
	if err != nil {
		return nil, failure(CodeSourceInvalid, "pigsty.yml could not be inspected")
	}
	document, err := readAnsibleConfig(configPath)
	if err != nil {
		return nil, err
	}
	patch, changed, err := planGuardedInventoryLiteral(document, home, "pigsty.yml")
	if err != nil {
		return nil, err
	}
	return &PigstySourcePlan{
		ConfigPath: configPath, InventoryPath: inventoryPath,
		Changed: changed, ConfigChanged: changed, configPatch: patch,
		inventoryBefore: bytes.Clone(inventoryBefore), inventoryMode: info.Mode(),
		inventoryOwnerUID: ownerUID, inventoryOwnerGID: ownerGID, inventoryExists: true,
	}, nil
}

func normalizedPigstyHome(home string) (string, error) {
	home = strings.TrimSpace(home)
	if home == "" {
		return "", failure(CodeSourceInvalid, "Pigsty home is invalid")
	}
	home, err := filepath.Abs(home)
	if err != nil {
		return "", failure(CodeSourceInvalid, "Pigsty home is invalid")
	}
	home = filepath.Clean(home)
	info, statErr := os.Lstat(home)
	if statErr != nil || !info.IsDir() || !utils.PathIsSymlinkFree(home) {
		return "", failure(CodeSourceInvalid, "Pigsty home must be a symlink-free directory")
	}
	ownerUID, ownerGID, owned := fileOwner(info)
	if !owned || ownerUID != uint32(os.Geteuid()) || ownerGID != uint32(os.Getegid()) {
		return "", failure(CodeSourceInvalid, "Pigsty home must be owner-controlled")
	}
	return home, nil
}

func planGuardedInventoryLiteral(document *ansibleConfigDocument, home, targetValue string) (*ansibleConfigPatch, bool, error) {
	if document == nil || (targetValue != "pigsty.yml" && targetValue != "inventory.sh") {
		return nil, false, failure(CodeSwitchInvalid, "Inventory source plan is invalid")
	}
	if document.ownerUID != uint32(os.Geteuid()) || document.ownerGID != uint32(os.Getegid()) {
		return nil, false, failure(CodeSwitchPermission, "ansible.cfg is not owner-controlled")
	}
	if document.value != "pigsty.yml" && document.value != "inventory.sh" {
		return nil, false, failure(CodeInventoryDirectiveUnmanaged, "ansible.cfg Inventory directive is user-owned")
	}
	currentTarget := filepath.Join(home, document.value)
	if document.locator != currentTarget {
		return nil, false, failure(CodeInventoryDirectiveUnmanaged, "ansible.cfg Inventory directive is outside Pigsty home")
	}
	target := filepath.Join(home, targetValue)
	if document.value == targetValue {
		return &ansibleConfigPatch{document: document, candidate: bytes.Clone(document.body)}, false, nil
	}
	patch, err := planAnsibleConfigLiteralPatch(document, targetValue, target)
	if err != nil {
		return nil, false, err
	}
	return patch, !bytes.Equal(document.body, patch.candidate), nil
}

// Apply commits a previously inspected source plan. It rechecks both local
// source revisions and never overwrites an unrecognized script or directive.
func (p *PigstySourcePlan) Apply() (PigstySourceResult, error) {
	if p == nil || p.ConfigPath == "" || p.InventoryPath == "" || p.configPatch == nil {
		return PigstySourceResult{}, failure(CodeSwitchInvalid, "Inventory source plan is incomplete")
	}
	current, err := readAnsibleConfig(p.ConfigPath)
	if err != nil || !bytes.Equal(current.body, p.configPatch.document.body) || current.mode != p.configPatch.document.mode ||
		current.ownerUID != p.configPatch.document.ownerUID || current.ownerGID != p.configPatch.document.ownerGID {
		return PigstySourceResult{}, failure(CodeSourceChanged, "ansible.cfg changed after planning")
	}
	if !p.inventorySourceCurrent() {
		return PigstySourceResult{}, failure(CodeSourceChanged, "Inventory source changed after planning")
	}
	if p.ScriptChanged {
		if err := utils.AtomicWriteFile(p.InventoryPath, p.scriptBody, 0o755); err != nil {
			return PigstySourceResult{}, failure(CodeSwitchFailed, "inventory.sh could not be written")
		}
		if !p.managedCandidateCurrent() {
			return PigstySourceResult{}, failure(CodeSwitchPartial, "inventory.sh replacement could not be verified")
		}
	}
	if p.ConfigChanged {
		if err := p.applyConfigChange(); err != nil {
			return PigstySourceResult{}, err
		}
	}
	return PigstySourceResult{
		ConfigPath: p.ConfigPath, InventoryPath: p.InventoryPath, Changed: p.Changed,
		ScriptChanged: p.ScriptChanged, ConfigChanged: p.ConfigChanged,
	}, nil
}

func (p *PigstySourcePlan) applyConfigChange() error {
	if p.ScriptChanged {
		if !p.managedCandidateCurrent() {
			return failure(CodeSwitchPartial, "inventory.sh changed before ansible.cfg could be switched")
		}
	} else if !p.inventorySourceCurrent() {
		return failure(CodeSourceChanged, "Inventory source changed after planning")
	}
	commit := commitAnsibleConfigPatch
	if p.commitConfig != nil {
		commit = p.commitConfig
	}
	if err := commit(p.configPatch); err != nil {
		return p.configCommitFailure(err)
	}
	return nil
}

func (p *PigstySourcePlan) configCommitFailure(commitErr error) error {
	if !p.ScriptChanged {
		return commitErr
	}
	if p.configCandidateCurrent() {
		return failure(CodeSwitchPartial, "ansible.cfg changed but its commit could not be verified")
	}
	if err := p.rollbackInventoryScript(); err != nil {
		return failure(CodeSwitchPartial, "inventory.sh changed and could not be rolled back after ansible.cfg failed")
	}
	return commitErr
}

func (p *PigstySourcePlan) configCandidateCurrent() bool {
	if p == nil || p.configPatch == nil || p.configPatch.document == nil {
		return false
	}
	current, err := readAnsibleConfig(p.ConfigPath)
	return err == nil && bytes.Equal(current.body, p.configPatch.candidate)
}

func (p *PigstySourcePlan) rollbackInventoryScript() error {
	if p == nil || p.InventoryPath == "" || !p.managedCandidateCurrent() {
		return errors.New("managed Inventory candidate changed before rollback")
	}
	if !p.inventoryExists {
		if err := os.Remove(p.InventoryPath); err != nil {
			return err
		}
		if err := utils.SyncDirectory(filepath.Dir(p.InventoryPath)); err != nil {
			return err
		}
		if _, err := os.Lstat(p.InventoryPath); !errors.Is(err, os.ErrNotExist) {
			return errors.New("new Inventory script still exists after rollback")
		}
		return nil
	}
	if err := utils.AtomicWriteFile(p.InventoryPath, p.inventoryBefore, p.inventoryMode.Perm()); err != nil {
		return err
	}
	info, err := os.Lstat(p.InventoryPath)
	if err != nil || info.Mode() != p.inventoryMode {
		return errors.New("inventory script mode was not restored")
	}
	ownerUID, ownerGID, owned := fileOwner(info)
	if !owned || ownerUID != p.inventoryOwnerUID || ownerGID != p.inventoryOwnerGID {
		return errors.New("inventory script ownership was not restored")
	}
	body, err := os.ReadFile(p.InventoryPath)
	if err != nil || !bytes.Equal(body, p.inventoryBefore) {
		return errors.New("inventory script content was not restored")
	}
	return nil
}

func (p *PigstySourcePlan) inventorySourceCurrent() bool {
	if p == nil || p.InventoryPath == "" {
		return false
	}
	info, err := os.Lstat(p.InventoryPath)
	if !p.inventoryExists {
		return errors.Is(err, os.ErrNotExist)
	}
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || info.Mode() != p.inventoryMode {
		return false
	}
	ownerUID, ownerGID, owned := fileOwner(info)
	if !owned || ownerUID != p.inventoryOwnerUID || ownerGID != p.inventoryOwnerGID {
		return false
	}
	body, err := os.ReadFile(p.InventoryPath)
	return err == nil && bytes.Equal(body, p.inventoryBefore)
}

func (p *PigstySourcePlan) managedCandidateCurrent() bool {
	if p == nil || p.InventoryPath == "" || len(p.scriptBody) == 0 {
		return false
	}
	info, err := os.Lstat(p.InventoryPath)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || !exactManagedScriptMode(info.Mode()) {
		return false
	}
	ownerUID, ownerGID, owned := fileOwner(info)
	if !owned || ownerUID != uint32(os.Geteuid()) || ownerGID != uint32(os.Getegid()) {
		return false
	}
	body, err := os.ReadFile(p.InventoryPath)
	return err == nil && bytes.Equal(body, p.scriptBody)
}

func exactManagedScriptMode(mode os.FileMode) bool {
	return mode.Perm() == 0o755 && mode&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) == 0
}

func literalConnectionHasPassword(value string) bool {
	return config.InventoryConnectionHasPassword(value)
}

func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
}
