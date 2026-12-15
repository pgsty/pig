package inventorycli

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"

	"pig/internal/config"
	"pig/internal/output"
	"pig/internal/pigstyparam"
	"pig/internal/utils"
	"pig/inventory"
)

const clusterKind = "pig.inventory.cluster/v1"

type selectionData struct {
	Kind      string        `json:"kind" yaml:"kind"`
	Inventory string        `json:"inventory" yaml:"inventory"`
	Results   []*moduleData `json:"results" yaml:"results"`
}

type moduleData struct {
	Kind          string          `json:"kind" yaml:"kind"`
	Inventory     string          `json:"inventory,omitempty" yaml:"inventory,omitempty"`
	Module        string          `json:"module" yaml:"module"`
	ClusterCount  int             `json:"cluster_count" yaml:"cluster_count"`
	InstanceCount int             `json:"instance_count" yaml:"instance_count"`
	Clusters      []moduleCluster `json:"clusters" yaml:"clusters"`
}

type moduleCluster struct {
	settings       inventory.ClusterSettings
	name           string
	selectedModule string
	incomplete     bool
	Groups         []string             `json:"groups,omitempty" yaml:"groups,omitempty"`
	InstanceCount  int                  `json:"instance_count" yaml:"instance_count"`
	Instances      []inventory.Instance `json:"instances" yaml:"instances"`
}

// SummaryModuleNames supplies the unambiguous spellings for help and completion.
func SummaryModuleNames() []string {
	names := inventory.SummaryModules()
	for i := range names {
		names[i] = strings.ToUpper(names[i])
	}
	return append(names, "JUICEFS")
}

// Use the same lightweight membership projection as the node table. This
// includes empty clusters and implicit names such as infra and etcd.
func clusterModules(doc *inventory.Document) map[string][]string {
	members := doc.Instances("")
	index := make(map[string][]string)
	for _, module := range inventory.SummaryModules() {
		for _, m := range members[module] {
			if m.Cluster != "" && !slices.Contains(index[m.Cluster], module) {
				index[m.Cluster] = append(index[m.Cluster], module)
			}
		}
	}
	return index
}

// Keep existing PostgreSQL lookups stable. A node group often shares its
// name with the service it hosts (for example, Vault and MySQL).
func clusterOwner(modules []string) string {
	if slices.Contains(modules, "pgsql") {
		return "pgsql"
	}
	if len(modules) == 1 {
		return modules[0]
	}
	if len(modules) == 2 && slices.Contains(modules, "node") {
		if modules[0] == "node" {
			return modules[1]
		}
		return modules[0]
	}
	return ""
}

type summaryTarget struct {
	module, cluster string
}

func summaryTargets(doc *inventory.Document, selectors []string) ([]summaryTarget, error) {
	modules := SummaryModuleNames()
	var index map[string][]string
	targets := make([]summaryTarget, len(selectors))
	for i, arg := range selectors {
		upper := strings.ToUpper(arg)
		known := slices.Contains(modules, upper)
		if !known || arg != upper {
			if index == nil {
				index = clusterModules(doc)
			}
			if matches := index[arg]; len(matches) != 0 {
				module := clusterOwner(matches)
				if module == "" {
					return nil, fmt.Errorf("pig inventory desc argument %d matches multiple clusters, select an uppercase module from %s", i+1, strings.ToUpper(strings.Join(matches, ", ")))
				}
				targets[i] = summaryTarget{module, arg}
				continue
			}
		}
		if !known {
			message := fmt.Sprintf("pig inventory desc argument %d matches no module or declared cluster", i+1)
			if !config.IsStructuredOutput() {
				if name := suggestSummaryName(arg, index); name != "" {
					message += ", did you mean " + name + "?"
				}
			}
			return nil, errors.New(message)
		}
		if upper == "JUICEFS" {
			upper = "JUICE"
		}
		targets[i].module = strings.ToLower(upper)
	}
	return targets, nil
}

// Resolve all selectors first. Cache each module projection separately so
// a detailed cluster query never expands lists in a module overview.
func selectedSummary(path string, doc *inventory.Document, selectors []string) *output.Result {
	targets, err := summaryTargets(doc, selectors)
	if err != nil {
		return output.Fail(output.CodeInventorySummaryInvalidArgs, err.Error())
	}
	data := &selectionData{Kind: "pig.inventory.selection/v1", Inventory: path}
	cache := make(map[summaryTarget]*moduleData)
	structured := config.IsStructuredOutput()
	for i, target := range targets {
		module := target.module
		whole := summaryTarget{module: module}
		if cache[whole] == nil && (target.cluster == "" || structured) {
			cache[whole] = moduleSummary(module, doc.Instances(module)[module])
		}
		if target.cluster != "" && cache[target] == nil {
			d := cache[whole]
			if !structured {
				d = moduleSummary(module, doc.ClusterInstances(module))
			}
			d.indexClusters(cache)
		}
		if cache[target] == nil {
			return output.Fail(output.CodeInventorySummaryInvalidArgs,
				fmt.Sprintf("pig inventory desc argument %d has no matching cluster", i+1))
		}
		data.Results = append(data.Results, cache[target])
	}
	if len(data.Results) == 1 {
		d := data.Results[0]
		d.Inventory = path
		return output.OK(d.headline(), d)
	}
	return output.OK("Inventory · "+summaryCount(len(data.Results), "selection"), data)
}

func (d *moduleData) indexClusters(cache map[summaryTarget]*moduleData) {
	for _, c := range d.Clusters {
		c.selectedModule = d.Module
		cache[summaryTarget{d.Module, c.name}] = &moduleData{
			Kind: clusterKind, Module: d.Module, ClusterCount: 1,
			InstanceCount: c.InstanceCount, Clusters: []moduleCluster{c},
		}
	}
}

func moduleSummary(module string, members []inventory.Instance) *moduleData {
	d := &moduleData{Kind: "pig.inventory.module/v1", Module: module, Clusters: []moduleCluster{}}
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
			if m.Host != "" {
				cluster.incomplete = true
			}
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
	return d
}

func (d *moduleData) headline() string {
	return strings.ToUpper(d.Module) + " · " + summaryCount(d.ClusterCount, "cluster") + " · " + summaryCount(d.InstanceCount, "instance")
}

func summaryCount(n int, what string) string {
	if n != 1 {
		what += "s"
	}
	return fmt.Sprintf("%d %s", n, what)
}

func (d *selectionData) Text() string {
	color, width := output.IsColorEnabled(), cmp.Or(output.TerminalWidth(), 80)
	var out strings.Builder
	out.WriteString(d.Inventory)
	for _, result := range d.Results {
		out.WriteString("\n\n")
		if result.Kind == clusterKind {
			result.Clusters[0].writeDetail(&out, color, width, strings.ToUpper(result.Module)+" · ")
			continue
		}
		out.WriteString(summaryPaint(color, utils.ColorCyan, result.headline()))
		for _, c := range result.Clusters {
			out.WriteString("\n")
			c.writeDetail(&out, color, width, "")
		}
	}
	return out.String()
}

func (d *moduleData) Text() string {
	return d.detail(output.IsColorEnabled(), cmp.Or(output.TerminalWidth(), 80))
}

func (d *moduleData) detail(color bool, width int) string {
	var out strings.Builder
	out.WriteString(d.Inventory)
	for _, c := range d.Clusters {
		out.WriteString("\n\n")
		c.writeDetail(&out, color, width, "")
	}
	return out.String()
}

func (c moduleCluster) writeDetail(out *strings.Builder, color bool, width int, prefix string) {
	title := summaryPaint(color, utils.ColorBold, c.name)
	count := " · " + summaryCount(c.InstanceCount, "instance")
	if prefix != "" {
		out.WriteString(summaryPaint(color, utils.ColorCyan, prefix))
	}
	out.WriteString(title + count)
	if detail := c.raftSummary(); detail != "" {
		sep := " · "
		if utf8.RuneCountInString(prefix+c.name+count+sep+detail) > width {
			sep = "\n" + clusterIndent
		}
		out.WriteString(sep + detail)
	}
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
			writeInstanceSettings(out, m.Settings, indent, ipWidth-len(m.Host)+2, width, color)
		}
	}
	c.writeSettings(out, color, width)
}

// This is the majority implied by the declared topology. It says nothing
// about which members are online, or which one has been elected leader.
func (c moduleCluster) raftSummary() string {
	if c.InstanceCount == 0 || c.selectedModule != "etcd" && c.selectedModule != "vault" {
		return ""
	}
	if c.incomplete {
		return "quorum ?"
	}
	voters := c.InstanceCount
	hosts, names := make(map[string]bool), make(map[string]bool)
	for _, m := range c.Instances {
		if hosts[m.Host] || names[m.Name] {
			return "quorum ?"
		}
		hosts[m.Host], names[m.Name] = true, true
		if c.selectedModule == "etcd" {
			switch m.EtcdRole {
			case "learner":
				voters--
			case "voter":
			default:
				return "quorum ?"
			}
		}
	}
	if voters == 0 {
		return "quorum ?"
	}
	text := fmt.Sprintf("quorum %d/%d", voters/2+1, voters)
	if voters < c.InstanceCount {
		text += " · " + summaryCount(c.InstanceCount-voters, "learner")
	}
	return text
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
		col += gap
		col += writeSetting(out, setting, width-col, indent, color)
		gap = 2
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

const clusterIndent = "   "

// Use CMDB sections as line breaks and align settings with instance names.
func (c moduleCluster) writeSettings(out *strings.Builder, color bool, width int) {
	keys := slices.SortedFunc(maps.Keys(c.settings), func(a, b string) int {
		return cmp.Or(cmp.Compare(pigstyparam.Lookup(a).ID, pigstyparam.Lookup(b).ID), strings.Compare(a, b))
	})
	available := width - len(clusterIndent)
	col, section := 0, ""
	for _, key := range keys {
		next := pigstyparam.Lookup(key).Section
		// Keep expanded objects together, separate from credentials and tuning.
		if c.settings[key].Expanded {
			next = "objects"
		}
		field := key + "=" + c.settings[key].Text
		if col == 0 || next != section || col+2+len(field) > available {
			out.WriteString("\n" + clusterIndent)
			col, section = 0, next
		} else {
			out.WriteString("  ")
			col += 2
		}
		col += writeSetting(out, field, available, len(clusterIndent), color)
	}
}

// Both host and cluster fields start on a fresh line if they need wrapping.
// Keep list entries intact when possible and return the final line's width.
func writeSetting(out *strings.Builder, field string, available, indent int, color bool) int {
	for available > 0 && len(field) > available {
		n := strings.LastIndexByte(field[:available], ',') + 1
		if n == 0 {
			n = strings.IndexByte(field[:available], '[') + 1
		}
		if n == 0 {
			n = available
		}
		out.WriteString(paintSetting(color, field[:n]))
		out.WriteString("\n" + strings.Repeat(" ", indent))
		field = strings.TrimPrefix(field[n:], " ")
	}
	out.WriteString(paintSetting(color, field))
	return len(field)
}
