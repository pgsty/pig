package pgbackrest

import (
	"fmt"

	"pig/internal/utils"
)

// CreateOptions holds options for stanza-create command.
type CreateOptions struct {
	NoOnline bool // Create stanza without PostgreSQL running
	Force    bool // Force creation
}

func stanzaCreateArgs(opts *CreateOptions) []string {
	var args []string
	if opts.NoOnline {
		args = append(args, "--no-online")
	}
	if opts.Force {
		args = append(args, "--force")
	}
	return args
}

func stanzaUpgradeArgs(opts *UpgradeOptions) []string {
	var args []string
	if opts.NoOnline {
		args = append(args, "--no-online")
	}
	return args
}

// Create initializes a new stanza (stanza-create).
// Must be run before the first backup.
func Create(cfg *Config, opts *CreateOptions) error {
	if opts == nil {
		return fmt.Errorf("create options are required")
	}
	effCfg, err := GetEffectiveConfig(cfg)
	if err != nil {
		return err
	}
	return RunPgBackRest(effCfg, "stanza-create", stanzaCreateArgs(opts), true)
}

// UpgradeOptions holds options for stanza-upgrade command.
type UpgradeOptions struct {
	NoOnline bool // Upgrade stanza without PostgreSQL running
}

// Upgrade updates stanza after PostgreSQL major version upgrade (stanza-upgrade).
func Upgrade(cfg *Config, opts *UpgradeOptions) error {
	if opts == nil {
		return fmt.Errorf("upgrade options are required")
	}
	effCfg, err := GetEffectiveConfig(cfg)
	if err != nil {
		return err
	}
	return RunPgBackRest(effCfg, "stanza-upgrade", stanzaUpgradeArgs(opts), true)
}

// DeleteOptions holds options for stanza-delete command.
type DeleteOptions struct {
	Yes bool // Skip interactive confirmation prompt
}

// Delete removes a stanza and all its backups (stanza-delete).
// WARNING: This is a destructive and irreversible operation!
func Delete(cfg *Config, opts *DeleteOptions) error {
	if opts == nil {
		return fmt.Errorf("delete options are required")
	}
	if _, err := RequireExplicitStanza(cfg); err != nil {
		return err
	}

	effCfg, err := GetEffectiveConfig(cfg)
	if err != nil {
		return err
	}

	if !opts.Yes {
		if err := utils.Confirm(
			fmt.Sprintf("This will permanently delete ALL backups and archives for stanza %s", effCfg.Stanza),
			"pb delete",
		); err != nil {
			return err
		}
	}

	return RunPgBackRest(effCfg, "stanza-delete", []string{"--force"}, true)
}
