package sty

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const probeTimeout = 3 * time.Second

func projectCA(home string) *x509.CertPool {
	if home == "" {
		return nil
	}
	path := filepath.Join(home, "files", "pki", "ca", "ca.crt")
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 1<<20 {
		return nil
	}
	body, err := os.ReadFile(path)
	roots := x509.NewCertPool()
	if err != nil || !roots.AppendCertsFromPEM(body) {
		return nil
	}
	return roots
}

func (c *ServiceCheck) probe(ctx context.Context, roots *x509.CertPool) {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	if ctx.Err() != nil {
		c.Status, c.Detail = "unknown", "verification cancelled"
		return
	}
	// A nil RootCAs would silently select the system trust store.
	if c.tls && roots == nil {
		c.Status, c.Detail = "unknown", "check the project CA in files/pki/ca/ca.crt"
		return
	}
	address := net.JoinHostPort(c.Host, strconv.Itoa(int(c.port)))
	c.Status = "failed"
	switch c.Service {
	case "postgres", "pgbouncer", "etcd":
		c.Detail = probeSocket(ctx, address, c.Service == "etcd")
	default:
		c.Detail = c.probeHTTP(ctx, address, roots)
	}
	if c.Detail == "" {
		c.Status = "passed"
	}
}

func probeSocket(ctx context.Context, address string, tcpOnly bool) string {
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "tcp4", address)
	if err != nil {
		return probeError(err)
	}
	defer conn.Close()
	if tcpOnly {
		return ""
	}
	deadline, _ := ctx.Deadline()
	if conn.SetDeadline(deadline) != nil {
		return "cannot set deadline"
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	// PostgreSQL SSLRequest (8 bytes, code 80877103). Stop before a
	// StartupMessage, authentication, SQL or any user-supplied data.
	if _, err = conn.Write([]byte{0, 0, 0, 8, 4, 210, 22, 47}); err != nil {
		return probeError(err)
	}
	var reply [16]byte
	n, err := conn.Read(reply[:])
	if err != nil {
		return probeError(err)
	}
	if n != 1 || reply[0] != 'S' && reply[0] != 'N' {
		return "unexpected PostgreSQL response"
	}
	return ""
}

func probeError(err error) string {
	var network net.Error
	if errors.Is(err, context.DeadlineExceeded) || errors.As(err, &network) && network.Timeout() {
		return "timeout"
	}
	var cert *tls.CertificateVerificationError
	if errors.As(err, &cert) {
		return "TLS certificate verification failed"
	}
	return "connection failed"
}

func (c *ServiceCheck) probeHTTP(ctx context.Context, address string, roots *x509.CertPool) string {
	scheme, path := "http", c.Method
	if c.Service == "patroni" {
		path = "/patroni"
	}
	if c.tls {
		scheme = "https"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, scheme+"://"+address+path, nil)
	if err != nil {
		return "invalid endpoint"
	}
	// RoundTrip never follows a redirect. Do not use the default proxy,
	// credentials, automatic decompression or project-supplied URL templates.
	transport := &http.Transport{DisableKeepAlives: true, DisableCompression: true, MaxResponseHeaderBytes: 16384,
		TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots}}
	defer transport.CloseIdleConnections()
	res, err := transport.RoundTrip(req)
	if err != nil {
		return probeError(err)
	}
	// Pigsty serves Grafana below /ui/. Try that fixed local path on a
	// subpath redirect without ever following a response-supplied URL.
	if c.Service == "grafana" && (res.StatusCode == http.StatusMovedPermanently || res.StatusCode == http.StatusFound) {
		res.Body.Close()
		req = req.Clone(ctx)
		req.URL.Path = "/ui/api/health"
		res, err = transport.RoundTrip(req)
		if err != nil {
			return probeError(err)
		}
		c.Method = req.URL.Path
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK && !(c.Service == "vault" && res.StatusCode == http.StatusTooManyRequests) {
		return "HTTP " + strconv.Itoa(res.StatusCode)
	}
	const limit = 64 << 10
	body, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil || len(body) > limit {
		return "invalid health response"
	}
	return c.health(body)
}

func (c *ServiceCheck) health(body []byte) string {
	switch c.Service {
	case "vault":
		var state struct{ Initialized, Sealed *bool }
		if json.Unmarshal(body, &state) == nil && state.Initialized != nil && *state.Initialized && state.Sealed != nil && !*state.Sealed {
			return ""
		}
	case "minio":
		if len(bytes.TrimSpace(body)) == 0 {
			return ""
		}
	case "grafana":
		var status struct{ Database string }
		if json.Unmarshal(body, &status) == nil && status.Database == "ok" {
			return ""
		}
	case "vmetrics":
		if strings.TrimSpace(string(body)) == "OK" {
			return ""
		}
	case "patroni":
		var status struct{ State, Role string }
		if json.Unmarshal(body, &status) != nil {
			return "invalid Patroni response"
		}
		switch status.State {
		case "running":
		case "starting", "stopping", "restarting", "stopped", "start failed", "stop failed", "restart failed", "creating replica":
			return "Patroni reports " + status.State
		default:
			return "Patroni did not report running"
		}
		switch status.Role {
		case "primary", "master":
			c.Role = "primary"
		case "replica", "standby_leader":
			c.Role = status.Role
		default:
			return "unrecognized Patroni role"
		}
		return ""
	}
	return "unexpected health response"
}
