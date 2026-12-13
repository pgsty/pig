package pe

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
)

func TestOptionsURLDefaults(t *testing.T) {
	if got := (&Options{}).URL("/metrics"); got != "http://127.0.0.1:9630/metrics" {
		t.Fatalf("default URL = %q", got)
	}
	if got := (&Options{Host: "10.0.0.2", Port: 9631}).URL("/stat"); got != "http://10.0.0.2:9631/stat" {
		t.Fatalf("custom URL = %q", got)
	}
	for host, want := range map[string]string{"exporter": "exporter", "::1": "[::1]", "[::1]": "[::1]", "[fe80::1%en0]": "[fe80::1%25en0]"} {
		if got := (&Options{Host: host}).URL("/metrics"); got != "http://"+want+":9630/metrics" {
			t.Errorf("host %q: %s", host, got)
		}
	}
}

func TestIPv6ExporterRequests(t *testing.T) {
	listener, err := net.Listen("tcp6", "[::1]:0")
	if err != nil {
		t.Skipf("IPv6 loopback unavailable: %v", err)
	}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/metrics" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte("pg_up 1"))
	}))
	srv.Listener.Close()
	srv.Listener = listener
	srv.Start()
	defer srv.Close()
	for _, host := range []string{"::1", "[::1]"} {
		opts := &Options{Host: host, Port: listener.Addr().(*net.TCPAddr).Port}
		body, err := opts.fetchBody(t.Context(), "/metrics")
		if err != nil || string(body) != "pg_up 1" {
			t.Errorf("%s: %q, %v", host, body, err)
		}
	}
}

func TestExporterHostValidation(t *testing.T) {
	for _, host := range []string{"", "pg-meta", "pg.example.", "127.0.0.1", "::1", "[::1]", "fe80::1%en0", "[fe80::1%en0]"} {
		if err := (&Options{Host: host}).ValidateHost(); err != nil {
			t.Errorf("valid host %q: %v", host, err)
		}
	}
	for _, host := range []string{"user:private@host", "host/path", "host?query", "host#fragment", "password=private", "host:9630", "[fe80::1%en0@host]"} {
		if err := (&Options{Host: host}).ValidateHost(); err == nil || strings.Contains(err.Error(), host) {
			t.Errorf("expected a value-free error for %q, got %v", host, err)
		}
	}
}

func TestExporterPortRange(t *testing.T) {
	for _, port := range []int{-1, 0, 1, 65535, 65536} {
		opts := &Options{Port: port}
		invalid := port < 0 || port > 65535
		if err := opts.ValidatePort(); (err != nil) != invalid {
			t.Errorf("port %d: %v", port, err)
		}
		if invalid {
			if result := opts.Result(t.Context(), "reload"); result.ExitCode() != 2 || !strings.Contains(result.Detail, "--port") {
				t.Errorf("fetch with port %d: %v", port, result)
			}
		}
	}
}

func TestFilterMetricsAndHelp(t *testing.T) {
	body := strings.Join([]string{
		"# HELP go_gc_duration_seconds ignored",
		"# HELP pg_up postgres up",
		"# TYPE pg_up gauge",
		"pg_up 1",
		"# HELP pg_up duplicate ignored",
		"# HELP pg_version version",
		"other_metric 2",
	}, "\n")
	metrics := FilterMetrics(body)
	if len(metrics) != 5 {
		t.Fatalf("FilterMetrics len = %d: %v", len(metrics), metrics)
	}
	help := FilterMetricHelp(body)
	if len(help) != 2 || help[0] != "# HELP pg_up postgres up" || help[1] != "# HELP pg_version version" {
		t.Fatalf("FilterMetricHelp = %v", help)
	}
}

func TestFetchBodyRedactsHTTPErrorBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte("SECRET_PASSWORD_IN_BODY"))
	}))
	defer srv.Close()

	parsed, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(parsed.Port())
	if err != nil {
		t.Fatal(err)
	}
	_, err = (&Options{Host: parsed.Hostname(), Port: port}).fetchBody(t.Context(), "/stat")
	if err == nil {
		t.Fatal("expected HTTP 401 error")
	}
	if strings.Contains(err.Error(), "SECRET_PASSWORD_IN_BODY") {
		t.Fatalf("error leaked response body: %v", err)
	}
	if !strings.Contains(err.Error(), "HTTP 401 (Unauthorized)") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestExporterCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := (&Options{}).fetchBody(ctx, "/metrics"); !errors.Is(err, context.Canceled) {
		t.Fatalf("request after cancellation: %v", err)
	}
}
