package install

import (
	"fmt"
	"os"
	"os/exec"
	"pig/cli/ext"
	"pig/internal/config"
	"pig/internal/pgver"
	"pig/internal/utils"
	"slices"
	"strings"

	"github.com/sirupsen/logrus"
)

// ErrInvalidPackageName marks a package operand that could be parsed as a
// native package-manager option or action modifier rather than a package name.
var ErrInvalidPackageName = ext.ErrInvalidPackageName

// ValidatePackageNames rejects operands whose trimmed form starts with '-', and
// on APT/Debian systems also rejects trailing '-' because apt-get install
// interprets <pkg>- as package removal.
func ValidatePackageNames(names []string) error {
	return ext.ValidateInstallPackageNames(names, config.OSType == config.DistroDEB || config.PackageManagerCmd() == "apt-get")
}

// PackageOptions keeps the existing installer as the single place that
// resolves aliases and builds package-manager argv. LocalOnly is used by
// offline bootstrap so enabled network repositories cannot be consulted.
type PackageOptions struct {
	Yes           bool
	NoTranslation bool
	LocalOnly     bool
	APTSourceList string
	Quiet         bool
}

var (
	runPackageInstall        = utils.SudoCommand
	runPackageInstallSummary = func(args []string) error { return utils.SudoCommandSummary(args, 4) }
	runPackageQuery          = func(name string, args ...string) ([]byte, error) {
		cmd := exec.Command(name, args...)
		cmd.Env = append(os.Environ(), "LC_ALL=C")
		return cmd.CombinedOutput()
	}
)

// InstallPackages installs packages using native package manager with alias translation
func InstallPackages(pgVer int, names []string, yes bool, noTranslation bool) error {
	return InstallPackagesWithOptions(pgVer, names, PackageOptions{Yes: yes, NoTranslation: noTranslation})
}

// InstallPackagesWithOptions installs packages with an optional strict local
// repository scope.
func InstallPackagesWithOptions(pgVer int, names []string, opts PackageOptions) error {
	logrus.Debugf("installing packages: pgVer=%d, names=%s, yes=%v, noTranslation=%v", pgVer, strings.Join(names, ", "), opts.Yes, opts.NoTranslation)
	tx, err := prepareInstall(pgVer, names, opts)
	if err != nil {
		return err
	}
	if len(tx.resolved.Packages) == 0 {
		return fmt.Errorf("no packages to be installed")
	}

	run := runPackageInstall
	if opts.Quiet {
		run = runPackageInstallSummary
	}
	if len(tx.refresh) > 0 {
		if err := run(tx.refresh); err != nil {
			return fmt.Errorf("failed to refresh local repository: %w", err)
		}
	}
	if opts.Quiet {
		logrus.Debugf("installing packages quietly: %s", strings.Join(tx.install, " "))
	} else {
		logrus.Infof("installing packages: %s", strings.Join(tx.install, " "))
	}
	if err := run(tx.install); err != nil {
		return err
	}
	if opts.LocalOnly {
		return verifyLocalPackagesAvailable(tx.install[0], tx.resolved.Packages, opts)
	}
	return nil
}

type installTransaction struct {
	resolved *ext.PackageResolveResult
	refresh  []string
	install  []string
}

// prepareInstall resolves the full request and constructs the exact native argv
// used by both execution and plan rendering. It does not run the package manager.
func prepareInstall(pgVer int, names []string, opts PackageOptions) (*installTransaction, error) {
	if len(names) == 0 {
		return nil, fmt.Errorf("no package names provided")
	}
	if err := ValidatePackageNames(names); err != nil {
		return nil, err
	}
	manager := config.PackageManagerCmd()
	if manager == "" {
		if config.OSType == config.DistroMAC {
			return nil, fmt.Errorf("macOS brew installation is not supported yet")
		}
		return nil, fmt.Errorf("unsupported OS type: %s", config.OSType)
	}
	if pgVer == 0 {
		pgVer = pgver.DefaultMajor
	}
	tx := &installTransaction{resolved: ext.ResolveInstallPackages(pgVer, names, opts.NoTranslation)}
	if err := ext.ValidateInstallResolution(tx.resolved, manager == "apt-get" || config.OSType == config.DistroDEB); err != nil {
		return nil, err
	}
	base := []string{manager}
	refresh := "makecache"
	if manager == "apt-get" {
		base = append(base, "-o", "Acquire::Retries=3")
		refresh = "update"
	}
	if opts.LocalOnly {
		base = append(base, opts.localRepositoryArgs(manager)...)
		tx.refresh = append(slices.Clone(base), refresh)
	}
	tx.install = append(base, "install")
	if opts.Yes {
		tx.install = append(tx.install, "-y")
	}
	tx.install = append(tx.install, tx.resolved.Packages...)
	return tx, nil
}

func (opts PackageOptions) localRepositoryArgs(manager string) []string {
	if manager == "apt-get" {
		source := opts.APTSourceList
		if source == "" {
			source = "/etc/apt/sources.list.d/local.list"
		}
		return []string{"-o", "Dir::Etc::sourcelist=" + source, "-o", "Dir::Etc::sourceparts=-"}
	}
	return []string{"--disablerepo=*", "--enablerepo=pigsty-local"}
}

// verifyLocalPackagesAvailable distinguishes an installed package from one the
// selected local repository can actually provide. Bootstrap calls this after
// its transaction so dnf/yum query tooling requested in the same package set is
// available even on a minimal host.
func verifyLocalPackagesAvailable(manager string, packages []string, opts PackageOptions) error {
	if err := ValidatePackageNames(packages); err != nil {
		return err
	}
	if manager != "apt-get" {
		return verifyELLocalPackagesAvailable(manager, packages, opts.localRepositoryArgs(manager))
	}
	args := append(opts.localRepositoryArgs(manager), "madison")
	args = append(args, packages...)
	output, err := runPackageQuery("apt-cache", args...)
	if err != nil {
		detail := strings.TrimSpace(string(output))
		if detail == "" {
			return fmt.Errorf("failed to query local repository packages: %w", err)
		}
		return fmt.Errorf("failed to query local repository packages: %w: %s", err, detail)
	}
	available := make(map[string]bool, len(packages))
	for _, line := range strings.Split(string(output), "\n") {
		line = strings.TrimSpace(line)
		if fields := strings.SplitN(line, "|", 2); len(fields) == 2 {
			available[strings.TrimSpace(fields[0])] = true
		}
	}
	missing := make([]string, 0)
	for _, pkg := range packages {
		if !available[pkg] {
			missing = append(missing, pkg)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("local repository does not provide required packages: %s", strings.Join(missing, ", "))
	}
	return nil
}

func verifyELLocalPackagesAvailable(manager string, packages, repoArgs []string) error {
	missing := make([]string, 0)
	for _, pkg := range packages {
		name := manager
		args := append([]string{"-q"}, repoArgs...)
		args = append(args, "repoquery", "--available", "--whatprovides", pkg, "--qf=%{name}")
		if manager == "yum" {
			name = "repoquery"
			args = []string{"--repoid=pigsty-local", "--whatprovides", pkg, "--qf=%{name}"}
		}
		output, err := runPackageQuery(name, args...)
		if err != nil {
			detail := strings.TrimSpace(string(output))
			if detail == "" {
				return fmt.Errorf("failed to query local repository provider for %s: %w", pkg, err)
			}
			return fmt.Errorf("failed to query local repository provider for %s: %w: %s", pkg, err, detail)
		}
		if strings.TrimSpace(string(output)) == "" {
			missing = append(missing, pkg)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("local repository does not provide required packages: %s", strings.Join(missing, ", "))
	}
	return nil
}
