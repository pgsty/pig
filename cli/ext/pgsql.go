package ext

import (
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"pig/internal/config"
	"pig/internal/output"
	"pig/internal/pgver"
	"slices"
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
	scanErr      error                        // a failed extension scan does not invalidate server metadata
}

var (
	Installs           map[int]*PostgresInstall    // Preferred installation for each major
	PathMap            map[string]*PostgresInstall // real pg_config path to pi map
	Active             *PostgresInstall            // The active PostgreSQL installation (in PATH)
	Postgres           *PostgresInstall            // The designated PostgreSQL installation
	Inited             = false                     // Whether the PostgreSQL installation has been initialized
	getActivePgConfig  = GetActivePgConfig
	newPostgresInstall = NewPostgresInstall
)

var (
	PostgresElSearchPath  = []string{"/usr/pgsql-%s/bin/pg_config", "/usr/mimus-%s/bin/pg_config"}
	PostgresDEBSearchPath = []string{"/usr/lib/postgresql/%s/bin/pg_config", "/usr/mimus-%s/bin/pg_config"}
	PostgresMACSearchPath = []string{"/opt/homebrew/opt/postgresql@%s/bin/pg_config"}
)

// NewPostgresInstall hold the information of a PostgreSQL installation
func NewPostgresInstall(pgConfigPath string) (*PostgresInstall, error) {
	pi := &PostgresInstall{PgConfig: pgConfigPath}
	if err := pi.ScanMeta(); err != nil {
		return nil, fmt.Errorf("failed to detect PostgreSQL from %s: %v", pgConfigPath, err)
	}
	if err := pi.ScanExtensions(); err != nil {
		return pi, fmt.Errorf("failed to scan extensions for %s: %w", pgConfigPath, err)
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
		p.MajorVersion, p.MinorVersion, err = pgver.Parse(p.Version)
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

// Server discovery also needs metadata from installations whose extension
// directories could not be scanned. Keep the scan error for extension commands.
func discoverPostgresInstall(path string) *PostgresInstall {
	pg, err := newPostgresInstall(path)
	if err != nil {
		logrus.Debugf("PostgreSQL discovery at %s: %v", path, err)
		if pg == nil || pg.scanErr == nil {
			return nil
		}
	}
	return pg
}

// DetectPostgres detects all installed PostgreSQL versions on the system
func DetectPostgres() error {
	allPostgres := make(map[int]*PostgresInstall)
	byPath := make(map[string]*PostgresInstall)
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
		Installs, PathMap, Inited = nil, nil, false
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
	for _, v := range pgver.KnownMajors() {
		// Search for pg_config in the determined paths
		for _, pattern := range searchPath {
			verStr := strconv.Itoa(v)
			pgConfigPath := fmt.Sprintf(pattern, verStr)
			if _, err := os.Stat(pgConfigPath); err != nil {
				continue // not exists
			}

			logrus.Debugf("found pg_config %s", pgConfigPath)
			pi := discoverPostgresInstall(pgConfigPath)
			if pi == nil {
				continue
			}
			if activePhysicalPath != "" && pi.PgConfigPath == activePhysicalPath {
				logrus.Debugf("found active PostgreSQL %d at %s", pi.MajorVersion, pgConfigPath)
				Active = pi
			} else {
				logrus.Debugf("found PostgreSQL %d at %s", v, pgConfigPath)
			}
			byPath[pi.PgConfigPath] = pi
			// Prefer the active installation, then the first (PGDG) search path.
			if allPostgres[pi.MajorVersion] == nil || pi == Active {
				allPostgres[pi.MajorVersion] = pi
			}
		}
	}

	// If active is not found by iteration, try to find it by pg_config path
	if Active == nil && activePhysicalPath != "" {
		Active = discoverPostgresInstall(activePhysicalPath)
		if Active != nil && Active.MajorVersion > 0 && filepath.IsAbs(Active.BinPath) {
			byPath[Active.PgConfigPath] = Active
			allPostgres[Active.MajorVersion] = Active
		}
	}

	Installs = allPostgres
	PathMap = byPath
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

	writeInstalledPostgres(writer)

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

func writeInstalledPostgres(writer io.Writer) {
	if len(PathMap) == 0 {
		fmt.Fprintln(writer, "No PostgreSQL installation found")
		return
	}
	fmt.Fprintln(writer, "Installed:")
	printInstall := func(marker string, pi *PostgresInstall) {
		if pi.scanErr != nil {
			fmt.Fprintf(writer, "%s %s\tExtensions unavailable", marker, pi.Version)
		} else {
			fmt.Fprintf(writer, "%s %s\t%-3d Extensions", marker, pi.Version, len(pi.Extensions))
		}
		if len(PathMap) > len(Installs) {
			fmt.Fprintf(writer, "\t%s", pi.PgConfigPath)
		}
		fmt.Fprintln(writer)
	}
	if Active != nil && PathMap[Active.PgConfigPath] == Active {
		printInstall("*", Active)
	}
	for _, path := range slices.Sorted(maps.Keys(PathMap)) {
		if pi := PathMap[path]; pi != Active {
			printInstall("-", pi)
		}
	}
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
	major, _, err := pgver.Parse(arg)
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

var PgLinkPath = "/usr/pgsql" // symlink created by 'pig ext link'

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
		if pgver.IsActive(pi.MajorVersion) && (latestActive == nil || pi.MajorVersion > latestActive.MajorVersion) {
			latestActive = pi
		}
	}
	if latestActive != nil {
		return latestActive
	}
	return latest
}

// ProbeError represents a structured PostgreSQL version/pg_config probe error.
type ProbeError struct {
	Code int
	Err  error
}

func (e *ProbeError) Error() string {
	if e != nil && e.Err != nil {
		return e.Err.Error()
	}
	return "failed to probe PostgreSQL"
}

func (e *ProbeError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

func (e *ProbeError) StatusCode() int {
	if e == nil {
		return 0
	}
	return e.Code
}

// MajorProbeOptions configures PostgreSQL major version probing.
type MajorProbeOptions struct {
	Version        int
	PGConfig       string
	DefaultVersion int
	CodedErrors    bool
	// Updating or removing an existing package must not silently switch majors.
	RequireMatchingMajor bool
}

// ProbePostgresMajorVersion resolves the target PostgreSQL major version from
// explicit flags or the active installation. Package operations that supply
// a default also check linked and installed versions before using it.
func ProbePostgresMajorVersion(opts MajorProbeOptions) (int, error) {
	if opts.Version != 0 && opts.PGConfig != "" {
		err := fmt.Errorf("both pg version and pg_config path are specified, please specify only one")
		if opts.CodedErrors {
			return 0, &ProbeError{Code: output.CodeExtensionInvalidArgs, Err: err}
		}
		return 0, err
	}

	if err := DetectPostgres(); err != nil {
		logrus.Debugf("failed to detect PostgreSQL: %v", err)
	}

	if opts.Version != 0 {
		if _, err := GetPostgres(strconv.Itoa(opts.Version)); err != nil {
			logrus.Debugf("PostgreSQL installation %d not found: %v , but it's ok", opts.Version, err)
		}
		return opts.Version, nil
	}

	if opts.PGConfig != "" {
		if _, err := GetPostgres(opts.PGConfig); err != nil {
			wrapped := fmt.Errorf("failed to get PostgreSQL by pg_config path %s: %w", opts.PGConfig, err)
			if opts.CodedErrors {
				return 0, &ProbeError{Code: output.CodeExtensionPgConfigError, Err: wrapped}
			}
			return 0, wrapped
		}
		return Postgres.MajorVersion, nil
	}

	if Active != nil {
		logrus.Debugf("fallback to active PostgreSQL: %d", Active.MajorVersion)
		Postgres = Active
		return Active.MajorVersion, nil
	}

	if opts.DefaultVersion != 0 {
		// A PGDG installation may exist without pg_config on PATH. Use the
		// same link and installed-major preference as local instance tools.
		if pg, err := FindPostgres(0); err == nil && pg.MajorVersion > 0 {
			return pg.MajorVersion, nil
		}
		logrus.Debugf("no PostgreSQL installation found, fall back to major %d", opts.DefaultVersion)
		return opts.DefaultVersion, nil
	}

	logrus.Debugf("no active PostgreSQL found, but it's ok")
	return 0, nil
}

// ProbePackageVersion resolves the target major and checks kernel package constraints.
func (opts MajorProbeOptions) ProbePackageVersion(names []string) (int, error) {
	if opts.DefaultVersion == 0 {
		opts.DefaultVersion = packageMajor(0, names)
	}
	major, err := ProbePostgresMajorVersion(opts)
	if err != nil {
		return 0, err
	}
	selected := 0
	if opts.Version != 0 || opts.PGConfig != "" {
		selected = major
	} else if capped := implicitPackageMajor(major, names); capped != major {
		if opts.RequireMatchingMajor {
			return 0, fmt.Errorf("detected PostgreSQL %d but the implicit target is %d, specify the target with -v or -p", major, capped)
		}
		major = capped
	}
	for _, name := range names {
		if err := validateKernelPackage(name, major, selected); err != nil {
			return major, err
		}
	}
	return packageMajor(major, names), nil
}
