package sty

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"
)

const deployTailRows = 10

type deployTail []string

func (t *deployTail) push(line string) {
	if len(*t) == deployTailRows {
		copy(*t, (*t)[1:])
		*t = (*t)[:deployTailRows-1]
	}
	*t = append(*t, line)
}

// A transcript is private, unredacted native data. Keep it out of the
// progress pipe, the PIG logger, structured output and the playbook tree.
func newDeployLog() (*os.File, error) {
	dir, err := os.UserHomeDir()
	if err != nil || !filepath.IsAbs(dir) || strings.IndexFunc(dir, unicode.IsControl) >= 0 {
		return nil, fmt.Errorf("no usable home directory")
	}
	for _, part := range []string{".pig", "logs", "deploy"} {
		dir = filepath.Join(dir, part)
		if err := os.Mkdir(dir, 0700); err != nil && !os.IsExist(err) {
			return nil, err
		}
		info, err := os.Lstat(dir)
		if err != nil {
			return nil, err
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok || int(stat.Uid) != os.Geteuid() || !info.IsDir() || info.Mode().Perm()&0022 != 0 ||
			part == "deploy" && info.Mode().Perm()&0077 != 0 {
			return nil, fmt.Errorf("unsafe deployment log directory")
		}
	}
	return os.CreateTemp(dir, time.Now().Format("20060102-150405-")+"*.log")
}

// os/exec can write the two native streams concurrently in raw mode.
// Drain both even on a full disk, and bound memory independently of log size.
type deployTranscript struct {
	mu      sync.Mutex
	file    *os.File
	err     error
	tail    deployTail
	partial []byte
}

func (t *deployTranscript) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.file != nil && t.err == nil {
		_, t.err = t.file.Write(p)
	}
	if t.tail != nil {
		t.consume(p)
	}
	return len(p), nil
}

var deployColor = regexp.MustCompile(`\x1b\[[0-9;]*m`)

func nativeLine(line []byte) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\t':
			return ' '
		case !unicode.IsPrint(r):
			return -1
		}
		return r
	}, string(deployColor.ReplaceAll(line, nil)))
}

func (t *deployTranscript) consume(p []byte) {
	const maxLine = 4096
	for len(p) > 0 {
		line, rest, found := bytes.Cut(p, []byte{'\n'})
		t.partial = append(t.partial, line[:min(len(line), maxLine-len(t.partial))]...)
		if !found {
			break
		}
		if s := nativeLine(t.partial); s != "" {
			t.tail.push(s)
		}
		t.partial = t.partial[:0]
		p = rest
	}
}

func (t *deployTranscript) lines() deployTail {
	t.mu.Lock()
	defer t.mu.Unlock()
	lines := append(deployTail(nil), t.tail...)
	if len(t.partial) > 0 {
		lines.push(nativeLine(t.partial))
	}
	return lines
}

func (t *deployTranscript) finish(out io.Writer, quiet bool) {
	if t.file == nil {
		return
	}
	err := t.file.Close()
	if err != nil || t.err != nil {
		fmt.Fprintln(out, "Warning: incomplete Ansible log.")
	} else if quiet {
		return
	}
	fmt.Fprintln(out, "  Ansible log:", t.file.Name())
}

// Native text can contain wide characters. Budget conservatively so even
// wide cells and emoji stay inside the redrawn region.
func clipNative(s string, width int) string {
	if width <= 0 {
		return ""
	}
	last := 0
	for i, r := range s {
		if width > 0 {
			last = i
		}
		width--
		if r > 127 {
			width--
		}
		if width < 0 {
			return s[:last] + "…"
		}
	}
	return s
}
