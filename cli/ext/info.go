package ext

import (
	"fmt"
	"strings"
)

// FormatInfo returns a formatted string of extension information
func (e *Extension) FormatInfo() string {
	info := e.ToInfoData()
	// A standalone entry can have a dependency index without a name index.
	info.RequiredBy = e.DependsOn()
	return info.formatCatalogInfo(e)
}

func (d *ExtensionInfoData) formatCatalogInfo(entry *Extension) string {
	var sb strings.Builder

	// Top border
	sb.WriteString("╭──────────────────────────────────────────────────────────────────────────────────────────────╮\n")

	// Name
	fmt.Fprintf(&sb, "│ %-92s │\n", d.Name)
	sb.WriteString("├──────────────────────────────────────────────────────────────────────────────────────────────┤\n")

	// Description
	fmt.Fprintf(&sb, "│ %-92s │\n", truncate(d.Description, 92))
	sb.WriteString("├──────────────┬───────────────────────────────────────────────────────────────────────────────┤\n")

	// Basic info
	fmt.Fprintf(&sb, "│ Extension    │ %-77s │\n", d.Name)
	fmt.Fprintf(&sb, "│ Package      │ %-77s │\n", d.Pkg)
	fmt.Fprintf(&sb, "│ Leading Ext  │ %-77s │\n", d.LeadExt)
	fmt.Fprintf(&sb, "│ Category     │ %-77s │\n", d.Category)
	fmt.Fprintf(&sb, "│ License      │ %-77s │\n", d.License)
	fmt.Fprintf(&sb, "│ Language     │ %-77s │\n", d.Language)
	fmt.Fprintf(&sb, "│ Website      │ %-77s │\n", truncate(d.URL, 80))
	fmt.Fprintf(&sb, "│ Details      │ %-77s │\n", entry.SummaryURL())
	if d.Source != "" {
		fmt.Fprintf(&sb, "│ Source       │ %-77s │\n", d.Source)
	}

	// Properties
	sb.WriteString("├──────────────┴───────────────────────────────────────────────────────────────────────────────┤\n")
	sb.WriteString("│ Properties                                                                                   │\n")
	sb.WriteString("├──────────────┬────────────┬─────────────┬───────────┬────────────┬─────────────┬─────────────┤\n")
	sb.WriteString("│  Attributes  │ Has Binary │ Has Library │ Need Load │ Create DDL │ Relocatable │   Trusted   │\n")
	sb.WriteString("├──────────────┼────────────┼─────────────┼───────────┼────────────┼─────────────┼─────────────┤\n")
	fmt.Fprintf(&sb, "│%s│%s│%s│%s│%s│%s│%s│\n",
		centerStr(entry.GetFlag(), 14),
		centerStr(yesNo(d.Properties.HasBin), 12),
		centerStr(yesNo(d.Properties.HasLib), 13),
		centerStr(yesNo(d.Properties.NeedLoad), 11),
		centerStr(yesNo(d.Properties.NeedDDL), 12),
		centerStr(triStateTF(d.Properties.Relocatable), 13),
		centerStr(triStateTF(d.Properties.Trusted), 13))
	sb.WriteString("├──────────────┴────────────┴─────────────┴───────────┴────────────┴─────────────┴─────────────┤\n")

	// Relationship section
	sb.WriteString("│ Relationship                                                                                 │\n")
	sb.WriteString("├──────────────┬───────────────────────────────────────────────────────────────────────────────┤\n")
	fmt.Fprintf(&sb, "│ Requires:    │ %-77s │\n", truncate(strings.Join(d.Requires, ", "), 77))
	fmt.Fprintf(&sb, "│ Required By: │ %-77s │\n", truncate(strings.Join(d.RequiredBy, ", "), 77))
	fmt.Fprintf(&sb, "│ See Also:    │ %-77s │\n", truncate(strings.Join(d.SeeAlso, ", "), 77))
	sb.WriteString("├──────────────┴───────────────────────────────────────────────────────────────────────────────┤\n")

	// EXT Summary section
	sb.WriteString("│ EXT Summary                                                                                  │\n")
	sb.WriteString("├──────────────┬───────────────────────────────────────────────────────────────────────────────┤\n")
	fmt.Fprintf(&sb, "│ Repository   │ %-77s │\n", entry.Repo)
	fmt.Fprintf(&sb, "│ Version      │ %-77s │\n", d.Version)
	fmt.Fprintf(&sb, "│ PG Version   │ %-77s │\n", strings.Join(d.PgVer, ", "))
	fmt.Fprintf(&sb, "│ Schemas      │ %-77s │\n", truncate(strings.Join(d.Schemas, ", "), 77))
	sb.WriteString("├──────────────┴───────────────────────────────────────────────────────────────────────────────┤\n")

	writeInfoPackage(&sb, "RPM", d.RpmPackage)
	writeInfoPackage(&sb, "DEB", d.DebPackage)

	// Operation section
	sb.WriteString("│ Operation                                                                                    │\n")
	sb.WriteString("├──────────────┬───────────────────────────────────────────────────────────────────────────────┤\n")
	fmt.Fprintf(&sb, "│ INSTALL      │ %-77s │\n", d.Operations.Install)
	if d.Operations.Config != "" {
		fmt.Fprintf(&sb, "│ CONFIG       │ %-77s │\n", d.Operations.Config)
	}
	if d.Operations.Create != "" {
		fmt.Fprintf(&sb, "│ CREATE       │ %-77s │\n", d.Operations.Create)
	}
	fmt.Fprintf(&sb, "│ BUILD        │ %-77s │\n", d.Operations.Build)

	// Comments (only if comment exists)
	if d.Comment != "" {
		sb.WriteString("├──────────────┴───────────────────────────────────────────────────────────────────────────────┤\n")
		fmt.Fprintf(&sb, "│ Comment: %-83s │\n", truncate(d.Comment, 83))
		sb.WriteString("╰──────────────────────────────────────────────────────────────────────────────────────────────╯")
	} else {
		sb.WriteString("╰──────────────┴───────────────────────────────────────────────────────────────────────────────╯")
	}

	return sb.String()
}

func writeInfoPackage(sb *strings.Builder, kind string, pkg *PackageInfo) {
	if pkg == nil {
		return
	}
	fmt.Fprintf(sb, "│ %-92s │\n", kind+" Package")
	sb.WriteString("├──────────────┬───────────────────────────────────────────────────────────────────────────────┤\n")
	fmt.Fprintf(sb, "│ Package      │ %-77s │\n", pkg.Package)
	fmt.Fprintf(sb, "│ Repository   │ %-77s │\n", pkg.Repository)
	fmt.Fprintf(sb, "│ Version      │ %-77s │\n", pkg.Version)
	fmt.Fprintf(sb, "│ PG Version   │ %-77s │\n", strings.Join(pkg.PgVer, ", "))
	if len(pkg.Deps) > 0 {
		fmt.Fprintf(sb, "│ Dependency   │ %-77s │\n", truncate(strings.Join(pkg.Deps, ", "), 77))
	}
	sb.WriteString("├──────────────┴───────────────────────────────────────────────────────────────────────────────┤\n")
}

// Helper functions

func truncate(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	if maxLen <= 3 {
		return s[:maxLen]
	}
	return s[:maxLen-3] + "..."
}

// GetExtraString returns a string value from the Extra map
func (e *Extension) GetExtraString(key string) string {
	if e.Extra == nil {
		return ""
	}
	if val, ok := e.Extra[key]; ok {
		if s, ok := val.(string); ok {
			return s
		}
	}
	return ""
}

// GetExtraBool returns a bool value from the Extra map
func (e *Extension) GetExtraBool(key string) bool {
	if e.Extra == nil {
		return false
	}
	if val, ok := e.Extra[key]; ok {
		if b, ok := val.(bool); ok {
			return b
		}
	}
	return false
}

// Use the canonical kernel alias in install and build examples.
func (e *Extension) commandPackage() string {
	if e.Pkg == "openhalo" {
		return "openhalo-19"
	}
	return e.Pkg
}

// GetBuildCommand returns the BUILD command with appropriate comment
func (e *Extension) GetBuildCommand() string {
	hasRpm := e.GetExtraBool("rpm")
	hasDeb := e.GetExtraBool("deb")

	if hasRpm && hasDeb {
		return fmt.Sprintf("pig build pkg %s;  # build rpm / deb", e.commandPackage())
	} else if hasRpm {
		return fmt.Sprintf("pig build pkg %s;  # build rpm", e.commandPackage())
	} else if hasDeb {
		return fmt.Sprintf("pig build pkg %s;  # build deb", e.commandPackage())
	}
	return "# no building spec available"
}
