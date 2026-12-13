package inventorycli

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"

	"pig/internal/output"
	"pig/internal/pigstyparam"
	"pig/internal/utils"
	"pig/inventory"
)

type moduleData struct {
	Kind          string          `json:"kind" yaml:"kind"`
	Inventory     string          `json:"inventory" yaml:"inventory"`
	Module        string          `json:"module" yaml:"module"`
	ClusterCount  int             `json:"cluster_count" yaml:"cluster_count"`
	InstanceCount int             `json:"instance_count" yaml:"instance_count"`
	Clusters      []moduleCluster `json:"clusters" yaml:"clusters"`
}

type moduleCluster struct {
	settings      inventory.ClusterSettings
	name          string
	Groups        []string             `json:"groups,omitempty" yaml:"groups,omitempty"`
	InstanceCount int                  `json:"instance_count" yaml:"instance_count"`
	Instances     []inventory.Instance `json:"instances" yaml:"instances"`
}

func moduleSummary(path, module string, members []inventory.Instance) *output.Result {
	d := &moduleData{Kind: "pig.inventory.module/v1", Inventory: path, Module: module, Clusters: []moduleCluster{}}
	index := make(map[string]int)
	seen := make(map[[3]string]int)
	for _, m := range members {
		if m.Cluster == "" {
			continue
		}
		i, ok := index[m.Cluster]
		if !ok {
			i = len(d.Clusters)
			index[m.Cluster] = i
			d.Clusters = append(d.Clusters, moduleCluster{
				name: m.Cluster, settings: make(inventory.ClusterSettings), Instances: []inventory.Instance{},
			})
		}
		cluster := &d.Clusters[i]
		cluster.settings.Merge(m.ClusterSettings)
		m.ClusterSettings = nil
		if m.Group != "" && !slices.Contains(cluster.Groups, m.Group) {
			cluster.Groups = append(cluster.Groups, m.Group)
		}
		if m.Name == "" || m.Host == "" {
			continue
		}
		key := [3]string{m.Cluster, m.Host, m.Name}
		if j, ok := seen[key]; ok {
			cluster.Instances[j].MergeSettings(m)
			continue
		}
		seen[key] = len(cluster.Instances)
		cluster.Instances = append(cluster.Instances, m)
		cluster.InstanceCount++
		d.InstanceCount++
	}
	d.ClusterCount = len(d.Clusters)
	msg := strings.ToUpper(module) + " · " + summaryCount(d.ClusterCount, "cluster") + " · " + summaryCount(d.InstanceCount, "instance")
	return output.OK(msg, d)
}

func summaryCount(n int, what string) string {
	if n != 1 {
		what += "s"
	}
	return fmt.Sprintf("%d %s", n, what)
}

func (d *moduleData) Text() string {
	return d.detail(output.IsColorEnabled(), cmp.Or(summaryWidth(), 80))
}

func (d *moduleData) detail(color bool, width int) string {
	var out strings.Builder
	out.WriteString(d.Inventory)
	for _, c := range d.Clusters {
		title := summaryPaint(color, utils.ColorBold, c.name)
		out.WriteString("\n\n" + title + " · " + summaryCount(c.InstanceCount, "instance"))
		c.writeSettings(&out, color, width)
		nameWidth, ipWidth := 0, 0
		for _, m := range c.Instances {
			if m.Name != m.Host {
				nameWidth = max(nameWidth, len(m.Name))
			}
			ipWidth = max(ipWidth, len(m.Host))
		}
		indent := 3 + ipWidth + 2
		if nameWidth > 0 {
			indent += nameWidth + 2
		}
		for i, m := range c.Instances {
			branch := "├─ "
			if i == c.InstanceCount-1 {
				branch = "╰─ "
			}
			out.WriteString("\n" + summaryPaint(color, summaryDim, branch))
			if nameWidth > 0 {
				name := m.Name
				if name == m.Host {
					name = "-"
				}
				out.WriteString(summaryPaint(color, pgRoleColor(m.PGRole), name))
				out.WriteString(strings.Repeat(" ", nameWidth-len(name)+2))
			}
			out.WriteString(m.Host)
			if len(m.Settings) > 0 {
				writeInstanceSettings(&out, m.Settings, indent, ipWidth-len(m.Host)+2, width, color)
			}
		}
	}
	return out.String()
}

func writeInstanceSettings(out *strings.Builder, settings []string, indent, gap, width int, color bool) {
	col := indent - gap
	for _, setting := range settings {
		if col+gap+len(setting) > width {
			if indent+len(setting) > width {
				indent = 5
			}
			out.WriteString("\n")
			col, gap = 0, indent
		}
		out.WriteString(strings.Repeat(" ", gap))
		out.WriteString(paintSetting(color, setting))
		col, gap = col+gap+len(setting), 2
	}
}

func paintSetting(color bool, setting string) string {
	key, value, ok := strings.Cut(setting, "=")
	if !ok {
		return setting
	}
	if value == "<hidden>" {
		return summaryPaint(color, summaryDim, setting)
	}
	return summaryPaint(color, summaryDim, key+"=") + value
}

// Use the same section order as pigsty.default_var. Drop a redundant prefix
// in the module view, e.g. PG_BOOTSTRAP becomes BOOTSTRAP.
func settingSection(key string) string {
	p := pigstyparam.Lookup(key)
	prefix := strings.ToUpper(p.Module)
	if prefix == "PGSQL" {
		prefix = "PG"
	}
	return strings.TrimPrefix(p.Section, prefix+"_")
}

func (c moduleCluster) writeSettings(out *strings.Builder, color bool, width int) {
	if len(c.settings) == 0 {
		return
	}
	keys := slices.SortedFunc(maps.Keys(c.settings), func(a, b string) int {
		return cmp.Or(cmp.Compare(pigstyparam.Lookup(a).ID, pigstyparam.Lookup(b).ID), strings.Compare(a, b))
	})
	labelWidth := 0
	if width >= 60 && settingSection(keys[0]) != settingSection(keys[len(keys)-1]) {
		for _, key := range keys {
			labelWidth = max(labelWidth, len(settingSection(key))+2)
		}
	}
	indent := 3 + labelWidth
	col, section := 0, ""
	for _, key := range keys {
		next := settingSection(key)
		field := key + "=" + c.settings[key].Text
		if col == 0 || (labelWidth > 0 && next != section) || col+2+len(field) > width {
			out.WriteString("\n" + summaryPaint(color, summaryDim, "│  "))
			label := ""
			if labelWidth > 0 && next != section {
				label = next
			}
			if label != "" {
				out.WriteString(summaryPaint(color, utils.ColorCyan, label))
			}
			out.WriteString(strings.Repeat(" ", labelWidth-len(label)))
			col, section = indent, next
		} else {
			out.WriteString("  ")
			col += 2
		}
		col += writeClusterField(out, field, indent, width, color)
	}
}

// Long lists such as pg_libs wrap after a comma when possible. Fields
// longer than one line always start at the section indent.
func writeClusterField(out *strings.Builder, field string, indent, width int, color bool) int {
	available := width - indent
	for available > 0 && len(field) > available {
		n := strings.LastIndexByte(field[:available], ',') + 1
		if n == 0 {
			n = available
		}
		out.WriteString(paintSetting(color, field[:n]))
		out.WriteString("\n" + summaryPaint(color, summaryDim, "│") + strings.Repeat(" ", indent-1))
		field = field[n:]
	}
	out.WriteString(paintSetting(color, field))
	return len(field)
}
