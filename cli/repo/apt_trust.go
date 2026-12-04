package repo

import (
	"fmt"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// APT merges binary/source entries and components by URI and suite. These
// release-level trust settings must agree even across different source files.
var aptTrustOptions = []string{"trusted", "signed-by", "allow-insecure", "allow-weak", "allow-downgrade-to-insecure"}

// Deb822 Enabled accepts false keywords and portable spellings of numeric zero.
var aptDisabled = regexp.MustCompile(`(?i)^(no|false|off|without|disable|[+-]?(0x)?0+)$`)
var aptEnabled = regexp.MustCompile(`(?i)^(yes|true|on|with|enable|\+?(0[bx])?0*1)$`)

// APT Signed-By accepts absolute keyring paths and 40-hex OpenPGP v4 fingerprints
// with an optional trailing '!' exact-signer qualifier (sources.list(5)).
var aptFingerprintPattern = regexp.MustCompile(`^[0-9A-Fa-f]{40}!?$`)

type aptSourceKey struct{ uri, suite string }

type aptSource struct {
	key   aptSourceKey
	trust map[string]string
	path  string
}

// APT merges entries by URI and suite. Files being written in this operation
// take the new policy together. Any retained definition must agree with it.
func (m *Manager) checkAPTTrust(modules []string, repositories []*Repository, replace bool) error {
	m.aptSources = nil
	requested := make(map[aptSourceKey]aptSource)
	selected := make(map[string]aptSourceKey)
	for _, r := range repositories {
		sources, err := parseAPTList(r.content(m.Region, m.adminIP))
		if err != nil || len(sources) != 1 {
			return fmt.Errorf("invalid APT definition for repository %q", r.Name)
		}
		source := sources[0]
		source.path = r.Name
		if prior, ok := requested[source.key]; ok && !maps.Equal(prior.trust, source.trust) {
			return fmt.Errorf("conflicting APT trust options for selected repositories %q and %q", prior.path, r.Name)
		}
		requested[source.key] = source
		selected[r.Name] = source.key
	}
	if replace || len(requested) == 0 {
		return nil
	}
	targets := make(map[string]bool)
	for _, module := range modules {
		if _, ok := m.Module[module]; ok {
			targets[m.getModulePath(module)] = true
		}
	}
	existing, err := m.readAPTSources()
	if err != nil {
		return err
	}
	retained := make(map[aptSourceKey]aptSource)
	for _, source := range existing {
		if _, ok := requested[source.key]; !ok || targets[source.path] {
			continue
		}
		if prior, ok := retained[source.key]; ok && !maps.Equal(prior.trust, source.trust) {
			return fmt.Errorf("APT trust conflict between retained sources %s and %s", prior.path, source.path)
		}
		retained[source.key] = source
	}
	rendered := make(map[string]string)
	for _, r := range repositories {
		key := selected[r.Name]
		source, ok := retained[key]
		if !ok || maps.Equal(requested[key].trust, source.trust) {
			continue
		}
		content, ok := m.matchArchiveKey(r, source.trust, requested[key].trust)
		if !ok {
			return fmt.Errorf("APT trust conflict for repository %q in %s: update the overlapping modules together, reconcile this source, or use pig repo set to replace existing definitions", r.Name, source.path)
		}
		rendered[r.Name] = content
	}
	m.aptSources = rendered
	return nil
}

// APT compares Signed-By paths literally. Match the spelling used by a
// retained distribution archive, including its legacy system-wide keyring.
func (m *Manager) matchArchiveKey(r *Repository, retained, requested map[string]string) (string, bool) {
	if len(r.signingKeys) != 1 || r.signingKeys[0].System == "" || len(requested) != 1 || requested["signed-by"] == "" {
		return "", false
	}
	defaults, err := catalogKeyDefaults()
	builtin := defaults[catalogSource{r.Name, r.BaseURL["default"]}]
	if err != nil || builtin == nil || builtin.Key != r.Key || builtin.GetBaseURL(m.Region) != r.GetBaseURL(m.Region) {
		return "", false
	}
	meta := maps.Clone(r.Meta)
	if len(retained) == 0 {
		delete(meta, "signed-by")
	} else {
		path := retained["signed-by"]
		if len(retained) != 1 || !sameArchiveKey(requested["signed-by"], path) {
			return "", false
		}
		meta["signed-by"] = path
	}
	rendered := *r
	rendered.Meta = meta
	return rendered.content(m.Region, m.adminIP), true
}

func sameArchiveKey(want, path string) bool {
	base := strings.TrimSuffix(want, filepath.Ext(want))
	if path != base+".pgp" && path != base+".gpg" {
		return false
	}
	a, errA := os.Stat(want)
	b, errB := os.Stat(path)
	return errA == nil && errB == nil && os.SameFile(a, b)
}

func aptTrustPolicy(options map[string]string) map[string]string {
	policy := make(map[string]string)
	for _, option := range aptTrustOptions {
		value := strings.TrimSpace(options[option])
		if value == "" {
			continue
		}
		if option == "signed-by" && !strings.Contains(value, "-----BEGIN PGP PUBLIC KEY BLOCK-----") {
			values := strings.Fields(strings.ReplaceAll(value, ",", " "))
			for i, v := range values {
				if aptFingerprintPattern.MatchString(v) {
					values[i] = strings.ToUpper(v)
				}
			}
			// APT compares the normalized sequence in order across matching releases.
			value = strings.Join(values, ",")
		} else if option != "signed-by" {
			switch {
			case aptEnabled.MatchString(value):
				value = "yes"
			case aptDisabled.MatchString(value):
				value = "no"
			}
		}
		policy[option] = value
	}
	return policy
}

func aptSourceCandidates(dir string) ([]string, error) {
	paths := []string{filepath.Join(filepath.Dir(dir), "sources.list")}
	entries, err := os.ReadDir(dir)
	if err != nil && !os.IsNotExist(err) {
		return nil, fmt.Errorf("read APT sources directory: %w", err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || strings.HasPrefix(name, ".") || strings.Trim(name, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_.-") != "" {
			continue
		}
		if strings.HasSuffix(name, ".list") || strings.HasSuffix(name, ".sources") {
			paths = append(paths, filepath.Join(dir, name))
		}
	}
	return paths, nil
}

func (m *Manager) readAPTSources() ([]aptSource, error) {
	paths, err := aptSourceCandidates(m.RepoDir)
	if err != nil {
		return nil, err
	}
	var sources []aptSource
	for _, path := range paths {
		info, err := os.Stat(path)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("inspect APT source %s: %w", path, err)
		}
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("APT source %s is not a regular file", path)
		}
		content, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("read APT source %s: %w", path, err)
		}
		var parsed []aptSource
		if strings.HasSuffix(path, ".sources") {
			parsed, err = parseAPTStanzas(string(content))
		} else {
			parsed, err = parseAPTList(string(content))
		}
		if err != nil {
			return nil, fmt.Errorf("parse APT source %s: %w", path, err)
		}
		for _, source := range parsed {
			source.path = path
			sources = append(sources, source)
		}
	}
	return sources, nil
}

func aptKey(uri, suite string) aptSourceKey {
	if !strings.HasSuffix(uri, "/") {
		uri += "/"
	}
	return aptSourceKey{uri: uri, suite: suite}
}

func parseAPTList(content string) ([]aptSource, error) {
	var sources []aptSource
	for i, line := range strings.Split(content, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 || strings.HasPrefix(fields[0], "#") {
			continue
		}
		if fields[0] != "deb" && fields[0] != "deb-src" {
			return nil, fmt.Errorf("unsupported source type at line %d", i+1)
		}
		rest := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), fields[0]))
		options := make(map[string]string)
		if strings.HasPrefix(rest, "[") {
			var err error
			options, rest, err = parseAPTOptions(rest[1:])
			if err != nil {
				return nil, fmt.Errorf("%w at line %d", err, i+1)
			}
		}
		rest, _, _ = strings.Cut(rest, "#")
		fields = strings.Fields(rest)
		if len(fields) < 2 {
			return nil, fmt.Errorf("missing source URI or suite at line %d", i+1)
		}
		sources = append(sources, aptSource{key: aptKey(fields[0], fields[1]), trust: aptTrustPolicy(options)})
	}
	return sources, nil
}

func parseAPTOptions(rest string) (map[string]string, string, error) {
	options := make(map[string]string)
	for {
		rest = strings.TrimLeft(rest, " \t")
		if strings.HasPrefix(rest, "]") {
			return options, rest[1:], nil
		}
		quoted := false
		end := strings.IndexFunc(rest, func(c rune) bool {
			if c == '"' {
				quoted = !quoted
			}
			return !quoted && (c == ' ' || c == '\t' || c == ']')
		})
		if end < 0 {
			return nil, "", fmt.Errorf("unclosed source options")
		}
		key, value, ok := strings.Cut(aptOptionWord(rest[:end]), "=")
		if !ok || key == "" || value == "" {
			return nil, "", fmt.Errorf("invalid source option")
		}
		options[strings.ToLower(key)] = value
		rest = rest[end:]
	}
}

func aptOptionWord(s string) string {
	s = strings.ReplaceAll(s, `"`, "")
	if unescaped, err := url.PathUnescape(s); err == nil {
		return unescaped
	}
	return s
}

func parseAPTStanzas(content string) ([]aptSource, error) {
	var sources []aptSource
	fields := make(map[string]string)
	last := ""
	for i, line := range strings.Split(content+"\n\n", "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		if strings.TrimSpace(line) == "" {
			if len(fields) != 0 {
				stanza, err := aptStanzaSources(fields)
				if err != nil {
					return nil, fmt.Errorf("stanza ending at line %d: %w", i+1, err)
				}
				sources = append(sources, stanza...)
			}
			fields = make(map[string]string)
			last = ""
			continue
		}
		if strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t") {
			if last == "" {
				return nil, fmt.Errorf("unexpected continuation at line %d", i+1)
			}
			fields[last] += "\n" + strings.TrimSpace(line)
			continue
		}
		key, value, ok := strings.Cut(line, ":")
		if !ok {
			return nil, fmt.Errorf("invalid field at line %d", i+1)
		}
		last = strings.ToLower(strings.TrimSpace(key))
		fields[last] = strings.TrimSpace(value)
	}
	return sources, nil
}

func aptStanzaSources(fields map[string]string) ([]aptSource, error) {
	if aptDisabled.MatchString(fields["enabled"]) {
		return nil, nil
	}
	types, uris, suites := strings.Fields(fields["types"]), strings.Fields(fields["uris"]), strings.Fields(fields["suites"])
	if len(types) == 0 || len(uris) == 0 || len(suites) == 0 {
		return nil, fmt.Errorf("missing Types, URIs, or Suites")
	}
	for _, kind := range types {
		if kind != "deb" && kind != "deb-src" {
			return nil, fmt.Errorf("unsupported source type")
		}
	}
	var sources []aptSource
	for _, uri := range uris {
		for _, suite := range suites {
			sources = append(sources, aptSource{key: aptKey(uri, suite), trust: aptTrustPolicy(fields)})
		}
	}
	return sources, nil
}
