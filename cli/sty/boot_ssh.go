package sty

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"pig/internal/utils"
	"strconv"
	"strings"
	"syscall"
	"time"
)

type localSSHUser struct {
	Name string
	Home string
	UID  int
	GID  int
}

const defaultLocalSSHKey = "id_ecdsa"

// BootstrapSSHWorkerCommand runs the SSH finishing step after dropping privileges.
const BootstrapSSHWorkerCommand = "__boot-ssh"

var (
	bootSSHUser     = bootstrapSSHUser
	bootSSHProbe    = probeLocalSSH
	bootSSHGenerate = generateLocalSSHKey
	bootSSHDerive   = deriveLocalSSHPublicKey
)

// ensureLocalSSH mirrors the useful, non-fatal part of the legacy bootstrap:
// use an existing administrator key when possible, otherwise generate one,
// authorize it, and retry localhost. Its caller turns every error into a warning.
func ensureLocalSSH(ctx context.Context) (string, error) {
	identity, err := bootSSHUser()
	if err != nil {
		return "warning", err
	}
	if identity.UID != os.Geteuid() {
		return runLocalSSHAsUser(ctx, identity)
	}
	sshDir := filepath.Join(identity.Home, ".ssh")
	if err := bootSSHProbe(ctx, identity, localSSHPrivateKeys(sshDir)); err == nil {
		return "ok", nil
	}
	if err := ctx.Err(); err != nil {
		return "warning", err
	}
	dir, err := lockLocalSSHDirectory(sshDir)
	if err != nil {
		return "warning", err
	}
	defer dir.Close()
	privateKey, publicKey, err := prepareLocalSSHKey(ctx, sshDir, localSSHPrivateKeys(sshDir))
	if err != nil {
		return "warning", err
	}
	if err := os.Chmod(privateKey+".pub", 0o644); err != nil {
		return "warning", err
	}
	if err := authorizeLocalSSHKey(filepath.Join(sshDir, "authorized_keys"), publicKey); err != nil {
		return "warning", err
	}
	if err := bootSSHProbe(ctx, identity, []string{privateKey}); err != nil {
		return "warning", err
	}
	return "repaired", nil
}

// RunBootstrapSSHWorker is the private child entry point. Only the caller's
// own account may inspect keys, modify file modes or append authorization.
func RunBootstrapSSHWorker(ctx context.Context) (string, error) {
	if os.Geteuid() == 0 {
		return "warning", fmt.Errorf("the SSH worker requires an unprivileged account")
	}
	return ensureLocalSSH(ctx)
}

func runLocalSSHAsUser(ctx context.Context, identity localSSHUser) (string, error) {
	if os.Geteuid() != 0 || identity.UID <= 0 || identity.GID < 0 {
		return "warning", fmt.Errorf("cannot prepare localhost SSH for uid %d", identity.UID)
	}
	executable, err := bootExecutable()
	if err != nil {
		return "warning", err
	}
	cmd := exec.CommandContext(ctx, executable, "sty", BootstrapSSHWorkerCommand)
	cmd.Dir = identity.Home
	cmd.Env = []string{"HOME=" + identity.Home, "USER=" + identity.Name, "LOGNAME=" + identity.Name, "PATH=" + os.Getenv("PATH")}
	if agent := os.Getenv("SSH_AUTH_SOCK"); agent != "" {
		cmd.Env = append(cmd.Env, "SSH_AUTH_SOCK="+agent)
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uint32(identity.UID), Gid: uint32(identity.GID)}}
	stdout, stderr := utils.NewLimitedBuffer(32), utils.NewLimitedBuffer(1024)
	cmd.Stdout, cmd.Stderr = stdout, stderr
	if err := cmd.Run(); err != nil {
		if detail := conciseBootText(stderr.String()); detail != "" {
			return "warning", fmt.Errorf("localhost SSH as %s: %s", identity.Name, detail)
		}
		return "warning", fmt.Errorf("localhost SSH as %s: %w", identity.Name, err)
	}
	switch reply := stdout.String(); reply {
	case "ok\n", "repaired\n":
		return strings.TrimSuffix(reply, "\n"), nil
	default:
		return "warning", fmt.Errorf("unexpected SSH worker result")
	}
}

func bootstrapSSHUser() (localSSHUser, error) {
	var account *user.User
	var err error
	if sudoUID := strings.TrimSpace(os.Getenv("SUDO_UID")); sudoUID != "" && sudoUID != "0" {
		account, err = user.LookupId(sudoUID)
		if err != nil {
			return localSSHUser{}, fmt.Errorf("find sudo caller uid %s: %w", sudoUID, err)
		}
	} else {
		account, err = user.Current()
		if err != nil {
			return localSSHUser{}, fmt.Errorf("find bootstrap user: %w", err)
		}
	}
	uid, err := strconv.Atoi(account.Uid)
	if err != nil {
		return localSSHUser{}, fmt.Errorf("parse bootstrap uid %q: %w", account.Uid, err)
	}
	gid, err := strconv.Atoi(account.Gid)
	if err != nil {
		return localSSHUser{}, fmt.Errorf("parse bootstrap gid %q: %w", account.Gid, err)
	}
	home := filepath.Clean(strings.TrimSpace(account.HomeDir))
	if account.Username == "" || !filepath.IsAbs(home) || home == string(filepath.Separator) {
		return localSSHUser{}, fmt.Errorf("bootstrap user has an invalid name or home directory")
	}
	return localSSHUser{Name: account.Username, Home: home, UID: uid, GID: gid}, nil
}

func localSSHPrivateKeys(sshDir string) []string {
	keys := make([]string, 0, 3)
	for _, name := range []string{defaultLocalSSHKey, "id_ed25519", "id_rsa"} {
		path := filepath.Join(sshDir, name)
		if utils.IsRegularFileNoFollow(path) {
			keys = append(keys, path)
		}
	}
	return keys
}

// Prefer a usable pair. If only a private key survives, recover its public
// half before considering generation. Existing files are never replaced.
func prepareLocalSSHKey(ctx context.Context, sshDir string, keys []string) (string, []byte, error) {
	var missingPubPath string
	var missingPub []byte
	for _, path := range keys {
		stored, err := readLocalSSHPublicKey(path + ".pub")
		missing := os.IsNotExist(err)
		if err != nil && !missing {
			continue
		}
		// OpenSSH rejects a private key with loose permissions. Preserve the
		// existing repair for that case before asking it to read the key.
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		if info.Mode().Perm() != 0o600 && os.Chmod(path, 0o600) != nil {
			continue
		}
		derived, err := bootSSHDerive(ctx, path)
		if err != nil {
			continue
		}
		id := localSSHKeyID(derived)
		if id == "" {
			continue
		}
		if id == localSSHKeyID(string(stored)) {
			return path, stored, nil
		}
		if missing && missingPubPath == "" {
			missingPubPath = path
			missingPub = []byte(derived + "\n")
		}
	}
	if err := ctx.Err(); err != nil {
		return "", nil, err
	}
	if missingPubPath != "" {
		// Publish the complete public key. A failed write must leave the
		// destination absent so the next boot can retry recovery.
		f, err := os.CreateTemp(sshDir, ".pig-ssh-pub-*")
		if err != nil {
			return "", nil, fmt.Errorf("create localhost SSH public key: %w", err)
		}
		defer os.Remove(f.Name())
		_, writeErr := f.Write(missingPub)
		closeErr := f.Close()
		if writeErr != nil {
			return "", nil, fmt.Errorf("write localhost SSH public key: %w", writeErr)
		}
		if closeErr != nil {
			return "", nil, closeErr
		}
		return missingPubPath, missingPub, os.Link(f.Name(), missingPubPath+".pub")
	}
	path := filepath.Join(sshDir, defaultLocalSSHKey)
	if err := bootSSHGenerate(ctx, path); err != nil {
		return "", nil, fmt.Errorf("generate localhost SSH key: %w", err)
	}
	public, err := readLocalSSHPublicKey(path + ".pub")
	return path, public, err
}

func readLocalSSHPublicKey(path string) ([]byte, error) {
	f, err := openLocalSSHFile(path, os.O_RDONLY)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(f)
}

func openLocalSSHFile(path string, flags int) (*os.File, error) {
	f, err := os.OpenFile(path, flags|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0o600)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err == nil && !info.Mode().IsRegular() {
		err = fmt.Errorf("expected a regular SSH file at %s", path)
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// The directory descriptor holds the repair lock until the final probe. A
// busy controller can retry without waiting for another process or sshd.
func lockLocalSSHDirectory(path string) (*os.File, error) {
	if err := os.Mkdir(path, 0o700); err != nil && !os.IsExist(err) {
		return nil, err
	}
	dir, err := os.OpenFile(path, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(dir.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		dir.Close()
		if err == syscall.EWOULDBLOCK {
			return nil, fmt.Errorf("another localhost SSH repair is in progress: %w", err)
		}
		return nil, fmt.Errorf("lock SSH directory for repair: %w", err)
	}
	if err := dir.Chmod(0o700); err != nil {
		dir.Close()
		return nil, err
	}
	return dir, nil
}

func generateLocalSSHKey(ctx context.Context, privateKey string) error {
	for _, path := range []string{privateKey, privateKey + ".pub"} {
		if _, err := os.Lstat(path); err == nil {
			return fmt.Errorf("SSH key path already exists: %s", path)
		} else if !os.IsNotExist(err) {
			return err
		}
	}
	keygen, err := exec.LookPath("ssh-keygen")
	if err != nil {
		return err
	}
	// ssh-keygen may overwrite an orphaned .pub or prompt if another boot
	// creates the private key. Publish each generated file exclusively.
	dir, err := os.MkdirTemp(filepath.Dir(privateKey), ".pig-keygen-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	key := filepath.Join(dir, defaultLocalSSHKey)
	if err := exec.CommandContext(ctx, keygen, "-q", "-t", "ecdsa", "-b", "384", "-N", "", "-f", key).Run(); err != nil {
		return err
	}
	if err := os.Link(key, privateKey); err != nil {
		return err
	}
	return os.Link(key+".pub", privateKey+".pub")
}

func deriveLocalSSHPublicKey(ctx context.Context, privateKey string) (string, error) {
	output, err := exec.CommandContext(ctx, "ssh-keygen", "-y", "-P", "", "-f", privateKey).Output()
	return strings.TrimSpace(string(output)), err
}

func localSSHKeyID(publicKey string) string {
	line := strings.TrimSpace(publicKey)
	fields := strings.Fields(line)
	if len(fields) < 2 || strings.ContainsAny(line, "\r\n") {
		return ""
	}
	return fields[0] + " " + fields[1]
}

func authorizeLocalSSHKey(path string, publicKey []byte) error {
	keyID := localSSHKeyID(string(publicKey))
	if keyID == "" {
		return fmt.Errorf("invalid localhost SSH public key")
	}
	const flags = os.O_RDWR | os.O_CREATE | os.O_APPEND
	f, err := openLocalSSHFile(path, flags)
	if os.IsPermission(err) {
		// An administrator may own a read-only authorized_keys. Repair its
		// mode on the verified file before reopening it for append.
		if existing, readErr := openLocalSSHFile(path, os.O_RDONLY); readErr == nil {
			modeErr := existing.Chmod(0o600)
			existing.Close()
			if modeErr == nil {
				f, err = openLocalSSHFile(path, flags)
			}
		}
	}
	if err != nil {
		return fmt.Errorf("open authorized_keys: %w", err)
	}
	defer f.Close()
	if err := f.Chmod(0o600); err != nil {
		return err
	}
	existing, err := io.ReadAll(f)
	if err != nil {
		return fmt.Errorf("read authorized_keys: %w", err)
	}
	for _, line := range strings.Split(string(existing), "\n") {
		if authorizedLineMatches(line, keyID) {
			return nil
		}
	}
	prefix := ""
	if len(existing) > 0 && existing[len(existing)-1] != '\n' {
		prefix = "\n"
	}
	if _, err := f.WriteString(prefix + strings.TrimSpace(string(publicKey)) + "\n"); err != nil {
		return fmt.Errorf("append authorized_keys: %w", err)
	}
	return f.Sync()
}

func authorizedLineMatches(line, keyID string) bool {
	// A commented-out entry can represent a deliberately disabled identity.
	// Leave it for the administrator if the localhost probe still fails.
	line = strings.TrimLeft(strings.TrimSpace(line), "# \t")
	if localSSHKeyID(line) == keyID {
		return true
	}
	// sshd allows one options field before the key, with quoted spaces and
	// escaped quotes. A restricted entry must never gain an unrestricted twin.
	quoted := false
	for i := 0; i < len(line); i++ {
		switch line[i] {
		case '\\':
			if i+1 < len(line) && line[i+1] == '"' {
				i++
			}
		case '"':
			quoted = !quoted
		case ' ', '\t':
			if !quoted {
				return localSSHKeyID(line[i:]) == keyID
			}
		}
	}
	return false
}

func probeLocalSSH(ctx context.Context, identity localSSHUser, identities []string) error {
	ssh, err := exec.LookPath("ssh")
	if err != nil {
		return err
	}
	probeCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	args := []string{
		"-F", "/dev/null", "-T", "-n",
		"-o", "BatchMode=yes",
		"-o", "PasswordAuthentication=no",
		"-o", "KbdInteractiveAuthentication=no",
		"-o", "NumberOfPasswordPrompts=0",
		"-o", "StrictHostKeyChecking=no",
		"-o", "UserKnownHostsFile=/dev/null",
		"-o", "UpdateHostKeys=no",
		"-o", "ConnectionAttempts=1",
		"-o", "ConnectTimeout=2",
		"-o", "IdentityFile=none",
		"-o", "IdentitiesOnly=yes",
		"-o", "LogLevel=ERROR",
	}
	for _, identity := range identities {
		args = append(args, "-i", identity)
	}
	args = append(args, identity.Name+"@127.0.0.1", "true")
	cmd := exec.CommandContext(probeCtx, ssh, args...)
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("SSH login for %s at 127.0.0.1: %w", identity.Name, err)
	}
	return nil
}
