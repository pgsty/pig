package sty

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"pig/internal/config"
	"pig/internal/utils"
	"strings"
)

type ReexecOutcome struct {
	Output   []byte
	ExitCode int
	Err      error
	Started  bool
	// ResourceMissing marks failures raised while resolving bootstrap inputs
	// (offline package path or URL) before sudo was attempted, so callers can
	// report them as resource errors rather than privilege errors.
	ResourceMissing bool
}

// ReexecBootstrapAsRoot performs the one privilege transition needed by the
// Go extractor. Existing package/repository helpers still execute ordinary
// dnf/apt and file commands after the child is root.
func ReexecBootstrapAsRoot(args []string, stderr io.Writer) ReexecOutcome {
	return reexecBootstrap(args, stderr, config.IsStructuredOutput(), config.IsStructuredOutput() || os.Getenv("PIG_NON_INTERACTIVE") != "")
}

func reexecBootstrap(args []string, stderr io.Writer, capture, nonInteractive bool) ReexecOutcome {
	if os.Getenv("PIG_NO_SUDO") == "1" || os.Getenv("PIG_NO_SUDO") == "true" {
		return ReexecOutcome{ExitCode: 3, Err: fmt.Errorf("PIG_NO_SUDO forbids sudo")}
	}
	if _, err := exec.LookPath("sudo"); err != nil {
		return ReexecOutcome{ExitCode: 3, Err: fmt.Errorf("sudo is not installed")}
	}
	executable, err := os.Executable()
	if err != nil {
		return ReexecOutcome{ExitCode: 3, Err: err}
	}
	executable, err = filepath.EvalSymlinks(executable)
	if err != nil {
		return ReexecOutcome{ExitCode: 3, Err: err}
	}
	args, err = prepareBootstrapArgs(args)
	if err != nil {
		return ReexecOutcome{ExitCode: 3, Err: err, ResourceMissing: true}
	}
	sudoArgs := []string{"--", executable}
	if nonInteractive {
		sudoArgs = append([]string{"-n"}, sudoArgs...)
	}
	childArgs := append(sudoArgs, args...)
	return runBootstrapChild(exec.Command("sudo", childArgs...), stderr, capture, nonInteractive)
}

func runBootstrapChild(cmd *exec.Cmd, stderr io.Writer, capture, nonInteractive bool) ReexecOutcome {
	var stdout bytes.Buffer
	if capture {
		cmd.Stdout = &stdout
	} else {
		cmd.Stdout = os.Stdout
	}
	if !nonInteractive {
		cmd.Stdin = os.Stdin
	}
	cmd.Stderr = stderr
	err := cmd.Run()
	if err == nil {
		return ReexecOutcome{Output: stdout.Bytes(), Started: true}
	}
	started := cmd.ProcessState != nil
	exitCode := 3
	if exitErr, ok := err.(*exec.ExitError); ok {
		exitCode = exitErr.ExitCode()
	}
	return ReexecOutcome{Output: stdout.Bytes(), ExitCode: exitCode, Err: err, Started: started}
}

func prepareBootstrapArgs(args []string) ([]string, error) {
	result := append([]string(nil), args...)
	if utils.IsRegularFileNoFollow(filepath.Join(bootRepoDir, "repo_complete")) {
		return result, nil
	}
	for i := 0; i < len(result); i++ {
		if result[i] == "-p" || result[i] == "--path" {
			if i+1 >= len(result) {
				return nil, fmt.Errorf("%s requires a value", result[i])
			}
			prepared, err := resolveBootPackage(result[i+1])
			if err != nil {
				return nil, err
			}
			result[i+1] = prepared
			i++
			continue
		}
		if strings.HasPrefix(result[i], "--path=") {
			prepared, err := resolveBootPackage(strings.TrimPrefix(result[i], "--path="))
			if err != nil {
				return nil, err
			}
			result[i] = "--path=" + prepared
			continue
		}
		prefix, value, compact := compactBootstrapPathArg(result[i])
		if !compact {
			continue
		}
		if value == "" && !strings.HasSuffix(prefix, "=") {
			if i+1 >= len(result) {
				return nil, fmt.Errorf("%s requires a value", prefix)
			}
			prepared, err := resolveBootPackage(result[i+1])
			if err != nil {
				return nil, err
			}
			result[i+1] = prepared
			i++
			continue
		}
		prepared, err := resolveBootPackage(value)
		if err != nil {
			return nil, err
		}
		result[i] = prefix + prepared
	}
	return result, nil
}

// compactBootstrapPathArg recognizes pflag's compact shorthand forms such as
// -pFILE, -p=FILE, and grouped boolean shorthands like -mkpFILE.
func compactBootstrapPathArg(arg string) (prefix, value string, ok bool) {
	if len(arg) < 2 || arg[0] != '-' || strings.HasPrefix(arg, "--") {
		return "", "", false
	}
	body := arg[1:]
	for i := 0; i < len(body); i++ {
		switch body[i] {
		case 'm', 'k':
			continue
		case 'p':
			prefix = "-" + body[:i+1]
			value = body[i+1:]
			if strings.HasPrefix(value, "=") {
				prefix += "="
				value = strings.TrimPrefix(value, "=")
			}
			return prefix, value, true
		default:
			return "", "", false
		}
	}
	return "", "", false
}
