package ext

import (
	"fmt"
	"strings"
)

// FormatInfo renders a full table from this catalog entry.
func (e *Extension) FormatInfo() string {
	info := e.ToInfoData()
	var sb strings.Builder

	// Top border
	sb.WriteString("╭──────────────────────────────────────────────────────────────────────────────────────────────╮\n")

	// Name
	fmt.Fprintf(&sb, "│ %-92s │\n", info.Name)
	sb.WriteString("├──────────────────────────────────────────────────────────────────────────────────────────────┤\n")

	// Description
	fmt.Fprintf(&sb, "│ %-92s │\n", truncate(info.Description, 92))
	sb.WriteString("├──────────────┬───────────────────────────────────────────────────────────────────────────────┤\n")

	// Basic info
	fmt.Fprintf(&sb, "│ Extension    │ %-77s │\n", info.Name)
	fmt.Fprintf(&sb, "│ Package      │ %-77s │\n", info.Pkg)
	fmt.Fprintf(&sb, "│ Leading Ext  │ %-77s │\n", info.LeadExt)
	fmt.Fprintf(&sb, "│ Category     │ %-77s │\n", info.Category)
	fmt.Fprintf(&sb, "│ License      │ %-77s │\n", info.License)
	fmt.Fprintf(&sb, "│ Language     │ %-77s │\n", info.Language)
	fmt.Fprintf(&sb, "│ Website      │ %-77s │\n", truncate(info.URL, 80))
	fmt.Fprintf(&sb, "│ Details      │ %-77s │\n", e.SummaryURL())
	if info.Source != "" {
		fmt.Fprintf(&sb, "│ Source       │ %-77s │\n", info.Source)
	}

	// Properties
	sb.WriteString("├──────────────┴───────────────────────────────────────────────────────────────────────────────┤\n")
	sb.WriteString("│ Properties                                                                                   │\n")
	sb.WriteString("├──────────────┬────────────┬─────────────┬───────────┬────────────┬─────────────┬─────────────┤\n")
	sb.WriteString("│  Attributes  │ Has Binary │ Has Library │ Need Load │ Create DDL │ Relocatable │   Trusted   │\n")
	sb.WriteString("├──────────────┼────────────┼─────────────┼───────────┼────────────┼─────────────┼─────────────┤\n")
	fmt.Fprintf(&sb, "│%s│%s│%s│%s│%s│%s│%s│\n",
		centerStr(e.GetFlag(), 14),
		centerStr(yesNo(info.Properties.HasBin), 12),
		centerStr(yesNo(info.Properties.HasLib), 13),
		centerStr(yesNo(info.Properties.NeedLoad), 11),
		centerStr(yesNo(info.Properties.NeedDDL), 12),
		centerStr(triStateTF(info.Properties.Relocatable), 13),
		centerStr(triStateTF(info.Properties.Trusted), 13))
	sb.WriteString("├──────────────┴────────────┴─────────────┴───────────┴────────────┴─────────────┴─────────────┤\n")

	// Relationship section
	sb.WriteString("│ Relationship                                                                                 │\n")
	sb.WriteString("├──────────────┬───────────────────────────────────────────────────────────────────────────────┤\n")
	fmt.Fprintf(&sb, "│ Requires:    │ %-77s │\n", truncate(strings.Join(info.Requires, ", "), 77))
	// Standalone entries can have a dependency index without a name index.
	fmt.Fprintf(&sb, "│ Required By: │ %-77s │\n", truncate(strings.Join(e.DependsOn(), ", "), 77))
	fmt.Fprintf(&sb, "│ See Also:    │ %-77s │\n", truncate(strings.Join(info.SeeAlso, ", "), 77))
	sb.WriteString("├──────────────┴───────────────────────────────────────────────────────────────────────────────┤\n")

	// EXT Summary section
	sb.WriteString("│ EXT Summary                                                                                  │\n")
	sb.WriteString("├──────────────┬───────────────────────────────────────────────────────────────────────────────┤\n")
	fmt.Fprintf(&sb, "│ Repository   │ %-77s │\n", e.Repo)
	fmt.Fprintf(&sb, "│ Version      │ %-77s │\n", info.Version)
	fmt.Fprintf(&sb, "│ PG Version   │ %-77s │\n", strings.Join(info.PgVer, ", "))
	fmt.Fprintf(&sb, "│ Schemas      │ %-77s │\n", truncate(strings.Join(info.Schemas, ", "), 77))
	sb.WriteString("├──────────────┴───────────────────────────────────────────────────────────────────────────────┤\n")

	writeInfoPackage(&sb, "RPM", info.RpmPackage)
	writeInfoPackage(&sb, "DEB", info.DebPackage)

	// Operation section
	sb.WriteString("│ Operation                                                                                    │\n")
	sb.WriteString("├──────────────┬───────────────────────────────────────────────────────────────────────────────┤\n")
	fmt.Fprintf(&sb, "│ INSTALL      │ %-77s │\n", info.Operations.Install)
	if info.Operations.Config != "" {
		fmt.Fprintf(&sb, "│ CONFIG       │ %-77s │\n", info.Operations.Config)
	}
	if info.Operations.Create != "" {
		fmt.Fprintf(&sb, "│ CREATE       │ %-77s │\n", info.Operations.Create)
	}
	fmt.Fprintf(&sb, "│ BUILD        │ %-77s │\n", info.Operations.Build)

	// Comments (only if comment exists)
	if info.Comment != "" {
		sb.WriteString("├──────────────┴───────────────────────────────────────────────────────────────────────────────┤\n")
		fmt.Fprintf(&sb, "│ Comment: %-83s │\n", truncate(info.Comment, 83))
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
