package grafana

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"pig/internal/config"
	"pig/internal/output"
	"pig/internal/utils"
	"regexp"
	"sort"
	"strings"
	"syscall"
)

const (
	maxGrafanaDashboardBytes = 16 << 20
	maxGrafanaInlineLength   = 400
	maxGrafanaInlineDepth    = 10
	grafanaDashboardAuthor   = "Ruohang Feng (rh@vonng.com)"
	grafanaDashboardLicense  = "https://pigsty.io/docs/about/license/"
	grafanaDashboardV2API    = "dashboard.grafana.app/v2"
	defaultGrafanaNamespace  = "default"
)

var (
	grafanaUIDPattern       = regexp.MustCompile(`^[A-Za-z0-9_-]{1,40}$`)
	grafanaNamespacePattern = regexp.MustCompile(`^[a-z0-9](?:[-a-z0-9]{0,61}[a-z0-9])?$`)
)

type grafanaAction uint8

const (
	grafanaActionLoad grafanaAction = iota + 1
	grafanaActionDump
	grafanaActionClean
)

type grafanaScopeKind string

const (
	grafanaScopeRoot   grafanaScopeKind = "root"
	grafanaScopeFolder grafanaScopeKind = "folder"
	grafanaScopeFile   grafanaScopeKind = "file"
)

type grafanaDashboardFormat uint8

const (
	grafanaDashboardLegacy grafanaDashboardFormat = iota + 1
	grafanaDashboardV2
)

type grafanaAsset struct {
	Path      string
	UID       string
	FolderUID string
	Namespace string
	Format    grafanaDashboardFormat
	Dashboard map[string]interface{}
}

type grafanaScope struct {
	anchor    *os.Root
	Root      string
	Path      string
	Kind      grafanaScopeKind
	FolderUID string
	UID       string
	Assets    []grafanaAsset
	Folders   []string
}

func resolveGrafanaScope(options GrafanaOptions, action grafanaAction) (*grafanaScope, error) {
	homeRoot := ""
	if strings.TrimSpace(options.Home) != "" {
		home, err := absoluteGrafanaPath(options.Home)
		if err != nil {
			return nil, grafanaConfigErr(fmt.Errorf("resolve Pigsty home: %w", err))
		}
		homeRoot = filepath.Join(home, "files", "grafana")
	}

	selectedText := strings.TrimSpace(options.Path)
	selected := ""
	root := ""
	if selectedText == "" {
		if homeRoot == "" {
			return nil, grafanaInvalidArgsErr(errors.New("grafana path is required because Pigsty home could not be resolved"))
		}
		selected, root = homeRoot, homeRoot
	} else {
		absolute, err := absoluteGrafanaPath(selectedText)
		if err != nil {
			return nil, grafanaConfigErr(fmt.Errorf("resolve Grafana path: %w", err))
		}
		selected = absolute
		if homeRoot != "" && pathWithin(homeRoot, selected) {
			root = homeRoot
		} else {
			root = nearestGrafanaRoot(selected)
		}
		if root == "" {
			return nil, grafanaInvalidArgsErr(errors.New("explicit path must be a grafana root or a direct folder/dashboard below one"))
		}
	}

	scope, err := classifyGrafanaScope(root, selected)
	if err != nil {
		return nil, err
	}
	return openGrafanaScope(scope, options.Home, action)
}

func classifyGrafanaScope(root, selected string) (*grafanaScope, error) {
	relative, ok := relativeWithinRoot(root, selected)
	if !ok {
		return nil, grafanaInvalidArgsErr(errors.New("grafana path escapes its root"))
	}
	scope := &grafanaScope{Root: root, Path: selected}
	parts := splitGrafanaRelative(relative)
	switch len(parts) {
	case 0:
		scope.Kind = grafanaScopeRoot
	case 1:
		if strings.EqualFold(filepath.Ext(parts[0]), ".json") {
			scope.Kind = grafanaScopeFile
			scope.UID = strings.TrimSuffix(parts[0], filepath.Ext(parts[0]))
			if err := validateGrafanaUID("dashboard", scope.UID); err != nil {
				return nil, err
			}
		} else {
			scope.Kind = grafanaScopeFolder
			scope.FolderUID = parts[0]
			if err := validateGrafanaUID("folder", scope.FolderUID); err != nil {
				return nil, err
			}
		}
	case 2:
		if !strings.EqualFold(filepath.Ext(parts[1]), ".json") {
			return nil, grafanaConfigErr(errors.New("only JSON dashboards may appear below a Grafana folder"))
		}
		scope.Kind = grafanaScopeFile
		scope.FolderUID = parts[0]
		scope.UID = strings.TrimSuffix(parts[1], filepath.Ext(parts[1]))
		if err := validateGrafanaUID("folder", scope.FolderUID); err != nil {
			return nil, err
		}
		if err := validateGrafanaUID("dashboard", scope.UID); err != nil {
			return nil, err
		}
	default:
		return nil, grafanaConfigErr(errors.New("grafana paths may contain only one folder layer"))
	}

	return scope, nil
}

func resolveGrafanaDumpScope(options GrafanaOptions) (*grafanaScope, error) {
	directory := strings.TrimSpace(options.DumpDir)
	if directory == "" {
		return resolveGrafanaScope(options, grafanaActionDump)
	}
	if strings.TrimSpace(options.Path) != "" {
		return nil, grafanaInvalidArgsErr(errors.New("--dir and PATH are mutually exclusive"))
	}
	root, err := absoluteGrafanaPath(directory)
	if err != nil {
		return nil, grafanaConfigErr(fmt.Errorf("resolve Grafana dump directory: %w", err))
	}
	scope := &grafanaScope{Root: root, Path: root, Kind: grafanaScopeRoot}
	return openGrafanaScope(scope, options.Home, grafanaActionDump)
}

func absoluteGrafanaPath(value string) (string, error) {
	expanded, err := config.ExpandHomePathE(strings.TrimSpace(value))
	if err != nil {
		return "", err
	}
	return filepath.Abs(filepath.Clean(expanded))
}

func nearestGrafanaRoot(selected string) string {
	current := selected
	if strings.EqualFold(filepath.Ext(current), ".json") {
		current = filepath.Dir(current)
	}
	for {
		if filepath.Base(current) == "grafana" {
			return current
		}
		parent := filepath.Dir(current)
		if parent == current {
			return ""
		}
		current = parent
	}
}

func pathWithin(root, selected string) bool {
	ok, err := utils.IsPathWithin(root, selected)
	return err == nil && ok
}

func splitGrafanaRelative(relative string) []string {
	if relative == "." || relative == "" {
		return nil
	}
	return strings.Split(relative, string(os.PathSeparator))
}

func validateGrafanaUID(kind, uid string) error {
	if !grafanaUIDPattern.MatchString(uid) {
		return grafanaInvalidArgsErr(fmt.Errorf("unsafe %s UID %q", kind, uid))
	}
	return nil
}

func inspectGrafanaScopePath(scope *grafanaScope, action grafanaAction) error {
	if scope == nil {
		return grafanaInvalidArgsErr(errors.New("grafana scope is nil"))
	}
	info, err := scope.lstat(scope.Path)
	if err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return grafanaInvalidArgsErr(fmt.Errorf("grafana scope must not be a symlink: %s", scope.Path))
		}
		if scope.Kind == grafanaScopeFile && !info.Mode().IsRegular() {
			return grafanaInvalidArgsErr(fmt.Errorf("grafana dashboard must be a regular file: %s", scope.Path))
		}
		if scope.Kind != grafanaScopeFile && !info.IsDir() {
			return grafanaInvalidArgsErr(fmt.Errorf("grafana scope must be a directory: %s", scope.Path))
		}
		return nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("inspect Grafana scope: %w", err)
	}
	if action != grafanaActionDump {
		return grafanaMissingErr(fmt.Errorf("grafana scope does not exist: %s", scope.Path))
	}
	parent, err := scope.openDir(filepath.Dir(scope.Path), false)
	if err != nil {
		return fmt.Errorf("grafana scope parent is unavailable: %w", err)
	}
	return parent.Close()
}

func loadGrafanaScopeAssets(scope *grafanaScope) error {
	if scope == nil {
		return grafanaInvalidArgsErr(errors.New("grafana scope is nil"))
	}
	assets, folders, err := readGrafanaScopeAssets(scope)
	if err != nil {
		return err
	}
	if err := rejectDuplicateGrafanaAssets(assets); err != nil {
		return err
	}
	sort.Slice(assets, func(i, j int) bool {
		if assets[i].FolderUID != assets[j].FolderUID {
			return assets[i].FolderUID < assets[j].FolderUID
		}
		return assets[i].UID < assets[j].UID
	})
	sort.Strings(folders)
	scope.Assets = assets
	scope.Folders = folders
	return nil
}

func readGrafanaScopeAssets(scope *grafanaScope) ([]grafanaAsset, []string, error) {
	switch scope.Kind {
	case grafanaScopeFile:
		asset, err := scope.readGrafanaAsset(scope.Path, scope.FolderUID)
		if err != nil {
			return nil, nil, err
		}
		return []grafanaAsset{asset}, nil, nil
	case grafanaScopeFolder:
		assets, err := scope.readGrafanaDirectory(scope.Path, scope.FolderUID)
		if err != nil {
			return nil, nil, err
		}
		return assets, []string{scope.FolderUID}, nil
	case grafanaScopeRoot:
		return scope.readGrafanaRoot(scope.Root)
	default:
		return nil, nil, grafanaInvalidArgsErr(errors.New("unsupported Grafana scope"))
	}
}

func rejectDuplicateGrafanaAssets(assets []grafanaAsset) error {
	seen := make(map[string]string, len(assets))
	for _, asset := range assets {
		if previous, exists := seen[asset.UID]; exists {
			return grafanaConfigErr(fmt.Errorf("dashboard UID %s is duplicated in %s and %s", asset.UID, previous, asset.Path))
		}
		seen[asset.UID] = asset.Path
	}
	return nil
}

func grafanaDashboardIdentity(dashboard map[string]interface{}) (grafanaDashboardFormat, string, string, error) {
	apiVersion, _ := dashboard["apiVersion"].(string)
	kind, _ := dashboard["kind"].(string)
	isDashboardResource := strings.HasPrefix(apiVersion, "dashboard.grafana.app/") || (apiVersion != "" && kind == "Dashboard")
	if !isDashboardResource {
		uid, _ := dashboard["uid"].(string)
		return grafanaDashboardLegacy, uid, "", nil
	}
	if apiVersion != grafanaDashboardV2API || kind != "Dashboard" {
		return 0, "", "", grafanaInvalidArgsErr(fmt.Errorf("unsupported Grafana dashboard resource %q kind %q", apiVersion, kind))
	}
	metadata, ok := dashboard["metadata"].(map[string]interface{})
	if !ok {
		return 0, "", "", grafanaInvalidArgsErr(errors.New("grafana dashboard resource metadata must be an object"))
	}
	uid, _ := metadata["name"].(string)
	namespace, _ := metadata["namespace"].(string)
	if namespace == "" {
		namespace = defaultGrafanaNamespace
	}
	if !grafanaNamespacePattern.MatchString(namespace) {
		return 0, "", "", grafanaInvalidArgsErr(fmt.Errorf("unsafe Grafana namespace %q", namespace))
	}
	if _, ok := dashboard["spec"].(map[string]interface{}); !ok {
		return 0, "", "", grafanaInvalidArgsErr(errors.New("grafana dashboard resource spec must be an object"))
	}
	return grafanaDashboardV2, uid, namespace, nil
}

func loadGrafanaScope(options GrafanaOptions, action grafanaAction, opName string, requireRoot bool) (*grafanaScope, *output.Result) {
	scope, err := resolveGrafanaScope(options, action)
	if err != nil {
		return nil, grafanaSetupFailure("Grafana "+opName+" scope is invalid", err)
	}
	defer scope.anchor.Close()
	if requireRoot && scope.Kind != grafanaScopeRoot {
		return nil, grafanaSetupFailure("Grafana "+opName+" scope is invalid", grafanaInvalidArgsErr(errors.New("init requires a complete grafana root; use load for a folder or dashboard")))
	}
	if err := loadGrafanaScopeAssets(scope); err != nil {
		return nil, grafanaSetupFailure("Grafana "+opName+" source is invalid", err)
	}
	return scope, nil
}

func relativeWithinRoot(root, selected string) (string, bool) {
	if root == "" || selected == "" {
		return "", false
	}
	relative, err := filepath.Rel(root, selected)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(os.PathSeparator)) || filepath.IsAbs(relative) {
		return "", false
	}
	return relative, true
}

// Anchor relative lookups at the selected home, or at the parent of an external corpus.
func openGrafanaScope(scope *grafanaScope, home string, action grafanaAction) (*grafanaScope, error) {
	anchor := filepath.Dir(scope.Root)
	if strings.TrimSpace(home) != "" {
		path, err := absoluteGrafanaPath(home)
		if err != nil {
			return nil, err
		}
		if pathWithin(path, anchor) {
			anchor = path
		}
	}
	root, err := os.OpenRoot(anchor)
	if err != nil {
		return nil, err
	}
	scope.anchor = root
	if err := inspectGrafanaScopePath(scope, action); err != nil {
		root.Close()
		return nil, err
	}
	return scope, nil
}

// Open each directory from its pinned parent. OpenRoot confines lookup, and
// SameFile ensures a symlink substitution cannot select a different directory.
func (s *grafanaScope) openDir(path string, create bool) (*os.Root, error) {
	relative, ok := relativeWithinRoot(s.anchor.Name(), path)
	if !ok {
		return nil, grafanaInvalidArgsErr(errors.New("grafana path escapes its root"))
	}
	dir, err := s.anchor.OpenRoot(".")
	if err != nil {
		return nil, err
	}
	for _, part := range splitGrafanaRelative(relative) {
		next, err := openGrafanaSubdir(dir, part, create && pathWithin(s.Root, filepath.Join(dir.Name(), part)))
		dir.Close()
		if err != nil {
			return nil, err
		}
		dir = next
	}
	return dir, nil
}

func openGrafanaSubdir(parent *os.Root, name string, create bool) (*os.Root, error) {
	info, err := parent.Lstat(name)
	if errors.Is(err, os.ErrNotExist) && create {
		if err := parent.Mkdir(name, 0755); err != nil && !errors.Is(err, os.ErrExist) {
			return nil, err
		}
		info, err = parent.Lstat(name)
	}
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, grafanaInvalidArgsErr(fmt.Errorf("grafana path must be a non-symlink directory: %s", name))
	}
	child, err := parent.OpenRoot(name)
	if err != nil {
		return nil, err
	}
	opened, err := child.Stat(".")
	if err != nil || !os.SameFile(info, opened) {
		child.Close()
		return nil, fmt.Errorf("grafana directory changed during lookup: %s", name)
	}
	return child, nil
}

func (s *grafanaScope) lstat(path string) (os.FileInfo, error) {
	if path == s.anchor.Name() {
		return s.anchor.Stat(".")
	}
	dir, err := s.openDir(filepath.Dir(path), false)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	return dir.Lstat(filepath.Base(path))
}

func (s *grafanaScope) readDir(path string) ([]os.DirEntry, error) {
	dir, err := s.openDir(path, false)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	return fs.ReadDir(dir.FS(), ".")
}

func (scope *grafanaScope) readGrafanaRoot(root string) ([]grafanaAsset, []string, error) {
	entries, err := scope.readDir(root)
	if err != nil {
		return nil, nil, fmt.Errorf("read Grafana root: %w", err)
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	var assets []grafanaAsset
	var folders []string
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".") || name == "__pycache__" {
			continue
		}
		path := filepath.Join(root, name)
		if entry.Type()&os.ModeSymlink != 0 {
			return nil, nil, grafanaInvalidArgsErr(fmt.Errorf("grafana corpus must not contain symlinks: %s", path))
		}
		if entry.IsDir() {
			if err := validateGrafanaUID("folder", name); err != nil {
				return nil, nil, err
			}
			folderAssets, err := scope.readGrafanaDirectory(path, name)
			if err != nil {
				return nil, nil, err
			}
			folders = append(folders, name)
			assets = append(assets, folderAssets...)
		} else if strings.EqualFold(filepath.Ext(name), ".json") {
			asset, err := scope.readGrafanaAsset(path, "")
			if err != nil {
				return nil, nil, err
			}
			assets = append(assets, asset)
		}
	}
	return assets, folders, nil
}

func (scope *grafanaScope) readGrafanaDirectory(directory, folderUID string) ([]grafanaAsset, error) {
	entries, err := scope.readDir(directory)
	if err != nil {
		return nil, fmt.Errorf("read Grafana directory %s: %w", directory, err)
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	assets := make([]grafanaAsset, 0)
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		path := filepath.Join(directory, name)
		if entry.Type()&os.ModeSymlink != 0 {
			return nil, grafanaInvalidArgsErr(fmt.Errorf("grafana corpus must not contain symlinks: %s", path))
		}
		if entry.IsDir() {
			return nil, grafanaConfigErr(fmt.Errorf("grafana corpus may contain only one folder layer: %s", path))
		}
		if !strings.EqualFold(filepath.Ext(name), ".json") {
			continue
		}
		asset, readErr := scope.readGrafanaAsset(path, folderUID)
		if readErr != nil {
			return nil, readErr
		}
		assets = append(assets, asset)
	}
	return assets, nil
}

func (scope *grafanaScope) readGrafanaAsset(path, folderUID string) (grafanaAsset, error) {
	raw, err := scope.readFile(path)
	if err != nil {
		return grafanaAsset{}, err
	}
	return parseGrafanaAsset(path, folderUID, raw)
}

func (s *grafanaScope) readFile(path string) ([]byte, error) {
	if !pathWithin(s.Root, path) {
		return nil, grafanaInvalidArgsErr(errors.New("grafana dashboard escapes its root"))
	}
	dir, err := s.openDir(filepath.Dir(path), false)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	name := filepath.Base(path)
	info, err := dir.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, grafanaInvalidArgsErr(fmt.Errorf("dashboard must be a regular non-symlink file: %s", path))
	}
	if info.Size() > maxGrafanaDashboardBytes {
		return nil, grafanaConfigErr(fmt.Errorf("dashboard exceeds %d bytes: %s", maxGrafanaDashboardBytes, path))
	}
	file, err := dir.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return nil, fmt.Errorf("dashboard changed during lookup: %s", path)
	}
	raw, err := io.ReadAll(io.LimitReader(file, maxGrafanaDashboardBytes+1))
	if len(raw) > maxGrafanaDashboardBytes {
		return nil, grafanaConfigErr(fmt.Errorf("dashboard exceeds %d bytes: %s", maxGrafanaDashboardBytes, path))
	}
	return raw, err
}

func parseGrafanaAsset(path, folderUID string, raw []byte) (grafanaAsset, error) {
	dashboard, err := decodeGrafanaDashboard(raw)
	if err != nil {
		detail := fmt.Errorf("parse dashboard %s: %w", path, err)
		var syntax *json.SyntaxError
		if errors.As(err, &syntax) {
			return grafanaAsset{}, grafanaInvalidArgsErr(detail)
		}
		return grafanaAsset{}, grafanaConfigErr(detail)
	}
	format, uid, namespace, err := grafanaDashboardIdentity(dashboard)
	if err != nil {
		return grafanaAsset{}, fmt.Errorf("%s: %w", path, err)
	}
	if err := validateGrafanaUID("dashboard", uid); err != nil {
		return grafanaAsset{}, fmt.Errorf("%s: %w", path, err)
	}
	filenameUID := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	if filenameUID != uid {
		return grafanaAsset{}, grafanaConfigErr(fmt.Errorf("dashboard filename UID %q does not match JSON UID %q: %s", filenameUID, uid, path))
	}
	return grafanaAsset{
		Path: path, UID: uid, FolderUID: folderUID, Namespace: namespace,
		Format: format, Dashboard: dashboard,
	}, nil
}

func (s *grafanaScope) writeAtomicFile(filename string, raw []byte) error {
	if !pathWithin(s.Root, filename) {
		return grafanaInvalidArgsErr(errors.New("grafana dump target escapes its root"))
	}
	dir, err := s.openDir(filepath.Dir(filename), true)
	if err != nil {
		return err
	}
	defer dir.Close()
	name := filepath.Base(filename)
	tempName := ".pig-grafana-" + rand.Text() + ".tmp"
	temporary, err := dir.OpenFile(tempName, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	committed := false
	defer func() {
		temporary.Close()
		if !committed {
			dir.Remove(tempName)
		}
	}()
	mode := os.FileMode(0644)
	if info, statErr := dir.Lstat(name); statErr == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return grafanaInvalidArgsErr(fmt.Errorf("grafana dump target must be a regular non-symlink file: %s", filename))
		}
		mode = info.Mode().Perm()
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return statErr
	}
	if err := temporary.Chmod(mode); err != nil {
		return err
	}
	if _, err := temporary.Write(raw); err != nil {
		return err
	}
	if err := temporary.Sync(); err != nil {
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	if err := dir.Rename(tempName, name); err != nil {
		return err
	}
	committed = true
	parent, err := dir.Open(".")
	if err != nil {
		return err
	}
	defer parent.Close()
	return parent.Sync()
}
