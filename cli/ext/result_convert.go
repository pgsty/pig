/*
Copyright 2018-2026 Ruohang Feng <rh@vonng.com>
*/
package ext

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

/********************
 * Conversion Methods
 ********************/

// ToSummary converts an Extension to ExtensionSummary
func (e *Extension) ToSummary(pgVer int) *ExtensionSummary {
	if e == nil {
		return nil
	}
	status := "not_avail"
	if Postgres != nil && Postgres.ExtensionMap != nil && Postgres.ExtensionMap[e.Name] != nil {
		status = "installed"
	} else if e.Available(pgVer) {
		status = "available"
	}

	return &ExtensionSummary{
		Name:        e.Name,
		Pkg:         e.Pkg,
		Version:     e.Version,
		Category:    e.Category,
		License:     e.License,
		Repo:        e.RepoName(),
		Status:      status,
		PackageName: e.PackageName(pgVer),
		Description: e.EnDesc,
		PgVer:       filterActivePGVersionStrings(e.PgVer),
	}
}

// ToInfoData converts an Extension to ExtensionInfoData
func (e *Extension) ToInfoData() *ExtensionInfoData {
	if e == nil {
		return nil
	}

	// Get dependents safely (DependsOn requires Catalog to be initialized)
	var requiredBy []string
	catalog := ActiveCatalog()
	if catalog != nil && catalog.ExtNameMap != nil {
		requiredBy = e.DependsOn()
	}

	info := &ExtensionInfoData{
		Name:        e.Name,
		Pkg:         e.Pkg,
		LeadExt:     e.LeadExt,
		Category:    e.Category,
		License:     e.License,
		Language:    e.Lang,
		Version:     e.Version,
		URL:         e.URL,
		Source:      e.Source,
		Description: e.EnDesc,
		ZhDesc:      e.ZhDesc,
		Properties: &ExtensionProperties{
			HasBin:      e.HasBin,
			HasLib:      e.HasLib,
			NeedLoad:    e.NeedLoad,
			NeedDDL:     e.NeedDDL,
			Relocatable: e.Relocatable,
			Trusted:     e.Trusted,
		},
		Requires:   slices.Clone(e.Requires),
		RequiredBy: slices.Clone(requiredBy),
		SeeAlso:    slices.Clone(e.SeeAlso),
		PgVer:      filterActivePGVersionStrings(e.PgVer),
		Schemas:    slices.Clone(e.Schemas),
		Comment:    e.Comment,
		RpmPackage: catalogPackageInfo(e.RpmPkg, e.RpmRepo, e.RpmVer, e.RpmPg, e.RpmDeps),
		DebPackage: catalogPackageInfo(e.DebPkg, e.DebRepo, e.DebVer, e.DebPg, e.DebDeps),

		catalogRow:        e,
		catalogRequiredBy: requiredBy,
	}

	ops := e.operations()
	info.Operations = &ops
	return info
}

var simpleExtensionName = regexp.MustCompile(`^[a-z_][a-z0-9_]*$`)

func (e *Extension) operations() ExtensionOperations {
	install := e.commandPackage()
	// One source package can build a separate binary package for a member.
	if lead := getLeadExtension(e); lead.RpmPkg != e.RpmPkg || lead.DebPkg != e.DebPkg {
		install = e.Name
	}
	ops := ExtensionOperations{Install: "pig ext add " + install, Build: e.GetBuildCommand()}
	if e.NeedLoad {
		libName := e.GetExtraString("lib")
		if libName == "" {
			libName = e.Name
		}
		ops.Config = fmt.Sprintf("shared_preload_libraries = '%s'", libName)
	}
	if e.NeedDDL {
		name := e.Name
		if !simpleExtensionName.MatchString(name) {
			name = `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
		}
		if len(e.Requires) > 0 {
			name += " CASCADE"
		}
		ops.Create = "CREATE EXTENSION " + name + ";"
	}
	return ops
}

func catalogPackageInfo(name, repository, version string, majors, deps []string) *PackageInfo {
	if repository == "" {
		return nil
	}
	return &PackageInfo{
		Package:    name,
		Repository: repository,
		Version:    version,
		PgVer:      filterActivePGVersionStrings(majors),
		Deps:       slices.Clone(deps),
	}
}
