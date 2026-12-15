package sty

import (
	"fmt"
	"net/netip"
	"strconv"
	"strings"

	"pig/inventory"
)

// Resolution is deliberately narrower than Ansible. Only literal settings
// used by the probes participate. A conflicting declaration at the same
// level is unknown, never an invitation to try several ports.
type probeSetting struct {
	rank    int
	value   string
	unknown bool
}

type probeHost struct {
	address            string
	infra, etcd, vault bool
	opaque             bool
	settings           map[string]probeSetting
}

var probeKeys = []string{
	"minio_cluster", "minio_https", "minio_port", "vault_port",
	"ansible_host", "ansible_ssh_host", "repo_home", "repo_name",
	"pg_cluster", "pg_role", "pg_port", "patroni_enabled", "patroni_mode", "patroni_port", "patroni_ssl_enabled",
	"pgbouncer_enabled", "pgbouncer_port", "grafana_enabled", "grafana_port", "vmetrics_enabled", "vmetrics_port", "etcd_port",
}

func (h *probeHost) collect(vars *inventory.Value, rank int) {
	if vars == nil {
		return
	}
	if vars.Alias != "" || vars.Tag != "" && !strings.HasPrefix(vars.Tag, "!!") {
		h.opaque = true
		return
	}
	if _, ok := vars.LookupKey("<<"); ok {
		h.opaque = true
	}
	for _, key := range probeKeys {
		value, ok := vars.LookupKey(key)
		if !ok {
			continue
		}
		current, exists := h.settings[key]
		if exists && current.rank > rank {
			continue
		}
		next := probeSetting{rank: rank}
		if !literalProbeValue(value) {
			next.unknown = true
		} else {
			next.value = fmt.Sprint(value.Scalar.Value)
			next.unknown = strings.Contains(next.value, "{{") || strings.Contains(next.value, "{%")
		}
		if exists && current.rank == rank && current != next {
			next.unknown = true
		}
		h.settings[key] = next
	}
}

func literalProbeValue(v *inventory.Value) bool {
	if v.Scalar == nil || v.Alias != "" || v.Tag != "" && !strings.HasPrefix(v.Tag, "!!") {
		return false
	}
	switch v.Scalar.Kind {
	case inventory.StringScalar, inventory.BoolScalar, inventory.IntegerScalar:
		return true
	}
	return false
}

func (h *probeHost) get(key, fallback string) (string, bool) {
	v, exists := h.settings[key]
	if !exists {
		return fallback, true
	}
	return v.value, !v.unknown
}

func (h *probeHost) boolean(key string, fallback bool) (bool, bool) {
	value, known := h.get(key, strconv.FormatBool(fallback))
	switch strings.ToLower(value) {
	case "yes", "on", "1", "true":
		return true, known
	case "no", "off", "0", "false":
		return false, known
	}
	return false, false
}

func declaredHosts(doc *inventory.Document, t inventory.Topology) map[string]*probeHost {
	hosts := make(map[string]*probeHost, len(t.Hosts))
	for _, ip := range t.Hosts {
		hosts[ip] = &probeHost{address: ip, settings: map[string]probeSetting{}}
	}
	var visit func(*inventory.Group, []*inventory.Group)
	visit = func(g *inventory.Group, parents []*inventory.Group) {
		scopes := append(parents, g)
		for _, host := range g.Hosts {
			h := hosts[host.Name]
			if h == nil {
				continue
			}
			for depth, scope := range scopes {
				h.infra = h.infra || scope.Name == "infra"
				h.etcd = h.etcd || scope.Name == "etcd"
				h.vault = h.vault || scope.Name == "vault"
				h.collect(scope.Vars, depth)
			}
			h.collect(&host.Vars, 1<<30)
		}
		for _, child := range g.Children {
			visit(child, scopes)
		}
	}
	if len(hosts) > 0 {
		visit(doc.Inventory().TraversalRoot(), nil)
	}
	return hosts
}

func probeTargets(doc *inventory.Document, t inventory.Topology) []ServiceCheck {
	hosts := declaredHosts(doc, t)
	var checks []ServiceCheck
	for _, ip := range t.Hosts {
		checks = append(checks, hosts[ip].checks()...)
	}
	return checks
}

// Only inventory keys are targets. Never follow ansible_host redirects, DNS,
// proxy settings, connection strings, callback URLs or arbitrary service paths.
func (h *probeHost) direct() bool {
	for _, key := range []string{"ansible_host", "ansible_ssh_host"} {
		if addr, ok := h.get(key, h.address); !ok || addr != h.address {
			return false
		}
	}
	ip, err := netip.ParseAddr(h.address)
	return !h.opaque && err == nil && ip.Is4() && (ip.IsGlobalUnicast() || ip.IsLoopback())
}

func (h *probeHost) checks() []ServiceCheck {
	if !h.direct() {
		return []ServiceCheck{{Host: h.address, Service: "inventory", Method: "scope", Status: "unknown", Detail: "unresolved address or variables"}}
	}
	checks := make([]ServiceCheck, 0, 6)
	if _, pg := h.settings["pg_cluster"]; pg {
		checks = append(checks, h.service("postgres", "pg", "PG protocol", 5432))
		checks = append(checks, h.service("patroni", "patroni", "REST", 8008))
		checks = append(checks, h.service("pgbouncer", "pgbouncer", "PG protocol", 6432))
	}
	if h.infra {
		checks = append(checks, h.service("grafana", "grafana", "/api/health", 3000))
		checks = append(checks, h.service("vmetrics", "vmetrics", "/health", 8428))
	}
	if h.etcd {
		checks = append(checks, h.service("etcd", "etcd", "TCP", 2379))
	}
	if h.vault {
		checks = append(checks, h.service("vault", "vault", "/v1/sys/health", 8200))
	}
	if _, exists := h.settings["minio_cluster"]; exists {
		checks = append(checks, h.service("minio", "minio", "/minio/health/cluster", 9000))
	}
	return checks
}

func (h *probeHost) service(name, key, method string, port int) ServiceCheck {
	check := ServiceCheck{Host: h.address, Service: name, Method: method}
	enabled, known := true, true
	switch name {
	case "patroni", "pgbouncer", "grafana", "vmetrics":
		enabled, known = h.boolean(key+"_enabled", true)
	}
	if known && !enabled {
		check.Status = "disabled"
		return check
	}
	cluster, identified := h.get("pg_cluster", "")
	switch name {
	case "postgres", "patroni", "pgbouncer":
		known = known && identified && cluster != ""
	case "minio":
		name, resolved := h.get("minio_cluster", "")
		check.tls, known = h.boolean("minio_https", true)
		known = known && resolved && name != ""
	case "vault":
		check.tls = true
	}
	if name == "patroni" {
		mode, ok := h.get("patroni_mode", "default")
		if mode == "remove" && ok {
			check.Status = "disabled"
			return check
		}
		ssl, literal := h.boolean("patroni_ssl_enabled", false)
		role, literalRole := h.get("pg_role", "")
		check.cluster, check.expectLeader, check.tls = cluster, role == "primary", ssl
		known = known && ok && literal && literalRole
	}
	raw, resolved := h.get(key+"_port", strconv.Itoa(port))
	number, err := strconv.ParseUint(raw, 10, 16)
	if !known || !resolved || err != nil || number == 0 {
		check.Status, check.Detail = "unknown", "unresolved service settings"
		return check
	}
	check.port = uint16(number)
	return check
}
