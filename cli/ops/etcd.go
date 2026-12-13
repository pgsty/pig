package ops

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"

	"pig/internal/output"
)

func (o *operation) etcdSteps() *failure {
	ts := o.selected
	group := o.x.cluster("etcd", ts[0].Cluster)
	if !sameHosts(group.hosts(), o.x.groups["etcd"]) || !sameHosts(group.hosts(), o.x.groups[ts[0].Cluster]) {
		return badConfig("logical etcd cluster, etcd group and peer group must match")
	}
	if !o.exactCluster() && o.Forks > 1 {
		return param("etcd member operations are serial")
	}
	for _, t := range ts {
		if strings.HasPrefix(o.Action, "del") && t.machine.enabled("etcd_safeguard", false) {
			return conflict("etcd_safeguard enabled")
		}
	}
	switch o.Action {
	case "add-cls", "add-ins":

		if f := o.bootstrapEtcd(ts); f != nil {
			return f
		}
	case "del-cls":
		s := o.add("etcd-rm", "", ts, "verify all members stopped and retention policy")
		s.skip = "etcd_leave"
		o.infra(s)
		o.risks = append(o.risks, "Full etcd shutdown. Requires no dependent PostgreSQL declarations and a recoverable local snapshot in PIG_ETCD_SNAPSHOT")
		for _, t := range ts {
			o.retention(t, "etcd data", t.machine.enabled("etcd_rm_data", true))
		}
	case "del-ins":
		if len(group) <= 1 {
			return conflict("cannot remove the final voting member")
		}
		o.add("etcd-rm", "etcd_leave", ts, "verify member ID absent on a surviving endpoint")
		s := o.add("etcd-rm", "etcd_deregister,etcd_stop,etcd_data,etcd_pkg", ts, "verify cleanup and surviving quorum")
		o.infra(s)
		o.retention(ts[0], "etcd data", ts[0].machine.enabled("etcd_rm_data", true))
	case "set-conf", "set-cert":
		o.risks = append(o.risks, "Restart one member at a time and wait for quorum recovery")
		for _, t := range ts {
			tag := "etcd_conf"
			if o.Action == "set-cert" {
				tag = "etcd_cert"
			}
			s := o.add("etcd", tag+",etcd_launch", targets{t}, "verify unchanged member identity and healthy voting majority")
			if o.Action == "set-cert" {
				s.delegate("localhost")
			}
		}
	}
	o.after = []output.NextAction{{Reason: "Review client endpoints and refresh the etcd client environment separately"}}
	return nil
}

func (o *operation) bootstrapEtcd(ts targets) *failure {
	group := o.x.objects["etcd"]
	s := o.add("etcd", "", ts, "verify cluster and member IDs, peers, voting rights and endpoint health")
	s.delegate("localhost")
	o.infra(s)
	if o.Action == "add-ins" {
		if len(group) < 2 {
			return conflict("join requires an existing cluster")
		}
		s.vars["etcd_init"] = "existing"
		s.skip = "etcd_auth"
	} else {
		s.vars["etcd_init"] = "new"
		s.delegate(o.x.groups["etcd"][0])
		for _, t := range group {
			if t.Role == "learner" {
				return conflict("bootstrap with voters, add learners individually")
			}
		}
	}

	return nil
}

func (o *operation) quorum(ev evidence, target *target, after, removed bool) *failure {
	if ev.ClusterID == "" || ev.Leader == "" || ev.MemberID == "" || len(ev.Members) == 0 {
		return conflict("missing authoritative etcd membership")
	}
	if id := o.identities["cluster"]; id != "" && id != ev.ClusterID {
		return conflict("etcd cluster ID changed")
	}
	o.identities["cluster"] = ev.ClusterID

	if f := o.checkMembers(ev, target, after, removed); f != nil {
		return f
	}
	voters, healthy := 0, 0
	for _, m := range ev.Members {
		if !m.Learner {
			voters++
			if m.Healthy {
				healthy++
			}
		}
	}
	if voters < 1 || healthy < voters/2+1 {
		return conflict("etcd has no healthy majority")
	}
	if after || removed {
		return nil
	}

	return o.transition(ev, target, voters, healthy)
}
func (o *operation) transition(ev evidence, target *target, voters, healthy int) *failure {
	switch o.Action {
	case "add-ins":
		if target.Role != "learner" {
			voters++
		}
	case "del-ins", "set-conf", "set-cert":
		for _, m := range ev.Members {
			if m.Name == target.Instance && !m.Learner {
				if m.Healthy {
					healthy--
				}
				if o.Action == "del-ins" {
					voters--
				}
			}
		}
	}
	if voters < 1 || healthy < voters/2+1 {
		return conflict("operation would lose the etcd voting majority")
	}
	return nil
}

func (o *operation) checkMembers(ev evidence, target *target, after, removed bool) *failure {
	expected := o.x.cluster("etcd", target.Cluster)
	skipping := o.Action == "add-ins" && !after || removed
	members := map[string]member{}
	ids := map[string]bool{}

	for _, m := range ev.Members {
		if m.ID == "" || m.Name == "" || ids[m.ID] || members[m.Name].ID != "" {
			return conflict("ambiguous etcd member identity")
		}
		ids[m.ID] = true
		members[m.Name] = m

	}
	if !ids[ev.Leader] || !ids[ev.MemberID] {
		return conflict("etcd endpoint or leader is not a member")
	}
	for _, t := range expected {
		if skipping && t == target {
			continue
		}
		m, ok := members[t.Instance]
		peer := fmt.Sprintf("https://%s:%d", t.IP, t.machine.number("etcd_peer_port", 2380))
		if !ok || m.Peer != peer || m.Learner != (t.Role == "learner") {
			return conflict("etcd peer, name or voting identity mismatch")
		}
		if id := o.identities[t.Instance]; id != "" && id != m.ID {
			return conflict("etcd member ID changed")
		}
		o.identities[t.Instance] = m.ID
		if after && (t == target || o.Action == "add-cls") && !m.Healthy {
			return conflict("etcd member has not recovered")
		}
		delete(members, t.Instance)
	}
	if len(members) > 0 || removed && ids[o.identities[target.Instance]] {
		return conflict("unexpected or still present etcd member")
	}

	return nil
}

func snapshot(ctx context.Context) *failure {
	path := os.Getenv("PIG_ETCD_SNAPSHOT")
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() || st.Size() == 0 {
		return conflict("verify a recoverable snapshot first and set PIG_ETCD_SNAPSHOT")
	}
	c, cancel := bounded(ctx)
	defer cancel()
	cmd := exec.CommandContext(c, "etcdutl", "snapshot", "status", path, "--write-out=json")
	cmd.Env = []string{"PATH=" + os.Getenv("PATH")}
	data, e := cmd.Output()
	var status struct{ Revision int64 }
	if e != nil || json.Unmarshal(data, &status) != nil || status.Revision <= 0 {
		return conflict("etcdutl could not verify the recovery snapshot")
	}
	return nil
}

func (o *operation) etcdCheck(ctx context.Context, s *step, after bool) *failure {
	t := s.direct[0]
	all := o.x.cluster("etcd", t.Cluster)
	if o.Action == "del-cls" && !after {
		if len(o.x.objects["pgsql"]) > 0 {
			return conflict("migrate PostgreSQL consumers before retiring etcd")
		}
		if f := snapshot(ctx); f != nil {
			return f
		}
	}
	if !after && (o.Action == "add-cls" || o.Action == "add-ins") {

		if f := o.emptyEtcd(ctx, s); f != nil {
			return f
		}
		if o.Action == "add-cls" {
			return nil
		}
	}
	cleanup := strings.HasPrefix(s.tags, "etcd_deregister")
	if after && (cleanup || o.Action == "del-cls") {

		if f := o.stoppedEtcd(ctx, s); f != nil {
			return f
		}
		if f := o.verifyDelegates(ctx, s, "del"); f != nil {
			return f
		}
		if o.Action == "del-cls" {
			return nil
		}
	}
	if f := o.checkEndpoints(ctx, s, t, all, after, cleanup); f != nil {
		return f
	}
	if after && strings.HasPrefix(o.Action, "add-") {
		return o.verifyDelegates(ctx, s, "register")
	}
	return nil
}
func (o *operation) emptyEtcd(ctx context.Context, s *step) *failure {
	for _, n := range s.direct {
		ev, f := o.observe(ctx, n, map[string]any{"empty": true})
		if f != nil {
			return f
		}
		if ev.Exists {
			return conflict("etcd service or data already present")
		}
	}

	return nil
}
func (o *operation) stoppedEtcd(ctx context.Context, s *step) *failure {
	for _, n := range s.direct {
		ev, f := o.observe(ctx, n, map[string]any{"removed": true, "keep": !n.machine.enabled("etcd_rm_data", true)})
		if f != nil {
			return f
		}
		if !ev.Verified {
			return failed("etcd service or data cleanup unverified")
		}
	}

	return nil
}
func (o *operation) checkEndpoints(ctx context.Context, s *step, t *target, all targets, after, cleanup bool) *failure {
	removed := o.Action == "del-ins" && (after || cleanup)
	for _, n := range all {
		if (removed || o.Action == "add-ins" && !after) && slices.Contains(s.direct, n) {
			continue
		}
		ev, f := o.observe(ctx, n, map[string]any{"require_auth": after && o.Action == "add-cls"})
		if f != nil {
			return f
		}
		if f = o.quorum(ev, t, after, removed); f != nil {
			return f
		}
		if o.identities[n.Instance] != ev.MemberID {
			return conflict("etcd endpoint answered with the wrong member ID")
		}
	}
	return nil
}
