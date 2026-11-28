package grafana

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"pig/internal/grafana"
	"pig/internal/output"
	"pig/inventory"
)

func prepareGrafana(options GrafanaOptions) (*grafanaPrepared, error) {
	return prepareGrafanaConnection(options, true)
}

func prepareGrafanaInfo(options GrafanaOptions) (*grafanaPrepared, error) {
	return prepareGrafanaConnection(options, false)
}

// prepareGrafanaInfoHealth keeps an explicitly selected endpoint observable
// even when the active Inventory cannot be used for credential resolution. If
// the endpoint itself still depends on Inventory, the regular preparation path
// remains authoritative so Pig never probes a guessed instance.
func prepareGrafanaInfoHealth(options GrafanaOptions) (grafanaAPI, *grafanaPrepared, error) {
	if _, err := grafanaAPIPassword(options.Password, options.PasswordFile, nil); err != nil {
		return nil, nil, err
	}
	endpoint := strings.TrimSpace(options.Endpoint)
	if endpoint == "" {
		endpoint = strings.TrimSpace(os.Getenv("GRAFANA_ENDPOINT"))
	}
	if endpoint != "" {
		client, err := grafana.NewClient(grafana.Config{Endpoint: endpoint, HTTPClient: options.HTTPClient})
		if err != nil {
			return nil, nil, grafanaInvalidArgsErr(err)
		}
		return client, nil, nil
	}
	prepared, err := prepareGrafanaInfo(options)
	if err != nil {
		return nil, nil, err
	}
	return prepared.client, prepared, nil
}

func prepareGrafanaConnection(options GrafanaOptions, requireAuthentication bool) (*grafanaPrepared, error) {
	explicitConnection := strings.TrimSpace(options.Endpoint) != "" &&
		strings.TrimSpace(options.Username) != "" &&
		(options.Password != "" || strings.TrimSpace(options.PasswordFile) != "")
	var doc *inventory.Document
	var err error
	if !explicitConnection {
		doc, err = loadGrafanaCredentialInventory(options.Inventory)
		if err != nil {
			return nil, err
		}
	}
	endpoint := grafanaResolveValue(options.Endpoint, "GRAFANA_ENDPOINT", doc, "grafana_endpoint", defaultGrafanaEndpoint)
	username := grafanaResolveValue(options.Username, "GRAFANA_USERNAME", doc, "grafana_admin_username", "admin")
	password, err := grafanaAPIPassword(options.Password, options.PasswordFile, doc)
	if err != nil {
		return nil, err
	}
	credentialConfigured := password != ""
	if requireAuthentication && !credentialConfigured {
		return nil, grafanaConfigErr(errors.New("grafana password is not available from --password, --password-file, GRAFANA_PASSWORD, or all.vars.grafana_admin_password"))
	}
	client, err := grafana.NewClient(grafana.Config{
		Endpoint: endpoint, Username: username, Password: password, HTTPClient: options.HTTPClient,
	})
	if err != nil {
		return nil, grafanaInvalidArgsErr(err)
	}
	return &grafanaPrepared{client: client, username: username, credentialConfigured: credentialConfigured}, nil
}

func loadGrafanaCredentialInventory(filename string) (*inventory.Document, error) {
	filename = strings.TrimSpace(filename)
	if filename == "" {
		return nil, nil
	}
	doc, err := inventory.Load(filename)
	if err != nil {
		return nil, grafanaConfigErr(errors.New("active Inventory could not be parsed for Grafana credential resolution"))
	}
	return doc, nil
}

func grafanaAPIPassword(password, passwordFile string, doc *inventory.Document) (string, error) {
	if password != "" && strings.TrimSpace(passwordFile) != "" {
		return "", grafanaInvalidArgsErr(errors.New("--password and --password-file are mutually exclusive"))
	}
	if password != "" {
		return validateGrafanaPassword(password, "--password")
	}
	passwordFile = strings.TrimSpace(passwordFile)
	if passwordFile != "" {
		absolute, err := filepath.Abs(passwordFile)
		if err != nil {
			return "", grafanaConfigErr(fmt.Errorf("resolve Grafana password file: %w", err))
		}
		info, err := os.Lstat(absolute)
		if err != nil {
			return "", grafanaMissingErr(errors.New("grafana password file is unavailable"))
		}
		if !info.Mode().IsRegular() || info.Size() > maxGrafanaPasswordBytes {
			return "", grafanaInvalidArgsErr(errors.New("grafana password file must be one bounded regular file"))
		}
		if runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0 {
			return "", grafanaInvalidArgsErr(errors.New("grafana password file must be owner-only"))
		}
		raw, err := os.ReadFile(absolute)
		if err != nil {
			return "", grafanaConfigErr(errors.New("grafana password file could not be read"))
		}
		password := strings.TrimSuffix(strings.TrimSuffix(string(raw), "\n"), "\r")
		return validateGrafanaPassword(password, "Grafana password file")
	}
	if password := os.Getenv("GRAFANA_PASSWORD"); password != "" {
		return validateGrafanaPassword(password, "GRAFANA_PASSWORD")
	}
	password, _ = grafanaInventoryString(doc, "grafana_admin_password")
	return validateGrafanaPassword(password, "all.vars.grafana_admin_password")
}

func validateGrafanaPassword(password, source string) (string, error) {
	if len(password) > maxGrafanaPasswordBytes || strings.ContainsAny(password, "\x00\r\n") {
		return "", grafanaInvalidArgsErr(fmt.Errorf("%s must contain one bounded credential line", source))
	}
	return password, nil
}

func grafanaInventoryString(doc *inventory.Document, key string) (string, bool) {
	if doc == nil {
		return "", false
	}
	value, ok := doc.Lookup(inventory.AllVars(key))
	if !ok || value == nil || value.Kind != inventory.ScalarValue || value.Scalar == nil || value.Scalar.Kind != inventory.StringScalar {
		return "", false
	}
	if value.Alias != "" || value.Tag != "" && !strings.HasPrefix(value.Tag, "!!") && !strings.HasPrefix(value.Tag, "tag:yaml.org,2002:") {
		return "", false
	}
	text, ok := value.Scalar.Value.(string)
	return text, ok && text != ""
}

func grafanaContext(options GrafanaOptions) context.Context {
	if options.Context != nil {
		return options.Context
	}
	return context.Background()
}

func preflightGrafanaOrganization(ctx context.Context, client grafanaAPI) (grafana.Organization, error) {
	health, err := client.Health(ctx)
	if err != nil {
		return grafana.Organization{}, err
	}
	if !strings.EqualFold(strings.TrimSpace(health.Database), "ok") {
		return grafana.Organization{}, errors.New("grafana database health is not ok")
	}
	return client.CurrentOrganization(ctx)
}

func fetchGrafanaLiveState(ctx context.Context, client grafanaAPI) (*grafanaLiveState, error) {
	search, err := client.Search(ctx)
	if err != nil {
		return nil, err
	}
	state := &grafanaLiveState{
		Dashboards: make(map[string]grafana.SearchItem),
		Folders:    make(map[string]grafana.SearchItem),
		Search:     append([]grafana.SearchItem(nil), search...),
	}
	for _, item := range search {
		switch item.Type {
		case "dash-db":
			if item.UID != "" {
				state.Dashboards[item.UID] = item
			}
		case "dash-folder":
			if item.UID != "" {
				state.Folders[item.UID] = item
			}
		}
	}
	return state, nil
}

func grafanaResolveValue(explicit, envKey string, doc *inventory.Document, invKey, fallback string) string {
	if value := strings.TrimSpace(explicit); value != "" {
		return value
	}
	if value := strings.TrimSpace(os.Getenv(envKey)); value != "" {
		return value
	}
	if value, ok := grafanaInventoryString(doc, invKey); ok {
		return value
	}
	return fallback
}

type grafanaSession struct {
	ctx    context.Context
	client grafanaAPI
	org    grafana.Organization
	state  *grafanaLiveState
}

func prepareGrafanaWithOrg(options GrafanaOptions, opName string) (*grafanaSession, *output.Result) {
	prepared, err := prepareGrafana(options)
	if err != nil {
		return nil, grafanaSetupFailure("Grafana "+opName+" setup failed", err)
	}
	ctx := grafanaContext(options)
	org, err := preflightGrafanaOrganization(ctx, prepared.client)
	if err != nil {
		return nil, grafanaAPIFailure("Grafana "+opName+" preflight failed", prepared.client, err)
	}
	return &grafanaSession{ctx: ctx, client: prepared.client, org: org}, nil
}

func prepareGrafanaWithState(options GrafanaOptions, opName string) (*grafanaSession, *output.Result) {
	session, failure := prepareGrafanaWithOrg(options, opName)
	if failure != nil {
		return nil, failure
	}
	state, err := fetchGrafanaLiveState(session.ctx, session.client)
	if err != nil {
		return nil, grafanaAPIFailure("Grafana "+opName+" preflight failed", session.client, err)
	}
	session.state = state
	return session, nil
}
