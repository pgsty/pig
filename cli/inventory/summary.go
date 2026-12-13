package inventorycli

import (
	"cmp"
	"fmt"
	"os"
	"strings"

	"pig/internal/config"
	"pig/internal/output"
	"pig/internal/utils"
	"pig/inventory"

	"golang.org/x/sys/unix"
)

// SummaryData never contains raw variables or Ansible's effective state.
type SummaryData struct {
	Kind               string `json:"kind" yaml:"kind"`
	Inventory          string `json:"inventory" yaml:"inventory"`
	HostCount          int    `json:"host_count" yaml:"host_count"`
	GroupCount         int    `json:"group_count" yaml:"group_count"`
	Draft              bool   `json:"draft" yaml:"draft"`
	inventory.Topology `yaml:",inline"`
	instances          map[string][]inventory.Instance
}

func Summary(path, module string) *output.Result {
	if err := config.CheckProjectPaths(path); err != nil {
		return output.Fail(output.CodeInventorySummaryInvalidArgs, err.Error())
	}
	doc, failure := loadStaticInventory(path, output.CodeInventorySummaryInvalidArgs)
	if failure != nil {
		return failure
	}
	if module != "" {
		return moduleSummary(path, module, doc.Instances(module)[module])
	}
	t := doc.Topology()
	d := &SummaryData{
		Kind: "pig.inventory.summary/v1", Inventory: path,
		HostCount: len(t.Hosts), GroupCount: len(t.Groups), Draft: t.Draft(), Topology: t,
	}
	if !config.IsStructuredOutput() {
		d.instances = doc.Instances("")
	}
	return output.OK(fmt.Sprintf("Declared topology · Hosts %d · Groups %d", d.HostCount, d.GroupCount), d)
}

func (d *SummaryData) Text() string {
	return d.Inventory + "\n" + d.table(output.IsColorEnabled(), summaryWidth())
}

const summaryDim = "\033[2m"

func summaryWidth() int {
	if size, err := unix.IoctlGetWinsize(int(os.Stdout.Fd()), unix.TIOCGWINSZ); err == nil && size.Col > 0 {
		return int(size.Col)
	}
	return 0
}

func summaryPaint(color bool, style, text string) string {
	if !color || style == "" {
		return text
	}
	return style + text + utils.ColorReset
}

func pgRoleColor(role string) string {
	switch role {
	case "primary":
		return utils.ColorOrange
	case "replica", "standby", "offline", "delayed":
		return utils.ColorGreen
	default:
		return ""
	}
}

func (d *SummaryData) rows(color bool) ([][]string, map[string]string) {
	var header []string
	for i, module := range inventory.SummaryModules() {
		if i < inventory.CoreModuleCount || len(d.instances[module]) > 0 {
			header = append(header, strings.ToUpper(module))
		}
	}
	rows := [][]string{header}
	byHost := make(map[string][]string, len(d.Hosts))
	for _, node := range d.instances["node"] {
		if node.Host == "" {
			continue
		}
		row := make([]string, len(header))
		row[0] = node.Host
		rows = append(rows, row)
		byHost[node.Host] = row
	}
	roles := make(map[string]string)
	for col, title := range header[1:] {
		i := col + 1
		module := strings.ToLower(title)
		for _, m := range d.instances[module] {
			if m.Name == "" || m.Host == "" {
				continue
			}
			row := byHost[m.Host]
			if module == "juice" || module == "app" {
				row[i] = strings.TrimPrefix(row[i]+","+m.Name, ",")
				continue
			}
			row[i] = mergeLabel(row[i], m.Name)
			if module == "pgsql" {
				roles[m.Host] = mergeLabel(roles[m.Host], m.PGRole)
			}
		}
	}
	for _, row := range rows[1:] {
		role := roles[row[0]]
		if row[1] == "?" {
			delete(roles, row[0])
		} else if role != "" && (!color || role != "primary" && role != "replica") {
			row[1] += " (" + role + ")"
		}
	}
	return rows, roles
}

func mergeLabel(current, next string) string {
	if current != "" && next != "" && current != next {
		return "?"
	}
	return cmp.Or(current, next)
}

func (d *SummaryData) table(color bool, width int) string {
	rows, roles := d.rows(color)
	// Measure the plain ASCII labels before applying terminal styles.
	widths := make([]int, len(rows[0]))
	for _, row := range rows {
		for i, cell := range row {
			widths[i] = max(widths[i], len(cell))
		}
	}
	// Repeat NODE if the full table would wrap on a narrow terminal. Pipes
	// always receive a single table, regardless of the number of modules.
	var out strings.Builder
	for next := 1; next < len(widths); {
		cols, padding, rule := tableColumns(widths, next, width)
		next += len(cols) - 1
		if out.Len() > 0 {
			out.WriteString("\n")
		}
		line := summaryPaint(color, summaryDim, "│")
		out.WriteString(summaryPaint(color, summaryDim, "╭"+rule+"╮") + "\n")
		for i, row := range rows {
			out.WriteString(line)
			for _, j := range cols {
				cell, style := row[j], ""
				switch {
				case i == 0:
					style = utils.ColorBold
				case cell == "":
					cell, style = "-", summaryDim
				case j == 1:
					style = pgRoleColor(roles[row[0]])
				}
				pad := widths[j] + padding - len(cell)
				out.WriteString(strings.Repeat(" ", pad/2))
				out.WriteString(summaryPaint(color, style, cell))
				out.WriteString(strings.Repeat(" ", pad-pad/2))
			}
			out.WriteString(line + "\n")
			if i == 0 && len(rows) > 1 {
				out.WriteString(summaryPaint(color, summaryDim, "├"+rule+"┤") + "\n")
			}
		}
		out.WriteString(summaryPaint(color, summaryDim, "╰"+rule+"╯"))
	}
	return out.String()
}

func tableColumns(widths []int, start, width int) (cols []int, padding int, rule string) {
	cols, total := []int{0}, widths[0]
	for i := start; i < len(widths); i++ {
		needed := total + widths[i] + 2*(len(cols)+1) + 2
		if width > 0 && needed > width && i > start {
			break
		}
		cols = append(cols, i)
		total += widths[i]
	}
	padding = 4
	if total+padding*len(cols)+2 > cmp.Or(width, 80) {
		padding = 2
	}
	return cols, padding, strings.Repeat("─", total+padding*len(cols))
}
