package pgbackrest

import (
	"bufio"
	"cmp"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"pig/internal/output"
)

// PbLsResultData contains typed data for `pig pb list` structured output.
type PbLsResultData struct {
	Type         string               `json:"type" yaml:"type"`
	Backups      *output.EmbeddedJSON `json:"backups,omitempty" yaml:"backups,omitempty"`
	Repositories []RepoListItem       `json:"repositories,omitempty" yaml:"repositories,omitempty"`
	Stanzas      []StanzaListItem     `json:"stanzas,omitempty" yaml:"stanzas,omitempty"`
}

// RepoListItem is a sanitized, typed view of one configured pgBackRest repo.
type RepoListItem struct {
	Name      string `json:"name" yaml:"name"`
	Key       int    `json:"key" yaml:"key"`
	Type      string `json:"type" yaml:"type"`
	URI       string `json:"uri,omitempty" yaml:"uri,omitempty"`
	Path      string `json:"path,omitempty" yaml:"path,omitempty"`
	Bucket    string `json:"bucket,omitempty" yaml:"bucket,omitempty"`
	Endpoint  string `json:"endpoint,omitempty" yaml:"endpoint,omitempty"`
	Region    string `json:"region,omitempty" yaml:"region,omitempty"`
	Container string `json:"container,omitempty" yaml:"container,omitempty"`
}

// StanzaListItem is a typed view of one configured pgBackRest stanza.
type StanzaListItem struct {
	Name   string `json:"name" yaml:"name"`
	PGPath string `json:"pg_path" yaml:"pg_path"`
	PGPort string `json:"pg_port" yaml:"pg_port"`
}

// LsResult returns structured output for `pig pb list` without wrapping text tables.
func LsResult(cfg *Config, opts *LsOptions) *output.Result {
	listType, err := normalizeLsType(opts)
	if err != nil {
		return output.Fail(output.CodePbInvalidInfoParams, "invalid list type").WithDetail(err.Error())
	}

	if listType == "backup" {
		return backupListResult(cfg)
	}
	data, err := configuredList(cfg, listType)
	if err != nil {
		return pbConfigErrorResult(err, output.CodePbInfoFailed, "pgBackRest list failed")
	}
	if listType == "repo" {
		return output.OK("pgBackRest repositories listed", data)
	}
	return output.OK("pgBackRest stanzas listed", data)
}

// configuredList reads only local configuration, never the backup repository.
func configuredList(cfg *Config, typ string) (*PbLsResultData, error) {
	data := &PbLsResultData{Type: typ}
	var err error
	switch typ {
	case "repo":
		data.Repositories, err = loadRepoList(cfg)
	case "stanza":
		data.Stanzas, err = loadStanzaList(cfg)
	default:
		return nil, fmt.Errorf("unknown configuration list type %q", typ)
	}
	return data, err
}

func backupListResult(cfg *Config) *output.Result {
	backups, failure := readInfo(cfg, "")
	if backups == nil {
		return failure
	}
	data := &PbLsResultData{Type: "backup", Backups: backups}
	if failure != nil {
		return failure.WithData(data)
	}
	return output.OK("pgBackRest backups listed", data)
}

func normalizeLsType(opts *LsOptions) (string, error) {
	listType := ""
	if opts != nil {
		listType = strings.ToLower(strings.TrimSpace(opts.Type))
	}
	switch listType {
	case "", "backup":
		return "backup", nil
	case "repo":
		return "repo", nil
	case "stanza":
		return "stanza", nil
	default:
		return "", fmt.Errorf("unknown list type: %s (use: backup, repo, stanza)", listType)
	}
}

func loadRepoList(cfg *Config) ([]RepoListItem, error) {
	content, err := readListConfig(cfg)
	if err != nil {
		return nil, err
	}
	return parseRepoConfigs(content)
}

func loadStanzaList(cfg *Config) ([]StanzaListItem, error) {
	content, err := readListConfig(cfg)
	if err != nil {
		return nil, err
	}
	return parseStanzaConfigs(content, ""), nil
}

// Listing repositories and stanzas only requires a readable configuration.
func readListConfig(cfg *Config) (string, error) {
	effective := cfg.withDefaults()
	if err := checkConfigExists(effective.ConfigPath, effective.DbSU); err != nil {
		return "", err
	}
	content, err := readConfigFile(effective.ConfigPath, effective.DbSU)
	if err != nil {
		return "", fmt.Errorf("%w: cannot read config file: %v", ErrConfigNotFound, err)
	}
	return content, nil
}

func parseRepoConfigs(content string) ([]RepoListItem, error) {
	repos := make(map[string]map[string]string)
	scanner := bufio.NewScanner(strings.NewReader(content))

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		if matches := repoConfigRegex.FindStringSubmatch(line); matches != nil {
			repoName, key, value := matches[1], matches[2], strings.TrimSpace(matches[3])
			if repos[repoName] == nil {
				repos[repoName] = make(map[string]string)
			}
			repos[repoName][key] = value
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("error reading config: %w", err)
	}

	names := make([]string, 0, len(repos))
	for name := range repos {
		names = append(names, name)
	}
	sort.Slice(names, func(i, j int) bool {
		return repoSortKey(names[i]) < repoSortKey(names[j])
	})

	items := make([]RepoListItem, 0, len(names))
	for _, name := range names {
		items = append(items, repoListItemFromConfig(name, repos[name]))
	}
	return items, nil
}

func repoListItemFromConfig(name string, repo map[string]string) RepoListItem {
	repoType := repo["type"]
	if repoType == "" {
		repoType = "posix"
	}

	item := RepoListItem{
		Name: name,
		Key:  repoSortKey(name),
		Type: repoType,
	}

	switch repoType {
	case "posix", "cifs":
		item.Path = repo["path"]
		item.URI = item.Path
	case "s3":
		item.Bucket = repo["s3-bucket"]
		item.Endpoint = repo["s3-endpoint"]
		item.Region = repo["s3-region"]
		if item.Bucket != "" {
			item.URI = "s3://" + item.Bucket
		}
	case "azure":
		item.Container = repo["azure-container"]
		if item.Container != "" {
			item.URI = "azure://" + item.Container
		}
	case "gcs":
		item.Bucket = repo["gcs-bucket"]
		if item.Bucket != "" {
			item.URI = "gcs://" + item.Bucket
		}
	default:
		item.Path = repo["path"]
		item.URI = item.Path
	}

	return item
}

func repoSortKey(name string) int {
	n, err := strconv.Atoi(strings.TrimPrefix(name, "repo"))
	if err != nil {
		return 0
	}
	return n
}

func repoDisplayLocation(repo RepoListItem) string {
	switch repo.Type {
	case "posix", "cifs":
		return repo.Path
	case "s3":
		if repo.Endpoint != "" {
			return fmt.Sprintf("%s (endpoint: %s)", repo.URI, repo.Endpoint)
		}
		if repo.Region != "" {
			return fmt.Sprintf("%s (%s)", repo.URI, repo.Region)
		}
		return repo.URI
	case "azure", "gcs":
		return repo.URI
	default:
		return repo.Path
	}
}

// Keep the first path in each stanza, pairing it only with the same instance's
// port. Ports may appear before their paths. An explicit stanza bypasses the
// listing filter, as it does for restore.
func parseStanzaConfigs(content, selected string) []StanzaListItem {
	var stanzas []StanzaListItem
	var current *StanzaListItem
	var instance string
	var ports map[string]string
	for line := range strings.SplitSeq(content, "\n") {
		line = strings.TrimSpace(line)
		if matches := sectionRegex.FindStringSubmatch(line); matches != nil {
			section := matches[1]
			current = nil
			if (selected == "" && strings.HasPrefix(section, "global")) || (selected != "" && section != selected) {
				continue
			}
			stanzas = append(stanzas, StanzaListItem{Name: section, PGPort: "5432"})
			current = &stanzas[len(stanzas)-1]
			instance, ports = "1", make(map[string]string)
			continue
		}
		if current == nil {
			continue
		}
		matches := pgSettingRegex.FindStringSubmatch(line)
		if matches == nil {
			continue
		}
		index, value := cmp.Or(matches[1], "1"), strings.TrimSpace(matches[3])
		if matches[2] == "port" {
			ports[index] = value
		} else if current.PGPath == "" {
			instance, current.PGPath = index, value
		}
		current.PGPort = cmp.Or(ports[instance], "5432")
	}
	return stanzas
}
