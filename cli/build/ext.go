// Package build provides functions to build PostgreSQL extensions and packages
package build

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"pig/cli/ext"
	"pig/internal/config"
	"pig/internal/pgver"
	"strconv"
	"strings"
	"time"

	"github.com/sirupsen/logrus"
)

// BuildExtensions processes multiple packages
func BuildExtensions(packages []string, pgVersions string, noDebug bool) error {
	if len(packages) == 0 {
		return fmt.Errorf("no packages specified")
	}
	targets, err := resolveBuildTargets(packages, pgVersions)
	if err != nil {
		return err
	}
	var failed []string
	for _, target := range targets {
		if err := BuildExtension(target, pgVersions, noDebug); err != nil {
			logrus.Errorf("Failed to build %s: %v", target, err)
			failed = append(failed, target)
		}
	}
	if len(failed) > 0 {
		return fmt.Errorf("%d of %d package(s) failed: %s", len(failed), len(targets), strings.Join(failed, ", "))
	}
	return nil
}

// BuildExtension is the main entry point for building a single package
func BuildExtension(pkg string, pgVersions string, noDebug bool) error {
	pkg, err := resolveBuildTarget(pkg, pgVersions)
	if err != nil {
		return err
	}
	extension, err := resolveExtension(pkg)
	if err != nil || shouldUseMakeForKernelPackage(pkg, extension) {
		return BuildMake(resolveMakeBuildTarget(pkg, extension), pgVersions, noDebug)
	}

	// run extension builder for postgres extension
	builder, err := NewExtensionBuilder(pkg)
	if err != nil {
		return err
	}
	builder.NoDebug = noDebug
	if err = builder.UpdateVersion(pgVersions); err != nil {
		return err
	}
	return builder.Build()
}

func shouldUseMakeForKernelPackage(pkg string, extension *ext.Extension) bool {
	if target, _ := ext.OpenHaloTarget(pkg); target != "" {
		return true
	}
	if extension == nil {
		return false
	}
	kernel := normalizeBuildName(extension.GetExtraString("kernel"))
	if kernel == "" {
		return false
	}
	key := normalizeBuildName(pkg)
	if key == kernel {
		return true
	}
	return key == normalizeBuildName(extension.Pkg) && key != normalizeBuildName(extension.Name)
}

func resolveMakeBuildTarget(pkg string, extension *ext.Extension) string {
	if target, _ := ext.OpenHaloTarget(pkg); target != "" {
		return target
	}
	if shouldUseMakeForKernelPackage(pkg, extension) {
		if kernel := strings.TrimSpace(extension.GetExtraString("kernel")); kernel != "" {
			return kernel
		}
	}
	return pkg
}

func normalizeBuildName(pkg string) string {
	return strings.ToLower(strings.TrimSpace(pkg))
}

func splitPGMajorSuffix(pkg string) (string, string, bool) {
	key := strings.TrimSpace(pkg)
	idx := strings.LastIndex(key, "-")
	if idx <= 0 || idx == len(key)-1 {
		return "", "", false
	}
	major := key[idx+1:]
	majorNum, err := strconv.Atoi(major)
	if err != nil || !pgver.IsInstallable(majorNum) {
		return "", "", false
	}
	return key[:idx], major, true
}

// BuildMake builds packages using Makefile
func BuildMake(pkg string, pgVersions string, noDebug bool) error {
	target, err := resolveBuildTarget(strings.TrimSpace(pkg), pgVersions)
	if err != nil {
		return err
	}

	// Print header
	headerWidth := 58
	logrus.Info(strings.Repeat("=", headerWidth))
	logrus.Infof("[BUILD MAKE] make %s", target)
	logrus.Info(strings.Repeat("=", headerWidth))

	// Determine build directory based on OS type
	var makeDir string
	switch config.OSType {
	case "rpm":
		makeDir = filepath.Join(config.HomeDir, "rpmbuild")
	case "deb":
		makeDir = filepath.Join(config.HomeDir, "debbuild")
	default:
		return fmt.Errorf("unsupported OS type for make build: %s", config.OSType)
	}

	// Check if Makefile exists
	makeFile := filepath.Join(makeDir, "Makefile")
	if _, err := os.Stat(makeFile); err != nil {
		return fmt.Errorf("makefile not found at %s", makeFile)
	}

	logrus.Infof("path   : %s", makeFile)
	logrus.Infof("target : %s", target)
	logrus.Info(strings.Repeat("-", headerWidth))

	// Setup logging
	logDir := filepath.Join(config.HomeDir, "ext", "log")
	if err := os.MkdirAll(logDir, 0755); err != nil {
		return fmt.Errorf("failed to create log dir: %w", err)
	}

	logPath := filepath.Join(logDir, target+".log")
	logFile, err := os.Create(logPath)
	if err != nil {
		return fmt.Errorf("failed to create log file: %w", err)
	}
	defer logFile.Close()

	// Write metadata to log
	startTime := time.Now()
	metadata := []string{
		fmt.Sprintf("BUILD: %s", target),
		fmt.Sprintf("TIME : %s", startTime.Format("2006-01-02 15:04:05 -07")),
		fmt.Sprintf("DIR  : %s", makeDir),
		fmt.Sprintf("CMD  : make %s", target),
		strings.Repeat("=", headerWidth),
	}
	for _, line := range metadata {
		fmt.Fprintln(logFile, line)
	}

	// Execute make command
	cmd := exec.Command("make", target)
	cmd.Dir = makeDir
	cmd.Env = buildCommandEnvironment(os.Environ(), config.OSType, noDebug, os.Getenv("PATH"))
	cmd.Stdout = logFile
	cmd.Stderr = logFile

	// Run command
	err = cmd.Run()
	duration := time.Since(startTime)

	// Report result
	if err != nil {
		logrus.Errorf("[MAKE] FAIL %s (%.1fs)", err.Error(), duration.Seconds())
		return fmt.Errorf("make build failed: %w", err)
	}

	logrus.Infof("[MAKE] PASS Build completed successfully (%.1fs)", duration.Seconds())
	return nil
}

// Helper functions (now mostly moved to builder.go)

func resolveExtension(pkg string) (*ext.Extension, error) {
	// Try by name first
	if e, found := ext.Catalog.ExtNameMap[pkg]; found {
		return e, nil
	}
	// Try by package name
	if e, found := ext.Catalog.ExtPkgMap[pkg]; found {
		return e, nil
	}
	return nil, fmt.Errorf("extension not found: %s", pkg)
}
