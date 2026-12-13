package cmd

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"go.yaml.in/yaml/v4"
	"pig/internal/config"
	"pig/internal/output"
	"pig/internal/utils"
)

func TestExporterHTTPStatusAndPrivateErrors(t *testing.T) {
	oldFormat := config.OutputFormat
	t.Cleanup(func() { config.OutputFormat = oldFormat })
	for _, status := range []int{200, 204, 302, 400, 403, 404, 500, 503} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			const private = "pg_secret_response_sentinel"
			var requests atomic.Int32
			var actualPath atomic.Value
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				actualPath.Store(r.Method + " " + r.URL.Path)
				w.WriteHeader(status)
				if status >= 400 {
					_, _ = fmt.Fprint(w, private)
				} else if status != 204 {
					_, _ = fmt.Fprint(w, "# HELP pg_up database status\n# TYPE pg_up gauge\npg_up 1\nother_metric 9\n")
				}
			}))
			defer server.Close()
			host, port, _ := net.SplitHostPort(strings.TrimPrefix(server.URL, "http://"))
			for _, mode := range []string{"text", "json", "json-pretty", "yaml"} {
				for _, action := range []string{"get", "list", "stat", "reload"} {
					t.Run(mode+"/"+action, func(t *testing.T) {
						config.OutputFormat = mode
						command := newPgExporterCommand()
						command.SilenceErrors, command.SilenceUsage = true, true
						command.SetArgs([]string{action, "--host", host, "--port", port})
						before := requests.Load()
						var runErr error
						var stderr string
						stdout := captureStdout(t, func() { stderr = captureStderr(t, func() { runErr = command.Execute() }) })
						wantPath := "GET /" + action
						if action == "get" || action == "list" {
							wantPath = "GET /metrics"
						}
						if requests.Load() != before+1 || actualPath.Load() != wantPath {
							t.Fatalf("expected one %s, got %d requests, last %v", wantPath, requests.Load()-before, actualPath.Load())
						}
						if mode == "text" && status >= 400 && (stdout != "" || strings.Count(stderr, "HTTP ") != 1) {
							t.Fatalf("error in data stream or repeated diagnostic: stdout=%q stderr=%q", stdout, stderr)
						}
						if (runErr != nil) != (status >= 400) || (utils.ExitCode(runErr) != 0) != (status >= 400) {
							t.Fatalf("HTTP %d returned %v stdout=%s", status, runErr, stdout)
						}
						if strings.Contains(stdout+stderr+fmt.Sprint(runErr), private) {
							t.Fatalf("HTTP error body leaked: stdout=%s stderr=%s error=%v", stdout, stderr, runErr)
						}
						if mode != "text" {
							var result output.Result
							var err error
							if mode != "yaml" {
								err = json.Unmarshal([]byte(stdout), &result)
							} else {
								err = yaml.Unmarshal([]byte(stdout), &result)
							}
							if err != nil || result.Success != (status < 400) {
								t.Fatalf("invalid structured outcome: %s %v", stdout, err)
							}
						} else if status == 200 {
							if !strings.Contains(stdout, "pg_up") {
								t.Fatalf("normal response lost: %s", stdout)
							}
							if action == "get" && strings.Contains(stdout, "other_metric") {
								t.Fatal("get metric filtering changed")
							}
							if action == "list" && strings.Contains(stdout, "pg_up 1") {
								t.Fatal("list filtering changed")
							}
						}
					})
				}
			}
		})
	}
}

func TestExporterCompleteScrape(t *testing.T) {
	body := strings.Repeat("pg_review{label=\"test\"} 1\n", 5000)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, "go_memstats_alloc_bytes 1\n", body)
	}))
	defer server.Close()
	host, port, _ := net.SplitHostPort(strings.TrimPrefix(server.URL, "http://"))
	for _, format := range resultFormats {
		got := projectCLI(t, t.TempDir(), 0, "-o", format, "pe", "get", "--host", host, "-p", port)
		if format != "text" {
			result := checkResult(t, format, got, 0)
			data, ok := result.Data.(map[string]any)
			if !ok || data["output_truncated"] != nil || data["command"] != "pig pg_exporter get" {
				t.Fatalf("%s: bad response metadata", format)
			}
			got, _ = data["captured_output"].(string)
			got += "\n"
		}
		if got != body {
			t.Errorf("%s: expected complete metrics, received %d bytes", format, len(got))
		}
	}
}
