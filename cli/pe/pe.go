/*
Copyright 2018-2026 Ruohang Feng <rh@vonng.com>
*/

package pe

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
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
	Host string
	Port int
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

// GetMetrics fetches /metrics and prints pg_-prefixed exposition lines.
func GetMetrics(opts *Options) error {
	body, err := opts.fetchBody("/metrics", true)
	if err != nil {
		return fmt.Errorf("failed to fetch metrics: %w", err)
	}
	for _, line := range FilterMetrics(string(body)) {
		fmt.Println(line)
	}
	return nil
}

// ListMetrics fetches /metrics and prints unique # HELP pg_ metric definitions.
func ListMetrics(opts *Options) error {
	body, err := opts.fetchBody("/metrics", false)
	if err != nil {
		return fmt.Errorf("failed to fetch metrics: %w", err)
	}
	for _, line := range FilterMetricHelp(string(body)) {
		fmt.Println(line)
	}
	return nil
}

// Reload requests pg_exporter configuration reload via /reload.
func Reload(opts *Options) error {
	body, err := opts.fetchBody("/reload", true)
	if err != nil {
		return fmt.Errorf("failed to reload: %w", err)
	}
	fmt.Println(string(body))
	return nil
}

// Stat fetches exporter statistics from /stat.
func Stat(opts *Options) error {
	body, err := opts.fetchBody("/stat", false)
	if err != nil {
		return fmt.Errorf("failed to get stats: %w", err)
	}
	fmt.Println(string(body))
	return nil
}

// FilterMetrics selects pg_-prefixed Prometheus metrics and metadata lines.
func FilterMetrics(body string) []string {
	var out []string
	for _, line := range strings.Split(body, "\n") {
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
	for _, line := range strings.Split(body, "\n") {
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

func (opts *Options) fetchBody(path string, hint bool) ([]byte, error) {
	if err := opts.ValidateHost(); err != nil {
		return nil, err
	}
	if err := opts.ValidatePort(); err != nil {
		return nil, err
	}
	endpoint := opts.URL(path)
	if hint {
		utils.PrintHint([]string{"curl", endpoint})
	}
	resp, err := utils.DefaultClient().Get(endpoint)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	// Error bodies and reason phrases may contain credentials or database
	// diagnostics. Report only the status code and standard HTTP description.
	if resp.StatusCode >= http.StatusBadRequest {
		return nil, fmt.Errorf("HTTP %d (%s)", resp.StatusCode, http.StatusText(resp.StatusCode))
	}
	return io.ReadAll(resp.Body)
}
