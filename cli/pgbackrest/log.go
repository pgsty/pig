package pgbackrest

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"pig/internal/utils"
)

var (
	logReadDir           = os.ReadDir
	logDBSUCommandStdout = utils.DBSUCommandStdout
	logRequireRegular    = utils.RequireRegularFileAsDBSU
)

// ResolveLogDir returns the pgBackRest log directory. If requireConfig is true,
// config read errors are returned instead of silently falling back to defaults.
func ResolveLogDir(configPath, dbsu string, requireConfig bool) (string, error) {
	logDir, err := getLogPathFromConfig(configPath, dbsu)
	if err != nil {
		if requireConfig {
			return "", fmt.Errorf("cannot read pgBackRest config: %w", err)
		}
		return DefaultLogDir, nil
	}
	if logDir != "" {
		return filepath.Abs(logDir)
	}
	return DefaultLogDir, nil
}

func getLogPathFromConfig(configPath, dbsu string) (string, error) {
	if configPath == "" {
		configPath = DefaultConfigPath
	}
	content, err := readConfigFile(configPath, dbsu)
	if err != nil {
		return "", err
	}
	for _, raw := range strings.Split(content, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok || strings.TrimSpace(key) != "log-path" {
			continue
		}
		value = strings.TrimSpace(value)
		value = strings.Trim(value, `"'`)
		if value != "" {
			return value, nil
		}
	}
	return "", nil
}

func logDirForCommand(configPath, dbsu string) (string, error) {
	return ResolveLogDir(configPath, dbsu, configPath != "")
}

func resolveRequestedLogFile(logDir string, file string) (string, error) {
	logPath, err := utils.ResolveLogFilePath(logDir, file)
	if err != nil {
		return "", err
	}
	if !strings.HasSuffix(file, ".log") {
		return "", fmt.Errorf("invalid log file: %s (must end with .log)", file)
	}
	return logPath, nil
}

// LogList lists pgbackrest log files in the log directory.
func LogList(configPath, dbsu string) error {
	logDir, err := logDirForCommand(configPath, dbsu)
	if err != nil {
		return err
	}

	files, err := getLogFiles(logDir, dbsu)
	if err != nil {
		return err
	}

	if len(files) == 0 {
		fmt.Fprintf(os.Stderr, "No log files found in %s\n", logDir)
		return nil
	}

	fmt.Fprintf(os.Stderr, "Log files in %s:\n\n", logDir)
	for _, f := range files {
		fmt.Println(f)
	}

	return nil
}

func logDirHooks() utils.LogDirHooks {
	return utils.LogDirHooks{
		ReadDir:        logReadDir,
		DBSUStdout:     logDBSUCommandStdout,
		RequireRegular: logRequireRegular,
	}
}

// getLogFiles returns sorted list of .log files in the directory
// Files are sorted by modification time in reverse order (newest first).
// Uses DBSU privilege escalation if needed.
func getLogFiles(logDir, dbsu string) ([]string, error) {
	return utils.ListRegularLogFiles(logDir, ".log", dbsu, logDirHooks())
}

func resolveLogTarget(configPath, dbsu, filename string, n int) (logPath, resolvedDBSU string, err error) {
	if n <= 0 {
		return "", "", fmt.Errorf("lines must be positive")
	}
	logDir, err := logDirForCommand(configPath, dbsu)
	if err != nil {
		return "", "", err
	}
	resolvedDBSU = utils.GetDBSU(dbsu)

	if filename != "" {
		logPath, err = resolveRequestedLogFile(logDir, filename)
		if err != nil {
			return "", "", err
		}
	} else {
		latestLog, err := findLatestLog(logDir, resolvedDBSU)
		if err != nil {
			return "", "", err
		}
		logPath = filepath.Join(logDir, latestLog)
	}
	if within, err := utils.IsPathWithin(logDir, logPath); err != nil || !within {
		return "", "", fmt.Errorf("invalid log file path")
	}
	if err := logRequireRegular(logPath, resolvedDBSU); err != nil {
		return "", "", fmt.Errorf("invalid pgBackRest log file: %w", err)
	}
	return logPath, resolvedDBSU, nil
}

// LogTail shows real-time log output using tail -f.
func LogTail(configPath, dbsu string, filename string, n int) error {
	logPath, resolvedDBSU, err := resolveLogTarget(configPath, dbsu, filename, n)
	if err != nil {
		return err
	}

	fmt.Fprintf(os.Stderr, "Tailing: %s\n\n", logPath)
	return utils.DBSUCommand(resolvedDBSU, []string{"tail", "-f", "-n", fmt.Sprintf("%d", n), logPath})
}

// LogCat displays log file contents.
// If filename is empty, shows the latest log file.
// If n > 0, shows only the last n lines.
func LogCat(configPath, dbsu string, filename string, n int) error {
	logPath, resolvedDBSU, err := resolveLogTarget(configPath, dbsu, filename, n)
	if err != nil {
		return err
	}

	return utils.DBSUCommand(resolvedDBSU, []string{"tail", "-n", fmt.Sprintf("%d", n), logPath})
}

// LogShowJSONL outputs pgBackRest log lines as JSONL.
func LogShowJSONL(configPath, dbsu string, filename string, n int) error {
	logPath, resolvedDBSU, err := resolveLogTarget(configPath, dbsu, filename, n)
	if err != nil {
		return err
	}

	output, err := logDBSUCommandStdout(resolvedDBSU, []string{"tail", "-n", fmt.Sprintf("%d", n), logPath})
	if err != nil {
		return err
	}
	return utils.PrintLogMessagesJSONL("pgbackrest", output)
}

// findLatestLog finds the most recent log file by name
func findLatestLog(logDir, dbsu string) (string, error) {
	name, err := utils.FindLatestRegularLogFile(logDir, ".log", dbsu, logDirHooks())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("no log files found in %s", logDir)
		}
		return "", err
	}
	return name, nil
}
