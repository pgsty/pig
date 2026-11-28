package sty

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"runtime"
	"strings"
	"time"

	"pig/internal/config"
)

func runPreflightChecks(opts ConfigureOptions, mode, primaryIP string) ([]string, error) {
	if opts.DisablePreflight {
		return nil, nil
	}
	warnings := make([]string, 0, 8)
	warnings = append(warnings, checkKernelWarnings()...)
	warnings = append(warnings, checkMachineWarnings()...)
	warnings = append(warnings, checkAutoModeWarnings(opts.Mode)...)

	packageWarnings, err := checkPackageManagerWarnings()
	if err != nil {
		return warnings, err
	}
	warnings = append(warnings, packageWarnings...)
	warnings = append(warnings, checkVendorVersionWarnings()...)
	warnings = append(warnings, checkSudoWarnings(opts.Skip)...)
	warnings = append(warnings, checkLocalSSHWarnings(opts.SSHPort)...)
	warnings = append(warnings, checkAdminWarnings(mode, primaryIP, opts.Skip, opts.SSHPort)...)
	warnings = append(warnings, checkAnsibleWarnings()...)
	return warnings, nil
}

func checkKernelWarnings() []string {
	switch goosFn() {
	case "linux":
		return nil
	case "darwin":
		return []string{"kernel=darwin, this node can be used as admin node only"}
	default:
		return []string{fmt.Sprintf("kernel=%s is not officially supported, Linux is recommended", goosFn())}
	}
}

func checkMachineWarnings() []string {
	switch goarchFn() {
	case "amd64", "arm64":
		return nil
	default:
		return []string{fmt.Sprintf("machine architecture=%s is not officially supported", goarchFn())}
	}
}

func checkAutoModeWarnings(requestedMode string) []string {
	if strings.TrimSpace(requestedMode) != "" || goosFn() != "linux" {
		return nil
	}
	vendor := strings.ToLower(strings.TrimSpace(config.OSVendor))
	version := strings.TrimSpace(config.OSVersion)
	warnings := make([]string, 0, 2)

	switch vendor {
	case "centos":
		if version == "7" {
			warnings = append(warnings, "mode=meta on CentOS 7.9 (EOL 2024-06-30), consider EL9/EL10")
		}
	case "debian":
		if version == "11" {
			warnings = append(warnings, "mode=meta on Debian 11 (EOL 2024-08-14), consider Debian 12/13")
		}
	case "ubuntu":
		if version == "20" {
			warnings = append(warnings, "mode=meta on Ubuntu 20.04 (EOL 2025-04-23), consider Ubuntu 22.04/24.04/26.04")
		}
	case "":
		warnings = append(warnings, "OS vendor unknown, fallback to conf/meta.yml")
	}
	return warnings
}

func hasDebPkgManager() bool {
	return commandExists("apt") || commandExists("apt-get") || commandExists("brew")
}

func hasRpmPkgManager() bool {
	return commandExists("dnf") || (config.OSMajor == 7 && commandExists("yum")) || commandExists("zypper") || commandExists("brew")
}

func checkPackageManagerWarnings() ([]string, error) {
	if goosFn() != "linux" {
		return nil, nil
	}
	switch strings.TrimSpace(config.OSType) {
	case config.DistroDEB:
		if !hasDebPkgManager() {
			return nil, fmt.Errorf("failed to determine os package manager for deb system")
		}
		return nil, nil
	case config.DistroEL:
		if !hasRpmPkgManager() {
			return nil, fmt.Errorf("failed to determine os package manager for rpm system")
		}
		return nil, nil
	}

	if commandExists("dpkg") {
		if !hasDebPkgManager() {
			return nil, fmt.Errorf("failed to determine os package manager for deb system")
		}
		return nil, nil
	}
	if commandExists("rpm") {
		if !hasRpmPkgManager() {
			return nil, fmt.Errorf("failed to determine os package manager for rpm system")
		}
		return nil, nil
	}
	return []string{"failed to determine os package type (dpkg/rpm not found)"}, nil
}

func checkVendorVersionWarnings() []string {
	if goosFn() != "linux" {
		return nil
	}
	if strings.TrimSpace(config.OSVendor) == "" || strings.TrimSpace(config.OSVersionFull) == "" {
		return []string{"os release is unknown, distro-specific defaults may be inaccurate"}
	}
	return nil
}

func checkSudoWarnings(skip bool) []string {
	if goosFn() == "darwin" {
		return nil
	}
	currentUser := effectiveCurrentUser()
	if currentUser == "" {
		currentUser = "current-user"
	}
	if currentUser == "root" {
		return nil
	}
	if !commandExists("sudo") {
		return []string{"sudo command not found, nopasswd sudo check skipped"}
	}
	if err := runCommandFn(2*time.Second, "sudo", "-n", "ls"); err != nil {
		if skip {
			return []string{fmt.Sprintf("sudo=%s may require password", currentUser)}
		}
		return []string{fmt.Sprintf("sudo=%s missing nopasswd, configure sudoers for deployment", currentUser)}
	}
	return nil
}

func buildConfigureSSHArgs(port string, trailing ...string) []string {
	args := []string{"-oBatchMode=yes", "-o", "StrictHostKeyChecking no", "-o", "ConnectTimeout=2"}
	if port != "" {
		args = append(args, "-p", port)
	}
	return append(args, trailing...)
}

func checkLocalSSHWarnings(port string) []string {
	if goosFn() == "darwin" {
		return nil
	}
	if !commandExists("ssh") {
		return []string{"ssh command not found, localhost ssh check skipped"}
	}
	target := "127.0.0.1"
	if currentUser := effectiveCurrentUser(); currentUser != "" {
		target = fmt.Sprintf("%s@127.0.0.1", currentUser)
	}
	port = strings.TrimSpace(port)
	if err := runCommandFn(3*time.Second, "ssh", buildConfigureSSHArgs(port, target, "ls")...); err != nil {
		if port != "" {
			return []string{fmt.Sprintf("ssh localhost check failed on port %s", port)}
		}
		return []string{"ssh localhost check failed"}
	}
	return nil
}

func checkAdminWarnings(mode, primaryIP string, skip bool, port string) []string {
	if goosFn() == "darwin" {
		return nil
	}
	if strings.HasPrefix(mode, "build/") {
		return []string{"admin ssh/sudo check skipped for build/* templates"}
	}
	if skip {
		return []string{"admin ssh/sudo check skipped due to --skip"}
	}
	warnings := make([]string, 0, 2)
	if !commandExists("ssh") {
		return append(warnings, "ssh command not found, admin ssh/sudo check skipped")
	}
	port = strings.TrimSpace(port)
	if err := runCommandFn(4*time.Second, "ssh", buildConfigureSSHArgs(port, primaryIP, "sudo", "-n", "ls")...); err != nil {
		if port != "" {
			warnings = append(warnings, fmt.Sprintf("admin ssh/sudo check failed for %s:%s", primaryIP, port))
		} else {
			warnings = append(warnings, fmt.Sprintf("admin ssh/sudo check failed for %s", primaryIP))
		}
	}
	if effectiveCurrentUser() == "root" {
		warnings = append(warnings, "user=root is not recommended")
	}
	return warnings
}

func checkAnsibleWarnings() []string {
	if commandExists("ansible-playbook") {
		return nil
	}
	return []string{"ansible-playbook not found, consider running `pig sty boot` first"}
}

func commandExists(name string) bool {
	_, err := lookPathFn(name)
	return err == nil
}

func effectiveCurrentUser() string {
	return strings.TrimSpace(currentUserFn())
}

func detectCurrentUser() string {
	if u := strings.TrimSpace(config.CurrentUser); u != "" {
		return u
	}
	if cu, err := user.Current(); err == nil && cu != nil {
		return strings.TrimSpace(cu.Username)
	}
	return strings.TrimSpace(os.Getenv("USER"))
}

func runCommandWithTimeout(timeout time.Duration, name string, args ...string) error {
	if timeout <= 0 {
		timeout = defaultCheckTimeout
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	if err := cmd.Run(); err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return fmt.Errorf("%s timeout", name)
		}
		return err
	}
	return nil
}

func detectedGOOS() string {
	if v := strings.TrimSpace(strings.ToLower(config.GOOS)); v != "" {
		return v
	}
	return runtime.GOOS
}

func detectedGOARCH() string {
	if v := strings.TrimSpace(strings.ToLower(config.OSArch)); v != "" {
		return v
	}
	if v := strings.TrimSpace(strings.ToLower(config.GOARCH)); v != "" {
		return v
	}
	return runtime.GOARCH
}
