/*
Copyright 2018-2026 Ruohang Feng <rh@vonng.com>
*/
package ext

import (
	"fmt"
	"pig/internal/config"
	"pig/internal/output"
	"pig/internal/pgver"
	"slices"
	"sort"
	"strconv"
	"strings"
)

/********************
 * Text() Methods for DTOs
 * Implement output.Texter interface for text-mode rendering
 ********************/

func writeExtensionPackageAction(sb *strings.Builder, action string, packages []string, pgVersion int) {
	if len(packages) == 0 {
		return
	}
	sb.WriteString(fmt.Sprintf("%s %d package(s) for PostgreSQL %d:\n", action, len(packages), pgVersion))
	for _, pkg := range packages {
		sb.WriteString(fmt.Sprintf("  - %s\n", pkg))
	}
}

func writeFailedAndDuration(sb *strings.Builder, failed []*FailedExtItem, durationMs int64) {
	if len(failed) > 0 {
		sb.WriteString(fmt.Sprintf("Failed %d package(s):\n", len(failed)))
		for _, item := range failed {
			if item == nil {
				continue
			}
			sb.WriteString(fmt.Sprintf("  - %s: %s\n", item.Name, item.Error))
		}
	}
	if durationMs > 0 {
		sb.WriteString(fmt.Sprintf("Duration: %dms\n", durationMs))
	}
}

// Text returns a human-readable tabulated extension list.
// Matches output quality of TabulteCommon/TabulteVersion.
func (d *ExtensionListData) Text() string {
	if d == nil {
		return ""
	}
	if d.PgVersion > 0 {
		return extensionListText(d.versionedRows(), d.Extensions, []string{"Name", "Status", "Version", "Cate", "Flags", "License", "Repo", "PGVer", "Package", "Description"})
	}
	return extensionListText(d.commonRows(), d.Extensions, []string{"Name", "Version", "Cate", "Flags", "License", "RPM", "DEB", "PG Ver", "Description"})
}

func extensionListText(rows [][]string, extensions []*ExtensionSummary, headers []string) string {
	if ShowPkg {
		headers[0] = "Pkg"
	}
	return output.RenderTable(headers, rows) + fmt.Sprintf("\n(%d Rows)", len(extensions))
}

func (d *ExtensionListData) versionedRows() [][]string {
	rows := make([][]string, 0, len(d.Extensions))
	for _, ext := range d.Extensions {
		if ext == nil {
			continue
		}
		pkg := ext.PackageName
		if strings.Contains(pkg, "$v") {
			pkg = fmt.Sprintf("[%s]", pkg)
		}
		rows = append(rows, []string{extensionListFirstColumn(ext), ext.Status, ext.Version, ext.Category,
			flagsFromSummary(ext), ext.License, ext.Repo, compactExtensionVersions(ext), pkg, truncateDesc(ext.Description, false)})
	}
	return rows
}

func (d *ExtensionListData) commonRows() [][]string {
	rows := make([][]string, 0, len(d.Extensions))
	for _, ext := range d.Extensions {
		if ext == nil {
			continue
		}
		rpmRepo, debRepo := extensionRepos(ext.Name)
		rows = append(rows, []string{extensionListFirstColumn(ext), ext.Version, ext.Category, flagsFromSummary(ext),
			ext.License, rpmRepo, debRepo, compactExtensionVersions(ext), truncateDesc(ext.Description, true)})
	}
	return rows
}

func extensionListFirstColumn(ext *ExtensionSummary) string {
	if ShowPkg {
		return ext.Pkg
	}
	return ext.Name
}

func compactExtensionVersions(ext *ExtensionSummary) string {
	if len(ext.PgVer) == 0 {
		return ""
	}
	return CompactVersion(ext.PgVer)
}

func extensionRepos(name string) (string, string) {
	if Catalog != nil {
		if ext, ok := Catalog.ExtNameMap[name]; ok {
			return ext.RpmRepo, ext.DebRepo
		}
	}
	return "", ""
}

// flagsFromSummary reconstructs flag string from summary.
// Since ExtensionSummary doesn't carry flag details, look up from catalog.
func flagsFromSummary(s *ExtensionSummary) string {
	if s == nil {
		return ""
	}
	if Catalog != nil {
		if e, ok := Catalog.ExtNameMap[s.Name]; ok {
			return e.GetFlag()
		}
	}
	return ""
}

// Text returns a human-readable formatted extension info.
func (d *ExtensionInfoData) Text() string {
	if d == nil {
		return ""
	}
	// The full table belongs to a catalog entry. A package alias can select
	// a different row from the name index, even within the same package.
	if entry := d.matchingCatalogEntry(); entry != nil {
		return entry.FormatInfo()
	}
	// Fallback: build a simplified text representation from DTO data
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("Extension: %s (%s)\n", d.Name, d.Pkg))
	sb.WriteString(fmt.Sprintf("  Category: %s  License: %s  Language: %s\n", d.Category, d.License, d.Language))
	sb.WriteString(fmt.Sprintf("  Version: %s  PG: %s\n", d.Version, strings.Join(d.PgVer, ", ")))
	sb.WriteString(fmt.Sprintf("  Description: %s\n", d.Description))
	if d.URL != "" {
		sb.WriteString(fmt.Sprintf("  URL: %s\n", d.URL))
	}
	if d.Operations != nil {
		sb.WriteString(fmt.Sprintf("  Install: %s\n", d.Operations.Install))
		if d.Operations.Config != "" {
			sb.WriteString(fmt.Sprintf("  Config: %s\n", d.Operations.Config))
		}
		if d.Operations.Create != "" {
			sb.WriteString(fmt.Sprintf("  Create: %s\n", d.Operations.Create))
		}
	}
	return sb.String()
}

func (d *ExtensionInfoData) matchingCatalogEntry() *Extension {
	if Catalog == nil {
		return nil
	}
	if d.catalogRow != nil {
		if !d.matchesCatalogSnapshot(d.catalogRow) || !slices.Equal(d.RequiredBy, d.catalogRequiredBy) {
			return nil
		}
		if catalogContainsRow(Catalog, d.catalogRow) {
			return d.catalogRow
		}
	}
	if d.lookupKey != "" {
		var reloaded *Extension
		if d.lookupByPkg {
			reloaded = Catalog.ExtPkgMap[d.lookupKey]
		} else {
			reloaded = Catalog.ExtNameMap[d.lookupKey]
		}
		if reloaded != nil && reloaded.Name == d.Name && reloaded.Pkg == d.Pkg && reloaded.Version == d.Version {
			return reloaded
		}
	}
	var matches []*Extension
	for _, entry := range []*Extension{Catalog.ExtNameMap[d.Name], Catalog.ExtPkgMap[d.Pkg]} {
		if entry == nil || entry.Name != d.Name || entry.Pkg != d.Pkg || entry.Version != d.Version || slices.Contains(matches, entry) {
			continue
		}
		matches = append(matches, entry)
	}
	if len(matches) == 0 {
		return nil
	}
	if len(matches) == 1 {
		return matches[0]
	}
	best, bestScore, tied := matches[0], -1, false
	for _, entry := range matches {
		score := d.catalogEntryScore(entry)
		if score > bestScore {
			best, bestScore, tied = entry, score, false
		} else if score == bestScore {
			tied = true
		}
	}
	if tied {
		return nil
	}
	return best
}

func catalogContainsRow(cat *ExtensionCatalog, row *Extension) bool {
	if cat == nil || row == nil {
		return false
	}
	return cat.ExtNameMap[row.Name] == row || cat.ExtPkgMap[row.Pkg] == row
}

func (d *ExtensionInfoData) matchesCatalogSnapshot(entry *Extension) bool {
	if entry == nil || entry.Name != d.Name || entry.Pkg != d.Pkg || entry.Version != d.Version {
		return false
	}
	if entry.LeadExt != d.LeadExt || entry.Category != d.Category || entry.License != d.License ||
		entry.Lang != d.Language || entry.URL != d.URL || entry.Source != d.Source ||
		entry.EnDesc != d.Description || entry.ZhDesc != d.ZhDesc || entry.Comment != d.Comment {
		return false
	}
	return slices.Equal(entry.Requires, d.Requires) &&
		slices.Equal(entry.SeeAlso, d.SeeAlso) &&
		slices.Equal(entry.Schemas, d.Schemas) &&
		slices.Equal(filterActivePGVersionStrings(entry.PgVer), d.PgVer) &&
		d.propertiesEqual(entry) &&
		d.operationsEqual(entry) &&
		packageInfoEqual(d.RpmPackage, catalogPackageInfo(entry.RpmPkg, entry.RpmRepo, entry.RpmVer, entry.RpmPg, entry.RpmDeps)) &&
		packageInfoEqual(d.DebPackage, catalogPackageInfo(entry.DebPkg, entry.DebRepo, entry.DebVer, entry.DebPg, entry.DebDeps))
}

func (d *ExtensionInfoData) catalogEntryScore(entry *Extension) int {
	score := 0
	for _, match := range []bool{
		entry.EnDesc == d.Description,
		entry.ZhDesc == d.ZhDesc,
		entry.LeadExt == d.LeadExt,
		entry.Category == d.Category,
		entry.License == d.License,
		entry.Lang == d.Language,
		entry.URL == d.URL,
		entry.Source == d.Source,
		entry.Comment == d.Comment,
		slices.Equal(entry.Requires, d.Requires),
		slices.Equal(entry.SeeAlso, d.SeeAlso),
		slices.Equal(entry.Schemas, d.Schemas),
		slices.Equal(filterActivePGVersionStrings(entry.PgVer), d.PgVer),
		d.propertiesEqual(entry),
		d.operationsEqual(entry),
		packageInfoEqual(d.RpmPackage, catalogPackageInfo(entry.RpmPkg, entry.RpmRepo, entry.RpmVer, entry.RpmPg, entry.RpmDeps)),
		packageInfoEqual(d.DebPackage, catalogPackageInfo(entry.DebPkg, entry.DebRepo, entry.DebVer, entry.DebPg, entry.DebDeps)),
	} {
		if match {
			score++
		}
	}
	return score
}

func (d *ExtensionInfoData) operationsEqual(entry *Extension) bool {
	if d.Operations == nil || entry == nil {
		return false
	}
	wantConfig := ""
	if entry.NeedLoad {
		libName := entry.GetExtraString("lib")
		if libName == "" {
			libName = entry.Name
		}
		wantConfig = fmt.Sprintf("shared_preload_libraries = '%s'", libName)
	}
	wantCreate := ""
	if entry.NeedDDL {
		if len(entry.Requires) > 0 {
			wantCreate = fmt.Sprintf("CREATE EXTENSION %s CASCADE;", entry.Name)
		} else {
			wantCreate = fmt.Sprintf("CREATE EXTENSION %s;", entry.Name)
		}
	}
	return d.Operations.Install == "pig ext add "+entry.commandPackage() &&
		d.Operations.Build == entry.GetBuildCommand() &&
		d.Operations.Config == wantConfig &&
		d.Operations.Create == wantCreate
}

func (d *ExtensionInfoData) propertiesEqual(entry *Extension) bool {
	if d.Properties == nil {
		return false
	}
	return entry.HasBin == d.Properties.HasBin &&
		entry.HasLib == d.Properties.HasLib &&
		entry.NeedLoad == d.Properties.NeedLoad &&
		entry.NeedDDL == d.Properties.NeedDDL &&
		entry.Relocatable == d.Properties.Relocatable &&
		entry.Trusted == d.Properties.Trusted
}

func packageInfoEqual(a, b *PackageInfo) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Package == b.Package &&
		a.Repository == b.Repository &&
		a.Version == b.Version &&
		slices.Equal(a.PgVer, b.PgVer) &&
		slices.Equal(a.Deps, b.Deps)
}

// Text returns a human-readable extension status summary.
// Matches output quality of ExtensionStatus().
func (d *ExtensionStatusData) Text() string {
	if d == nil {
		return ""
	}

	var sb strings.Builder
	writePgInfoSummary(&sb, d.PgInfo)

	if d.Summary != nil {
		nonContribCnt := 0
		parts := make([]string, 0)
		for repo, count := range d.Summary.ByRepo {
			if repo != "CONTRIB" {
				nonContribCnt += count
				parts = append(parts, fmt.Sprintf("%s %d", repo, count))
			}
		}
		contribCnt := d.Summary.ByRepo["CONTRIB"]
		sort.Strings(parts)
		fmt.Fprintf(&sb, "\nExtension Stat: %d Installed (%s) + %d CONTRIB = %d Total\n",
			nonContribCnt, strings.Join(parts, ", "), contribCnt, d.Summary.TotalInstalled)
	}

	if len(d.Extensions) > 0 {
		headers := []string{"Name", "Version", "Cate", "Flags", "License", "Repo", "Package", "Description"}
		if ShowPkg {
			headers[0] = "Pkg"
		}
		rows := make([][]string, 0, len(d.Extensions))
		for _, ext := range d.Extensions {
			if ext == nil {
				continue
			}
			rows = append(rows, []string{extensionListFirstColumn(ext), ext.Version, ext.Category, flagsFromSummary(ext), ext.License, ext.Repo, ext.PackageName, truncateDesc(ext.Description, false)})
		}
		sb.WriteString("\n")
		sb.WriteString(output.RenderTable(headers, rows))
		fmt.Fprintf(&sb, "\n(%d Rows)", len(d.Extensions))
	}

	if len(d.NotFound) > 0 {
		fmt.Fprintf(&sb, "\nNot found in catalog: %s", strings.Join(d.NotFound, ", "))
	}

	return sb.String()
}

// Text returns a human-readable scan result.
// Matches output quality of PostgresInstallSummary + ExtensionInstallSummary.
func (d *ScanResultData) Text() string {
	if d == nil {
		return ""
	}

	var sb strings.Builder
	writePgInfoSummary(&sb, d.PgInfo)

	if len(d.Extensions) > 0 {
		headers := []string{"Name", "Version", "Description", "Meta"}
		rows := make([][]string, 0, len(d.Extensions))
		for _, ext := range d.Extensions {
			if ext == nil {
				continue
			}
			meta := ""
			if len(ext.ControlMeta) > 0 {
				metaParts := make([]string, 0, len(ext.ControlMeta))
				for k, v := range ext.ControlMeta {
					metaParts = append(metaParts, fmt.Sprintf("%s=%s", k, v))
				}
				meta = strings.Join(metaParts, " ")
			}
			if len(ext.Libraries) > 0 {
				if meta != "" {
					meta += " "
				}
				meta += "lib=" + strings.Join(ext.Libraries, ", ")
			}
			rows = append(rows, []string{ext.Name, ext.Version, truncateDesc(ext.Description, true), meta})
		}
		sb.WriteString("\n")
		sb.WriteString(output.RenderTable(headers, rows))
	}

	// Unmatched/encoding/builtin libs
	if len(d.EncodingLibs) > 0 {
		sort.Strings(d.EncodingLibs)
		sb.WriteString(fmt.Sprintf("\nEncoding Libs: %s", strings.Join(d.EncodingLibs, ", ")))
	}
	if len(d.BuiltInLibs) > 0 {
		sort.Strings(d.BuiltInLibs)
		sb.WriteString(fmt.Sprintf("\nBuilt-in Libs: %s", strings.Join(d.BuiltInLibs, ", ")))
	}
	if len(d.UnmatchedLibs) > 0 {
		sort.Strings(d.UnmatchedLibs)
		sb.WriteString(fmt.Sprintf("\nUnmatched Shared Libraries: %s", strings.Join(d.UnmatchedLibs, ", ")))
	}

	return sb.String()
}

// Text returns a human-readable availability matrix.
// Matches output quality of PrintAvailability/PrintGlobalAvailability.
func (d *ExtensionAvailData) Text() string {
	if d == nil {
		return ""
	}

	// Single extension mode
	if d.Extension != "" {
		return d.textSingleExtension()
	}

	// Global availability mode
	return d.textGlobalAvailability()
}

func (d *ExtensionAvailData) textSingleExtension() string {
	if d == nil {
		return ""
	}

	// Try to use the rich matrix display from the Extension object
	if Catalog != nil {
		if e, ok := Catalog.ExtNameMap[d.Extension]; ok {
			var sb strings.Builder
			sb.WriteString(fmt.Sprintf("\n%s (%s) - %s\n", e.Name, e.Pkg, e.EnDesc))

			leadExt := getLeadExtension(e)
			if leadExt != e {
				sb.WriteString(fmt.Sprintf("(Matrix data from lead extension: %s)\n", leadExt.Name))
			}

			matrix := leadExt.GetPkgMatrix()
			if len(matrix) == 0 {
				sb.WriteString("No availability matrix data available")
				return sb.String()
			}

			// Info line
			if ver := matrix.LatestVersion(); ver != "" {
				sb.WriteString("Latest: " + ver + " | ")
			}
			sb.WriteString(matrix.Summary())
			if pgVers := leadExt.GetPGVersions(); len(pgVers) > 0 {
				pgStrs := make([]string, len(pgVers))
				for i, pg := range pgVers {
					pgStrs[i] = fmt.Sprintf("PG%d", pg)
				}
				sb.WriteString(", " + strings.Join(pgStrs, ", "))
			}
			sb.WriteString(fmt.Sprintf("\nDetails: %s/ext/e/%s  %s\n\n", config.PigstyIO, e.Name, colorLegend()))
			sb.WriteString(matrix.TabulateAvailability())
			return sb.String()
		}
	}

	// Fallback: simple text from DTO data
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("Extension: %s\n", d.Extension))
	if d.LatestVer != "" {
		sb.WriteString(fmt.Sprintf("Latest: %s | %s\n", d.LatestVer, d.Summary))
	}
	if len(d.Matrix) > 0 {
		headers := []string{"OS", "Arch", "PG", "State", "Version", "Org"}
		rows := make([][]string, 0, len(d.Matrix))
		for _, entry := range d.Matrix {
			if entry == nil {
				continue
			}
			rows = append(rows, []string{entry.OS, entry.Arch, fmt.Sprintf("%d", entry.PG), entry.State, entry.Version, entry.Org})
		}
		sb.WriteString(output.RenderTable(headers, rows))
	}
	return sb.String()
}

func (d *ExtensionAvailData) textGlobalAvailability() string {
	if d == nil {
		return ""
	}

	// Try to use the rich global display
	if Catalog != nil && len(Catalog.Extensions) > 0 {
		var sb strings.Builder
		osCode := d.OSCode
		arch := d.Arch
		if osCode == "" {
			osCode = config.OSCode
		}
		if arch == "" {
			arch = config.OSArch
		}
		if norm, ok := config.NormalizeArch(arch); ok {
			arch = norm
		}

		if !validOSCodes[osCode] {
			sb.WriteString(fmt.Sprintf("\nNote: Current OS '%s' is not a supported Linux distribution.\n", osCode))
			sb.WriteString("Supported OS: el8, el9, el10, d12, d13, u22, u24, u26\n")
			sb.WriteString("Showing matrix for el9.x86_64 as example:\n")
			osCode, arch = "el9", "amd64"
		}

		var packages []*Extension
		for _, ext := range Catalog.Extensions {
			if ext.Contrib || !ext.Lead {
				continue
			}
			packages = append(packages, ext)
		}

		osName := osFullName(osCode, arch)
		sb.WriteString(fmt.Sprintf("\nExtension Availability on %s : %s/ext/os/%s\n", osName, config.PigstyIO, osName))
		sb.WriteString(fmt.Sprintf("Showing %d packages with %d extensions  %s\n\n", len(packages), Catalog.ExtensionCount(), colorLegend()))

		sort.Slice(packages, func(i, j int) bool {
			return packages[i].ID < packages[j].ID
		})

		sb.WriteString(tabulateGlobalMatrix(packages, osCode, arch, d.globalMatrixMajors(osCode)))
		return sb.String()
	}

	// Fallback: simple text from DTO data
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("Packages available on %s.%s: %d\n", d.OSCode, d.Arch, d.PackageCount))
	if len(d.Packages) > 0 {
		headers := []string{"Pkg", "Versions"}
		rows := make([][]string, 0, len(d.Packages))
		for _, pkg := range d.Packages {
			if pkg == nil {
				continue
			}
			verParts := make([]string, 0, len(pkg.Versions))
			for pg, ver := range pkg.Versions {
				verParts = append(verParts, fmt.Sprintf("%s:%s", pg, ver))
			}
			sort.Strings(verParts)
			rows = append(rows, []string{pkg.Pkg, strings.Join(verParts, " ")})
		}
		sb.WriteString(output.RenderTable(headers, rows))
	}
	return sb.String()
}

func (d *ExtensionAvailData) globalMatrixMajors(osCode string) []int {
	var majors []int
	for _, pg := range pgver.ActiveMajors {
		key := strconv.Itoa(pg)
		if pgver.SupportsOS(osCode, pg) || slices.ContainsFunc(d.Packages, func(pkg *PackageAvailability) bool {
			if pkg == nil {
				return false
			}
			_, ok := pkg.Versions[key]
			return ok
		}) {
			majors = append(majors, pg)
		}
	}
	return majors
}

// Text returns a human-readable summary of extension add operation.
func (d *ExtensionAddData) Text() string {
	if d == nil {
		return ""
	}
	var sb strings.Builder
	if len(d.Installed) > 0 {
		sb.WriteString(fmt.Sprintf("Installed %d package(s) for PostgreSQL %d:\n", len(d.Installed), d.PgVersion))
		for _, item := range d.Installed {
			if item == nil {
				continue
			}
			sb.WriteString(fmt.Sprintf("  - %s (%s)\n", item.Name, item.Package))
		}
	}
	writeFailedAndDuration(&sb, d.Failed, d.DurationMs)
	return sb.String()
}

// Text returns a human-readable summary of extension remove operation.
func (d *ExtensionRmData) Text() string {
	if d == nil {
		return ""
	}
	var sb strings.Builder
	writeExtensionPackageAction(&sb, "Removed", d.Removed, d.PgVersion)
	writeFailedAndDuration(&sb, d.Failed, d.DurationMs)
	return sb.String()
}

// Text returns a human-readable summary of extension update operation.
func (d *ExtensionUpdateData) Text() string {
	if d == nil {
		return ""
	}
	var sb strings.Builder
	writeExtensionPackageAction(&sb, "Updated", d.Updated, d.PgVersion)
	writeFailedAndDuration(&sb, d.Failed, d.DurationMs)
	return sb.String()
}

// Text returns a human-readable summary of extension import operation.
func (d *ImportResultData) Text() string {
	if d == nil {
		return ""
	}
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("Import to %s for PostgreSQL %d:\n", d.RepoDir, d.PgVersion))
	if len(d.Downloaded) > 0 {
		sb.WriteString(fmt.Sprintf("  Downloaded %d package(s):\n", len(d.Downloaded)))
		for _, pkg := range d.Downloaded {
			sb.WriteString(fmt.Sprintf("    - %s\n", pkg))
		}
	}
	if len(d.Failed) > 0 {
		sb.WriteString(fmt.Sprintf("  Failed %d package(s):\n", len(d.Failed)))
		for _, pkg := range d.Failed {
			sb.WriteString(fmt.Sprintf("    - %s\n", pkg))
		}
	}
	if d.DurationMs > 0 {
		sb.WriteString(fmt.Sprintf("Duration: %dms\n", d.DurationMs))
	}
	return sb.String()
}

// Text returns a human-readable summary of link operation.
func (d *LinkResultData) Text() string {
	if d == nil {
		return ""
	}
	var sb strings.Builder
	if d.Action == "unlink" {
		sb.WriteString(fmt.Sprintf("Unlinked PostgreSQL from %s\n", d.SymlinkPath))
	} else {
		sb.WriteString(fmt.Sprintf("Linked %s -> %s\n", d.SymlinkPath, d.PgHome))
	}
	sb.WriteString(fmt.Sprintf("Profile: %s\n", d.ProfilePath))
	if d.ActivatedCmd != "" {
		sb.WriteString(fmt.Sprintf("Activate: %s\n", d.ActivatedCmd))
	}
	return sb.String()
}

// Text returns a human-readable summary of catalog reload operation.
func (d *ReloadResultData) Text() string {
	if d == nil {
		return ""
	}
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("Reloaded catalog from %s\n", d.SourceURL))
	sb.WriteString(fmt.Sprintf("  Extensions: %d\n", d.ExtensionCount))
	sb.WriteString(fmt.Sprintf("  Saved to: %s\n", d.CatalogPath))
	if d.DurationMs > 0 {
		sb.WriteString(fmt.Sprintf("  Duration: %dms\n", d.DurationMs))
	}
	return sb.String()
}

func truncateDesc(desc string, ellipsis bool) string {
	if len(desc) <= 64 {
		return desc
	}
	if ellipsis {
		return desc[:64] + "..."
	}
	return desc[:64]
}

func writePgInfoSummary(sb *strings.Builder, info *PostgresInfo) {
	if info == nil {
		return
	}
	fmt.Fprintf(sb, "PostgreSQL %d: %s\n", info.MajorVersion, info.Version)
	fmt.Fprintf(sb, "  Binary: %s\n", info.BinDir)
	fmt.Fprintf(sb, "  Extension: %s\n", info.ExtensionDir)
}
