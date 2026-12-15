package get

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"pig/internal/config"
)

const (
	ViaIO = "pigsty.io"
	ViaCC = "pigsty.cc"
	ViaNA = "nowhere"

	googleProbe = "google.com"
)

type ProbeOptions struct {
	ChinaMirror bool      // Use the China mirror for release downloads after discovery.
	Details     io.Writer // Optional human-readable probe diagnostics.
}

// Network contains the observations and the release list from one probe.
type Network struct {
	Source         string // effective download mirror
	ListSource     string // checksum list selected before any mirror override
	Region         string
	InternetAccess bool
	Versions       []VersionInfo
}

type VersionInfo struct {
	Version     string `json:"version" yaml:"version"`
	Checksum    string `json:"checksum,omitempty" yaml:"checksum,omitempty"`
	DownloadURL string `json:"download_url" yaml:"download_url"`
}

type probeResult struct {
	tag      string
	ok       bool
	versions []VersionInfo
	detail   string
}

func probeEndpoint(ctx context.Context, client *http.Client, tag, url string) probeResult {
	result := probeResult{tag: tag}
	method := http.MethodGet
	if tag == googleProbe {
		method = http.MethodHead
	}
	req, err := http.NewRequestWithContext(ctx, method, url, nil)
	if err != nil {
		result.detail = fmt.Sprintf("%-10s request error", tag)
		return result
	}
	start := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		message := "unreachable"
		if tag == googleProbe {
			message = "request error"
		}
		result.detail = fmt.Sprintf("%-10s %s", tag, message)
		return result
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		if tag == googleProbe {
			result.detail = fmt.Sprintf("%-10s ping fail: %d ms", tag, time.Since(start).Milliseconds())
		}
		return result
	}
	if tag == googleProbe {
		result.ok = true
		result.detail = fmt.Sprintf("%-10s ping ok: %d ms", tag, time.Since(start).Milliseconds())
		return result
	}
	result.versions, err = ParseChecksums(resp.Body, tag)
	if err != nil {
		result.detail = fmt.Sprintf("%-10s parse error: %v", tag, err)
		return result
	}
	result.ok = len(result.versions) > 0
	result.detail = fmt.Sprintf("%s  ping ok: %d ms", tag, time.Since(start).Milliseconds())
	return result
}

// ProbeNetwork checks the three endpoints within a single deadline. A usable
// IO checksum list takes precedence over CC regardless of response order.
func ProbeNetwork(opts ProbeOptions) Network {
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	return probeNetwork(ctx, &http.Client{Transport: http.DefaultTransport}, opts)
}

func probeNetwork(ctx context.Context, client *http.Client, opts ProbeOptions) Network {
	endpoints := map[string]string{
		googleProbe: "https://www.google.com",
		ViaIO:       config.RepoPigstyIO + "/src/checksums",
		ViaCC:       config.RepoPigstyCC + "/src/checksums",
	}
	results := make(chan probeResult, len(endpoints))
	for tag, url := range endpoints {
		go func() { results <- probeEndpoint(ctx, client, tag, url) }()
	}
	seen := make(map[string]probeResult, len(endpoints))
collect:
	for range endpoints {
		select {
		case res := <-results:
			seen[res.tag] = res
		case <-ctx.Done():
			// Include observations already queued when the deadline was observed.
			for range len(results) {
				res := <-results
				seen[res.tag] = res
			}
			break collect
		}
	}

	network := Network{Source: ViaNA, Region: "default"}
	for _, tag := range []string{ViaIO, ViaCC} {
		if result := seen[tag]; result.ok {
			network.Source, network.Versions = tag, result.versions
			break
		}
	}
	network.InternetAccess = network.Source != ViaNA || seen[googleProbe].ok
	network.ListSource = network.Source
	if network.InternetAccess && !seen[googleProbe].ok {
		network.Region = "china"
	}
	if opts.ChinaMirror {
		network.Source, network.Region = ViaCC, "china"
		for i, v := range network.Versions {
			network.Versions[i].DownloadURL = releaseURL(config.RepoPigstyCC, v.Version)
		}
	}
	if opts.Details != nil {
		for _, tag := range []string{googleProbe, ViaIO, ViaCC} {
			if detail := seen[tag].detail; detail != "" {
				fmt.Fprintln(opts.Details, detail)
			}
		}
		fmt.Fprintln(opts.Details, "Internet Access   : ", network.InternetAccess)
		fmt.Fprintln(opts.Details, "Pigsty Repo       : ", network.Source)
		fmt.Fprintln(opts.Details, "Inferred Region   : ", network.Region)
		fmt.Fprintln(opts.Details, "Latest Pigsty Ver : ", network.latestVersion())
	}
	return network
}

func (n Network) latestVersion() string {
	for _, v := range n.Versions {
		if !strings.Contains(v.Version, "-") {
			return v.Version
		}
	}
	return config.PigstyVersion
}

// VersionsSince selects the same ordered releases for text and structured output.
func (n Network) VersionsSince(since string) []VersionInfo {
	versions := make([]VersionInfo, 0, len(n.Versions))
	for _, v := range n.Versions {
		if CompareVersions(v.Version, since) >= 0 {
			versions = append(versions, v)
		}
	}
	return versions
}

func (n Network) PrintVersions(since string) {
	const format = "%-10s\t%-36s\t%s\n"
	fmt.Printf(format, "VERSION", "CHECKSUM", "DOWNLOAD URL")
	fmt.Println(strings.Repeat("-", 90))
	for _, v := range n.VersionsSince(since) {
		fmt.Printf(format, v.Version, v.Checksum, v.DownloadURL)
	}
}
