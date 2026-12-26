package ext

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"pig/internal/config"
	"pig/internal/utils"
)

func TestExtensionCatalogURLsMirrorUsesPigstyCCOnly(t *testing.T) {
	urls := extensionCatalogURLs(true)
	if len(urls) != 1 {
		t.Fatalf("mirror urls length = %d, want 1", len(urls))
	}
	want := config.RepoPigstyCC + "/ext/data/extension.csv"
	if urls[0] != want {
		t.Fatalf("mirror url = %q, want %q", urls[0], want)
	}
}

func TestExtensionCatalogURLsDefaultKeepsFallbackOrder(t *testing.T) {
	urls := extensionCatalogURLs(false)
	if len(urls) != 2 {
		t.Fatalf("default urls length = %d, want 2", len(urls))
	}
	if urls[0] != config.RepoPigstyIO+"/ext/data/extension.csv" {
		t.Fatalf("default first url = %q", urls[0])
	}
	if urls[1] != config.RepoPigstyCC+"/ext/data/extension.csv" {
		t.Fatalf("default fallback url = %q", urls[1])
	}
}

func TestMirrorAttemptDetailHandlesSingleMirrorURL(t *testing.T) {
	detail := utils.MirrorAttemptDetail([]string{config.RepoPigstyCC + "/ext/data/extension.csv"}, errors.New("boom"))
	if !strings.Contains(detail, config.RepoPigstyCC+"/ext/data/extension.csv") {
		t.Fatalf("detail missing mirror url: %q", detail)
	}
	if !strings.Contains(detail, "boom") {
		t.Fatalf("detail missing error: %q", detail)
	}
}

type catalogRoundTripFunc func(*http.Request) (*http.Response, error)

func (f catalogRoundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func mockCatalogMirrors(t *testing.T, content func(string) []byte) {
	t.Helper()
	client := utils.DefaultClient()
	origTransport, origConfigDir := client.Transport, config.ConfigDir
	config.ConfigDir = t.TempDir()
	client.Transport = catalogRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		var body io.ReadCloser = http.NoBody
		if req.Method == http.MethodGet {
			body = io.NopCloser(bytes.NewReader(content(req.URL.Hostname())))
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     make(http.Header),
			Body:       body,
			Request:    req,
		}, nil
	})
	t.Cleanup(func() { client.Transport, config.ConfigDir = origTransport, origConfigDir })
}

func TestSupersededCatalogCacheAndMirrorSelection(t *testing.T) {
	old := append(bytes.Clone(embedExtensionData), '\n')
	hash := fmt.Sprintf("%x", sha256.Sum256(old))
	supersededCatalogs[hash] = "test-release"
	t.Cleanup(func() { delete(supersededCatalogs, hash) })
	staleRequested := make(chan struct{})
	mockCatalogMirrors(t, func(host string) []byte {
		if host == "repo.pigsty.io" {
			close(staleRequested)
			return old
		}
		<-staleRequested
		return embedExtensionData
	})
	path := filepath.Join(config.ConfigDir, "extension.csv")
	check := func(want string, paths ...string) {
		t.Helper()
		got, err := NewExtensionCatalog(paths...)
		if err != nil {
			t.Fatal(err)
		}
		if got.DataPath != want {
			t.Fatalf("catalog selection = %v, want %s", got.DataPath, want)
		}
	}
	if err := os.WriteFile(path, old, 0600); err != nil {
		t.Fatal(err)
	}
	check("embedded")
	check(path, path)
	custom := append(bytes.Clone(old), '\n')
	if err := os.WriteFile(path, custom, 0600); err != nil {
		t.Fatal(err)
	}
	check(path)
	t.Run("all stale", func(t *testing.T) {
		mockCatalogMirrors(t, func(string) []byte { return old })
		config.ConfigDir = filepath.Dir(path)
		if result := ReloadCatalogResult(); result.Success || !strings.Contains(result.Detail, "test-release") {
			t.Fatalf("stale mirrors: %+v", result)
		}
		if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, custom) {
			t.Fatalf("failed reload replaced the cache: %v", err)
		}
	})
	result := ReloadCatalogResult()
	data, ok := result.Data.(*ReloadResultData)
	if !result.Success || !ok || data.SourceURL != extensionCatalogURLs(true)[0] {
		t.Fatalf("did not select the current mirror: %+v", result)
	}
	if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, embedExtensionData) {
		t.Fatalf("expected current catalog on disk: %v", err)
	}
}

func TestReloadCatalogCountsEveryDownloadedRecord(t *testing.T) {
	ec := loadEmbeddedCatalogForTest(t)
	want := len(ec.Extensions)
	mockCatalogMirrors(t, func(string) []byte { return embedExtensionData })

	result := ReloadCatalogResult(true)
	data, ok := result.Data.(*ReloadResultData)
	if !result.Success || !ok || data.ExtensionCount != want {
		t.Fatalf("reload result = %#v, want %d catalog records", result, want)
	}
	if !strings.Contains(result.Message, fmt.Sprintf("%d extensions", want)) {
		t.Fatalf("reload message = %q, want %d catalog records", result.Message, want)
	}
	saved, err := os.ReadFile(filepath.Join(config.ConfigDir, "extension.csv"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(saved, embedExtensionData) {
		t.Fatal("reload must preserve the downloaded catalog")
	}
}

func TestReloadRejectsHeaderOnlyWithoutReplacingCache(t *testing.T) {
	header, _, _ := bytes.Cut(embedExtensionData, []byte{'\n'})
	mockCatalogMirrors(t, func(string) []byte { return header })
	path := filepath.Join(config.ConfigDir, "extension.csv")
	if err := os.WriteFile(path, embedExtensionData, 0600); err != nil {
		t.Fatal(err)
	}
	if result := ReloadCatalogResult(); result.Success {
		t.Fatal("accepted an empty catalog")
	}
	if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, embedExtensionData) {
		t.Fatalf("empty response replaced cache: %v", err)
	}
}
