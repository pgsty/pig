package postgres

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"pig/internal/utils"
)

// initdb --show parses its options but exits before the server checks GUCs or
// initdb inspects an external WAL directory. Check these before removing PGDATA.
func checkInitReplacementInputs(binDir, dbsu string, args []string) error {
	var settings []string
	var walDir, passwordFile *string
	for len(args) > 0 && args[0] != "--" {
		name, value, attached := initDBValueOption(args[0])
		args = args[1:]
		if name == "" {
			continue
		}
		if !attached {
			if len(args) == 0 {
				return errors.New("initdb option requires a value")
			}
			value, args = args[0], args[1:]
		}
		switch name {
		case "-c", "--set":
			settings = append(settings, "-c", value)
		case "-X", "--waldir":
			walDir = &value
		case "--pwfile":
			passwordFile = &value
		}
	}
	if len(settings) > 0 {
		// -C only queries a setting. Avoid reading the old cluster configuration
		// and keep both native streams private, since a GUC may carry a secret.
		probe := append([]string{filepath.Join(binDir, "postgres"), "-D", binDir}, settings...)
		probe = append(probe, "-c", "config_file="+os.DevNull, "-C", "port")
		if err := utils.DBSUCommandQuiet(dbsu, probe); err != nil {
			return fmt.Errorf("postgres could not validate initdb server settings: %w", err)
		}
	}
	if passwordFile != nil {
		const readable = `[ -f "$1" ] && [ -r "$1" ] && [ -s "$1" ]`
		if err := utils.DBSUCommandQuiet(dbsu, []string{"sh", "-c", readable, "sh", *passwordFile}); err != nil {
			return errors.New("initdb password file must be a readable, nonempty regular file")
		}
	}
	if walDir != nil {
		return checkExternalWALDir(dbsu, *walDir)
	}
	return nil
}

func checkExternalWALDir(dbsu, dir string) error {
	if !filepath.IsAbs(dir) {
		return errors.New("initdb requires an absolute external WAL directory")
	}
	// initdb can create missing parents. Check permissions as the actual
	// database user, and reject dangling symlinks and non-directory parents.
	const canCreate = `p=$1
while [ ! -e "$p" ] && [ ! -L "$p" ]; do
  p=$(dirname "$p") || exit 1
done
[ -d "$p" ] && [ -w "$p" ] && [ -x "$p" ]`
	if err := utils.DBSUCommandQuiet(dbsu, []string{"sh", "-c", canCreate, "sh", dir}); err != nil {
		return errors.New("external WAL directory must be writable and accessible to the database user")
	}
	exists, err := testPathAsDBSU(dbsu, "-d", dir)
	if err != nil {
		return errors.New("cannot inspect the external WAL directory")
	}
	if exists {
		// find normally examines the symlink itself, so explicitly visit its target.
		empty, err := utils.IsDirEmptyAsDBSU(dbsu, dir+"/.")
		if err != nil || !empty {
			return errors.New("external WAL directory must be accessible and empty")
		}
	}
	return nil
}

// Native initdb diagnostics can contain option values. Expose only a known
// reason and the exit status, and never print the captured bytes.
func runPrivateInitDB(dbsu string, args []string, stdin io.Reader) error {
	cmd, err := utils.BuildDBSUCommand(dbsu, args)
	if err != nil {
		return err
	}
	tail := utils.NewTailBuffer(4096)
	cmd.Stderr, cmd.Stdin = tail, stdin
	if err := cmd.Run(); err != nil {
		msg := strings.ToLower(tail.String())
		switch {
		case strings.Contains(msg, "role names cannot begin with"):
			return fmt.Errorf("initdb superuser name uses a reserved prefix: %w", err)
		case strings.Contains(msg, "wal-segsize"):
			return fmt.Errorf("initdb WAL segment size was rejected: %w", err)
		case utils.IsPermissionError(err, msg):
			return fmt.Errorf("initdb permission denied: %w", err)
		case strings.Contains(msg, "no space left on device"):
			return fmt.Errorf("insufficient space for initdb: %w", err)
		default:
			return err
		}
	}
	return nil
}

// The preceding native --show has checked the syntax. Consume arguments to
// other options too, so a username or password-file path beginning -c or -X
// cannot be interpreted as a setting.
func initDBValueOption(arg string) (name, value string, attached bool) {
	if strings.HasPrefix(arg, "--") {
		key, value, attached := strings.Cut(arg, "=")
		for _, option := range []string{"--auth", "--auth-host", "--auth-local", "--encoding", "--locale", "--locale-provider", "--icu-locale", "--icu-rules", "--builtin-locale", "--pwfile", "--set", "--sync-method", "--text-search-config", "--username", "--waldir", "--wal-segsize"} {
			if strings.HasPrefix(option, key) {
				return option, value, attached
			}
		}
	} else if strings.HasPrefix(arg, "-") {
		if i := strings.IndexAny(arg, "AcELTUX"); i >= 1 {
			return "-" + arg[i:i+1], arg[i+1:], i+1 < len(arg)
		}
	}
	return "", "", false
}
