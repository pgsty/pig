package ops

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/xdg-go/scram"
	"golang.org/x/sys/unix"
	terminal "golang.org/x/term"
	"pig/internal/output"
)

// Password is input only. It is never a field of a plan or a receipt.
type Password struct {
	Source, Value    string
	Plaintext, SCRAM bool
	prompt           func() ([]byte, error)
	stdin            io.Reader
}

var envName = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z_0-9]*$`)
var preencoded = regexp.MustCompile(`(?i)^(scram-sha-256\$|md5[0-9a-f]{32}$)`)

func (p Password) validate() *failure {
	if p.Plaintext && p.SCRAM || p.Source == "" && (p.Plaintext || p.SCRAM) {
		return param("choose one storage mode with one password source")
	}
	switch p.Source {
	case "", "prompt", "stdin":
	case "env":
		if !envName.MatchString(p.Value) {
			return param("expected a password environment variable name")
		}
	case "argument", "file":
		if p.Value == "" {
			return param("password option must not be empty")
		}
	default:
		return param("unknown password source")
	}
	return nil
}

func readSecret(in io.Reader) ([]byte, error) {
	b, e := io.ReadAll(io.LimitReader(in, 65539))
	if bytes.HasSuffix(b, []byte("\n")) {
		b = bytes.TrimSuffix(b[:len(b)-1], []byte("\r"))
	}
	return b, e
}

func privateFile(path string) ([]byte, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(fd), "password")
	defer file.Close()
	var st unix.Stat_t
	if unix.Fstat(fd, &st) != nil || st.Mode&unix.S_IFMT != unix.S_IFREG || st.Mode&0077 != 0 || st.Uid != uint32(os.Geteuid()) {
		return nil, os.ErrPermission
	}
	return readSecret(file)
}

func (p Password) read() (string, *failure) {
	var b []byte
	var err error
	switch p.Source {
	case "prompt":
		if p.prompt == nil {
			if !terminal.IsTerminal(int(os.Stdin.Fd())) {
				return "", param("hidden password input requires a terminal")
			}
			p.prompt = func() ([]byte, error) {
				fmt.Fprint(os.Stderr, "Password: ")
				v, e := terminal.ReadPassword(int(os.Stdin.Fd()))
				fmt.Fprintln(os.Stderr)
				return v, e
			}
		}
		b, err = p.prompt()
		if err == nil {
			second, e := p.prompt()
			if e != nil || !bytes.Equal(b, second) {
				return "", param("passwords do not match or input cancelled")
			}
		}
	case "stdin":
		if p.stdin == nil {
			p.stdin = os.Stdin
		}
		b, err = readSecret(p.stdin)
	case "env":
		b = []byte(os.Getenv(p.Value))
	case "file":
		b, err = privateFile(p.Value)
		if err != nil {
			return "", &failure{category: output.CAT_PERM, message: "password file must be a readable private regular file owned by the caller"}
		}
	case "argument":
		b = []byte(p.Value)
	default:
		return "", param("missing password source")
	}
	if err != nil || len(b) == 0 || len(b) > 65536 || !utf8.Valid(b) || bytes.ContainsAny(b, "\r\n\x00") || preencoded.Match(b) {
		return "", param("expected a single non-empty plaintext password, use a reviewed declaration for verifiers")
	}
	if p.Plaintext {
		if strings.Contains(string(b), "{{") || strings.Contains(string(b), "{%") || strings.Contains(string(b), "{#") {
			return "", param("plaintext cannot contain template expressions")
		}
		return string(b), nil
	}

	return verifier(b)
}

func verifier(b []byte) (string, *failure) {
	// PostgreSQL applies SASLprep when possible and otherwise uses the original bytes.
	c, e := scram.SHA256.NewClient("pig", string(b), "")
	if e != nil {
		c, e = scram.SHA256.NewClientUnprepped("pig", string(b), "")
	}
	if e != nil {
		return "", failed("cannot prepare SCRAM password")
	}
	salt := make([]byte, 16)
	if _, e = rand.Read(salt); e != nil {
		return "", failed("cannot generate SCRAM salt")
	}
	cred, e := c.GetStoredCredentialsWithError(scram.KeyFactors{Salt: string(salt), Iters: 4096})
	if e != nil {
		return "", failed("cannot generate SCRAM verifier")
	}
	encode := base64.StdEncoding.EncodeToString
	return fmt.Sprintf("SCRAM-SHA-256$4096:%s$%s:%s", encode(salt), encode(cred.StoredKey), encode(cred.ServerKey)), nil
}
