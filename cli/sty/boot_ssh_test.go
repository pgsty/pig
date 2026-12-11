package sty

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func setupLocalSSHTest(t *testing.T) localSSHUser {
	t.Helper()
	origUser, origProbe := bootSSHUser, bootSSHProbe
	origGenerate, origDerive := bootSSHGenerate, bootSSHDerive
	t.Cleanup(func() {
		bootSSHUser, bootSSHProbe = origUser, origProbe
		bootSSHGenerate, bootSSHDerive = origGenerate, origDerive
	})
	identity := localSSHUser{Name: "admin", Home: t.TempDir(), UID: os.Getuid(), GID: os.Getgid()}
	bootSSHUser = func() (localSSHUser, error) { return identity, nil }
	return identity
}

func TestEnsureLocalSSHAuthorizesExistingKey(t *testing.T) {
	identity := setupLocalSSHTest(t)
	sshDir := filepath.Join(identity.Home, ".ssh")
	if err := os.MkdirAll(sshDir, 0o700); err != nil {
		t.Fatal(err)
	}
	privateKey := filepath.Join(sshDir, "id_ed25519")
	publicKey := "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIFixture admin@test\n"
	if err := os.WriteFile(privateKey, []byte("private fixture"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(privateKey+".pub", []byte(publicKey), 0o644); err != nil {
		t.Fatal(err)
	}
	probes := 0
	bootSSHProbe = func(_ context.Context, user localSSHUser, keys []string) error {
		probes++
		if user != identity {
			t.Fatalf("SSH user = %+v", user)
		}
		if probes == 1 {
			return errors.New("not authorized")
		}
		if len(keys) != 1 || keys[0] != privateKey {
			t.Fatalf("repair probe keys = %v", keys)
		}
		return nil
	}
	bootSSHGenerate = func(context.Context, string) error {
		t.Fatal("existing key should not be replaced")
		return nil
	}
	bootSSHDerive = func(_ context.Context, path string) (string, error) {
		if path != privateKey {
			t.Fatalf("checking unexpected private key %q", path)
		}
		return "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIFixture", nil
	}

	status, err := ensureLocalSSH(context.Background())
	if err != nil || status != "repaired" {
		t.Fatalf("SSH repair = %q, %v", status, err)
	}
	authorized, err := os.ReadFile(filepath.Join(sshDir, "authorized_keys"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(authorized), "AAAAC3NzaC1lZDI1NTE5AAAAIFixture") != 1 {
		t.Fatalf("authorized_keys = %q", authorized)
	}
	if info, err := os.Stat(privateKey); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("existing private key mode = %v, %v", info, err)
	}
}

func TestEnsureLocalSSHGeneratesKeyWhenMissing(t *testing.T) {
	if _, err := exec.LookPath("ssh-keygen"); err != nil {
		t.Skip("ssh-keygen is not installed")
	}
	identity := setupLocalSSHTest(t)
	probes := 0
	bootSSHProbe = func(_ context.Context, _ localSSHUser, keys []string) error {
		probes++
		if probes == 1 {
			return errors.New("no key")
		}
		if len(keys) != 1 || filepath.Base(keys[0]) != "id_ecdsa" {
			t.Fatalf("generated repair key = %v", keys)
		}
		return nil
	}
	bootSSHDerive = func(context.Context, string) (string, error) {
		t.Fatal("generated key already has a public key")
		return "", nil
	}

	status, err := ensureLocalSSH(context.Background())
	if err != nil || status != "repaired" {
		t.Fatalf("SSH repair = %q, %v", status, err)
	}
	authorized, err := os.ReadFile(filepath.Join(identity.Home, ".ssh", "authorized_keys"))
	if err != nil || !strings.HasPrefix(string(authorized), "ecdsa-sha2-nistp384 ") {
		t.Fatalf("expected an authorized P-384 key, read error: %v", err)
	}
	privateKey := filepath.Join(identity.Home, ".ssh", "id_ecdsa")
	derived, err := deriveLocalSSHPublicKey(context.Background(), privateKey)
	if err != nil || localSSHKeyID(derived) != localSSHKeyID(string(authorized)) {
		t.Fatalf("generated private key does not match authorized_keys: %v", err)
	}
	if status, err := ensureLocalSSH(context.Background()); err != nil || status != "ok" {
		t.Fatalf("second SSH check = %q, %v", status, err)
	}
}

func TestPrepareLocalSSHKeyReusesUsablePairs(t *testing.T) {
	keygen, err := exec.LookPath("ssh-keygen")
	if err != nil {
		t.Skip("ssh-keygen is not installed")
	}
	identity := setupLocalSSHTest(t)
	dir := identity.Home
	ecdsa := filepath.Join(dir, "id_ecdsa")
	ed25519 := filepath.Join(dir, "id_ed25519")
	rsa := filepath.Join(dir, "id_rsa")
	runKeygen := func(args ...string) {
		t.Helper()
		if err := exec.Command(keygen, args...).Run(); err != nil {
			t.Fatal(err)
		}
	}
	runKeygen("-q", "-t", "ecdsa", "-b", "256", "-N", "", "-f", ecdsa)
	runKeygen("-q", "-t", "ed25519", "-N", "", "-f", ed25519)
	runKeygen("-q", "-t", "rsa", "-b", "2048", "-N", "", "-f", rsa)

	checkSelection := func(want string) {
		t.Helper()
		path, _, err := prepareLocalSSHKey(context.Background(), dir, localSSHPrivateKeys(dir))
		if err != nil || path != want {
			t.Fatalf("selected key = %q, %v; want %q", path, err, want)
		}
	}
	checkSelection(ecdsa)
	runKeygen("-q", "-p", "-P", "", "-N", "test-only", "-f", ecdsa)
	checkSelection(ed25519)

	// A complete RSA pair takes precedence over recreating a missing .pub.
	original, err := os.ReadFile(ed25519 + ".pub")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(ed25519 + ".pub"); err != nil {
		t.Fatal(err)
	}
	checkSelection(rsa)
	if err := os.WriteFile(rsa+".pub", original, 0o644); err != nil {
		t.Fatal(err)
	}
	checkSelection(ed25519)
	restored, err := os.ReadFile(ed25519 + ".pub")
	if err != nil || localSSHKeyID(string(restored)) != localSSHKeyID(string(original)) {
		t.Fatalf("failed to recover the Ed25519 public key: %v", err)
	}
}

func TestEnsureLocalSSHPreservesOccupiedGenerationPaths(t *testing.T) {
	for _, name := range []string{"id_ecdsa", "id_ecdsa.pub"} {
		t.Run(name, func(t *testing.T) {
			identity := setupLocalSSHTest(t)
			dir := filepath.Join(identity.Home, ".ssh")
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, name)
			if err := os.WriteFile(path, []byte("existing file"), 0o600); err != nil {
				t.Fatal(err)
			}
			bootSSHProbe = func(context.Context, localSSHUser, []string) error {
				return errors.New("localhost SSH unavailable")
			}
			status, err := ensureLocalSSH(context.Background())
			if status != "warning" || err == nil {
				t.Fatalf("occupied key path = %q, %v", status, err)
			}
			content, err := os.ReadFile(path)
			if err != nil || string(content) != "existing file" {
				t.Fatalf("existing file changed, read error: %v", err)
			}
			entries, err := os.ReadDir(dir)
			if err != nil || len(entries) != 1 {
				t.Fatalf("unexpected SSH files: %v, %v", entries, err)
			}
		})
	}
}

func TestLocalSSHWorkerRequiresCallingUser(t *testing.T) {
	if os.Geteuid() != 0 {
		identity := setupLocalSSHTest(t)
		identity.UID = 0
		bootSSHUser = func() (localSSHUser, error) { return identity, nil }
		bootSSHProbe = func(context.Context, localSSHUser, []string) error {
			t.Fatal("worker accessed another user's SSH files")
			return nil
		}
	}
	if status, err := RunBootstrapSSHWorker(context.Background()); status != "warning" || err == nil {
		t.Fatalf("mismatched or privileged worker = %q, %v", status, err)
	}
}

func TestAuthorizeLocalSSHKeyIsIdempotent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "authorized_keys")
	if err := os.WriteFile(path, []byte("# previous entries"), 0o400); err != nil {
		t.Fatal(err)
	}
	key := []byte("ssh-ed25519 AAAAC3Fixture comment\n")
	if err := authorizeLocalSSHKey(path, key); err != nil {
		t.Fatal(err)
	}
	if err := authorizeLocalSSHKey(path, key); err != nil {
		t.Fatal(err)
	}
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != "# previous entries\n"+string(key) {
		t.Fatalf("unexpected authorized_keys: %q", content)
	}
}

func TestAuthorizeLocalSSHKeyHonorsExistingRestrictions(t *testing.T) {
	const key = "ssh-ed25519 AAAAC3Fixture"
	for _, line := range []string{
		"restrict\tssh-ed25519  AAAAC3Fixture old-comment",
		`command="echo \"limited access\"",restrict ` + key,
		"# " + key + " disabled",
	} {
		path := filepath.Join(t.TempDir(), "authorized_keys")
		if err := os.WriteFile(path, []byte(line), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := authorizeLocalSSHKey(path, []byte(key+" new-comment")); err != nil {
			t.Fatal(err)
		}
		after, err := os.ReadFile(path)
		if err != nil || string(after) != line {
			t.Fatalf("existing authorization was changed: %v", err)
		}
	}
}

func TestLocalSSHRejectsSpecialAuthorizationFiles(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	if err := os.WriteFile(target, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	fifo := filepath.Join(dir, "fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{link, fifo} {
		if err := authorizeLocalSSHKey(path, []byte("ssh-ed25519 AAAAC3Fixture")); err == nil {
			t.Fatalf("accepted a special authorized_keys file: %s", path)
		}
	}
	if after, err := os.ReadFile(target); err != nil || string(after) != "keep" {
		t.Fatalf("authorization modified the link target: %v", err)
	}
}

func TestEnsureLocalSSHConcurrentRepair(t *testing.T) {
	identity := setupLocalSSHTest(t)
	dir := filepath.Join(identity.Home, ".ssh")
	started, resume := make(chan struct{}), make(chan struct{})
	bootSSHProbe = func(_ context.Context, _ localSSHUser, _ []string) error {
		_, err := os.Stat(filepath.Join(dir, "authorized_keys"))
		return err
	}
	bootSSHGenerate = func(_ context.Context, path string) error {
		close(started)
		<-resume
		if err := os.WriteFile(path, []byte("test key"), 0o600); err != nil {
			return err
		}
		return os.WriteFile(path+".pub", []byte("ecdsa-sha2-nistp384 fixture\n"), 0o644)
	}
	result := make(chan string, 1)
	go func() {
		status, _ := ensureLocalSSH(context.Background())
		result <- status
	}()
	select {
	case <-started:
	case status := <-result:
		t.Fatalf("first repair returned %q before generating a key", status)
	}
	concurrent, err := ensureLocalSSH(context.Background())
	close(resume)
	if first := <-result; first != "repaired" || concurrent != "warning" || !errors.Is(err, syscall.EWOULDBLOCK) {
		t.Fatalf("first = %q, concurrent = %q, %v", first, concurrent, err)
	}
	if retry, err := ensureLocalSSH(context.Background()); retry != "ok" || err != nil {
		t.Fatalf("subsequent SSH check = %q, %v", retry, err)
	}
	if data, err := os.ReadFile(filepath.Join(dir, "authorized_keys")); err != nil || string(data) != "ecdsa-sha2-nistp384 fixture\n" {
		t.Fatalf("unexpected authorization after concurrent repair: %v", err)
	}
}
