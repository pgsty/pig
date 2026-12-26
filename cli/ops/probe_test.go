package ops

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const etcdFixture = `
import json, subprocess, os
urls=['https://192.0.2.%d:2379'%i for i in (1,2,3)]
def mock(args, **kw):
    args=list(args)
    assert args[:3]==['etcdctl','-w','json']
    args=args[3:]
    if args==['member','list']:
        data=dict(header=dict(cluster_id=15, member_id=1),members=[
            dict(ID=i+1,name='etcd-%d'%(i+1),clientURLs=[url],peerURLs=[url.replace('2379','2380')])
            for i,url in enumerate(urls)])
    elif args==['endpoint','health','--cluster']:
        data=[dict(endpoint=url,health=i!=2) for i,url in enumerate(urls+['unexpected'])]
        return subprocess.CompletedProcess(args,1,json.dumps(data))
    else:
        assert args==['endpoint','status']
        assert kw['env']['ETCDCTL_ENDPOINTS']==','.join(urls[:2])
        data=[dict(Endpoint=url,Status=dict(header=dict(cluster_id=15, member_id=i+1),leader=1))
              for i,url in enumerate(urls[:2])]
    return subprocess.CompletedProcess(args,0,json.dumps(data))
subprocess.run=mock
os.path.exists=lambda path: path=='/fixture/member'
`

// When one voter is offline, etcdctl --cluster health returns evidence
// despite exit 1, but --cluster status may return no JSON at all.
func TestEtcdProbeUsesHealthyAdvertisedEndpoints(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 unavailable")
	}
	cmd := exec.CommandContext(t.Context(), python, "-I", "-c", etcdFixture+probeScript)
	cmd.Stdin = strings.NewReader(`{"module":"etcd","instance":"etcd-1","host":"192.0.2.1","etcd_data":"/fixture"}`)
	data, err := cmd.CombinedOutput()
	var ev evidence
	if err != nil || json.Unmarshal(data, &ev) != nil || !ev.Ready || len(ev.Members) != 3 ||
		!ev.Members[0].Healthy || !ev.Members[1].Healthy || ev.Members[2].Healthy {
		t.Fatalf("degraded cluster evidence: %v %s", err, data)
	}
}

func TestEtcdLearnerEvidence(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 unavailable")
	}
	const https = `
import http.client, ssl
class Stub:
    status = 200
    def __init__(self, ip=None, port=None, **kw):
        self.ip=ip
    def load_cert_chain(self, *args): pass
    def close(self): pass
    def getresponse(self): return self
    def request(self, method, path, data, headers):
        assert method=='POST'
        if self.ip=='192.0.2.1':
            assert path=='/v3/auth/authenticate' and 'Authorization' not in headers
            self.value={'token':'fixture-only-token'}
        else:
            assert self.ip=='192.0.2.3' and path=='/v3/maintenance/status'
            assert headers['Authorization']=='fixture-only-token'
            self.value=dict(header=dict(cluster_id='15',member_id=reported),leader='1',isLearner=True,raftAppliedIndex='8')
    def read(self): return json.dumps(self.value).encode()
ssl.create_default_context=Stub
http.client.HTTPSConnection=Stub
`
	for _, id := range []string{"3", "4"} {
		// The learner cannot serve a linearizable read. Its status must
		// match its own member ID and never count toward quorum.
		base := strings.Replace(etcdFixture, "dict(ID=i+1", "dict(isLearner=i==2,ID=i+1", 1)
		source := base + https + "\nreported='" + id + "'\n" + probeScript
		cmd := exec.CommandContext(t.Context(), python, "-I", "-c", source)
		cmd.Stdin = strings.NewReader(`{"module":"etcd","instance":"etcd-3","host":"192.0.2.3","etcd_data":"/fixture","etcd_voter":"192.0.2.1","etcd_learners":{"etcd-3":"192.0.2.3"}}`)
		data, err := cmd.CombinedOutput()
		var ev evidence
		if err != nil || json.Unmarshal(data, &ev) != nil || ev.Ready != (id == "3") ||
			ev.HealthyVoters != 2 || ev.Quorum != 2 || strings.Contains(string(data), "fixture-only-token") ||
			ev.Ready && (ev.MemberID != "3" || ev.Role != "learner") {
			t.Fatalf("unexpected learner evidence: %v %s", err, data)
		}
	}
}

func TestModuleCompatibilityPostconditions(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 unavailable")
	}
	const noAuth = `
import os,subprocess
os.path.exists=lambda path: path=='/fixture/member'
def no_auth(args, **kwargs):
    assert args == ('etcdctl','-w','json','auth','status')
    return subprocess.CompletedProcess(args,0,'{"enabled":false}')
subprocess.run=no_auth
`
	const stale = `
import os, urllib.request
def stale(path):
    assert path=='/infra/datasources/pg-test-1.demo.json'
    return True
os.path.lexists=stale
def offline(*args, **kwargs):
    raise AssertionError("unexpected request")
urllib.request.urlopen=offline
`
	for _, tc := range []struct{ name, script, params string }{
		{"authentication disabled", noAuth, `{"module":"etcd","instance":"etcd-9","host":"192.0.2.9","etcd_data":"/fixture","require_auth":true}`},
		{"stale datasource", stale, `{"module":"node","instance":"infra-1","datasources":[{"instance":"pg-test-1"}],"name":"demo","remove":true}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.CommandContext(t.Context(), python, "-I", "-c", tc.script+probeScript)
			cmd.Stdin = strings.NewReader(tc.params)
			data, err := cmd.CombinedOutput()
			var ev evidence
			if err != nil || json.Unmarshal(data, &ev) != nil || ev.Verified || tc.script == noAuth && ev.Ready {
				t.Fatalf("postcondition not enforced: %v %s", err, data)
			}
		})
	}
}

func TestPGRemovalBackupCheck(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 unavailable")
	}
	for _, tc := range []struct {
		name     string
		pin      any
		major    int
		existing string
		verified bool
	}{
		{"old project", nil, 18, "pg-meta-18", false},
		{"new project", nil, 19, "pg-meta-19", false},
		{"other major", nil, 19, "pg-meta-18", true},
		{"inventory wins", "18", 19, "pg-meta-18", false},
		{"ignore project default when pinned", 17, 18, "pg-meta-18", true},
		{"missing version", nil, 0, "pg-meta-18", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.Mkdir(filepath.Join(dir, tc.existing), 0700); err != nil {
				t.Fatal(err)
			}
			const stub = `
import subprocess
subprocess.run = lambda *a, **kw: subprocess.CompletedProcess(a[0], 3, 'inactive\n', '')
`
			params, _ := json.Marshal(map[string]any{
				"module":            "pgsql",
				"action":            "del-cls",
				"instance":          "pg-meta-1",
				"host":              "192.0.2.10",
				"pg_cluster":        "pg-meta",
				"pg_version":        tc.pin,
				"pg_remove_version": tc.major,
				"pg_data":           dir + "/missing-data",
				"pg_fs_main":        dir + "/missing-main",
				"pg_fs_backup":      dir,
				"keep":              false,
				"remove_backup":     true,
			})
			cmd := exec.CommandContext(t.Context(), python, "-I", "-c", stub+probeScript)
			cmd.Stdin = strings.NewReader(string(params))
			data, err := cmd.CombinedOutput()
			var ev evidence
			if err != nil || json.Unmarshal(data, &ev) != nil || ev.Verified != tc.verified {
				t.Fatalf("verified=%v want %v (err=%v output=%s)", ev.Verified, tc.verified, err, data)
			}
		})
	}
}

func TestPGRemovalUsesProjectDefaults(t *testing.T) {
	const defaults = "roles/pg_remove/defaults/main.yml"
	for _, tc := range []struct {
		name, vars, role string
		keep, reject     bool
		want             int
	}{
		{"old project", "", "pg_version: 18", false, false, 18},
		{"new project", "", "pg_version: '19'", false, false, 19},
		{"inventory version", ", pg_version: 17", "", false, false, 0},
		{"keep backup", "", "", true, false, 0},
		{"retention policy", ", pg_rm_backup: false", "", false, false, 0},
		{"remote backup", ", pgbackrest_method: minio", "", false, false, 0},
		{"missing defaults", "", "", false, true, 0},
		{"unresolved default", "", "pg_version: '{{ secret_canary }}'", false, true, 0},
		{"invalid explicit version", ", pg_version: null", "pg_version: 19", false, true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			writeProjectFile(t, home, "pgsql-rm.yml", "[]")
			if tc.role != "" {
				writeProjectFile(t, home, defaults, tc.role)
			}
			x := fixture(t, "all:\n  children:\n    pg-meta:\n      hosts: {192.0.2.1: {pg_seq: 1, pg_role: primary}}\n      vars: {pg_cluster: pg-meta"+tc.vars+"}\n")
			o, f := (Request{Home: home, Module: "pgsql", Action: "del-cls", Selector: "pg-meta", KeepBackup: tc.keep}).build(x)
			if f != nil {
				t.Fatal(f)
			}
			s := o.steps[0]
			f = o.checkTasks(s)
			if tc.reject {
				if f == nil || strings.Contains(f.message, "secret_canary") {
					t.Fatal("accepted unknown backup version or exposed role contents")
				}
				return
			}
			if f != nil {
				t.Fatal(f)
			}
			if tc.want != 0 && string(s.view[defaults]) != tc.role {
				t.Fatal("execution did not pin the defaults used by the probe")
			}
			o.probeTarget = func(_ context.Context, _ *target, p map[string]any) (evidence, *failure) {
				if got, _ := p["pg_remove_version"].(int); got != tc.want {
					t.Errorf("probe default = %d, want %d", got, tc.want)
				}
				return evidence{Verified: true}, nil
			}
			if f := o.verifyDirect(t.Context(), s, "del-cls"); f != nil {
				t.Fatal(f)
			}
			if tc.want != 0 {
				writeProjectFile(t, home, defaults, "pg_version: 17")
				if f := o.checkTasks(s); f == nil {
					t.Fatal("changed role version accepted after preflight")
				}
			}
		})
	}
}
