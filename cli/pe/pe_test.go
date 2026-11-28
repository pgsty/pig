package pe

import (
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
	err = Stat(&Options{Host: parsed.Hostname(), Port: port})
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
