package sty

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/user"
	"pig/internal/config"
	"pig/internal/output"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
)

func resolvePrimaryIPs(opts ConfigureOptions, mode string, beforePrompt func()) ([]string, []string, error) {
	var warnings []string
	style := configureTextStyle{color: output.IsColorEnabled()}
	if opts.Skip && strings.TrimSpace(opts.PrimaryIP) != "" {
		return nil, warnings, errors.New("--skip and --ip are mutually exclusive")
	}
	if strings.HasPrefix(mode, "build/") {
		warnings = append(warnings, "primary_ip replacement skipped for build/* templates")
		return []string{defaultPrimaryIP}, warnings, nil
	}
	if opts.Skip {
		return []string{defaultPrimaryIP}, warnings, nil
	}

	if strings.TrimSpace(opts.PrimaryIP) != "" {
		primaryIPs, err := parsePrimaryIPs(opts.PrimaryIP)
		if err != nil {
			return nil, warnings, err
		}
		return primaryIPs, warnings, nil
	}

	if goosFn() == "darwin" {
		warnings = append(warnings, "macOS detected, fallback to placeholder primary_ip")
		return []string{defaultPrimaryIP}, warnings, nil
	}

	candidates := localIPv4CandidatesFn()
	switch len(candidates) {
	case 0:
		warnings = append(warnings, "failed to probe local IPv4, fallback to placeholder primary_ip")
		return []string{defaultPrimaryIP}, warnings, nil
	case 1:
		return []string{candidates[0].IP}, warnings, nil
	}

	structured := config.IsStructuredOutput()
	for _, candidate := range candidates {
		if candidate.IP != defaultPrimaryIP {
			continue
		}
		if !structured {
			if beforePrompt != nil {
				beforePrompt()
			}
			printLocalIPv4Candidates(errWriter, candidates, style)
			fmt.Fprintln(errWriter, style.ok(formatConfigureKV("primary_ip", defaultPrimaryIP+" (from demo)")))
		}
		return []string{defaultPrimaryIP}, warnings, nil
	}

	nonInteractive := opts.NonInteractive || structured || strings.TrimSpace(os.Getenv("PIG_NON_INTERACTIVE")) != ""
	if nonInteractive {
		if !structured {
			if beforePrompt != nil {
				beforePrompt()
			}
			printLocalIPv4Candidates(errWriter, candidates, style)
		}
		return nil, warnings, fmt.Errorf("multiple IP candidates found, specify --ip in non-interactive mode")
	}

	if beforePrompt != nil {
		beforePrompt()
	}
	printLocalIPv4Candidates(errWriter, candidates, style)

	fmt.Fprint(errWriter, style.inputPrompt(fmt.Sprintf("INPUT primary_ip candidate number [1-%d] or IPv4 address:", len(candidates))))
	var input string
	if _, err := fmt.Fscanln(inReader, &input); err != nil {
		if errors.Is(err, io.EOF) {
			// Piped or closed stdin: report the same actionable guidance as
			// the non-interactive branch instead of a bare EOF read error.
			return nil, warnings, fmt.Errorf("multiple IP candidates found, specify --ip in non-interactive mode")
		}
		return nil, warnings, fmt.Errorf("failed to read primary ip: %w", err)
	}
	selected, err := selectPrimaryIP(input, candidates)
	if err != nil {
		return nil, warnings, err
	}
	return []string{selected}, warnings, nil
}

func parsePrimaryIPs(raw string) ([]string, error) {
	parts := strings.Split(strings.TrimSpace(raw), ",")
	if len(parts) > MaxConfigureIPs {
		return nil, fmt.Errorf("--ip accepts at most %d comma-separated IPv4 addresses", MaxConfigureIPs)
	}
	primaryIPs := make([]string, 0, len(parts))
	seen := make(map[string]struct{}, len(parts))
	for index, part := range parts {
		ip := strings.TrimSpace(part)
		if ip == "" {
			return nil, fmt.Errorf("invalid primary ip at position %d: empty value", index+1)
		}
		parsed := net.ParseIP(ip)
		if parsed == nil || parsed.To4() == nil {
			return nil, fmt.Errorf("invalid primary ip at position %d: %s", index+1, ip)
		}
		normalized := parsed.To4().String()
		if _, exists := seen[normalized]; exists {
			return nil, fmt.Errorf("duplicate primary ip at position %d: %s", index+1, normalized)
		}
		seen[normalized] = struct{}{}
		primaryIPs = append(primaryIPs, normalized)
	}
	return primaryIPs, nil
}

func normalizeConfigureDomain(domain string) (string, error) {
	domain = strings.TrimSpace(domain)
	if domain == "" {
		return DefaultConfigureDomain, nil
	}
	if len(domain) > 253 {
		return "", fmt.Errorf("invalid domain: %s", domain)
	}
	for _, label := range strings.Split(domain, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return "", fmt.Errorf("invalid domain: %s", domain)
		}
		for _, r := range label {
			if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' {
				continue
			}
			return "", fmt.Errorf("invalid domain: %s", domain)
		}
	}
	return domain, nil
}

type localIPv4Candidate struct {
	IP         string
	Interfaces []string
}

func printLocalIPv4Candidates(w io.Writer, candidates []localIPv4Candidate, style configureTextStyle) {
	if w == nil || len(candidates) == 0 {
		return
	}
	fmt.Fprintln(w, style.warn("Multiple IP address candidates found:"))
	width := len(strconv.Itoa(len(candidates)))
	for i, candidate := range candidates {
		index := fmt.Sprintf("%*d", width, i+1)
		ip := fmt.Sprintf("%-15s", candidate.IP)
		fmt.Fprintf(w, "    (%s) %s  %s\n",
			style.paint(configureANSICyan, index),
			style.paint(configureANSIRed, ip),
			style.paint(configureANSIYellow, strings.Join(candidate.Interfaces, ", ")),
		)
	}
}

func selectPrimaryIP(input string, candidates []localIPv4Candidate) (string, error) {
	input = strings.TrimSpace(input)
	if isDecimal(input) {
		selection, err := strconv.Atoi(input)
		if err != nil || selection < 1 || selection > len(candidates) {
			return "", fmt.Errorf("invalid primary ip selection: %s (valid range: 1-%d)", input, len(candidates))
		}
		return candidates[selection-1].IP, nil
	}
	if parsed := net.ParseIP(input); parsed == nil || parsed.To4() == nil {
		return "", fmt.Errorf("invalid primary ip: %s", input)
	} else {
		return parsed.To4().String(), nil
	}
}

func isDecimal(value string) bool {
	if value == "" {
		return false
	}
	for _, r := range value {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func localIPv4Candidates() []localIPv4Candidate {
	interfacesByIP := make(map[string]map[string]struct{})
	ifaces, err := networkInterfacesFn()
	if err != nil {
		return nil
	}
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := interfaceAddrsFn(iface)
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			var ip net.IP
			switch v := addr.(type) {
			case *net.IPNet:
				ip = v.IP
			case *net.IPAddr:
				ip = v.IP
			}
			if ip == nil || ip.IsLoopback() {
				continue
			}
			ip = ip.To4()
			if ip == nil {
				continue
			}
			s := ip.String()
			interfaces, ok := interfacesByIP[s]
			if !ok {
				interfaces = make(map[string]struct{})
				interfacesByIP[s] = interfaces
			}
			interfaces[iface.Name] = struct{}{}
		}
	}

	out := make([]localIPv4Candidate, 0, len(interfacesByIP))
	for ip, interfaceSet := range interfacesByIP {
		interfaces := make([]string, 0, len(interfaceSet))
		for name := range interfaceSet {
			interfaces = append(interfaces, name)
		}
		slices.Sort(interfaces)
		out = append(out, localIPv4Candidate{IP: ip, Interfaces: interfaces})
	}
	slices.SortFunc(out, func(a, b localIPv4Candidate) int {
		return bytes.Compare(net.ParseIP(a.IP).To4(), net.ParseIP(b.IP).To4())
	})
	return out
}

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
	}
	if vendor == "" {
		warnings = append(warnings, "OS vendor unknown, fallback to conf/meta.yml")
	}
	return warnings
}

func checkPackageManagerWarnings() ([]string, error) {
	if goosFn() != "linux" {
		return nil, nil
	}
	switch strings.TrimSpace(config.OSType) {
	case config.DistroDEB:
		if commandExists("apt") || commandExists("apt-get") || commandExists("brew") {
			return nil, nil
		}
		return nil, fmt.Errorf("failed to determine os package manager for deb system")
	case config.DistroEL:
		if commandExists("dnf") || (config.OSMajor == 7 && commandExists("yum")) || commandExists("zypper") || commandExists("brew") {
			return nil, nil
		}
		return nil, fmt.Errorf("failed to determine os package manager for rpm system")
	}

	if commandExists("dpkg") {
		if commandExists("apt") || commandExists("apt-get") || commandExists("brew") {
			return nil, nil
		}
		return nil, fmt.Errorf("failed to determine os package manager for deb system")
	}
	if commandExists("rpm") {
		if commandExists("dnf") || (config.OSMajor == 7 && commandExists("yum")) || commandExists("zypper") || commandExists("brew") {
			return nil, nil
		}
		return nil, fmt.Errorf("failed to determine os package manager for rpm system")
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

func checkLocalSSHWarnings(port string) []string {
	if goosFn() == "darwin" {
		return nil
	}
	if !commandExists("ssh") {
		return []string{"ssh command not found, localhost ssh check skipped"}
	}
	currentUser := effectiveCurrentUser()
	target := "127.0.0.1"
	if currentUser != "" {
		target = fmt.Sprintf("%s@127.0.0.1", currentUser)
	}
	args := []string{"-oBatchMode=yes", "-o", "StrictHostKeyChecking no", "-o", "ConnectTimeout=2"}
	if port = strings.TrimSpace(port); port != "" {
		args = append(args, "-p", port)
	}
	args = append(args, target, "ls")
	if err := runCommandFn(3*time.Second, "ssh", args...); err != nil {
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
		warnings = append(warnings, "ssh command not found, admin ssh/sudo check skipped")
		return warnings
	}
	args := []string{"-oBatchMode=yes", "-o", "StrictHostKeyChecking no", "-o", "ConnectTimeout=2"}
	if port = strings.TrimSpace(port); port != "" {
		args = append(args, "-p", port)
	}
	args = append(args, primaryIP, "sudo", "-n", "ls")
	if err := runCommandFn(4*time.Second, "ssh", args...); err != nil {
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
