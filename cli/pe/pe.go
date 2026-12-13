/*
Copyright 2018-2026 Ruohang Feng <rh@vonng.com>
*/

package pe

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"pig/internal/output"
	"pig/internal/utils"
	"regexp"
	"strconv"
	"strings"
)

const (
	DefaultPort = 9630
	DefaultHost = "127.0.0.1"
)

// Options selects the target pg_exporter HTTP endpoint.
type Options struct {
	Host string `json:"host" yaml:"host"`
	Port int    `json:"port" yaml:"port"`
}

var hostNameChars = regexp.MustCompile(`^[\pL\pM\pN_.-]+$`)

// ErrInvalidPort identifies an invalid exporter port without echoing the input.
var ErrInvalidPort = errors.New("--port must be between 1 and 65535, or 0 for the default")

// ValidateHost accepts a bare host or IP literal. Report the field without copying its value.
func (opts *Options) ValidateHost() error {
	if opts == nil || opts.Host == "" || hostNameChars.MatchString(opts.Host) {
		return nil
	}
	addr, err := netip.ParseAddr(unbracketHost(opts.Host))
	if err == nil && addr.Is6() && (addr.Zone() == "" || hostNameChars.MatchString(addr.Zone())) {
		return nil
	}
	return errors.New("--host must be a hostname or IP address")
}

// ValidatePort accepts zero for the default exporter port.
func (opts *Options) ValidatePort() error {
	if opts != nil && (opts.Port < 0 || opts.Port > 65535) {
		return ErrInvalidPort
	}
	return nil
}

func unbracketHost(host string) string {
	if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		return host[1 : len(host)-1]
	}
	return host
}

// URL builds the target endpoint URL with defaults applied.
func (opts *Options) URL(path string) string {
	host := DefaultHost
	port := DefaultPort
	if opts != nil {
		if opts.Host != "" {
			host = unbracketHost(opts.Host)
		}
		if opts.Port != 0 {
			port = opts.Port
		}
	}
	endpoint := url.URL{Scheme: "http", Host: net.JoinHostPort(host, strconv.Itoa(port)), Path: path}
	return endpoint.String()
}

// Keep the original machine fields without routing a scrape through stdout.
type response struct {
	Command string  `json:"command" yaml:"command"`
	Params  Options `json:"params" yaml:"params"`
	Body    string  `json:"captured_output,omitempty" yaml:"captured_output,omitempty"`
}

// The native entry points share endpoint selection and filtering with
// structured output. Their stdout is data, so progress belongs on stderr.
func GetMetrics(opts *Options) error  { return opts.print("get") }
func ListMetrics(opts *Options) error { return opts.print("list") }
func Stat(opts *Options) error        { return opts.print("stat") }
func Reload(opts *Options) error      { return opts.print("reload") }

func (opts *Options) print(action string) error {
	if opts == nil {
		opts = &Options{}
	}
	if err := opts.ValidatePort(); err != nil {
		return err
	}
	if err := opts.ValidateHost(); err != nil {
		return err
	}
	body, err := opts.query(context.Background(), action, true)
	if err != nil {
		return err
	}
	if body == "" && (action == "get" || action == "list") {
		return nil
	}
	_, err = fmt.Println(body)
	return err
}

// Result retrieves the endpoint once and selects the same lines in all formats.
func (opts Options) Result(ctx context.Context, action string) *output.Result {
	if err := opts.ValidatePort(); err != nil {
		return output.Fail(output.GenericParamError(output.MODULE_PE), "invalid exporter port").WithDetail(err.Error())
	}
	if err := opts.ValidateHost(); err != nil {
		return output.Fail(output.GenericParamError(output.MODULE_PE), "invalid exporter host").WithDetail(err.Error())
	}
	data := response{Command: "pig pg_exporter " + action, Params: opts}
	body, err := opts.query(ctx, action, false)
	if err != nil {
		return output.Fail(output.GenericOpFailed(output.MODULE_PE), data.Command+" failed").WithDetail(err.Error()).WithData(data)
	}
	data.Body = strings.TrimSuffix(body, "\n")
	return output.OK(data.Command+" completed", data)
}

func (opts *Options) query(ctx context.Context, action string, hint bool) (string, error) {
	path := "/" + action
	switch action {
	case "get", "list":
		path = "/metrics"
	case "stat", "reload":
	default:
		return "", errors.New("unknown exporter action")
	}
	if hint && (action == "get" || action == "reload") {
		utils.PrintHint([]string{"curl", opts.URL(path)})
	}
	body, err := opts.fetchBody(ctx, path)
	if err != nil {
		return "", err
	}
	switch action {
	case "get":
		return strings.Join(FilterMetrics(body), "\n"), nil
	case "list":
		return strings.Join(FilterMetricHelp(body), "\n"), nil
	default:
		return body, nil
	}
}

// FilterMetrics selects pg_-prefixed Prometheus metrics and metadata lines.
func FilterMetrics(body string) []string {
	var out []string
	for line := range strings.SplitSeq(body, "\n") {
		if strings.HasPrefix(line, "pg_") || strings.HasPrefix(line, "# HELP pg_") || strings.HasPrefix(line, "# TYPE pg_") {
			out = append(out, line)
		}
	}
	return out
}

// FilterMetricHelp selects unique # HELP pg_ lines preserving first occurrence order.
func FilterMetricHelp(body string) []string {
	seen := make(map[string]bool)
	var out []string
	for line := range strings.SplitSeq(body, "\n") {
		if !strings.HasPrefix(line, "# HELP pg_") {
			continue
		}
		parts := strings.SplitN(line, " ", 4)
		if len(parts) < 3 || seen[parts[2]] {
			continue
		}
		seen[parts[2]] = true
		out = append(out, line)
	}
	return out
}

func (opts *Options) fetchBody(ctx context.Context, path string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, opts.URL(path), nil)
	if err != nil {
		return "", errors.New("invalid exporter request")
	}
	resp, err := utils.DefaultClient().Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", errors.New("cannot connect to pg_exporter")
	}
	defer resp.Body.Close()
	// Neither server reason phrases nor failure bodies are safe diagnostics.
	if resp.StatusCode >= http.StatusBadRequest {
		return "", fmt.Errorf("HTTP %d (%s)", resp.StatusCode, http.StatusText(resp.StatusCode))
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", errors.New("cannot read pg_exporter response")
	}
	return string(body), nil
}
