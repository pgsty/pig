package sty

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"pig/internal/output"
	"pig/inventory"
)

func localProtocol(t *testing.T, reply string) int {
	t.Helper()
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	t.Cleanup(func() { l.Close(); <-done })
	go func() {
		defer close(done)
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			if reply != "" {
				_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
				var request [8]byte
				if _, err := io.ReadFull(conn, request[:]); err != nil || !bytes.Equal(request[:], []byte{0, 0, 0, 8, 4, 210, 22, 47}) {
					t.Error("expected only a PG SSLRequest")
				}
				_, _ = io.WriteString(conn, reply)
			}
			conn.Close()
		}
	}()
	return l.Addr().(*net.TCPAddr).Port
}

func TestVerifyLocalServices(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "pigsty.yml")
	var count, redirects atomic.Int32
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { redirects.Add(1) }))
	defer redirect.Close()
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		count.Add(1)
		if r.Method != "GET" || r.Header.Get("Authorization") != "" || r.URL.RawQuery != "" {
			t.Error("unexpected request")
		}
		switch r.URL.Path {
		case "/patroni":
			fmt.Fprint(w, `{"state":"running","role":"master","other":"PRIVATE_SENTINEL"}`)
		case "/api/health":
			fmt.Fprint(w, `{"database":"ok","note":"PRIVATE_SENTINEL"}`)
		case "/health":
			fmt.Fprintln(w, "OK")
		default:
			t.Error("unexpected path", r.URL.Path)
		}
	})
	httpServer := httptest.NewServer(handler)
	defer httpServer.Close()
	httpsServer := httptest.NewTLSServer(handler)
	defer httpsServer.Close()
	cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: httpsServer.Certificate().Raw})
	setupFile(t, filepath.Join(dir, "files/pki/ca/ca.crt"), string(cert))
	pg, pool, etcd := localProtocol(t, "S"), localProtocol(t, "N"), localProtocol(t, "")
	httpPort := httpServer.Listener.Addr().(*net.TCPAddr).Port
	t.Setenv("HTTP_PROXY", redirect.URL)
	t.Setenv("HTTPS_PROXY", redirect.URL)
	raw := fmt.Sprintf(`all:
  vars:
    admin_ip: 127.0.0.1
    pg_admin_password: PRIVATE_SENTINEL
    pg_port: 1
    vmetrics_port: %d
    patroni_ssl_enabled: true
    patroni_port: %d
  children:
    infra:
      hosts: {127.0.0.1: {infra_seq: 1, grafana_port: %d}}
    etcd:
      hosts: {127.0.0.1: {etcd_seq: 1}}
      vars: {etcd_cluster: etcd, etcd_port: %d}
    pg-test:
      hosts: {127.0.0.1: {pg_seq: 1, pg_role: primary, pg_port: %d}}
      vars: {pg_cluster: pg-test, pgbouncer_port: %d}
`, httpPort, httpsServer.Listener.Addr().(*net.TCPAddr).Port, httpPort, etcd, pg, pool)
	setupFile(t, path, raw)
	for i := 1; i <= 2; i++ {
		r := Verify(t.Context(), dir, path)
		b, _ := json.Marshal(r)
		if !r.Success || r.Data.(*VerifyData).Passed != 6 || !strings.Contains(r.Text(), "127.0.0.1") || !strings.Contains(r.Text(), "primary") || strings.Contains(string(b)+r.Text(), "PRIVATE_SENTINEL") || count.Load() != int32(i*3) || redirects.Load() != 0 {
			t.Fatalf("service result: %s\n%s", r.Text(), b)
		}
	}
	if setupRead(t, path) != raw {
		t.Fatal("verification changed the inventory")
	}
}

func TestVerifyPatroniTLSRequiresProjectCA(t *testing.T) {
	dir := t.TempDir()
	for _, invalid := range []bool{false, true} {
		if invalid {
			setupFile(t, filepath.Join(dir, "files/pki/ca/ca.crt"), "invalid")
		}
		d := &VerifyData{Checks: []ServiceCheck{{Host: "127.0.0.1", Service: "patroni", Method: "REST", tls: true}}}
		d.run(t.Context(), dir)
		if r := d.result(); r.Code != output.CodeStyVerifyIncomplete || d.Unknown != 1 || !strings.Contains(r.Text(), "project CA") {
			t.Fatal(r.Text())
		}
	}
}

func TestVerifyLimitsAndFailures(t *testing.T) {
	var unexpected atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/health":
			http.Redirect(w, r, "/PRIVATE_SENTINEL", http.StatusTemporaryRedirect)
		case "/health":
			_, _ = w.Write(bytes.Repeat([]byte("PRIVATE_SENTINEL"), 6000))
		case "/patroni":
			<-r.Context().Done()
		default:
			unexpected.Add(1)
		}
	}))
	defer server.Close()
	port := uint16(server.Listener.Addr().(*net.TCPAddr).Port)
	for _, tc := range []struct{ name, path, want string }{
		{"grafana", "/api/health", "HTTP 307"},
		{"vmetrics", "/health", "invalid health response"},
		{"patroni", "REST", "timeout"},
	} {
		ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
		c := ServiceCheck{Host: "127.0.0.1", Service: tc.name, port: port, Method: tc.path}
		c.probe(ctx, nil)
		cancel()
		if c.Status != "failed" || c.Detail != tc.want || unexpected.Load() != 0 {
			t.Fatal(c)
		}
	}
	c := ServiceCheck{Host: "127.0.0.1", Service: "postgres", port: uint16(localProtocol(t, "SSH-2.0-PRIVATE_SENTINEL"))}
	c.probe(t.Context(), nil)
	if c.Status != "failed" || strings.Contains(c.Detail, "PRIVATE_SENTINEL") {
		t.Fatal(c)
	}
}

func TestVerifyScopeAndUnknowns(t *testing.T) {
	const raw = `all:
  vars: {admin_ip: 127.0.0.1, pg_port: 5433, patroni_mode: remove, pgbouncer_enabled: false}
  children:
    pg-meta:
      hosts: {127.0.0.1: {pg_seq: 1, pg_role: primary}}
      vars: {pg_cluster: pg-meta, pg_port: "{{ PRIVATE_SENTINEL }}"}
`
	dir := t.TempDir()
	path := filepath.Join(dir, "pigsty.yml")
	setupFile(t, path, raw)
	r := Verify(t.Context(), dir, path)
	b, _ := json.Marshal(r)
	if r.Code != output.CodeStyVerifyIncomplete || r.Data.(*VerifyData).Unknown != 1 || bytes.Count(b, []byte("disabled")) != 2 || bytes.Contains(b, []byte("PRIVATE_SENTINEL")) {
		t.Fatal(r.Text(), string(b))
	}
	for _, input := range []string{
		strings.Replace(raw, "pg_seq: 1", "pg_seq: 1, ansible_host: 192.0.2.3", 1),
		strings.Replace(raw, `"{{ PRIVATE_SENTINEL }}"`, "65536", 1),
		strings.Replace(raw, `"{{ PRIVATE_SENTINEL }}"`, "5432.0", 1),
		strings.Replace(raw, `"{{ PRIVATE_SENTINEL }}"`, "-1", 1),
		strings.Replace(raw, `"{{ PRIVATE_SENTINEL }}"`, "0", 1),
		"all: {vars: {admin_ip: 127.0.0.1}, children: {other: {hosts: {127.0.0.1: {}}}}}\n",
	} {
		setupFile(t, path, input)
		if r = Verify(t.Context(), dir, path); r.Code != output.CodeStyVerifyIncomplete {
			t.Fatal(r.Text())
		}
	}
	// An unresolved port keeps this test offline even on a live lab network.
	setupFile(t, path, strings.ReplaceAll(raw, "127.0.0.1", "10.10.10.10"))
	if r = Verify(t.Context(), dir, path); r.Code != output.CodeStyVerifyIncomplete || !strings.Contains(r.Text(), "10.10.10.10") {
		t.Fatal(r.Text())
	}
	setupFile(t, path, "all: {hosts: {}}\n")
	if r = Verify(t.Context(), dir, path); r.Code != output.CodeStyInventoryInvalid || r.ExitCode() != 8 {
		t.Fatal(r.Text())
	}
	if err := os.Chmod(path, 0700); err != nil {
		t.Fatal(err)
	}
	if r = Verify(t.Context(), dir, path); r.ExitCode() != 2 {
		t.Fatal(r.Text())
	}
	doc, err := inventory.Parse("test", []byte(strings.Replace(raw, `"{{ PRIVATE_SENTINEL }}"`, "6431", 1)))
	if err != nil {
		t.Fatal(err)
	}
	if got := probeTargets(doc, doc.Topology()); len(got) != 3 || got[0].port != 6431 || got[1].Status != "disabled" || got[2].Status != "disabled" {
		t.Fatal(got)
	}
}

func TestVerifyTopLevelGroupSettings(t *testing.T) {
	doc, err := inventory.Parse("test", []byte(`all:
  vars: {pg_port: 5433, patroni_enabled: false, pgbouncer_enabled: false}
  children:
    infra: {hosts: {192.0.2.1: {infra_seq: 1}}}
pg-edge:
  vars: {pg_cluster: pg-edge}
  hosts:
    192.0.2.1: {pg_seq: 1, pg_role: primary, ansible_host: 192.0.2.99}
    192.0.2.2: {pg_seq: 2, pg_role: replica}
`))
	if err != nil {
		t.Fatal(err)
	}
	got := probeTargets(doc, doc.Topology())
	if len(got) != 4 || got[0].Host != "192.0.2.1" || got[0].Status != "unknown" ||
		got[1].Host != "192.0.2.2" || got[1].Service != "postgres" || got[1].port != 5433 ||
		got[2].Status != "disabled" || got[3].Status != "disabled" {
		t.Fatalf("incomplete service scope: %+v", got)
	}
}

func TestVerifyRedirectedHost(t *testing.T) {
	for _, key := range []string{"ansible_host", "ansible_ssh_host"} {
		doc, err := inventory.Parse("test", []byte("all: {children: {infra: {hosts: {127.0.0.1: {"+key+": 192.0.2.1}}}}}\n"))
		if err != nil {
			t.Fatal(err)
		}
		got := probeTargets(doc, doc.Topology())
		if len(got) != 1 || got[0].Service != "inventory" || got[0].Status != "unknown" {
			t.Fatalf("%s allowed service probes: %+v", key, got)
		}
	}
}

func TestVerifyOpaquePGCluster(t *testing.T) {
	h := probeHost{address: "127.0.0.1", settings: map[string]probeSetting{
		"pg_cluster": {unknown: true}, "patroni_enabled": {value: "false"},
	}}
	got := h.checks()
	if len(got) != 3 || got[0].Status != "unknown" || got[1].Status != "disabled" || got[2].Status != "unknown" {
		t.Fatal(got)
	}
}

func TestVerifyPatroniTransition(t *testing.T) {
	for _, tc := range []struct{ state, want string }{
		{"stopping", "Patroni reports stopping"},
		{"starting", "Patroni reports starting"},
		{"PRIVATE_SENTINEL", "Patroni did not report running"},
	} {
		c := ServiceCheck{Service: "patroni"}
		body := []byte(fmt.Sprintf(`{"state":%q,"role":"primary"}`, tc.state))
		if got := c.health(body); got != tc.want || c.Role != "" {
			t.Fatalf("state %s: %q, role %q", tc.state, got, c.Role)
		}
	}
}

func TestVerifyLeadersFollowSwitchover(t *testing.T) {
	for _, tc := range []struct {
		one, two string
		success  bool
	}{
		{"primary", "replica", true}, {"replica", "primary", true}, {"standby_leader", "replica", true}, {"primary", "primary", false}, {"replica", "replica", false},
	} {
		d := &VerifyData{Checks: []ServiceCheck{
			{cluster: "PRIVATE_SENTINEL", Service: "patroni", Status: "passed", Role: tc.one, expectLeader: true},
			{cluster: "PRIVATE_SENTINEL", Service: "patroni", Status: "passed", Role: tc.two},
			{cluster: "other", Service: "patroni", Status: "passed", Role: "primary", expectLeader: true},
		}}
		d.checkLeaders()
		r := d.result()
		b, _ := json.Marshal(r)
		if r.Success != tc.success || bytes.Contains(b, []byte("PRIVATE_SENTINEL")) || !tc.success && r.Code != output.CodeStyVerifyFailed {
			t.Fatal(tc, r.Text())
		}
	}
}

func TestStatusInfrastructureEndpoints(t *testing.T) {
	dir := t.TempDir()
	var calls atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		switch r.URL.Path {
		case "/minio/health/cluster":
			w.WriteHeader(http.StatusOK)
		case "/v1/sys/health":
			w.WriteHeader(http.StatusTooManyRequests)
			fmt.Fprint(w, `{"initialized":true,"sealed":false,"cluster_name":"PRIVATE_SENTINEL"}`)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	}))
	defer srv.Close()
	cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	setupFile(t, filepath.Join(dir, "files/pki/ca/ca.crt"), string(cert))
	port := srv.Listener.Addr().(*net.TCPAddr).Port
	path := filepath.Join(dir, "candidate.yml")
	setupFile(t, path, fmt.Sprintf(`all:
  vars: {admin_ip: 127.0.0.1, vault_port: %d, minio_port: %d}
  children:
    vault:
      vars: {vault_cluster: vault}
      hosts: {127.0.0.1: {vault_seq: 1}}
    minio:
      vars: {minio_cluster: minio}
      hosts: {127.0.0.1: {minio_seq: 1}}
`, port, port))
	r := Verify(t.Context(), dir, path)
	body, _ := json.Marshal(r)
	if !r.Success || r.Data.(*VerifyData).Passed != 2 || strings.Contains(string(body), "PRIVATE_SENTINEL") || strings.Count(r.Text(), "127.0.0.1") != 1 {
		t.Fatal(r.Text(), string(body))
	}
	r = Verify(t.Context(), t.TempDir(), path)
	if calls.Load() != 2 || r.Code != output.CodeStyVerifyIncomplete || r.Data.(*VerifyData).Unknown != 2 {
		t.Fatal(r.Text())
	}
	if (&ServiceCheck{Service: "vault"}).health([]byte(`{"initialized":true,"sealed":true}`)) == "" {
		t.Fatal("accepted sealed Vault")
	}
}

func TestStatusGrafanaSubpath(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/health":
			http.Redirect(w, r, "/PRIVATE_SENTINEL", http.StatusFound)
		case "/ui/api/health":
			fmt.Fprint(w, `{"database":"ok"}`)
		default:
			t.Error("followed redirect")
		}
	}))
	defer srv.Close()
	c := ServiceCheck{Host: "127.0.0.1", Service: "grafana", Method: "/api/health", port: uint16(srv.Listener.Addr().(*net.TCPAddr).Port)}
	c.probe(t.Context(), nil)
	if c.Status != "passed" || c.Method != "/ui/api/health" {
		t.Fatal(c)
	}
}

func TestDeployServiceScope(t *testing.T) {
	for _, tc := range []struct {
		play string
		want string
	}{
		{"slim.yml", "postgres etcd patroni"},
		{"infra.yml", "grafana vmetrics"},
		{"deploy.yml", "postgres etcd patroni grafana vmetrics minio vault"},
	} {
		var checks []ServiceCheck
		for _, name := range strings.Fields("postgres etcd patroni grafana vmetrics minio vault") {
			checks = append(checks, ServiceCheck{Host: "127.0.0.1", Service: name})
		}
		scope := serviceScope{playbook: tc.play}
		var got []string
		for _, check := range scope.selectChecks(checks) {
			if check.Status != "unknown" {
				t.Fatal("unobserved host is eligible for probe")
			}
			got = append(got, check.Service)
		}
		if strings.Join(got, " ") != tc.want {
			t.Fatalf("%s: %v", tc.play, got)
		}
	}
}

func TestDeployServiceOutputLevels(t *testing.T) {
	dir := t.TempDir()
	var status atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(int(status.Load()))
		fmt.Fprint(w, `{"database":"ok"}`)
	}))
	defer srv.Close()
	opts := DeployOptions{PigstyHome: dir, PigstyConfig: filepath.Join(dir, "pigsty.yml")}
	setupFile(t, opts.PigstyConfig, fmt.Sprintf(`all:
  vars: {admin_ip: 127.0.0.1, grafana_port: %d, vmetrics_enabled: false}
  children: {infra: {hosts: {127.0.0.1: {infra_seq: 1}}}}
`, srv.Listener.Addr().(*net.TCPAddr).Port))
	opts.pinInventory()
	for _, level := range []int{-3, -2, -1, 0, 1, 2} {
		v, out := testDeployView()
		v.level, v.success = level, true
		v.reached["127.0.0.1"] = true
		status.Store(200)
		opts.checkServices(v)
		if (out.Len() == 0) != (level == -3) || strings.Contains(out.String(), "127.0.0.1") != (level >= 0) {
			t.Fatalf("success at %d: %q", level, out)
		}
		out.Reset()
		status.Store(503)
		opts.checkServices(v)
		if !strings.Contains(out.String(), "1 failed") || strings.Contains(out.String(), "HTTP 503") != (level >= 0) {
			t.Fatalf("failure at %d: %q", level, out)
		}
		out.Reset()
		clear(v.reached)
		opts.checkServices(v)
		if !strings.Contains(out.String(), "1 unknown") {
			t.Fatalf("missing observation at %d: %q", level, out)
		}
	}
	setupFile(t, opts.PigstyConfig, "all: {vars: {admin_ip: 127.0.0.1}, children: {other: {hosts: {127.0.0.1: {}}}}}\n")
	opts.pinInventory()
	v, out := testDeployView()
	v.level, v.success = deployErrorsOnly, true
	opts.checkServices(v)
	if !strings.Contains(out.String(), "No enabled service checks") || strings.Count(out.String(), "\n") != 1 {
		t.Fatalf("missing one-line alert: %q", out)
	}
}
