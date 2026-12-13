package ops

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"pig/cli/sty"
	"pig/internal/output"
	"slices"
	"strconv"
	"strings"
	"time"
)

//go:embed probe.py
var probeScript string

//go:embed pig_receipt.py
var callback []byte

type member struct {
	ID      string
	Name    string
	Peer    string
	Learner bool
	Healthy bool
}
type evidence struct {
	Observation
	Exists, Ready, Verified bool
	Members                 []member
	PublicKey               string
	Authorized              []string
}
type runner struct {
	home, dir, file string
	level           int
	display         io.Writer
	view            *sty.ModuleView
	stream          bool
}

func (r Request) sandbox(x *index) (runner, *failure) {
	dir, err := os.MkdirTemp("", "pig-ops-*")
	if err != nil {
		return runner{}, failed("cannot create private Ansible workspace")
	}
	b := runner{home: r.Home, dir: dir, file: filepath.Join(dir, "inventory.yml"), display: r.Display, level: r.Verbosity, view: r.view}
	if os.WriteFile(b.file, x.doc.Bytes(), 0600) != nil || os.WriteFile(filepath.Join(dir, "pig_receipt.py"), callback, 0600) != nil {
		b.close()
		return runner{}, failed("cannot prepare private inventory snapshot")
	}
	return b, nil
}
func (b runner) close() { _ = os.RemoveAll(b.dir) }
func (b runner) command(ctx context.Context, program string, args ...string) ([]byte, *failure) {
	cmd := exec.CommandContext(ctx, program, args...)
	cmd.Dir = b.home
	for _, k := range []string{"PATH", "HOME", "USER", "LANG", "LC_ALL", "SSH_AUTH_SOCK", "TMPDIR"} {
		if val, ok := os.LookupEnv(k); ok {
			cmd.Env = append(cmd.Env, k+"="+val)
		}
	}
	cmd.Env = append(cmd.Env, "ANSIBLE_STDOUT_CALLBACK=pig_receipt", "ANSIBLE_CALLBACK_PLUGINS="+b.dir,
		"ANSIBLE_NOCOLOR=1", "ANSIBLE_LOCAL_TEMP="+b.dir, "ANSIBLE_LOG_PATH=/dev/null", "ANSIBLE_DISPLAY_ARGS_TO_STDOUT=0", "ANSIBLE_RETRY_FILES_ENABLED=false", "ANSIBLE_CACHE_PLUGIN=memory", "ANSIBLE_INVENTORY_ENABLED=yaml", "ANSIBLE_HOST_PATTERN_MISMATCH=error", "ANSIBLE_PIPELINING=true", "ANSIBLE_NOCOWS=1", "PYTHONDONTWRITEBYTECODE=1")
	cmd.WaitDelay = time.Second
	b.trace(program, args)
	var res []byte
	var err error
	if b.stream && b.view != nil {
		cmd.Env = append(cmd.Env, "PIG_MODULE_PROGRESS=1", "PYTHONUNBUFFERED=1")
		sink := &eventWriter{view: b.view}
		cmd.Stdout = sink
		err = cmd.Run()
		res = sink.finish()
	} else {
		res, err = cmd.Output()
	}
	if ctx.Err() != nil {
		return nil, &failure{category: output.CAT_NETWORK, message: "observation or execution timed out"}
	}
	if errors.Is(err, exec.ErrNotFound) {
		return nil, &failure{category: output.CAT_DEPEND, message: "install Ansible on the controller"}
	}
	if err != nil {
		return nil, failed("Ansible failed or the target was unreachable")
	}
	return res, nil
}

type recap struct {
	Hosts     map[string]int
	Completed map[string][]string
	Ignored   int
	Events    int
	Evidence  json.RawMessage
}

func (b runner) play(ctx context.Context, args ...string) (recap, *failure) {
	var result recap
	data, f := b.command(ctx, "ansible-playbook", append([]string{"-i", b.file}, args...)...)
	if f != nil {
		return result, f
	}
	result, f = parseReceipt(data)
	if f == nil && b.stream && b.view != nil {
		b.view.CheckSequence(result.Events)
	}
	return result, f
}

func parseReceipt(data []byte) (recap, *failure) {
	var result recap
	for line := range bytes.SplitSeq(data, []byte{'\n'}) {
		body, ok := bytes.CutPrefix(line, []byte("PIG_RECEIPT "))
		if !ok {
			continue
		}
		if result.Hosts != nil || json.Unmarshal(body, &result) != nil || result.Hosts == nil {
			return recap{}, &failure{category: output.CAT_NETWORK, message: "invalid Ansible receipt, inspect target state before retrying"}
		}
	}
	if result.Hosts == nil {
		return recap{}, &failure{category: output.CAT_NETWORK, message: "missing Ansible receipt, inspect target state before retrying"}
	}
	return result, nil
}

func (r Request) probe(ctx context.Context, x *index, t *target, params map[string]any) (evidence, *failure) {
	b, f := r.sandbox(x)
	if f != nil {
		return evidence{}, f
	}
	defer b.close()
	if params == nil {
		params = map[string]any{}
	}
	params["module"] = t.module
	params["port"] = t.Port
	params["instance"] = t.Instance
	params["host"] = t.Host
	if t.module == "etcd" {
		// Learners cannot authenticate an etcdctl client. Only use declared
		// peers in this logical cluster for the separate TLS status check.
		learners := map[string]string{}
		for _, peer := range x.cluster("etcd", t.Cluster) {
			if !isIP(peer.Host) || peer.Conflict {
				continue
			}
			if peer.Role == "learner" {
				learners[peer.Instance] = peer.Host
			} else if t.Role == "learner" && params["etcd_voter"] == nil {
				params["etcd_voter"] = peer.Host
			}
		}
		params["etcd_learners"] = learners
	}
	// No value from a declaration enters the process argument vector. Ansible
	// resolves these keys in the pinned snapshot, then supplies stdin remotely.
	keys := map[string]string{
		"node":  "node_packages node_ntp_enabled node_dns_method node_dns_servers node_default_etc_hosts node_etc_hosts node_write_etc_hosts node_tune node_repo_modules admin_ip node_exporter_enabled vector_enabled",
		"infra": "nginx_home repo_home repo_name repo_enabled nginx_enabled vmetrics_enabled vlogs_enabled grafana_enabled",
		"pgsql": "pg_dbsu_home pg_fs_main pgbackrest_method pg_fs_backup pg_version pg_port pg_dbsu pg_localhost pg_data pg_cluster pg_seq pg_role pgbouncer_enabled pgbouncer_port pg_reload",
		"redis": "redis_mode redis_password redis_instances redis_sentinel_monitor redis_exporter_enabled redis_fs_main vector_enabled",
		"etcd":  "etcd_port etcd_root_password etcd_data",
	}[t.module]
	if params["datasources"] != nil {
		keys = "grafana_admin_username grafana_admin_password grafana_port"
	} else if params["delegate"] != nil {
		keys = "pg_reload"
	} else if params["monitor"] != nil {
		keys = ""
	}
	for k := range strings.FieldsSeq(keys) {
		params[k] = "{{ " + k + " | default(None) }}"
	}
	// Python consumes the fixed program from the first line. The rest is a
	// separate JSON document. Neither the program defaults nor the resolved
	// fields are exposed through the remote process listing.
	source, _ := json.Marshal(probeScript)
	task := map[string]any{
		"name": "read service state", "register": "pig_observation",
		"ansible.builtin.command": map[string]any{
			"argv":  []string{"python3", "-c", "import sys,json; exec(json.loads(sys.stdin.readline()))"},
			"stdin": string(source) + "\n{{ pig_input | to_json }}", "expand_argument_vars": false,
		},
		"changed_when": false, "no_log": true,
	}
	play := []any{map[string]any{
		"hosts": "all", "become": true, "gather_facts": false,
		"vars": map[string]any{"pig_input": params},
		"tasks": []any{task, map[string]any{
			"name":                  "pig observation",
			"ansible.builtin.debug": map[string]any{"msg": "{{ pig_observation.stdout | from_json }}"},
		}},
	}}
	raw, err := json.Marshal(play)
	if err != nil || os.WriteFile(filepath.Join(b.dir, "observe.yml"), raw, 0600) != nil {
		return evidence{}, failed("cannot prepare observation")
	}
	got, f := b.play(ctx, filepath.Join(b.dir, "observe.yml"), "-l", t.Host)
	if f != nil {
		return evidence{}, f
	}
	var ev evidence
	if len(got.Hosts) != 1 || got.Hosts[t.Host] == 0 || json.Unmarshal(got.Evidence, &ev) != nil || !ev.validPublicFields() || got.Ignored != 0 {
		return evidence{}, failed("incomplete observation")
	}
	return ev, nil
}

// Restrict every externally supplied string before it can enter a public
// result, even if a callback is replaced or a remote command is noisy.
func (ev evidence) validPublicFields() bool {
	if !slices.Contains([]string{"healthy", "unhealthy", "disabled"}, ev.Status) ||
		!slices.Contains([]string{"", "primary", "replica", "sentinel", "voter", "learner"}, ev.Role) ||
		ev.Reason != "" {
		return false
	}
	for _, id := range []string{ev.ClusterID, ev.MemberID, ev.Leader} {
		if id != "" {
			if _, err := strconv.ParseUint(id, 10, 64); err != nil {
				return false
			}
		}
	}
	for k, v := range ev.Components {
		if !slices.Contains([]string{"node_exporter", "vector", "nginx", "vmetrics", "vlogs", "grafana", "replication", "writable", "slots", "monitoring"}, k) ||
			!slices.Contains([]string{"healthy", "inactive", "disabled", "streaming", "not_receiving", "yes", "no", "covered", "incomplete"}, v) {
			return false
		}
	}
	return true
}
