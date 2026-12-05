// Package pgbackrest provides pgBackRest backup/restore management for PostgreSQL.
package pgbackrest

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strings"

	"pig/internal/utils"

	"github.com/sirupsen/logrus"
)

// Default paths and settings (Pigsty conventions)
const (
	DefaultConfigPath = "/etc/pgbackrest/pgbackrest.conf"
	DefaultLogDir     = "/pg/log/pgbackrest"
)

// Sentinel errors for configuration resolution. Result builders classify with
// errors.Is instead of matching error message substrings.
var (
	// ErrConfigNotFound marks a missing or unreadable pgBackRest config file.
	ErrConfigNotFound = errors.New("pgBackRest config not found")
	// ErrStanzaNotFound marks a config file that defines no stanza.
	ErrStanzaNotFound = errors.New("pgBackRest stanza not found")
)

type ambiguousStanzas []string

func (names ambiguousStanzas) Error() string {
	return fmt.Sprintf("%d stanzas configured (%s): specify --stanza explicitly", len(names), strings.Join(names, ", "))
}

// Config holds pgBackRest configuration.
type Config struct {
	ConfigPath string // pgBackRest config file path
	Stanza     string // Stanza name
	Repo       string // Repository number (1, 2, etc.) for multi-repo setups
	DbSU       string // Database superuser (default: postgres)
}

// DefaultConfig returns a new Config with default values.
func DefaultConfig() *Config {
	return (&Config{}).withDefaults()
}

func (cfg *Config) withDefaults() *Config {
	var effective Config
	if cfg != nil {
		effective = *cfg
	}
	if effective.ConfigPath == "" {
		effective.ConfigPath = DefaultConfigPath
	}
	effective.DbSU = utils.GetDBSU(effective.DbSU)
	return &effective
}

// Pre-compiled regex patterns
var (
	// sectionRegex matches INI section headers like [pg-meta]
	sectionRegex = regexp.MustCompile(`^\[([^\]:]+)\]`)
	// repoConfigRegex matches repo config lines like "repo1-type = posix"
	repoConfigRegex = regexp.MustCompile(`^(repo\d+)-(.+?)\s*=\s*(.+)$`)
	// pgPathRegex matches pg path config like "pg1-path = /pg/data"
	pgPathRegex = regexp.MustCompile(`^pg\d*-path\s*=\s*(.+)$`)
	// pgPortRegex matches pg port config like "pg1-port = 5432"
	pgPortRegex = regexp.MustCompile(`^pg\d*-port\s*=\s*(.+)$`)
)

// GetStanza extracts the first non-global stanza name from config file.
// It looks for section headers like [pg-meta] and skips [global*] sections.
func GetStanza(configPath, dbsu string) (string, error) {
	return detectStanza(configPath, dbsu, false)
}

func detectStanza(configPath, dbsu string, requireSingle bool) (string, error) {
	stanzas, err := ListStanzaNames(configPath, dbsu)
	if err != nil {
		return "", err
	}
	if len(stanzas) == 0 {
		return "", fmt.Errorf("%w: no stanza defined in %s", ErrStanzaNotFound, configPath)
	}
	if len(stanzas) > 1 {
		if requireSingle {
			return "", ambiguousStanzas(stanzas)
		}
		logrus.Warnf("multiple stanzas found: %v, using first: %s", stanzas, stanzas[0])
		logrus.Warnf("use --stanza to specify a different stanza")
	}
	return stanzas[0], nil
}

// ListStanzaNames returns all non-global stanza names from config file.
// Uses DBSU privilege escalation if needed.
func ListStanzaNames(configPath, dbsu string) ([]string, error) {
	content, err := readConfigFile(configPath, dbsu)
	if err != nil {
		return nil, fmt.Errorf("%w: cannot read config file: %v", ErrConfigNotFound, err)
	}

	rows, err := parseStanzaConfigs(content)
	if err != nil {
		return nil, fmt.Errorf("error parsing config file: %w", err)
	}
	var stanzas []string
	for _, row := range rows {
		stanzas = append(stanzas, row.Name)
	}
	return stanzas, nil
}

// GetPgPathFromConfig reads pg1-path from the stanza section in config file.
// Uses DBSU privilege escalation if needed.
func GetPgPathFromConfig(configPath, stanza, dbsu string) string {
	content, err := readConfigFile(configPath, dbsu)
	if err != nil {
		return ""
	}

	inStanza := false
	scanner := bufio.NewScanner(strings.NewReader(content))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		if matches := sectionRegex.FindStringSubmatch(line); matches != nil {
			inStanza = matches[1] == stanza
			continue
		}
		if inStanza {
			if matches := pgPathRegex.FindStringSubmatch(line); matches != nil {
				return strings.TrimSpace(matches[1])
			}
		}
	}
	return ""
}

// readConfigFile tries the caller's permissions first. Only a permission
// error warrants a second read under the selected database account.
func readConfigFile(configPath, dbsu string) (string, error) {
	content, err := os.ReadFile(configPath)
	dbsu = utils.GetDBSU(dbsu)
	if os.IsPermission(err) && !utils.IsDBSU(dbsu) {
		logrus.Debugf("permission denied reading %s, trying as %s", configPath, dbsu)
		// Preserve the exact native config path, including symlink/.. traversal,
		// and the cat invocation accepted by existing sudoers rules.
		args := []string{"cat"}
		if strings.HasPrefix(configPath, "-") {
			args = append(args, "--")
		}
		return utils.DBSUCommandStdout(dbsu, append(args, configPath))
	}
	return string(content), err
}

// GetEffectiveConfig returns merged config with defaults and auto-detection.
// Priority: explicit flags > auto-detected values > defaults
func GetEffectiveConfig(cfg *Config) (*Config, error) {
	return getEffectiveConfig(cfg, false)
}

// GetTargetConfig resolves exactly one stanza for recovery or backup deletion.
func GetTargetConfig(cfg *Config) (*Config, error) {
	return getEffectiveConfig(cfg, true)
}

func getEffectiveConfig(cfg *Config, requireSingle bool) (*Config, error) {
	if cfg == nil {
		return nil, errors.New("pgBackRest configuration is required")
	}
	result := cfg.withDefaults()

	// Check config file exists (use DBSU if needed for permission)
	if err := checkConfigExists(result.ConfigPath, result.DbSU); err != nil {
		return nil, err
	}

	if result.Stanza == "" {
		var stanza string
		var err error
		if requireSingle {
			stanza, err = detectStanza(result.ConfigPath, result.DbSU, true)
		} else {
			stanza, err = GetStanza(result.ConfigPath, result.DbSU)
		}
		if err != nil {
			if _, ambiguous := errors.AsType[ambiguousStanzas](err); ambiguous {
				return nil, err
			}
			return nil, fmt.Errorf("cannot detect stanza: %w (use --stanza to specify)", err)
		}
		result.Stanza = stanza
	}
	return result, nil
}

// checkConfigExists checks if config file exists, using DBSU privilege if needed
func checkConfigExists(configPath, dbsu string) error {
	// Try direct stat first
	if _, err := os.Stat(configPath); err == nil {
		return nil
	} else if !os.IsPermission(err) {
		// Not a permission error - file doesn't exist
		return fmt.Errorf("%w: config file not found: %s", ErrConfigNotFound, configPath)
	}

	// Permission denied - try reading with DBSU to verify existence
	_, err := readConfigFile(configPath, dbsu)
	if err != nil {
		return fmt.Errorf("%w: config file not accessible: %s", ErrConfigNotFound, configPath)
	}
	return nil
}

// RequireExplicitStanza returns the configured stanza names and an error when
// cfg does not name a stanza explicitly while the config file defines more
// than one. Commands call this before prompting. The execution path resolves
// its own target and reports any configuration read failure.
func RequireExplicitStanza(cfg *Config) ([]string, error) {
	if cfg != nil && cfg.Stanza != "" {
		return nil, nil
	}
	effective := cfg.withDefaults()
	stanzas, err := ListStanzaNames(effective.ConfigPath, effective.DbSU)
	if err != nil {
		return nil, nil
	}
	if len(stanzas) > 1 {
		return stanzas, ambiguousStanzas(stanzas)
	}
	return stanzas, nil
}

// ConfirmationConfig pins a unique discovered stanza before a prompt so later
// steps cannot switch targets if the file changes. Missing configs are diagnosed
// by execution as usual.
func ConfirmationConfig(cfg *Config) (*Config, []string, error) {
	names, err := RequireExplicitStanza(cfg)
	if err != nil || len(names) != 1 {
		return cfg, names, err
	}
	return commandConfig(cfg, &Config{Stanza: names[0]}), nil, nil
}

// buildPgBackRestArgs builds the argument list for pgbackrest command.
func buildPgBackRestArgs(cfg *Config, command string, extraArgs []string) ([]string, error) {
	bin, err := exec.LookPath("pgbackrest")
	if err != nil {
		return nil, errPgBackRestMissing
	}

	args := []string{bin}
	if cfg.ConfigPath != "" && cfg.ConfigPath != DefaultConfigPath {
		args = append(args, "--config="+cfg.ConfigPath)
	}
	if cfg.Stanza != "" {
		args = append(args, "--stanza="+cfg.Stanza)
	}
	if cfg.Repo != "" {
		args = append(args, "--repo="+cfg.Repo)
	}
	args = append(args, extraArgs...)
	args = append(args, command)
	return args, nil
}

// RunPgBackRest executes a pgbackrest command as DBSU.
// If hint is true, prints the command before execution.
func RunPgBackRest(cfg *Config, command string, extraArgs []string, hint bool) error {
	return runPgBackRestTo(nil, cfg, command, extraArgs, hint)
}

func runPgBackRestTo(w io.Writer, cfg *Config, command string, extraArgs []string, hint bool) error {
	args, err := buildPgBackRestArgs(cfg, command, extraArgs)
	if err != nil {
		return err
	}
	if hint {
		utils.PrintHintTo(w, args)
	}
	return utils.DBSUCommandTo(cfg.DbSU, args, w)
}

// RunPgBackRestRaw executes a pgbackrest command as DBSU while preserving stdout.
// This is used by raw passthrough modes where callers expect native stdout output.
func RunPgBackRestRaw(cfg *Config, command string, extraArgs []string, hint bool) error {
	args, err := buildPgBackRestArgs(cfg, command, extraArgs)
	if err != nil {
		return err
	}
	if hint {
		utils.PrintHint(args)
	}
	return utils.DBSUCommandPreserveStdout(cfg.DbSU, args)
}

// RunPgBackRestOutput executes pgbackrest and captures combined diagnostic
// output. Machine-readable callers should use runPgBackRestStdout instead.
func RunPgBackRestOutput(cfg *Config, command string, extraArgs []string) (string, error) {
	return capturePgBackRest(cfg, command, extraArgs, utils.DBSUCommandOutput)
}

func runPgBackRestStdout(cfg *Config, command string, extraArgs []string) (string, error) {
	return capturePgBackRest(cfg, command, extraArgs, utils.DBSUCommandStdout)
}

func capturePgBackRest(cfg *Config, command string, extraArgs []string, capture func(string, []string) (string, error)) (string, error) {
	args, err := buildPgBackRestArgs(cfg, command, extraArgs)
	if err != nil {
		return "", err
	}
	dbsu := cfg.DbSU
	if dbsu == "" {
		dbsu = utils.GetDBSU("")
	}
	return capture(dbsu, args)
}

var errPgBackRestMissing = errors.New("pgbackrest not found (install with: pig ext add pgbackrest)")

// commandFailure keeps native output, which can contain credentials, out of PIG results.
func commandFailure(command string, err error) error {
	if errors.Is(err, errPgBackRestMissing) {
		return errPgBackRestMissing
	}
	if exit, ok := errors.AsType[*exec.ExitError](err); ok {
		switch {
		case utils.IsPermissionError(err, ""):
			return fmt.Errorf("pgbackrest %s: permission denied: %w", command, exit)
		case IsBackupNotFoundError(err.Error()):
			return fmt.Errorf("pgbackrest %s: backup not found: %w", command, exit)
		default:
			return fmt.Errorf("pgbackrest %s: %w", command, exit)
		}
	}
	return fmt.Errorf("could not run pgbackrest %s", command)
}
