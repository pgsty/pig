package patroni

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"pig/internal/output"
	"pig/internal/utils"

	"github.com/sirupsen/logrus"
	"go.yaml.in/yaml/v4"
)

const (
	DefaultLogDir     = "/pg/log/patroni"
	DefaultLogFile    = "patroni.log"
	DefaultConfigPath = "/etc/patroni/patroni.yml"
	InfraConfigPath   = "/infra/conf/patronictl.yml"
)

const conventionalConfigProbe = `if [ -f /etc/patroni/patroni.yml ] && [ -r /etc/patroni/patroni.yml ]; then printf etc; elif [ -f /infra/conf/patronictl.yml ] && [ -r /infra/conf/patronictl.yml ]; then printf infra; else printf fallback; fi`

// CommandOptions are the small Patronictl root-option surface owned by Pig.
type CommandOptions struct {
	ConfigFile string
	DCSURL     string
	Insecure   bool
	DBSU       string
}

var (
	patroniConfigReadable = func(path string) bool {
		file, err := os.Open(path)
		if err != nil {
			return false
		}
		info, statErr := file.Stat()
		_ = file.Close()
		return statErr == nil && info.Mode().IsRegular()
	}
)

// Resolved returns the options for one config-aware invocation. Native help
// and systemd helpers can use their own paths without probing configuration.
func (o CommandOptions) Resolved(dbsu string) (CommandOptions, error) {
	if dbsu == "" {
		dbsu = o.DBSU
	}
	o.DBSU = utils.GetDBSU(dbsu)
	path, err := ResolveConfigFile(o.ConfigFile, o.DBSU)
	if err != nil {
		return CommandOptions{}, &codedPatroniError{code: output.CodePtConfigResolveFailed, err: err}
	}
	o.ConfigFile = path
	return o, nil
}

// ResolveConfigFile implements the normative explicit, environment, /etc,
// /infra, fallback precedence. Conventional readability is checked as DBSU.
func ResolveConfigFile(explicit, dbsu string) (string, error) {
	if strings.TrimSpace(explicit) != "" {
		absolute, err := absolutePath(explicit)
		if err != nil {
			return "", fmt.Errorf("resolve explicit Patronictl config path: %w", err)
		}
		logrus.Debugf("patronictl config selected: source=explicit path=%s", absolute)
		return absolute, nil
	}
	environment := os.Getenv("PATRONICTL_CONFIG_FILE")
	if strings.TrimSpace(environment) != "" {
		absolute, err := absolutePath(environment)
		if err != nil {
			return "", fmt.Errorf("resolve PATRONICTL_CONFIG_FILE path: %w", err)
		}
		logrus.Debugf("patronictl config selected: source=environment path=%s", absolute)
		return absolute, nil
	}

	if dbsu == "" {
		dbsu = utils.GetDBSU("")
	}
	if utils.IsDBSU(dbsu) {
		if patroniConfigReadable(DefaultConfigPath) {
			logrus.Debugf("patronictl config selected: source=etc path=%s", DefaultConfigPath)
			return DefaultConfigPath, nil
		}
		logrus.Debugf("patronictl config candidate skipped: path=%s reason=not-readable", DefaultConfigPath)
		if patroniConfigReadable(InfraConfigPath) {
			logrus.Debugf("patronictl config selected: source=infra path=%s", InfraConfigPath)
			return InfraConfigPath, nil
		}
		logrus.Debugf("patronictl config candidate skipped: path=%s reason=not-readable", InfraConfigPath)
		logrus.Debugf("patronictl config fallback: path=%s reason=no-readable-candidate", DefaultConfigPath)
		return DefaultConfigPath, nil
	}

	probe, err := patroniDBSUCommandStdout(dbsu, []string{"sh", "-c", conventionalConfigProbe})
	if err != nil {
		return "", fmt.Errorf("probe conventional Patronictl configs as %s: %w", dbsu, err)
	}
	switch strings.TrimSpace(probe) {
	case "etc":
		logrus.Debugf("patronictl config selected: source=etc path=%s", DefaultConfigPath)
		return DefaultConfigPath, nil
	case "infra":
		logrus.Debugf("patronictl config candidate skipped: path=%s reason=not-readable", DefaultConfigPath)
		logrus.Debugf("patronictl config selected: source=infra path=%s", InfraConfigPath)
		return InfraConfigPath, nil
	case "fallback":
		logrus.Debugf("patronictl config candidate skipped: path=%s reason=not-readable", DefaultConfigPath)
		logrus.Debugf("patronictl config candidate skipped: path=%s reason=not-readable", InfraConfigPath)
		logrus.Debugf("patronictl config fallback: path=%s reason=no-readable-candidate", DefaultConfigPath)
		return DefaultConfigPath, nil
	default:
		return "", fmt.Errorf("unexpected Patronictl config probe result %q", strings.TrimSpace(probe))
	}
}

func absolutePath(path string) (string, error) {
	if filepath.IsAbs(path) {
		return filepath.Clean(path), nil
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	return absolute, nil
}

// configPath returns the already-selected config. Callers must resolve command
// options before entering a config-aware workflow.
func (o CommandOptions) configPath() string {
	if o.ConfigFile != "" {
		return o.ConfigFile
	}
	return DefaultConfigPath
}

func (o CommandOptions) patronictlArgs(binPath string, args ...string) []string {
	result := []string{binPath, "-c", o.configPath()}
	if o.DCSURL != "" {
		result = append(result, "--dcs-url", o.DCSURL)
	}
	if o.Insecure {
		result = append(result, "--insecure")
	}
	return append(result, args...)
}

func patronictlHelpRequested(args []string) bool {
	if len(args) == 0 {
		return false
	}
	isHelpFlag := func(arg string) bool { return arg == "-h" || arg == "--help" }
	if isHelpFlag(args[0]) {
		return true
	}
	// Deliberately recognize only the canonical COMMAND --help form. Scanning
	// arbitrary argv would misclassify a literal help-looking option value,
	// such as `query -c --help`, and would change a normal invocation.
	return len(args) > 1 && !strings.HasPrefix(args[0], "-") && isHelpFlag(args[1])
}

// Passthrough launches Patronictl with direct terminal file descriptors. For
// config-aware commands it prepends only Pig's selected root options. It never
// inspects native output.
func (o CommandOptions) Passthrough(dbsu string, args []string) error {
	_, err := o.runPatronictl(dbsu, args)
	return err
}

// runPatronictl returns the target used for the actual subprocess so local
// helpers can generate follow-up commands without selecting a target again.
func (o CommandOptions) runPatronictl(dbsu string, args []string) (CommandOptions, error) {
	binPath, err := patroniLookPath("patronictl")
	if err != nil {
		return CommandOptions{}, &codedPatroniError{
			code: output.CodePtNotFound,
			err:  fmt.Errorf("patronictl not found in PATH, please install Patroni first"),
		}
	}
	if !filepath.IsAbs(binPath) {
		binPath, err = filepath.Abs(binPath)
		if err != nil {
			return CommandOptions{}, fmt.Errorf("resolve patronictl executable path: %w", err)
		}
	}
	// Native help is config-independent. Launch it without probing a config or
	// injecting Pig-owned Patronictl root options, so help also works before a
	// node has been configured.
	if patronictlHelpRequested(args) {
		logrus.Debug("starting patronictl native help passthrough")
		return o, patroniPassthroughDBSUCommand(dbsu, append([]string{binPath}, args...))
	}
	// Resolve the binary in the caller's PATH before a conventional config
	// probe or the native command changes OS identity.
	o, err = o.Resolved(dbsu)
	if err != nil {
		return CommandOptions{}, err
	}
	logrus.Debug("starting patronictl passthrough")
	return o, patroniPassthroughDBSUCommand(o.DBSU, o.patronictlArgs(binPath, args...))
}

// SetRoute identifies the one native edit-config flag for a set pair.
type SetRoute string

const (
	SetRoutePatroni    SetRoute = "set"
	SetRoutePostgreSQL SetRoute = "pg"
)

// SetPair is a validated token. Token remains byte-for-byte as supplied.
type SetPair struct {
	Token string
	Key   string
	Route SetRoute
}

var patroniScalarSetKeys = map[string]struct{}{
	"loop_wait":               {},
	"ttl":                     {},
	"retry_timeout":           {},
	"primary_race_backoff":    {},
	"maximum_lag_on_failover": {},
	"maximum_lag_on_syncnode": {},
	"max_timelines_history":   {},
	"primary_start_timeout":   {},
	"primary_stop_timeout":    {},
	"synchronous_mode":        {},
	"synchronous_mode_strict": {},
	"synchronous_node_count":  {},
	"failsafe_mode":           {},
	"check_timeline":          {},
	"member_slots_ttl":        {},
}

var rejectedStructuralPrefixes = []string{
	"postgresql.",
	"standby_cluster.",
	"slots.",
	"ignore_slots.",
}

// ParseSetPairs validates and classifies complete key=value tokens.
func ParseSetPairs(tokens []string) ([]SetPair, error) {
	if len(tokens) == 0 {
		return nil, fmt.Errorf("at least one key=value pair is required")
	}
	pairs := make([]SetPair, 0, len(tokens))
	for index, token := range tokens {
		equals := strings.IndexByte(token, '=')
		if equals < 0 {
			return nil, fmt.Errorf("configuration argument %d must use key=value syntax", index+1)
		}
		key := strings.TrimSpace(token[:equals])
		if key == "" {
			return nil, fmt.Errorf("configuration argument %d has an empty key", index+1)
		}
		if strings.HasPrefix(key, "-") {
			return nil, fmt.Errorf("configuration key %q must not start with '-'", key)
		}
		for _, prefix := range rejectedStructuralPrefixes {
			if strings.HasPrefix(key, prefix) {
				return nil, fmt.Errorf("%q is a structural Patroni path; use 'pig pt edit-config --set KEY=VALUE'", key)
			}
		}
		route := SetRoutePostgreSQL
		if _, ok := patroniScalarSetKeys[key]; ok {
			route = SetRoutePatroni
		}
		pairs = append(pairs, SetPair{Token: token, Key: key, Route: route})
	}
	return pairs, nil
}

// BuildSetArgs returns one ordered edit-config operation.
func BuildSetArgs(pairs []SetPair, force bool) []string {
	args := []string{"edit-config"}
	for _, pair := range pairs {
		flag := "--pg"
		if pair.Route == SetRoutePatroni {
			flag = "--set"
		}
		args = append(args, flag, pair.Token)
	}
	if force {
		args = append(args, "--force")
	}
	return args
}

// PostgreSQLSetTokens returns only tokens routed through --pg.
func PostgreSQLSetTokens(pairs []SetPair) []string {
	result := make([]string, 0, len(pairs))
	for _, pair := range pairs {
		if pair.Route == SetRoutePostgreSQL {
			result = append(result, pair.Token)
		}
	}
	return result
}

// ApplySet executes exactly one Patronictl edit-config call. Patronictl owns
// the diff, prompt, concurrency check, parsing, and DCS update.
// The returned options identify the target used for follow-up commands.
func (o CommandOptions) ApplySet(dbsu string, pairs []SetPair, force bool) (CommandOptions, error) {
	if len(pairs) == 0 {
		return CommandOptions{}, fmt.Errorf("at least one key=value pair is required")
	}
	return o.runPatronictl(dbsu, BuildSetArgs(pairs, force))
}

// GetClusterName reads the configured Patroni scope for local status output.
func (o CommandOptions) GetClusterName(dbsu string) (string, error) {
	path := o.configPath()
	content, err := patroniReadFile(path)
	if err != nil {
		if dbsu == "" {
			dbsu = utils.GetDBSU("")
		}
		text, dbsuErr := patroniDBSUCommandStdout(dbsu, []string{"cat", path})
		if dbsuErr != nil {
			return "", patroniConfigError(fmt.Errorf("cannot read %s (direct: %v; as %s: %v)", path, err, dbsu, dbsuErr))
		}
		content = []byte(text)
	}
	cluster, err := parseClusterNameFromConfig(path, string(content))
	if err != nil {
		return "", patroniConfigError(err)
	}
	return cluster, nil
}

// Systemctl operates only the local patroni unit.
func Systemctl(action string) error {
	logrus.Debugf("systemctl %s patroni", action)
	return utils.RunSystemctl(action, "patroni")
}

// Status preserves the combined v1.5.1 local status view.
func (o CommandOptions) Status(dbsu string) error {
	fmt.Println("=== Patroni Service Status ===")
	service := exec.Command("systemctl", "status", "patroni", "--no-pager", "-l")
	service.Stdout = os.Stdout
	service.Stderr = os.Stderr
	if err := service.Run(); err != nil {
		logrus.Debugf("systemctl status patroni: %v (may be expected)", err)
	}

	fmt.Println("\n=== Patroni Processes ===")
	processes := exec.Command("bash", "-c", "ps aux | grep -E '[p]atroni' || echo 'No patroni processes found'")
	processes.Stdout = os.Stdout
	processes.Stderr = os.Stderr
	_ = processes.Run()

	fmt.Println("\n=== Patroni Cluster Status ===")
	binPath, err := patroniLookPath("patronictl")
	if err != nil {
		fmt.Println("patronictl not found, skipping cluster status")
		return nil
	}
	return patroniDBSUCommand(dbsu, o.patronictlArgs(binPath, "list", "-e", "-t"))
}

// LogDir returns the explicit, configured, or Pigsty-default log directory.
func (o CommandOptions) LogDir(override, dbsu string) string {
	if override != "" {
		return override
	}
	content, err := o.readPatroniLogConfig(dbsu)
	if err != nil {
		return DefaultLogDir
	}
	var cfg struct {
		Log struct {
			Dir string `yaml:"dir"`
		} `yaml:"log"`
	}
	if err := yaml.Unmarshal(content, &cfg); err != nil {
		return DefaultLogDir
	}
	if dir := strings.TrimSpace(cfg.Log.Dir); dir != "" {
		return dir
	}
	return DefaultLogDir
}

func (o CommandOptions) readPatroniLogConfig(dbsu string) ([]byte, error) {
	path := o.configPath()
	content, err := patroniReadFile(path)
	if err == nil {
		return content, nil
	}
	if !os.IsPermission(err) {
		return nil, err
	}
	if dbsu == "" {
		dbsu = utils.GetDBSU("")
	}
	text, dbsuErr := patroniDBSUCommandStdout(dbsu, []string{"cat", path})
	if dbsuErr != nil {
		return nil, fmt.Errorf("cannot read Patroni config %s: direct: %v; as %s: %w", path, err, dbsu, dbsuErr)
	}
	return []byte(text), nil
}

func resolveCurrentLogFile(logDir string) string {
	return filepath.Join(filepath.Clean(logDir), DefaultLogFile)
}

func (o CommandOptions) currentLogFile(logDirOverride, dbsu string) (string, error) {
	path := resolveCurrentLogFile(o.LogDir(logDirOverride, dbsu))
	if err := utils.RequireRegularFileAsDBSU(path, dbsu); err != nil {
		return "", fmt.Errorf("invalid Patroni log file: %w", err)
	}
	return path, nil
}

func (o CommandOptions) LogTail(logDirOverride, dbsu string, lines int) error {
	logFile, dbsu, err := o.preparePatroniLogFile(logDirOverride, dbsu, lines, false)
	if err != nil {
		return err
	}
	args := []string{"tail", "-n", fmt.Sprintf("%d", lines), "-f", logFile}
	utils.PrintHint(args)
	return patroniDBSUCommand(dbsu, args)
}

func (o CommandOptions) LogCat(logDirOverride, dbsu string, lines int) error {
	logFile, dbsu, err := o.preparePatroniLogFile(logDirOverride, dbsu, lines, false)
	if err != nil {
		return err
	}
	args := []string{"tail", "-n", fmt.Sprintf("%d", lines), logFile}
	utils.PrintHint(args)
	return patroniDBSUCommand(dbsu, args)
}

func (o CommandOptions) LogShowJSONL(logDirOverride, dbsu string, lines int) error {
	logFile, dbsu, err := o.preparePatroniLogFile(logDirOverride, dbsu, lines, false)
	if err != nil {
		return err
	}
	out, err := patroniDBSUCommandStdout(dbsu, []string{"tail", "-n", fmt.Sprintf("%d", lines), logFile})
	if err != nil {
		return err
	}
	return utils.PrintLogMessagesJSONL("patroni", out)
}

func (o CommandOptions) LogGrep(logDirOverride, dbsu, pattern string, lines int) error {
	logFile, dbsu, err := o.preparePatroniLogFile(logDirOverride, dbsu, lines, true)
	if err != nil {
		return err
	}
	args := []string{"grep", "--color=auto", "-i", "--", pattern, logFile}
	if lines > 0 {
		if _, err := patroniDBSUCommandStdout(dbsu, []string{"test", "-r", logFile}); err != nil {
			return fmt.Errorf("cannot read log file %s: %w", logFile, err)
		}
		args = []string{
			"bash", "-o", "pipefail", "-c",
			`tail -n "$1" "$2" | grep --color=auto -i -- "$3"`,
			"bash", fmt.Sprintf("%d", lines), logFile, pattern,
		}
	}
	utils.PrintHint(args)
	err = patroniDBSUCommand(dbsu, args)
	var exitErr *utils.ExitCodeError
	if errors.As(err, &exitErr) && exitErr.Code == 1 {
		return &utils.ExitCodeError{Code: 1, Err: err, Silent: true}
	}
	return err
}

func (o CommandOptions) preparePatroniLogFile(logDirOverride, dbsu string, lines int, allowZeroLines bool) (logFile, effDBSU string, err error) {
	if lines < 0 || (!allowZeroLines && lines == 0) {
		return "", "", fmt.Errorf("lines must be positive")
	}
	if dbsu == "" {
		dbsu = utils.GetDBSU("")
	}
	logFile, err = o.currentLogFile(logDirOverride, dbsu)
	if err != nil {
		return "", "", err
	}
	return logFile, dbsu, nil
}
