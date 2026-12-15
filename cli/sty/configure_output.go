package sty

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"pig/internal/config"
	"pig/internal/output"
	"pig/internal/utils"
)

func validateConfigureFlags(opts ConfigureOptions) *output.Result {
	if err := config.CheckProjectPaths(opts.PigstyHome, config.PigstyConfig, opts.OutputFile, opts.Mode, opts.Domain, opts.PGVersion, opts.Region); err != nil {
		return output.Fail(output.CodeStyConfigureInvalidArgs, err.Error())
	}
	if strings.TrimSpace(opts.PigstyHome) == "" {
		return output.Fail(output.CodeStyConfigureInvalidArgs, "pigsty home is required")
	}
	if opts.OutputFile != "" && (strings.TrimSpace(opts.OutputFile) == "" || opts.OutputFile == "=") {
		return output.Fail(output.CodeStyConfigureInvalidArgs, "--output-file requires a filename")
	}
	if opts.SSHPort != "" {
		port, err := strconv.ParseUint(opts.SSHPort, 10, 16)
		if err != nil || port == 0 {
			return output.Fail(output.CodeStyConfigureInvalidArgs, "--port must be between 1 and 65535")
		}
	}
	return nil
}

// Resolve a destination before controller probes or password generation.
// Keep the revision shown to the user across the prompt and validation.
type configureOutput struct {
	path   string
	before os.FileInfo
}

func prepareConfigureOutput(opts ConfigureOptions, source, destination string) (configureOutput, *output.Result) {
	target := configureOutput{path: destination}
	if err := config.CheckProjectPaths(source, destination); err != nil {
		return target, output.Fail(output.CodeStyConfigureInvalidArgs, err.Error())
	}
	same, err := configurePathsSameFile(source, destination)
	if err != nil {
		return target, output.Fail(output.CodeStyConfigureWriteFailed, "could not inspect output path")
	}
	if same {
		return target, output.Fail(output.CodeStyConfigureInvalidArgs, "output file must not overwrite its source template")
	}
	info, err := os.Lstat(destination)
	if errors.Is(err, os.ErrNotExist) {
		return target, nil
	}
	if err != nil || !info.Mode().IsRegular() {
		return target, output.Fail(output.CodeStyConfigureInvalidArgs, "choose a regular output file, not a symlink or directory")
	}
	target.before = info
	if !opts.Force {
		if opts.NonInteractive || opts.ConfirmOverwrite == nil || utils.IsNonInteractive() || !utils.StdinIsTerminal() {
			return target, output.Fail(output.CodeStyConfConfirmationRequired, "output exists. Use -O with a new filename or --force to replace it").WithDetail(destination)
		}
		if err := opts.ConfirmOverwrite("Local edits and credentials in this file will be replaced.", "replacing "+utils.ShellQuoteArg(destination)); err != nil {
			return target, output.Fail(output.CodeStyConfConfirmationRequired, "existing inventory preserved")
		}
	}
	return target, nil
}

// Publish a complete 0600 sibling. A newly created file can never clobber a
// concurrent writer. A confirmed replacement rechecks the selected revision.
func (target configureOutput) publish(body []byte) *output.Result {
	dir := filepath.Dir(target.path)
	failure := func(err error) *output.Result {
		if errors.Is(err, os.ErrExist) {
			return output.Fail(output.CodeStyConfigureConflict, "output changed during configuration. Inspect the file and retry")
		}
		return output.Fail(output.CodeStyConfigureWriteFailed, fmt.Sprintf("cannot write %s. Check directory permissions", target.path))
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		return failure(err)
	}
	f, err := os.CreateTemp(dir, ".pig-conf-*")
	if err != nil {
		return failure(err)
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(body); err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return failure(err)
	}
	if target.before == nil {
		err = os.Link(f.Name(), target.path)
	} else {
		lock, lockErr := utils.LockFileForUpdate(target.path)
		if lockErr != nil {
			return failure(os.ErrExist)
		}
		defer lock.Close()
		current, statErr := os.Lstat(target.path)
		if statErr != nil || !utils.SameFileRevision(target.before, current) {
			return failure(os.ErrExist)
		}
		err = os.Rename(f.Name(), target.path)
	}
	if err != nil {
		return failure(err)
	}
	if err = utils.SyncDirectory(dir); err != nil {
		return output.Fail(output.CodeStyConfigureWriteFailed, "inventory written but directory sync failed. Check the file before retrying")
	}
	return nil
}
