package ext

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"pig/internal/config"
	"pig/internal/utils"
	"slices"
	"sort"
	"strconv"
	"strings"
	"text/tabwriter"

	"github.com/sirupsen/logrus"
)

// PostgresInstall stores information about a PostgreSQL installation
type PostgresInstall struct {
	PgConfig     string                       // pg_config path
	PgConfigPath string                       // pg_config physical path
	PgConfigMap  map[string]string            // metadata from pg_config
	Version      string                       // the raw version string
	MajorVersion int                          // PostgreSQL major version
	MinorVersion int                          // PostgreSQL minor version
	BinPath      string                       // PostgreSQL binary path
	ExtPath      string                       // PostgreSQL extension path
	LibPath      string                       // PostgreSQL library path
	SharedLibs   map[string]bool              // shared libraries
	Extensions   []*ExtensionInstall          // installed extensions
	ExtensionMap map[string]*ExtensionInstall // extension map
}

var (
	Installs           map[int]*PostgresInstall    // All installed PostgreSQL installations
	PathMap            map[string]*PostgresInstall // real pg_config path to pi map
	Active             *PostgresInstall            // The active PostgreSQL installation (in PATH)
	Postgres           *PostgresInstall            // The designated PostgreSQL installation
	Inited             = false                     // Whether the PostgreSQL installation has been initialized
	getActivePgConfig  = GetActivePgConfig
	newPostgresInstall = NewPostgresInstall
)

// PostgresDefaultMajorVersion is the recommended major used when no active
// installation or explicit target version is supplied. It remains decoupled
// from the newest active major so PG 18 stays the default during PG 19 rollout.
const PostgresDefaultMajorVersion = 18

var (
	// PostgresBetaMajorVersion is the current beta major accepted by opt-in
	// build/install/config flows. Zero indicates no active beta major.
	PostgresBetaMajorVersion = 0
	// PostgresActiveMajorVersions is the stable support window used for catalog
	// display, availability matrices, build defaults, and Pigsty configuration.
	PostgresActiveMajorVersions = []int{19, 18, 17, 16, 15}
	// PostgresLegacyMajorVersions retains EOL majors that remain explicitly
	// operable via -v, pgN* aliases, removal protection, and local detection.
	PostgresLegacyMajorVersions = []int{14, 13, 12, 11, 10}
	// PostgresInstallableMajorVersions includes active and opt-in beta majors
	// accepted by lifecycle-scoped build/config commands.
	PostgresInstallableMajorVersions = defaultInstallableMajorVersions()
	PostgresElSearchPath             = []string{"/usr/pgsql-%s/bin/pg_config"}
	PostgresDEBSearchPath            = []string{"/usr/lib/postgresql/%s/bin/pg_config"}
	PostgresMACSearchPath            = []string{"/opt/homebrew/opt/postgresql@%s/bin/pg_config"}
)

func defaultInstallableMajorVersions() []int {
	if PostgresBetaMajorVersion > 0 && !slices.Contains(PostgresActiveMajorVersions, PostgresBetaMajorVersion) {
		return append([]int{PostgresBetaMajorVersion}, PostgresActiveMajorVersions...)
	}
	return append([]int(nil), PostgresActiveMajorVersions...)
}

// IsActivePGMajor checks whether the PostgreSQL major version is in active support window.
func IsActivePGMajor(ver int) bool {
	return slices.Contains(PostgresActiveMajorVersions, ver)
}

// IsBetaPGMajor checks whether the major version is the current beta placeholder.
func IsBetaPGMajor(ver int) bool {
	return PostgresBetaMajorVersion > 0 && ver == PostgresBetaMajorVersion && !IsActivePGMajor(ver)
}

// IsLegacyPGMajor checks whether the major version is a retired EOL major kept for explicit operations.
func IsLegacyPGMajor(ver int) bool {
	return slices.Contains(PostgresLegacyMajorVersions, ver) && !IsActivePGMajor(ver) && !IsBetaPGMajor(ver)
}

// IsInstallablePGMajor checks whether the PostgreSQL major version is within the supported lifecycle/beta set.
func IsInstallablePGMajor(ver int) bool {
	return IsActivePGMajor(ver) || IsBetaPGMajor(ver) || slices.Contains(PostgresInstallableMajorVersions, ver)
}

// IsKnownPGMajor checks whether the PostgreSQL major version is active, beta, or a retained legacy major.
func IsKnownPGMajor(ver int) bool {
	return IsInstallablePGMajor(ver) || IsLegacyPGMajor(ver)
}

// SupportsOSPG reports whether osCode supports the specified PostgreSQL major version.
// EL 8 and Debian 11 stop at PG 18 (PG 19+ packages are unavailable on those platforms);
// EL 7 stops at PG 15. Empty or unrecognized OS codes impose no extra upper bound.
func SupportsOSPG(osCode string, ver int) bool {
	if ver <= 0 {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(osCode)) {
	case "el8", "d11":
		return ver < 19
	case "el7":
		return ver <= 15
	default:
		return true
	}
}

// IsInstallablePGMajorForOS checks whether ver is in the lifecycle/beta window and supported on osCode.
func IsInstallablePGMajorForOS(osCode string, ver int) bool {
	return IsInstallablePGMajor(ver) && SupportsOSPG(osCode, ver)
}

// PostgresActiveMajorVersionsForOS returns active PG major versions supported on osCode (descending).
func PostgresActiveMajorVersionsForOS(osCode string) []int {
	versions := make([]int, 0, len(PostgresActiveMajorVersions))
	for _, v := range PostgresActiveMajorVersions {
		if SupportsOSPG(osCode, v) {
			versions = append(versions, v)
		}
	}
	return versions
}

// PostgresActiveMajorVersionsAscForOS returns active PG major versions supported on osCode (ascending).
func PostgresActiveMajorVersionsAscForOS(osCode string) []int {
	versions := PostgresActiveMajorVersionsForOS(osCode)
	sort.Ints(versions)
	return versions
}

// PostgresInstallableVersionStringForOS returns a comma-separated ascending list of
// installable PG major versions supported on osCode.
func PostgresInstallableVersionStringForOS(osCode string) string {
	asc := PostgresInstallableMajorVersionsAsc()
	parts := make([]string, 0, len(asc))
	for _, v := range asc {
		if SupportsOSPG(osCode, v) {
			parts = append(parts, strconv.Itoa(v))
		}
	}
	return strings.Join(parts, ",")
}

// PostgresKnownMajorVersions returns all active, beta, and retained legacy majors (descending, deduplicated).
func PostgresKnownMajorVersions() []int {
	seen := make(map[int]bool, len(PostgresInstallableMajorVersions)+len(PostgresLegacyMajorVersions)+2)
	var result []int
	add := func(v int) {
		if v > 0 && !seen[v] {
			seen[v] = true
			result = append(result, v)
		}
	}
	if IsBetaPGMajor(PostgresBetaMajorVersion) {
		add(PostgresBetaMajorVersion)
	}
	for _, v := range PostgresActiveMajorVersions {
		add(v)
	}
	for _, v := range PostgresInstallableMajorVersions {
		add(v)
	}
	for _, v := range PostgresLegacyMajorVersions {
		add(v)
	}
	sort.Sort(sort.Reverse(sort.IntSlice(result)))
	return result
}

// PostgresLatestMajorVersion returns the maximum active PG major version.
func PostgresLatestMajorVersion() int {
	latest := 0
	for _, v := range PostgresActiveMajorVersions {
		if v > latest {
			latest = v
		}
	}
	return latest
}

// PostgresActiveVersionStrings returns active versions as string slice (descending).
func PostgresActiveVersionStrings() []string {
	result := make([]string, len(PostgresActiveMajorVersions))
	for i, v := range PostgresActiveMajorVersions {
		result[i] = strconv.Itoa(v)
	}
	return result
}

// PostgresInstallableMajorVersionsAsc returns installable PG versions sorted ascending.
func PostgresInstallableMajorVersionsAsc() []int {
	seen := make(map[int]bool, len(PostgresInstallableMajorVersions)+2)
	var versions []int
	add := func(v int) {
		if v > 0 && !seen[v] {
			seen[v] = true
			versions = append(versions, v)
		}
	}
	for _, v := range PostgresActiveMajorVersions {
		add(v)
	}
	for _, v := range PostgresInstallableMajorVersions {
		add(v)
	}
	if IsBetaPGMajor(PostgresBetaMajorVersion) {
		add(PostgresBetaMajorVersion)
	}
	sort.Ints(versions)
	return versions
}

// PostgresInstallableVersionString returns a comma-separated string of installable PG versions.
func PostgresInstallableVersionString() string {
	asc := PostgresInstallableMajorVersionsAsc()
	parts := make([]string, len(asc))
	for i, v := range asc {
		parts[i] = strconv.Itoa(v)
	}
	return strings.Join(parts, ",")
}

// NewPostgresInstall hold the information of a PostgreSQL installation
func NewPostgresInstall(pgConfigPath string) (*PostgresInstall, error) {
	pi := &PostgresInstall{PgConfig: pgConfigPath}
	if err := pi.ScanMeta(); err != nil {
		return nil, fmt.Errorf("failed to detect PostgreSQL from %s: %v", pgConfigPath, err)
	}
	if err := pi.ScanExtensions(); err != nil {
		return pi, fmt.Errorf("failed to scan extensions for %s: %v", pgConfigPath, err)
	}
	return pi, nil
}

// ScanMeta retrieves installation information from the specified pg_config path
func (p *PostgresInstall) ScanMeta() error {
	// check pg_config exists and executable
	if info, err := os.Stat(p.PgConfig); err != nil {
		return fmt.Errorf("pg_config %s not found: %v", p.PgConfig, err)
	} else if info.Mode()&0111 == 0 {
		return fmt.Errorf("pg_config %s is not executable", p.PgConfig)
	}

	// read any symbolic link
	realPath, err := filepath.EvalSymlinks(p.PgConfig)
	if err != nil {
		logrus.Debugf("failed to resolve symbolic link %s: %v", p.PgConfig, err)
	} else {
		p.PgConfigPath = realPath
	}

	// run pg_config and parse the output
	cmd := exec.Command(p.PgConfig)
	output, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("failed to execute pg_config: %v", err)
	}
	config := strings.TrimSpace(string(output))
	lines := strings.Split(config, "\n")
	configMap := make(map[string]string)
	for _, line := range lines {
		parts := strings.SplitN(line, "=", 2)
		if len(parts) == 2 {
			key := strings.TrimSpace(parts[0])
			value := strings.TrimSpace(parts[1])
			configMap[key] = value
		}
	}
	p.PgConfigMap = configMap

	// parse the version
	if version, ok := configMap["VERSION"]; ok {
		p.Version = version
		p.MajorVersion, p.MinorVersion, err = utils.ParsePostgresVersion(p.Version)
		if err != nil {
			return fmt.Errorf("failed to parse PostgreSQL version: %v", err)
		}
	}

	if bindir, ok := configMap["BINDIR"]; ok {
		p.BinPath = bindir
	}
	if libdir, ok := configMap["PKGLIBDIR"]; ok {
		p.LibPath = libdir
	}
	if sharedir, ok := configMap["SHAREDIR"]; ok {
		p.ExtPath = filepath.Join(sharedir, "extension")
	}
	return nil
}

// GetActivePgConfig returns the active pg_config path
func GetActivePgConfig() (string, error) {
	pgConfig, err := exec.LookPath("pg_config")
	if err != nil {
		return "", fmt.Errorf("pg_config not found in PATH: %v", err)
	}
	absPgConfigPath, err := filepath.Abs(pgConfig)
	if err != nil {
		return "", fmt.Errorf("failed to get absolute path of pg_config: %v", err)
	}
	return absPgConfigPath, nil
}

// DetectPostgres detects all installed PostgreSQL versions on the system
func DetectPostgres() error {
	allPostgres := make(map[int]*PostgresInstall)
	Active = nil
	Postgres = nil
	var searchPath []string

	// Determine the search path based on the OS type
	switch config.OSType {
	case config.DistroEL:
		searchPath = PostgresElSearchPath
	case config.DistroDEB:
		searchPath = PostgresDEBSearchPath
	case config.DistroMAC:
		searchPath = PostgresMACSearchPath
	default:
		return fmt.Errorf("unsupported OS type: %v", config.OSType)
	}

	// Get the active pg_config path
	activePhysicalPath, err := getActivePgConfig()
	if err != nil {
		logrus.Debugf("failed to detect active PostgreSQL: %v", err)
		activePhysicalPath = ""
	} else {
		activePhysicalPath, err = filepath.EvalSymlinks(activePhysicalPath)
		if err != nil {
			logrus.Debugf("failed to resolve symbolic link %s: %v", activePhysicalPath, err)
			activePhysicalPath = ""
		}
	}

	// Iterate over possible PostgreSQL major versions (including retained legacy majors)
	for _, v := range PostgresKnownMajorVersions() {
		// Search for pg_config in the determined paths
		for _, pattern := range searchPath {
			verStr := strconv.Itoa(v)
			pgConfigPath := fmt.Sprintf(pattern, verStr)
			if _, err := os.Stat(pgConfigPath); err != nil {
				continue // not exists
			}

			logrus.Debugf("found pg_config %s", pgConfigPath)
			pi, err := newPostgresInstall(pgConfigPath)
			if err != nil {
				logrus.Debugf("failed to detect PostgreSQL %d at %s: %v", v, pgConfigPath, err)
				continue
			}
			if activePhysicalPath != "" && pi.PgConfigPath == activePhysicalPath {
				logrus.Debugf("found active PostgreSQL %d at %s", pi.MajorVersion, pgConfigPath)
				Active = pi
			} else {
				logrus.Debugf("found PostgreSQL %d at %s", v, pgConfigPath)
			}
			allPostgres[pi.MajorVersion] = pi
		}
	}

	// If active is not found by iteration, try to find it by pg_config path
	if Active == nil && activePhysicalPath != "" {
		Active, err = newPostgresInstall(activePhysicalPath)
		if err != nil {
			logrus.Debugf("failed to detect active PostgreSQL: %v", err)
		}
	}

	Installs = allPostgres
	PathMap = make(map[string]*PostgresInstall)
	for _, pi := range allPostgres {
		PathMap[pi.PgConfigPath] = pi
	}
	Inited = true
	return nil
}

// PostgresInstallSummary print the summary of PostgreSQL installation
func PostgresInstallSummary() {
	if !Inited {
		if err := DetectPostgres(); err != nil {
			logrus.Errorf("failed to detect PostgreSQL: %v", err)
			return
		}
	}
	// print installed PostgreSQL versions using tabwriter
	writer := new(tabwriter.Writer)
	writer.Init(os.Stdout, 0, 8, 2, ' ', 0)

	if len(Installs) > 0 {
		fmt.Fprintln(writer, "Installed:")
		for _, v := range Installs {
			if v == Active {
				fmt.Fprintf(writer, "* %s\t%s\n", v.Version, fmt.Sprintf("%-3d Extensions", len(v.Extensions)))
			}
		}
		for _, v := range Installs {
			if v != Active {
				fmt.Fprintf(writer, "- %s\t%s\n", v.Version, fmt.Sprintf("%-3d Extensions", len(v.Extensions)))
			}
		}
	} else {
		fmt.Fprintln(writer, "No PostgreSQL installation found")
	}

	// print active PostgreSQL detail using tabwriter
	if Active != nil {
		fmt.Fprintln(writer, "\nActive:")
		fmt.Fprintf(writer, "PG Version\t:  %s\n", Active.Version)
		fmt.Fprintf(writer, "Config Path\t:  %s\n", Active.PgConfig)
		fmt.Fprintf(writer, "Binary Path\t:  %s\n", Active.BinPath)
		fmt.Fprintf(writer, "Library Path\t:  %s\n", Active.LibPath)
		fmt.Fprintf(writer, "Extension Path\t:  %s\n", Active.ExtPath)
	} else {
		fmt.Fprintln(writer, "\nNo active PostgreSQL found in PATH:")
		// split the PATH and print each path
		paths := strings.Split(os.Getenv("PATH"), ":")
		for _, path := range paths {
			fmt.Fprintf(writer, "- %s\n", path)
		}
	}

	writer.Flush()
}

func GetPostgres(args ...string) (pi *PostgresInstall, err error) {
	// you can give at most 1 arg, could be a path, or version
	if len(args) == 0 {
		if Active != nil {
			Postgres = Active
			return Active, nil
		} else {
			return nil, fmt.Errorf("no args & no active postgres")
		}
	}
	if len(args) > 1 {
		return nil, fmt.Errorf("too many arguments, only one path/version is allowed")
	}

	arg := args[0]
	if strings.HasSuffix(arg, "pg_config") {
		// read the path and check if it eix
		realPath, err := validatePgConfigPath(arg)
		if err != nil {
			return nil, fmt.Errorf("failed to validate pg_config path %s: %v", arg, err)
		}
		// if it can be found in PathMap, return it
		if pi, ok := PathMap[realPath]; ok {
			Postgres = pi
			return pi, nil
		} else {
			Postgres, err = NewPostgresInstall(realPath)
			if err != nil {
				return nil, fmt.Errorf("failed to detect PostgreSQL from %s: %v", realPath, err)
			}
			return Postgres, nil
		}
	}

	// treat it as a version string
	major, _, err := utils.ParsePostgresVersion(arg)
	if err != nil {
		return nil, fmt.Errorf("failed to parse PostgreSQL version %s: %v", arg, err)
	}
	if pi, ok := Installs[major]; ok {
		Postgres = pi
		return pi, nil
	}
	return nil, fmt.Errorf("postgresql %d not found", major)
}

func validatePgConfigPath(path string) (string, error) {
	if info, err := os.Stat(path); err != nil {
		return "", fmt.Errorf("pg_config %s is not executable: %v", path, err)
	} else if info.Mode()&0111 == 0 {
		return "", fmt.Errorf("pg_config %s is not executable", path)
	}
	realPath, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", fmt.Errorf("failed to resolve symbolic link %s: %v", path, err)
	}
	return realPath, nil
}

// ============================================================================
// PostgreSQL Binary Path Helpers (for pig pg commands)
// ============================================================================

const PgLinkPath = "/usr/pgsql" // symlink created by 'pig ext link'

// PgCtl returns the full path to pg_ctl
func (p *PostgresInstall) PgCtl() string {
	return filepath.Join(p.BinPath, "pg_ctl")
}

// Initdb returns the full path to initdb
func (p *PostgresInstall) Initdb() string {
	return filepath.Join(p.BinPath, "initdb")
}

// Psql returns the full path to psql
func (p *PostgresInstall) Psql() string {
	return filepath.Join(p.BinPath, "psql")
}

// PgControldata returns the full path to pg_controldata
func (p *PostgresInstall) PgControldata() string {
	return filepath.Join(p.BinPath, "pg_controldata")
}

// FindPostgres finds a PostgreSQL installation by version or uses Active/default
// Priority: specified version > Active (in PATH) > /usr/pgsql > latest installed
func FindPostgres(pgVersion int) (*PostgresInstall, error) {
	// Ensure detection has run
	if !Inited {
		if err := DetectPostgres(); err != nil {
			logrus.Debugf("DetectPostgres: %v", err)
		}
	}

	// 1. If version specified, find that exact version
	if pgVersion > 0 {
		if pi, ok := Installs[pgVersion]; ok {
			Postgres = pi
			return pi, nil
		}
		return nil, fmt.Errorf("postgresql %d not installed", pgVersion)
	}

	// 2. Use Active (from PATH)
	if Active != nil {
		Postgres = Active
		return Active, nil
	}

	// 3. Try /usr/pgsql/bin (set by 'pig ext link')
	pgConfigPath := filepath.Join(PgLinkPath, "bin", "pg_config")
	if _, err := os.Stat(pgConfigPath); err == nil {
		if pi, err := NewPostgresInstall(pgConfigPath); err == nil {
			logrus.Debugf("found PostgreSQL at %s", PgLinkPath)
			Postgres = pi
			return pi, nil
		}
	}

	// 4. Use the latest installed version (stable majors take precedence over beta)
	if latest := latestInstall(Installs); latest != nil {
		Postgres = latest
		return latest, nil
	}

	return nil, fmt.Errorf("no PostgreSQL installation found")
}

// latestInstall picks the default installation from a detected install map:
// the highest major within the stable active window wins, so an explicitly
// installed beta major never becomes the implicit default unless it is the only
// installation on the host.
func latestInstall(installs map[int]*PostgresInstall) *PostgresInstall {
	var latest, latestActive *PostgresInstall
	for _, pi := range installs {
		if pi == nil {
			continue
		}
		if latest == nil || pi.MajorVersion > latest.MajorVersion {
			latest = pi
		}
		if IsActivePGMajor(pi.MajorVersion) && (latestActive == nil || pi.MajorVersion > latestActive.MajorVersion) {
			latestActive = pi
		}
	}
	if latestActive != nil {
		return latestActive
	}
	return latest
}
