package inventorycli

import (
	"fmt"
	"strings"

	"pig/internal/config"
	"pig/internal/output"
	"pig/inventory"
)

// SummaryData never contains raw variables or Ansible's effective state.
type SummaryData struct {
	Kind               string `json:"kind" yaml:"kind"`
	Inventory          string `json:"inventory" yaml:"inventory"`
	HostCount          int    `json:"host_count" yaml:"host_count"`
	GroupCount         int    `json:"group_count" yaml:"group_count"`
	Draft              bool   `json:"draft" yaml:"draft"`
	inventory.Topology `yaml:",inline"`
}

func (d *SummaryData) Text() string {
	lines := []string{d.Inventory}
	var rows [][]string
	for _, g := range d.Groups {
		if len(rows) == 12 {
			lines = append(lines, fmt.Sprintf("%d more groups in -o json", len(d.Groups)-len(rows)))
			break
		}
		var hosts []string
		for _, m := range g.Members {
			if len(hosts) == 3 {
				hosts = append(hosts, fmt.Sprintf("+%d", len(g.Members)-len(hosts)))
				break
			}
			hosts = append(hosts, strings.TrimSpace(m.Host+" "+m.PGRole))
		}
		rows = append(rows, []string{g.Name, strings.Join(g.Modules, ","), fmt.Sprint(len(g.Members)), strings.Join(hosts, ", ")})
	}
	if len(rows) != 0 {
		lines = append(lines, strings.TrimSuffix(output.RenderTable([]string{"GROUP", "MODULES", "N", "DECLARED MEMBERS"}, rows), "\n"))
	}
	if d.Draft {
		lines = append(lines, "Review "+d.ReviewReason()+" before deployment.")
	}
	return strings.Join(lines, "\n")
}

func Summary(path string) *output.Result {
	if err := config.CheckProjectPaths(path); err != nil {
		return output.Fail(output.CodeInventorySummaryInvalidArgs, err.Error())
	}
	doc, failure := loadStaticInventory(path, output.CodeInventorySummaryInvalidArgs)
	if failure != nil {
		return failure
	}
	t := doc.Topology()
	d := &SummaryData{Kind: "pig.inventory.summary/v1", Inventory: path, HostCount: len(t.Hosts), GroupCount: len(t.Groups), Draft: t.Draft(), Topology: t}
	return output.OK(fmt.Sprintf("Declared topology · Hosts %d · Groups %d", d.HostCount, d.GroupCount), d)
}
