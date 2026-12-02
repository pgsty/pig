package get

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"pig/internal/config"
)

func TestGetVerFromName(t *testing.T) {
	tests := []struct {
		filename string
		expected string
		wantErr  bool
	}{
		{"pigsty-v1.0.0.tgz", "v1.0.0", false},
		{"pigsty-v2.3.1.tgz", "v2.3.1", false},
		{"pigsty-v3.5.1.tgz", "v3.5.1", false},
		{"pigsty-v2.3.1-a1.tgz", "v2.3.1-a1", false},
		{"pigsty-v3.5.1-b1.tgz", "v3.5.1-b1", false},
		{"pigsty-v2.3.1-c1.tgz", "v2.3.1-c1", false},
		{"pigsty-v3.5.1-alpha3.tgz", "v3.5.1-alpha3", false},
		{"pigsty-v3.5.1-beta4.tgz", "v3.5.1-beta4", false},
		{"pigsty-v3.5.1-rc5.tgz", "v3.5.1-rc5", false},
		{"invalid-filename.tgz", "", true},
		{"pgisty-v1.2.3.tgz", "", true},
		{"pigsty-v1.2.3.tar.gz", "", true},
	}

	for _, tt := range tests {
		version, err := GetVerFromName(tt.filename)
		if (err != nil) != tt.wantErr {
			t.Errorf("GetVerFromName(%s) error = %v, wantErr %v", tt.filename, err, tt.wantErr)
			continue
		}
		if version != tt.expected {
			t.Errorf("ExtractVersionFromFilename(%s) = %s, expected %s", tt.filename, version, tt.expected)
		}
	}
}

func TestCompareVersions(t *testing.T) {
	tests := []struct {
		v1       string
		v2       string
		expected int
	}{
		// Compare main version numbers
		{"v1.0.0", "v1.0.0", 0},
		{"v2.0.0", "v1.0.0", 1},
		{"v1.0.0", "v2.0.0", -1},
		{"v2.1.0", "v2.0.9", 1},
		{"v2.0.10", "v2.0.9", 1},
		{"v2.0.0", "v2.0.0.1", -1},
		{"v2.0.0", "v2.0.0", 0},

		// Compare release vs pre-release versions
		{"v2.0.0", "v2.0.0-a1", 1}, // Release is greater than alpha
		{"v2.0.0", "v2.0.0-b1", 1}, // Release is greater than beta
		{"v2.0.0", "v2.0.0-c1", 1}, // Release is greater than rc

		// Compare different pre-release types
		{"v2.0.0-a1", "v2.0.0-b1", -1}, // alpha < beta
		{"v2.0.0-b1", "v2.0.0-c1", -1}, // beta < rc
		{"v2.0.0-a1", "v2.0.0-c1", -1}, // alpha < rc

		// Compare same pre-release type with different numbers
		{"v2.0.0-a1", "v2.0.0-a2", -1},
		{"v2.0.0-b1", "v2.0.0-b2", -1},
		{"v2.0.0-c1", "v2.0.0-c2", -1},

		// Compare versions with pre-release across different versions
		{"v2.0.0-c1", "v2.0.1", -1},    // Lower version with rc < higher version
		{"v2.0.0-b1", "v2.0.1-a1", -1}, // Lower version with beta < higher version with alpha

		// Compare pre-release type with full name
		{"v2.0.0-alpha1", "v2.0.0-b1", -1}, // alpha < beta
		{"v2.0.0-beta1", "v2.0.0-rc1", -1}, // beta < rc
		{"v2.0.0-a1", "v2.0.0-rc1", -1},    // alpha < rc
	}

	for _, tt := range tests {
		result := CompareVersions(tt.v1, tt.v2)
		if result != tt.expected {
			t.Errorf("CompareVersions(%s, %s) = %d, expected %d", tt.v1, tt.v2, result, tt.expected)
		}
	}
}

func TestParseChecksums(t *testing.T) {
	data := `
649c7b9f778c61324cb6d350dbda4f5e  pigsty-v0.8.1.tgz
8436905916465e74bfcb3d8192c11c85  pigsty-v1.0.0.tgz
0b9958a9305775a703a990d7c6728c21  pigsty-v1.0.0.tgz
invalid line without proper format
e62f9ce9f89a58958609da7b234bf2f2  pigsty-v3.1.0.tgz
`

	reader := strings.NewReader(data)
	versions, err := ParseChecksums(reader, "pigsty")

	if err != nil {
		t.Errorf("ParseChecksums error: %v", err)
	}

	if len(versions) != 4 {
		t.Errorf("Expected 4 versions, got %d", len(versions))
	}

	expectedVersions := []string{"v3.1.0", "v1.0.0", "v1.0.0", "v0.8.1"}
	for i, v := range versions {
		if v.Version != expectedVersions[i] {
			t.Errorf("Expected version %s at index %d, got %s", expectedVersions[i], i, v.Version)
		}
	}
}

func TestCompleteVersion(t *testing.T) {
	network := Network{Versions: []VersionInfo{
		{Version: "v4.0.0"},
		{Version: "v2.7.0"},
		{Version: "v2.0.2"},
		{Version: "v2.0.1-rc1"},
		{Version: "v2.0.0"},
		{Version: "v1.5.1"},
		{Version: "v1.0.0"},
	}}

	tests := []struct {
		input    string
		expected string
	}{
		// Complete version strings should return as-is
		{"v1.0.0", "v1.0.0"},
		{"v2.0.0", "v2.0.0"},

		// Partial versions should return highest matching stable version
		{"v1", "v1.5.1"},
		{"v1.0", "v1.0.0"},
		{"v2", "v2.7.0"},
		{"v2.0", "v2.0.2"},

		// Version without v prefix should get prefix added
		{"1.0.0", "v1.0.0"},
		{"2.0.0", "v2.0.0"},

		// Non-matching versions should return unchanged
		{"v9.9.9", "v9.9.9"},
		{"v4", "v4.0.0"},

		// Pre-release versions should be ignored when completing
		{"v2.0", "v2.0.2"},
	}

	for _, tt := range tests {
		result := network.CompleteVersion(tt.input)
		if result != tt.expected {
			t.Errorf("CompleteVersion(%s) = %s, expected %s", tt.input, result, tt.expected)
		}
	}
}

type probeTransport func(*http.Request) (*http.Response, error)

func (f probeTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// Different commands may probe concurrently and choose different mirrors. A
// list containing only prereleases must fall back to the built-in stable version.
func TestNetworkSnapshotsAreIndependent(t *testing.T) {
	for _, tc := range []struct {
		name, ioList, ccList   string
		google, mirror         bool
		source, region, latest string
	}{
		{"io-first", "abc pigsty-v9.2.0.tgz", "def pigsty-v9.9.0.tgz", true, false, ViaIO, "default", "v9.2.0"},
		{"mirror-keeps-metadata", "abc pigsty-v9.2.0.tgz", "", true, true, ViaCC, "china", "v9.2.0"},
		{"cc-only", "", "def pigsty-v9.9.0.tgz", false, false, ViaCC, "china", "v9.9.0"},
		{"prerelease-only", "abc pigsty-v9.9.0-rc1.tgz", "", true, false, ViaIO, "default", config.PigstyVersion},
		{"offline", "", "", false, false, ViaNA, "default", config.PigstyVersion},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			client := &http.Client{Transport: probeTransport(func(r *http.Request) (*http.Response, error) {
				code, body := http.StatusOK, ""
				switch r.URL.Host {
				case "repo.pigsty.io":
					body = tc.ioList
				case "repo.pigsty.cc":
					body = tc.ccList
				case "www.google.com":
					if !tc.google {
						code = http.StatusServiceUnavailable
					}
				}
				return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(body))}, nil
			})}
			network := probeNetwork(t.Context(), client, ProbeOptions{ChinaMirror: tc.mirror})
			if network.Source != tc.source || network.Region != tc.region ||
				network.CompleteVersion("latest") != tc.latest || network.InternetAccess != (tc.google || tc.ioList != "" || tc.ccList != "") {
				t.Fatalf("unexpected network snapshot: %+v", network)
			}
			if tc.mirror {
				v := network.LookupVersion("9.2.0")
				if v == nil || v.DownloadURL != config.RepoPigstyCC+"/src/pigsty-v9.2.0.tgz" || v.Checksum != "abc" {
					t.Fatalf("mirrored release = %+v", v)
				}
			}
		})
	}
}

func TestCancelledProbeReturnsBeforeSlowEndpoints(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	started := make(chan struct{}, 3)
	release := make(chan struct{})
	defer close(release)
	client := &http.Client{Transport: probeTransport(func(r *http.Request) (*http.Response, error) {
		started <- struct{}{}
		<-r.Context().Done()
		<-release
		return nil, r.Context().Err()
	})}
	var details bytes.Buffer
	done := make(chan Network, 1)
	go func() { done <- probeNetwork(ctx, client, ProbeOptions{Details: &details}) }()
	for range 3 {
		<-started
	}
	cancel()
	select {
	case n := <-done:
		if n.Source != ViaNA || n.InternetAccess || !strings.Contains(details.String(), "Inferred Region") {
			t.Fatalf("cancelled probe = %+v, details %q", n, &details)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("probe waited for endpoints after cancellation")
	}
}

type slowProbeDetails struct {
	bytes.Buffer
}

func (w *slowProbeDetails) Write(data []byte) (int, error) {
	time.Sleep(time.Second)
	return w.Buffer.Write(data)
}

func TestSlowDiagnosticsDoNotChangeNetworkSelection(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
		defer cancel()
		client := &http.Client{Transport: probeTransport(func(r *http.Request) (*http.Response, error) {
			if r.URL.Host != "www.google.com" {
				time.Sleep(20 * time.Millisecond)
			}
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("abc pigsty-v9.2.0.tgz"))}, nil
		})}
		var details slowProbeDetails
		n := probeNetwork(ctx, client, ProbeOptions{Details: &details})
		if n.Source != ViaIO || n.Region != "default" || !n.InternetAccess {
			t.Fatalf("slow diagnostic writer changed snapshot: %+v", n)
		}
		for _, tag := range []string{googleProbe, ViaIO, ViaCC} {
			if !strings.Contains(details.String(), tag) {
				t.Fatalf("missing %s observation: %s", tag, &details)
			}
		}
	})
}

func TestProbeNetworkChinaMirrorDetailsReflectEffectiveSelection(t *testing.T) {
	client := &http.Client{Transport: probeTransport(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusServiceUnavailable, Body: io.NopCloser(strings.NewReader(""))}, nil
	})}
	var details bytes.Buffer
	n := probeNetwork(t.Context(), client, ProbeOptions{ChinaMirror: true, Details: &details})
	if n.Source != ViaCC || n.Region != "china" {
		t.Fatalf("network = %+v, want pigsty.cc / china", n)
	}
	got := details.String()
	if !strings.Contains(got, "Pigsty Repo       :  pigsty.cc") || !strings.Contains(got, "Inferred Region   :  china") {
		t.Fatalf("ChinaMirror details did not reflect effective override:\n%s", got)
	}
}
