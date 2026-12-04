package repo

import (
	_ "embed"
	"fmt"
	"os"
	"path/filepath"
	"pig/cli/get"
	"pig/internal/config"
	"pig/internal/pgver"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/sirupsen/logrus"

	"go.yaml.in/yaml/v4"
)

//go:embed assets/repo.yml
var embedRepoData []byte

// Manager represents a package repository manager
type Manager struct {
	Data           []*Repository
	List           []*Repository
	Map            map[string]*Repository
	Module         map[string][]string
	Region         string
	OsDistroCode   string
	OsType         string
	OsArch         string
	OsMajorVersion int
	RepoDir        string
	RepoPattern    string
	BackupDir      string
	UpdateCmd      []string
	DataSource     string
	adminIP        string
	aptSources     map[string]string // Per-operation rendering for overlapping distribution archives.
}

// NewManager creates a new repo Manager
func NewManager(paths ...string) (m *Manager, err error) {
	m = &Manager{
		List:       make([]*Repository, 0),
		Map:        make(map[string]*Repository),
		Module:     make(map[string][]string),
		DataSource: "embedded",
	}
	m.OsDistroCode = strings.ToLower(config.OSCode)
	m.OsMajorVersion = GetMajorVersionFromCode(m.OsDistroCode)
	m.OsType = config.OSType
	m.OsArch = config.OSArch
	m.Region = "default"

	switch config.OSType {
	case config.DistroEL:
		m.RepoDir = "/etc/yum.repos.d"
		m.BackupDir = "/etc/yum.repos.d/backup"
		m.RepoPattern = "/etc/yum.repos.d/*.repo"
		m.UpdateCmd = []string{"dnf", "makecache"}
		if m.OsMajorVersion == 7 {
			m.UpdateCmd = []string{"yum", "makecache"}
		}
	case config.DistroDEB:
		m.RepoDir = "/etc/apt/sources.list.d"
		m.BackupDir = "/etc/apt/sources.list.d/backup"
		m.RepoPattern = "/etc/apt/sources.list.d/*.list"
		m.UpdateCmd = []string{"apt-get", "update"}
	default:
		m.RepoDir = "/tmp/"
		m.BackupDir = "/tmp/repo-backup"
	}

	var data []byte
	if config.ConfigDir != "" {
		defaultPath := filepath.Join(config.ConfigDir, "repo.yml")
		if !slices.Contains(paths, defaultPath) {
			paths = append(paths, defaultPath)
		}
	}
	for _, path := range paths {
		fileData, err := os.ReadFile(path)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		data, m.DataSource = fileData, path
		break
	}
	if err := m.LoadData(data); err != nil {
		return nil, fmt.Errorf("load repository catalog %s: %w", m.DataSource, err)
	}
	logrus.Debugf("repo data loaded: %s", m.DataSource)
	return m, nil
}

// LoadData loads repository configurations for a given OS type
func (m *Manager) LoadData(data []byte) error {
	custom := data != nil
	if !custom {
		logrus.Debugf("load repo with nil data, fallback to embedded repo.yml")
		data = embedRepoData
	}

	var tmpData []Repository
	if err := yaml.Unmarshal(data, &tmpData); err != nil {
		return fmt.Errorf("failed to parse %s repo: %v", m.OsType, err)
	}

	if len(tmpData) == 0 {
		return fmt.Errorf("empty repository catalog")
	}

	if custom {
		if err := inheritCatalogKeys(tmpData); err != nil {
			return err
		}
	}
	keys, err := readSigningKeys()
	if err != nil {
		return err
	}

	// Filter available repos and build maps
	m.Data = make([]*Repository, 0, len(tmpData))
	m.List = make([]*Repository, 0)
	m.Map = make(map[string]*Repository)
	m.Module = make(map[string][]string)

	isLinuxDistro := m.OsType == config.DistroEL || m.OsType == config.DistroDEB
	for i := range tmpData {
		repo := &tmpData[i]
		repo.Distro = repo.InferOS()
		m.Data = append(m.Data, repo)
		m.applyRepositoryDefaults(repo)

		available := repo.Available(m.OsDistroCode, m.OsArch)
		// Native references also appear in cross-platform catalog previews.
		if available || repo.Key == "" {
			repo.signingKeyErr = m.bindSigningKeys(repo, keys)
		}
		if available {
			m.List = append(m.List, repo)
			if _, exists := m.Map[repo.Name]; exists {
				m.Map[repo.Name] = nil // Ambiguous on this host. Other modules still work.
			} else {
				m.Map[repo.Name] = repo
			}
		}
		if repo.Module != "" && (available || !isLinuxDistro) {
			if _, exists := m.Module[repo.Module]; !exists {
				m.Module[repo.Module] = make([]string, 0)
			}
			// append repo name to module list if not already present
			if !slices.Contains(m.Module[repo.Module], repo.Name) {
				m.Module[repo.Module] = append(m.Module[repo.Module], repo.Name)
			}
		}
	}

	m.addDefaultModules()

	logrus.Debugf("load %d %s repo, %d modules", len(m.Map), m.OsType, len(m.Module))
	return nil
}

func (m *Manager) applyRepositoryDefaults(repo *Repository) {
	switch repo.Distro {
	case config.DistroEL:
		repo.Meta = mergeRepoMeta(map[string]string{"enabled": "1", "gpgcheck": "1"}, repo.Meta)
		// EL7 has no DNF module support.
		if GetMajorVersionFromCode(m.OsDistroCode) == 7 {
			delete(repo.Meta, "module_hotfixes")
		}
	case config.DistroDEB:
		if repo.Meta == nil {
			repo.Meta = make(map[string]string)
		}
	default:
		logrus.Debugf("found unsupported distro in repo %s: %v", repo.Name, repo)
	}
}

func (m *Manager) lookupRepository(name string) (*Repository, error) {
	r, found := m.Map[name]
	if found && r == nil {
		return nil, fmt.Errorf("duplicate repository name %q for %s/%s", name, m.OsDistroCode, m.OsArch)
	}
	return r, nil
}

func mergeRepoMeta(defaults, overrides map[string]string) map[string]string {
	for key, value := range overrides {
		defaults[key] = value
	}
	return defaults
}

func (m *Manager) availableRepos(names ...string) []string {
	result := make([]string, 0, len(names))
	for _, name := range names {
		if _, ok := m.Map[name]; ok {
			result = append(result, name)
		}
	}
	return result
}

func joinUniqueRepos(groups ...[]string) []string {
	var result []string
	seen := make(map[string]bool)
	for _, group := range groups {
		for _, name := range group {
			if name != "" && !seen[name] {
				seen[name] = true
				result = append(result, name)
			}
		}
	}
	if result == nil {
		return []string{}
	}
	return result
}

// adjustRepoMeta adjusts the repository metadata
func (m *Manager) addDefaultModules() {
	switch m.OsType {
	case config.DistroEL:
		m.Module["pigsty"] = m.availableRepos("pigsty-infra", "pigsty-pgsql")
		pgdgCandidates := make([]string, 0, len(pgver.ActiveMajors)+1)
		pgdgCandidates = append(pgdgCandidates, "pgdg-common")
		for _, v := range pgver.ActiveMajors {
			pgdgCandidates = append(pgdgCandidates, "pgdg"+strconv.Itoa(v))
		}
		m.Module["pgdg"] = m.availableRepos(pgdgCandidates...)
		m.Module["all"] = joinUniqueRepos(m.Module["pigsty"], m.Module["pgdg"], m.Module["node"])
	case config.DistroDEB:
		m.Module["pigsty"] = m.availableRepos("pigsty-infra", "pigsty-pgsql")
		m.Module["pgdg"] = m.availableRepos("pgdg")
		m.Module["all"] = joinUniqueRepos(m.Module["pigsty"], m.Module["pgdg"], m.Module["node"])
	default:
		m.Module["pigsty"] = []string{"pigsty-infra", "pigsty-pgsql"}
		m.Module["pgdg"] = slices.DeleteFunc(append([]string(nil), m.Module["pgsql"]...), func(name string) bool {
			return name == "pigsty-pgsql"
		})
		m.Module["all"] = joinUniqueRepos(m.Module["pigsty"], m.Module["pgsql"], m.Module["node"])
	}
	if _, exists := m.Module["beta"]; !exists {
		m.Module["beta"] = []string{}
	}
}

// ModuleOrder returns the order of modules in given precedence
func (m *Manager) ModuleOrder() []string {
	// Define the desired order of specific modules
	desiredOrder := []string{"all", "pigsty", "pgdg", "node", "infra", "pgsql", "extra", "mssql", "mysql", "kube", "grafana", "pgml"}

	// Create a map to store the index of each module in the desired order
	orderMap := make(map[string]int)
	for i, module := range desiredOrder {
		orderMap[module] = i
	}

	// Collect all modules from m.Module
	modules := make([]string, 0, len(m.Module))
	for module := range m.Module {
		modules = append(modules, module)
	}

	// Sort the modules based on the desired order
	sort.Slice(modules, func(i, j int) bool {
		indexI, okI := orderMap[modules[i]]
		indexJ, okJ := orderMap[modules[j]]
		if okI && okJ {
			return indexI < indexJ
		}
		if okI {
			return true
		}
		if okJ {
			return false
		}
		return modules[i] < modules[j]
	})

	return modules
}

// DetectRegion if region is given, use it, otherwise detect from network condition
func (m *Manager) DetectRegion(region string) {
	if region != "" {
		m.Region = region
		logrus.Debugf("using specified region: %s", region)
		return
	}
	network := get.ProbeNetwork(get.ProbeOptions{})
	if !network.InternetAccess {
		logrus.Warnf("no internet access, using default region")
		m.Region = "default"
	} else {
		m.Region = network.Region
		logrus.Debugf("detected region: %s", m.Region)
	}
}
