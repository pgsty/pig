package repo

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// APT merges binary/source entries and components by URI and suite. These
// release-level trust settings must agree even across different source files.
var aptTrustOptions = []string{"trusted", "signed-by", "allow-insecure", "allow-weak", "allow-downgrade-to-insecure"}

// Deb822 Enabled accepts false keywords and portable spellings of numeric zero.
var aptDisabled = regexp.MustCompile(`(?i)^(no|false|off|without|disable|[+-]?(0x)?0+)$`)

type aptSourceKey struct{ uri, suite string }

type aptSource struct {
	key   aptSourceKey
	trust map[string]string
	path  string
}

// APT merges entries by URI and suite. Files being written in this operation
// take the new policy together. Any retained definition must agree with it.
func (m *Manager) checkAPTTrust(modules []string, repositories []*Repository, replace bool) error {
	requested := make(map[aptSourceKey]aptSource)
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
	for _, source := range existing {
		want, ok := requested[source.key]
		if !ok || targets[source.path] || maps.Equal(want.trust, source.trust) {
			continue
		}
		return fmt.Errorf("APT trust conflict for repository %q in %s: update the overlapping modules together, reconcile this source, or use pig repo set to replace existing definitions", want.path, source.path)
	}
	return nil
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
			slices.Sort(values)
			value = strings.Join(values, ",")
		} else if option != "signed-by" {
			switch strings.ToLower(value) {
			case "yes", "true", "1", "on":
				value = "yes"
			case "no", "false", "0", "off":
				value = "no"
			}
		}
		policy[option] = value
	}
	return policy
}

func (m *Manager) readAPTSources() ([]aptSource, error) {
	paths := []string{filepath.Join(filepath.Dir(m.RepoDir), "sources.list")}
	entries, err := os.ReadDir(m.RepoDir)
	if err != nil && !os.IsNotExist(err) {
		return nil, fmt.Errorf("read APT sources directory: %w", err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || strings.HasPrefix(name, ".") || strings.Trim(name, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_.-") != "" {
			continue
		}
		if strings.HasSuffix(name, ".list") || strings.HasSuffix(name, ".sources") {
			paths = append(paths, filepath.Join(m.RepoDir, name))
		}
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
		line, _, _ = strings.Cut(line, "#")
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		if fields[0] != "deb" && fields[0] != "deb-src" {
			return nil, fmt.Errorf("unsupported source type at line %d", i+1)
		}
		rest := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), fields[0]))
		options := make(map[string]string)
		if strings.HasPrefix(rest, "[") {
			end := strings.IndexByte(rest, ']')
			if end < 0 {
				return nil, fmt.Errorf("unclosed source options at line %d", i+1)
			}
			for _, field := range strings.Fields(rest[1:end]) {
				key, value, ok := strings.Cut(field, "=")
				if !ok {
					return nil, fmt.Errorf("invalid source option at line %d", i+1)
				}
				options[strings.ToLower(key)] = value
			}
			rest = rest[end+1:]
		}
		fields = strings.Fields(rest)
		if len(fields) < 2 {
			return nil, fmt.Errorf("missing source URI or suite at line %d", i+1)
		}
		sources = append(sources, aptSource{key: aptKey(fields[0], fields[1]), trust: aptTrustPolicy(options)})
	}
	return sources, nil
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
