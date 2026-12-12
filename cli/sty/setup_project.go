package sty

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"pig/cli/get"
	"pig/internal/config"
	"pig/internal/output"
	"pig/internal/utils"
	"pig/inventory"
)

func unsafeSetupHome(path string) bool {
	if strings.TrimSpace(path) != path || strings.ContainsAny(path, "\x00\r\n") || filepath.Dir(path) == path {
		return true
	}
	home, err := config.ExpandHomePathE("~")
	if err != nil || home == path || strings.HasPrefix(home, path+string(os.PathSeparator)) {
		return true
	}
	switch path {
	case "/etc", "/bin", "/usr", "/tmp", "/var", "/opt", "/srv", "/www", "/root", "/home", "/var/tmp", "/www/pigsty":
		return true
	}
	return false
}

// Never extract a distribution's sample inventory, including into a fresh
// stage. This makes the only possible publication a validated candidate.
func setupProtectedFile(name, dst string) bool {
	switch name {
	case "pigsty.yml", ".git", ".ssh":
		return true
	case "ansible.cfg":
		return utils.IsRegularFileNoFollow(filepath.Join(dst, name))
	}
	base := filepath.Base(name)
	if strings.HasSuffix(base, ".key") || strings.HasSuffix(base, ".pem") || strings.HasPrefix(base, "id_") {
		if _, err := os.Lstat(filepath.Join(dst, name)); !os.IsNotExist(err) {
			return true
		}
	}
	return strings.HasPrefix(name, ".git/") || strings.HasPrefix(name, ".ssh/")
}

func (s *Setup) inspect() error {
	home := s.data.Home
	_, _, exists, err := inspectInstallTarget(home, true)
	if err != nil {
		return setupConflict("Home must be a dedicated directory, not a file or symbolic link")
	}
	s.existing = exists
	if exists {
		if err := checkSetupLayout(home); err != nil {
			return err
		}
		if s.opts.Init.Force && insideGitProject(home) {
			return setupConflict("use Git to update this checkout, or omit --force")
		}
	}
	if err := s.checkSource(); err != nil {
		return err
	}
	s.original, err = s.snapshot()
	if err != nil {
		return err
	}
	s.reuse = s.original["pigsty.yml"] != nil
	if s.reuse && (s.opts.ConfigureRequested || s.opts.GenerateSet) {
		return setupConflict("pigsty.yml already exists. Omit configuration options or use pig sty conf -O with an unused path and compare with pig inv diff")
	}
	if exists && !s.reuse && hasSetupPKI(home) {
		return setupConflict("found existing PKI without pigsty.yml. Restore the matching inventory or use the independent commands")
	}
	if !s.reuse {
		s.data.Mode = s.opts.Conf.Mode
	}
	if !s.install() {
		return s.loadProject(home)
	}
	if s.reuse {
		return s.loadExisting(home)
	}
	return nil
}

func checkSetupLayout(home string) error {
	for _, name := range []string{"roles", "conf"} {
		info, err := os.Lstat(filepath.Join(home, name))
		if err != nil || !info.IsDir() {
			return setupConflict("expected a Pigsty project with roles/ and conf/. Select a new path for a fresh installation")
		}
	}
	if !utils.IsRegularFileNoFollow(filepath.Join(home, "ansible.cfg")) ||
		(!regularFileExists(filepath.Join(home, "deploy.yml")) && !regularFileExists(filepath.Join(home, "install.yml"))) {
		return setupConflict("expected a Pigsty project with ansible.cfg and deploy.yml or install.yml")
	}
	return nil
}

func insideGitProject(path string) bool {
	for {
		if _, err := os.Lstat(filepath.Join(path, ".git")); !os.IsNotExist(err) {
			return true
		}
		if filepath.Dir(path) == path {
			return false
		}
		path = filepath.Dir(path)
	}
}

func hasSetupPKI(home string) bool {
	entries, err := os.ReadDir(filepath.Join(home, "files", "pki"))
	if os.IsNotExist(err) {
		return false
	}
	if err != nil {
		return true
	}
	for _, entry := range entries {
		if entry.Name() != ".gitkeep" && entry.Name() != ".gitignore" && entry.Name() != "README.md" {
			return true
		}
	}
	return false
}

func (s *Setup) checkSource() error {
	src := config.InventorySourceForHome(s.data.Home)
	if src.Path != s.data.Inventory || src.Symlink || src.Executable ||
		(src.Type != config.InventorySourceMissing && src.Type != config.InventorySourceStaticYAML) {
		return setupConflict("setup requires a static <Home>/pigsty.yml. Check the active source with pig inv status -H <Home>")
	}
	return nil
}

// An overlay replaces the whole project, so protect the whole original tree.
// Reuse touches only the inventory. In that case ignore unrelated file churn.
func (s *Setup) snapshot() (map[string]os.FileInfo, error) {
	files := make(map[string]os.FileInfo)
	home := s.data.Home
	if s.existing && s.opts.Init.Force {
		err := filepath.WalkDir(home, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(home, path)
			if err != nil {
				return err
			}
			files[rel], err = entry.Info()
			return err
		})
		return files, err
	}
	for _, rel := range []string{".", "ansible.cfg", "pigsty.yml"} {
		info, err := os.Lstat(filepath.Join(home, rel))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		files[rel] = info
	}
	return files, nil
}

func (s *Setup) unchanged() error {
	now, err := s.snapshot()
	conflict := setupConflict("project changed during setup, review the target and retry")
	if err != nil || len(now) != len(s.original) {
		return conflict
	}
	for name, before := range s.original {
		after := now[name]
		if name == "." && !s.install() && after != nil && os.SameFile(before, after) {
			continue
		}
		if !utils.SameFileRevision(before, after) {
			return conflict
		}
	}
	if s.existing && !s.reuse && hasSetupPKI(s.data.Home) {
		return conflict
	}
	if s.templateRevision != nil {
		mode, path, err := resolveTemplatePath(s.data.Home, s.opts.Conf.Mode)
		if err != nil || mode != s.data.Mode {
			return conflict
		}
		info, err := os.Stat(path)
		if err != nil || !utils.SameFileRevision(s.templateRevision, info) {
			return conflict
		}
	}
	return s.checkSource()
}

var setupVersionLine = regexp.MustCompile(`(?m)^PIGSTY_VERSION=["']?(v?[0-9][a-z0-9.-]*)["']?[ \t]*$`)

func projectVersion(home string) string {
	for _, file := range []string{"bootstrap", "configure"} {
		path := filepath.Join(home, file)
		if !utils.IsRegularFileNoFollow(path) {
			continue
		}
		body, err := os.ReadFile(path)
		if err == nil {
			if match := setupVersionLine.FindSubmatch(body); match != nil && get.ValidVersion(string(match[1])) {
				return "v" + strings.TrimPrefix(string(match[1]), "v")
			}
		}
	}
	return ""
}

func (s *Setup) loadProject(dir string) error {
	if err := checkSetupLayout(dir); err != nil {
		return err
	}
	// A relative directive must still select the fixed path after the stage
	// is renamed. An absolute one must name the final Home, never the stage.
	directive, err := config.ReadAnsibleInventoryDirective(filepath.Join(dir, "ansible.cfg"))
	if err == nil {
		if directive.Path != s.data.Inventory && (filepath.IsAbs(directive.Value) || directive.Path != filepath.Join(dir, "pigsty.yml")) {
			return setupConflict("ansible.cfg points to a different inventory. Review with pig inv status -H <Home>")
		}
	} else if !errors.Is(err, config.ErrAnsibleInventoryDirectiveMissing) {
		return setupConflict("cannot determine the inventory in ansible.cfg")
	}
	current := projectVersion(dir)
	if !s.install() {
		s.data.Version = current
		v := s.opts.Init.Version
		if v != "" && (v == "latest" || current == "" || !strings.HasPrefix(current+".", "v"+strings.TrimPrefix(v, "v")+".")) {
			return setupConflict("local version does not match the requested release. Omit --version to reuse it or review --force")
		}
	} else if current != "" && s.data.Version != current {
		return setupConflict("archive version does not match the selected release")
	}
	if s.reuse {
		return s.loadExisting(dir)
	}
	return s.loadTemplate(dir)
}

func (s *Setup) loadExisting(dir string) error {
	doc, err := inventory.Load(filepath.Join(dir, "pigsty.yml"))
	if err != nil || inventory.HasErrors(doc.ValidateComplete()) {
		return commandFailedf(output.CodeStyInventoryInvalid, "existing pigsty.yml is invalid. Review it with pig inv validate -H <Home>")
	}
	s.reviewDraft(doc)
	return nil
}

func (s *Setup) loadTemplate(dir string) error {
	mode, path, err := resolveTemplatePath(dir, s.opts.Conf.Mode)
	if err != nil {
		return commandFailedf(output.CodeStyConfigureTemplateNotFound, "template not found under conf/")
	}
	root, err := filepath.EvalSymlinks(filepath.Join(dir, "conf"))
	if err != nil {
		return err
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil || !strings.HasPrefix(real, root+string(os.PathSeparator)) {
		return setupConflict("template must resolve inside the project's conf directory")
	}
	if !s.install() {
		s.templateRevision, err = os.Stat(real)
		if err != nil {
			return err
		}
	}
	doc, err := inventory.Load(real)
	if err != nil {
		return commandFailedf(output.CodeStyInventoryInvalid, "could not parse the selected template")
	}
	if !s.opts.GenerateSet && customSetupPassword(doc) {
		return setupConflict("template contains custom credentials. Choose --generate or --generate=false explicitly")
	}
	s.prepared, err = preparePGTemplate(doc, mode, s.pg)
	if err != nil {
		return commandFailedf(output.StatusCodeOf(err, output.CodeStyInventoryInvalid), "cannot prepare this template with the selected PostgreSQL major")
	}
	s.data.Mode, s.data.PGVersion = mode, formatOptionalPGVersion(s.prepared.EffectivePGVersion)
	if len(s.ips) > 0 {
		return s.validateIPs()
	}
	return nil
}

func (s *Setup) validateIPs() error {
	mode, doc := s.data.Mode, s.prepared.Document
	if strings.HasPrefix(mode, "build/") {
		if s.opts.Conf.PrimaryIP != "" {
			return setupInvalid("build templates do not accept IP addresses")
		}
		return nil
	}
	if err := validateConfigureIPReplacementPlanDoc(doc, mode, s.ips); err != nil {
		return setupInvalid("IP list conflicts with existing template hosts")
	}
	if s.opts.Conf.PrimaryIP != "" {
		plan := replaceConfigurePlaceholdersDetailed(string(doc.Bytes()), mutationOptions{Mode: mode, PrimaryIPs: s.ips})
		if len(plan.DiscardedIPs) > 0 {
			return setupInvalid("more addresses than matching template placeholders")
		}
	}
	return nil
}

func customSetupPassword(doc *inventory.Document) bool {
	for _, key := range configurePasswordKeys {
		for _, path := range doc.PathsByKey(key) {
			value, ok := doc.Lookup(path)
			if !ok || value.Scalar == nil || !setupExamplePassword(fmt.Sprint(value.Scalar.Value)) {
				return true
			}
		}
	}
	return false
}

func setupExamplePassword(value string) bool {
	switch value {
	case "pigsty", "DBUser.DBA", "DBUser.Monitor", "DBUser_Monitor", "DBUser.Replicator", "Patroni.API", "S3User.MinIO", "Etcd.Root":
		return true
	}
	return strings.HasPrefix(value, "CHANGE_ME_")
}

func (s *Setup) reviewDraft(doc *inventory.Document) {
	if s.draft {
		return
	}
	if s.opts.Conf.Skip || hasSetupPlaceholders(doc) {
		s.draft = true
		s.data.Warnings = append(s.data.Warnings, "Review placeholder addresses or sample credentials before deploying.")
	}
}

// Only the ten addresses handled by the template renderer are placeholders.
func setupPlaceholderAddress(ip string) bool {
	last, ok := strings.CutPrefix(ip, "10.10.10.")
	n, err := strconv.Atoi(last)
	return ok && err == nil && n >= 10 && n < 10+MaxConfigureIPs
}

func hasSetupPlaceholders(doc *inventory.Document) bool {
	for _, group := range doc.Inventory().Groups {
		for _, host := range group.Hosts {
			if setupPlaceholderAddress(host.Name) {
				return true
			}
		}
	}
	for _, path := range doc.PathsByKey("admin_ip") {
		if value, ok := doc.Lookup(path); ok && value.Scalar != nil && setupPlaceholderAddress(fmt.Sprint(value.Scalar.Value)) {
			return true
		}
	}
	for _, key := range configurePasswordKeys {
		for _, path := range doc.PathsByKey(key) {
			if value, ok := doc.Lookup(path); ok && value.Scalar != nil && setupExamplePassword(fmt.Sprint(value.Scalar.Value)) {
				return true
			}
		}
	}
	body := doc.Bytes()
	for _, token := range configurePasswordTokens {
		if bytes.Contains(body, []byte(token)) {
			return true
		}
	}
	return false
}
