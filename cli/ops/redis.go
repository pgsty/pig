package ops

import (
	"context"
	"fmt"
	"pig/internal/output"
	"slices"
	"strings"
	"time"
)

func (o *operation) redisSteps() *failure {
	ts := o.selected
	first := ts[0]

	deleting := strings.HasPrefix(o.Action, "del-")
	lifecycle := deleting || strings.HasPrefix(o.Action, "add-")
	for _, t := range ts {
		if t.machine.fields["redis_port"] != nil {
			return badConfig("remove inventory redis_port before using module operations")
		}
		if deleting && t.machine.enabled("redis_safeguard", false) {
			return conflict("redis_safeguard enabled")
		}
		if lifecycle && !o.exactCluster() && t.Mode == "cluster" {
			return conflict("native Redis Cluster membership and slot migration require a separate procedure")
		}
		if lifecycle && t.Mode != first.Mode {
			return badConfig("conflicting Redis modes")
		}
		if o.Action == "set-exporter" && !t.machine.enabled("redis_exporter_enabled", true) {
			return conflict("exporter is disabled")
		}
	}

	if lifecycle {
		return o.redisLifecycle(ts, first, deleting)
	}
	return o.redisConfig(ts)
}
func (o *operation) redisConfig(ts targets) *failure {
	if o.Action == "set-conf" {
		if o.Forks > 1 {
			return param("Redis restart is serial")
		}
		o.confirm = true
		o.risks = append(o.risks, "Restart one selected Redis process at a time. Check replication and availability before each restart")
		for _, t := range ts {
			s := o.add("redis", "redis_config,redis_launch", targets{t}, "verify process, role and mode readiness")
			s.vars["redis_port"] = t.Port
		}
		return nil
	}
	if o.Action == "set-sentinel" {
		for _, t := range ts {
			v := t.machine.fields["redis_sentinel_monitor"]
			if t.Mode != "sentinel" || v == nil || len(v.Sequence) == 0 {
				return badConfig("select a complete Sentinel cluster with monitor declarations")
			}
		}
		o.confirm = true
		o.add("redis", "redis-ha", ts, "verify actual monitored masters and Sentinel quorum")
		return nil
	}

	return o.redisNodeConfig(ts)
}
func (o *operation) redisNodeConfig(ts targets) *failure {
	for _, t := range ts {
		for _, n := range t.machine.objects["redis"] {
			if !slices.Contains(ts, n) {
				return param("select complete Redis nodes")
			}
		}
	}
	terms, _ := parseTerms("redis", o.Selector)
	for _, p := range terms {
		if p.field == "ins" || p.field == "port" || p.field == "endpoint" {
			return param("process selection cannot be promoted to a node")
		}
		for _, t := range ts {
			if p.field == "" && p.pattern == t.Instance {
				return param("select a Redis node instead of a process")
			}
		}
	}
	if o.Action == "set-monitor" {
		if len(o.x.groups["infra"]) == 0 {
			return badConfig("Redis monitoring requires an infrastructure group")
		}
		s := o.add("redis", "redis_register", ts, "verify delegated monitoring endpoints and vector logs")
		o.infra(s)
	} else {
		o.add("redis", "redis_exporter", ts, "verify exporter service and process health")
	}
	return nil

}
func (o *operation) redisLifecycle(ts targets, first *target, deleting bool) *failure {
	cluster := o.x.cluster("redis", first.Cluster)

	for _, peer := range cluster {
		if peer.Conflict || peer.Mode != first.Mode {
			return badConfig("ambiguous Redis cluster membership")
		}
	}
	if o.Action == "del-node" && len(cluster.hosts()) <= 1 {
		return conflict("use del-cls for the final Redis node")
	}
	if strings.HasSuffix(o.Action, "-ins") && len(first.machine.objects["redis"]) <= 1 {
		return conflict("single process change requires an existing sibling")
	}
	play := "redis"
	if deleting {
		play = "redis-rm"
	}
	s := o.add(play, "", ts, "verify exact Redis processes, shared resources and monitoring")
	o.infra(s)
	if strings.HasSuffix(o.Action, "-ins") {
		s.vars["redis_port"] = first.Port
	}
	if deleting {
		s.vars["redis_rm_pkg"] = o.Uninstall
		if o.KeepData {
			s.vars["redis_rm_data"] = false
		}
		for _, t := range ts {
			o.retention(t, "Redis data", !o.KeepData && t.machine.enabled("redis_rm_data", true))
		}
		o.after = []output.NextAction{{Reason: "Update the retired topology before any subsequent registration or removal"}}
	} else if o.Action == "add-node" && first.Mode == "sentinel" {
		s.skip = "redis-ha"
	}
	return nil
}

func (o *operation) redisCheck(ctx context.Context, s *step, after bool) *failure {

	for _, host := range s.direct.hosts() {

		if f := o.checkRedisNode(ctx, s, host, after); f != nil {
			return f
		}
	}
	return nil
}

func (o *operation) checkRedisNode(ctx context.Context, s *step, host string, after bool) *failure {
	adding := strings.HasPrefix(o.Action, "add-")
	deleting := strings.HasPrefix(o.Action, "del-")

	m := o.x.machines[host]
	ports := []int{}
	node := ""
	for _, t := range m.objects["redis"] {
		chosen := slices.Contains(s.direct, t)
		node = t.RedisNode
		removed := chosen && deleting && after
		if !removed {
			ports = append(ports, t.Port)
		}
		if !chosen && o.Action == "set-conf" {
			continue
		}
		params := o.redisEvidence(t, after, removed, chosen && adding && !after)
		wait := after && chosen && (adding || o.Action == "set-conf" || o.Action == "set-sentinel")
		ev, f := o.observeRedis(ctx, t, params, wait)
		if f != nil {
			return f
		}
		if chosen && adding && !after {
			if ev.Exists {
				return conflict("Redis port, service, data or configuration already exists. Inspect the retired instance before reusing this port")
			}
			continue
		}
		if removed {
			if !ev.Verified {
				return failed("Redis port cleanup was not verified")
			}
			continue
		}
		if !ev.Ready || !ev.Verified {
			return conflict("Redis service, remaining ports or mode readiness could not be verified")
		}
	}

	if after {
		return o.checkMonitoring(ctx, s, host, node, ports)
	}
	return nil
}

// A listening socket can precede replication, Sentinel peer discovery or
// Cluster slot convergence. Only repeat successful reads of an unready
// process. Never replay a playbook or retry an ambiguous observation.
func (o *operation) observeRedis(ctx context.Context, t *target, params map[string]any, wait bool) (evidence, *failure) {
	ctx, cancel := bounded(ctx)
	defer cancel()
	for {
		ev, f := o.observe(ctx, t, params)
		if !wait || f != nil || !ev.Exists || ev.Ready {
			return ev, f
		}
		select {
		case <-ctx.Done():
			return evidence{}, failed("Redis readiness did not converge before the verification deadline")
		case <-time.After(time.Second):
		}
	}
}

func (o *operation) checkMonitoring(ctx context.Context, s *step, host, node string, ports []int) *failure {
	for _, delegate := range s.delegates {
		t := o.x.machines[delegate].objects["node"][0]
		ev, f := o.observe(ctx, t, map[string]any{"monitor": node, "ports": ports, "address": host})
		if f != nil {
			return f
		}
		if !ev.Verified {
			return failed("Redis monitoring contains missing or stale ports")
		}
	}

	return nil
}

func (o *operation) redisEvidence(t *target, after, removed, empty bool) map[string]any {
	params := map[string]any{"redis_action": o.Action, "node": t.RedisNode, "after": after, "removed": removed, "empty": empty, "keep": o.KeepData || !t.machine.enabled("redis_rm_data", true)}
	if t.Mode == "cluster" && !removed {
		var peers []string
		for _, n := range o.x.cluster("redis", t.Cluster) {
			peers = append(peers, fmt.Sprintf("%s:%d", n.IP, n.Port))
		}
		params["expected_peers"] = peers
	}

	return params
}
