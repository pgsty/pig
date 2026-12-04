package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

type parsedGoFile struct {
	relPath string
	pkgPath string
	isTest  bool
	imports map[string]string // local alias -> import path
	rawImps []string
	file    *ast.File
	fset    *token.FileSet
}

func loadRepoGoFiles(t *testing.T) []parsedGoFile {
	t.Helper()

	fset := token.NewFileSet()
	var files []parsedGoFile

	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			if path != "." && strings.HasPrefix(filepath.Base(path), ".") && os.IsNotExist(walkErr) {
				return nil
			}
			return walkErr
		}
		if d.IsDir() {
			name := d.Name()
			if (name != "." && strings.HasPrefix(name, ".")) || name == "testdata" || name == "vendor" || name == "dist" || name == "bin" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(d.Name(), ".go") {
			return nil
		}

		astFile, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}

		relPath := filepath.ToSlash(path)
		dir := filepath.ToSlash(filepath.Dir(path))
		pkgPath := "pig"
		if dir != "." {
			pkgPath = "pig/" + dir
		}

		imports := make(map[string]string, len(astFile.Imports))
		rawImps := make([]string, 0, len(astFile.Imports))
		for _, spec := range astFile.Imports {
			impPath, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				return err
			}
			rawImps = append(rawImps, impPath)
			alias := defaultImportAlias(impPath)
			if spec.Name != nil {
				alias = spec.Name.Name
			}
			if alias != "_" && alias != "." {
				imports[alias] = impPath
			}
		}

		files = append(files, parsedGoFile{
			relPath: relPath,
			pkgPath: pkgPath,
			isTest:  strings.HasSuffix(d.Name(), "_test.go"),
			imports: imports,
			rawImps: rawImps,
			file:    astFile,
			fset:    fset,
		})
		return nil
	})
	if err != nil {
		t.Fatalf("failed to scan repository Go files: %v", err)
	}
	if len(files) == 0 {
		t.Fatal("expected to discover Go files in repository")
	}
	return files
}

func defaultImportAlias(importPath string) string {
	last := importPath
	if idx := strings.LastIndexByte(importPath, '/'); idx >= 0 {
		last = importPath[idx+1:]
	}
	// Handle semantic import versioning suffixes like /v4 or /v5.
	if len(last) >= 2 && last[0] == 'v' && last[1] >= '0' && last[1] <= '9' {
		trimmed := strings.TrimSuffix(importPath, "/"+last)
		if idx := strings.LastIndexByte(trimmed, '/'); idx >= 0 {
			last = trimmed[idx+1:]
		}
	}
	if idx := strings.IndexByte(last, '.'); idx >= 0 {
		last = last[:idx]
	}
	return last
}

// TestArchitectureFlatCmdLayout enforces the repository rule in AGENTS.md:
// cmd/ must stay flat (one top-level command family per Go file, no subdirectories).
func TestArchitectureFlatCmdLayout(t *testing.T) {
	entries, err := os.ReadDir("cmd")
	if err != nil {
		t.Fatalf("failed to read cmd/: %v", err)
	}
	var subdirs []string
	for _, entry := range entries {
		if entry.IsDir() && entry.Name() != "testdata" {
			subdirs = append(subdirs, entry.Name())
		}
	}
	if len(subdirs) > 0 {
		sort.Strings(subdirs)
		t.Fatalf("cmd/ must remain flat (no subdirectories); found: %s", strings.Join(subdirs, ", "))
	}
}

// TestArchitectureLayerBoundaries enforces strict acyclic architectural layering:
//   - internal/* never imports cmd, cli/*, or inventory
//   - inventory only imports internal/utils within pig/*
//   - cli/* never imports cmd
//   - internal/grafana is private to cli/grafana; internal/cmdb is private to cli/inventory
//   - cmd/pe.go never re-couples to cli/postgres
func TestArchitectureLayerBoundaries(t *testing.T) {
	files := loadRepoGoFiles(t)
	var violations []string

	for _, f := range files {
		if f.isTest {
			continue
		}
		for _, imp := range f.rawImps {
			switch {
			case strings.HasPrefix(f.pkgPath, "pig/internal/"):
				if imp == "pig/cmd" || strings.HasPrefix(imp, "pig/cli/") || imp == "pig/inventory" {
					violations = append(violations, f.relPath+": internal package must not import "+imp)
				}
			case f.pkgPath == "pig/inventory":
				if strings.HasPrefix(imp, "pig/") && imp != "pig/internal/utils" {
					violations = append(violations, f.relPath+": inventory must only import pig/internal/utils within pig/*, found "+imp)
				}
			case strings.HasPrefix(f.pkgPath, "pig/cli/"):
				if imp == "pig/cmd" {
					violations = append(violations, f.relPath+": cli package must not import pig/cmd")
				}
			}

			if imp == "pig/internal/grafana" && f.pkgPath != "pig/cli/grafana" && f.pkgPath != "pig/internal/grafana" {
				violations = append(violations, f.relPath+": pig/internal/grafana is owned exclusively by pig/cli/grafana")
			}
			if imp == "pig/internal/cmdb" && f.pkgPath != "pig/cli/inventory" && f.pkgPath != "pig/internal/cmdb" {
				violations = append(violations, f.relPath+": pig/internal/cmdb is owned exclusively by pig/cli/inventory")
			}
			if f.relPath == "cmd/pe.go" && imp == "pig/cli/postgres" {
				violations = append(violations, f.relPath+": cmd/pe.go must depend on pig/cli/pe, not pig/cli/postgres")
			}
		}
	}

	if len(violations) > 0 {
		sort.Strings(violations)
		t.Fatalf("layer boundary violations:\n%s", strings.Join(violations, "\n"))
	}
}

// TestArchitectureCliPeerDependencies locks in the approved cli/* -> cli/* dependency graph
// to prevent accidental peer coupling (e.g., cli/sty -> cli/ext, cli/pitr -> cli/ext,
// cli/proxy -> cli/build, cli/grafana -> cli/sty).
func TestArchitectureCliPeerDependencies(t *testing.T) {
	allowed := map[string]map[string]bool{
		"pig/cli/build":      {"pig/cli/ext": true},
		"pig/cli/context":    {"pig/cli/ext": true, "pig/cli/patroni": true, "pig/cli/pgbackrest": true, "pig/cli/postgres": true},
		"pig/cli/install":    {"pig/cli/ext": true},
		"pig/cli/pgbackrest": {"pig/cli/postgres": true},
		"pig/cli/pitr":       {"pig/cli/pgbackrest": true, "pig/cli/postgres": true},
		"pig/cli/postgres":   {"pig/cli/ext": true},
		"pig/cli/repo":       {"pig/cli/get": true},
		"pig/cli/status":     {"pig/cli/ext": true, "pig/cli/get": true, "pig/cli/license": true},
		"pig/cli/sty":        {"pig/cli/get": true, "pig/cli/install": true, "pig/cli/license": true, "pig/cli/repo": true},
	}

	used := make(map[[2]string]bool)
	files := loadRepoGoFiles(t)
	var violations []string
	for _, f := range files {
		if f.isTest || !strings.HasPrefix(f.pkgPath, "pig/cli/") {
			continue
		}
		for _, imp := range f.rawImps {
			if !strings.HasPrefix(imp, "pig/cli/") || imp == f.pkgPath {
				continue
			}
			used[[2]string{f.pkgPath, imp}] = true
			if !allowed[f.pkgPath][imp] {
				violations = append(violations, f.relPath+": unapproved cli peer dependency "+f.pkgPath+" -> "+imp)
			}
		}
	}

	for from, peers := range allowed {
		for to := range peers {
			if !used[[2]string{from, to}] {
				violations = append(violations, "unused cli peer permission "+from+" -> "+to)
			}
		}
	}
	if len(violations) > 0 {
		sort.Strings(violations)
		t.Fatalf("cli peer dependency violations:\n%s", strings.Join(violations, "\n"))
	}
}

// TestArchitectureLibraryEncapsulation enforces single-owner boundaries for key external libraries:
//   - github.com/spf13/viper: strictly inside internal/config
//   - github.com/spf13/cobra & pflag: strictly inside cmd and internal/ancs
//   - github.com/jackc/pgx/*: strictly inside internal/cmdb
//   - Single canonical YAML stack (go.yaml.in/yaml/v4): reject direct imports of competing and legacy YAML libraries
func TestArchitectureLibraryEncapsulation(t *testing.T) {
	files := loadRepoGoFiles(t)
	var violations []string

	for _, f := range files {
		for _, imp := range f.rawImps {
			if strings.HasPrefix(imp, "github.com/goccy/go-yaml") ||
				imp == "go.yaml.in/yaml/v2" ||
				imp == "go.yaml.in/yaml/v3" ||
				imp == "gopkg.in/yaml.v2" ||
				imp == "gopkg.in/yaml.v3" {
				violations = append(violations, f.relPath+": forbidden legacy YAML library "+imp+" (use go.yaml.in/yaml/v4)")
			}

			if f.isTest {
				continue
			}
			if imp == "github.com/spf13/viper" && f.pkgPath != "pig/internal/config" {
				violations = append(violations, f.relPath+": github.com/spf13/viper must be encapsulated inside pig/internal/config")
			}
			if (imp == "github.com/spf13/cobra" || imp == "github.com/spf13/pflag") &&
				f.pkgPath != "pig/cmd" && f.pkgPath != "pig/internal/ancs" {
				violations = append(violations, f.relPath+": "+imp+" is only allowed in pig/cmd and pig/internal/ancs")
			}
			if strings.HasPrefix(imp, "github.com/jackc/pgx") && f.pkgPath != "pig/internal/cmdb" {
				violations = append(violations, f.relPath+": "+imp+" must be encapsulated inside pig/internal/cmdb")
			}
		}
	}

	if len(violations) > 0 {
		sort.Strings(violations)
		t.Fatalf("library encapsulation violations:\n%s", strings.Join(violations, "\n"))
	}
}

// TestArchitectureProcessExitSafety prevents domain and helper packages from terminating the
// process abruptly via os.Exit or Fatal loggers, which breaks structured output, deferred cleanup,
// and testability. Only main.go and cmd/root.go may terminate the process.
func TestArchitectureProcessExitSafety(t *testing.T) {
	files := loadRepoGoFiles(t)
	var violations []string

	for _, f := range files {
		if f.isTest || f.relPath == "main.go" || f.relPath == "cmd/root.go" {
			continue
		}
		ast.Inspect(f.file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			ident, ok := sel.X.(*ast.Ident)
			if !ok {
				return true
			}
			impPath := f.imports[ident.Name]
			method := sel.Sel.Name
			if (impPath == "os" && method == "Exit") ||
				((impPath == "log" || impPath == "github.com/sirupsen/logrus") &&
					(method == "Fatal" || method == "Fatalf" || method == "Fatalln")) {
				pos := f.fset.Position(call.Pos())
				violations = append(violations, pos.String()+": forbidden process exit call "+ident.Name+"."+method)
			}
			return true
		})
	}

	if len(violations) > 0 {
		sort.Strings(violations)
		t.Fatalf("process exit safety violations:\n%s", strings.Join(violations, "\n"))
	}
}

// TestArchitectureNoFunctionLocalMustCompile ensures regular expressions are compiled once at
// package scope rather than inside function bodies on hot or repeated paths.
func TestArchitectureNoFunctionLocalMustCompile(t *testing.T) {
	files := loadRepoGoFiles(t)
	var violations []string

	for _, f := range files {
		if f.isTest {
			continue
		}
		hasRegexp := false
		for _, impPath := range f.imports {
			if impPath == "regexp" {
				hasRegexp = true
				break
			}
		}
		if !hasRegexp {
			continue
		}

		checkBody := func(body *ast.BlockStmt) {
			if body == nil {
				return
			}
			ast.Inspect(body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				ident, ok := sel.X.(*ast.Ident)
				if !ok {
					return true
				}
				if f.imports[ident.Name] == "regexp" && (sel.Sel.Name == "MustCompile" || sel.Sel.Name == "MustCompilePOSIX") {
					pos := f.fset.Position(call.Pos())
					violations = append(violations, pos.String()+": hoist "+ident.Name+"."+sel.Sel.Name+" to package scope")
				}
				return true
			})
		}

		for _, decl := range f.file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Name.Name == "init" {
				continue
			}
			checkBody(fn.Body)
		}
	}

	if len(violations) > 0 {
		sort.Strings(violations)
		t.Fatalf("function-local regexp.MustCompile violations:\n%s", strings.Join(violations, "\n"))
	}
}
