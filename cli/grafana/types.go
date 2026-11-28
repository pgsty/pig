package grafana

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"sort"
	"strings"

	"pig/internal/grafana"
	"pig/internal/output"
)

const (
	GrafanaInfoKind  = "pig.sty.grafana.info/v1"
	GrafanaListKind  = "pig.sty.grafana.list/v1"
	GrafanaBootKind  = "pig.sty.grafana.boot/v1"
	GrafanaLoadKind  = "pig.sty.grafana.load/v1"
	GrafanaInitKind  = "pig.sty.grafana.init/v1"
	GrafanaDumpKind  = "pig.sty.grafana.dump/v1"
	GrafanaCleanKind = "pig.sty.grafana.clean/v1"
	GrafanaLangKind  = "pig.sty.grafana.lang/v1"
	GrafanaStyleKind = "pig.sty.grafana.style/v1"

	defaultGrafanaEndpoint  = "http://i.pigsty/ui"
	maxGrafanaPasswordBytes = 64 << 10
	grafanaLanguageSet      = "Grafana 13.1.0"
)

// GrafanaOptions contains Grafana connection details and one local dashboard
// scope. Secrets are consumed while preparing the client and are never copied
// into result DTOs.
type GrafanaOptions struct {
	Context      context.Context
	Home         string
	Inventory    string
	Path         string
	DumpDir      string
	Endpoint     string
	Username     string
	Password     string
	PasswordFile string
	All          bool
	Yes          bool
	DryRun       bool
	PlanDigest   string
	HTTPClient   *http.Client
}

type GrafanaObjectResult struct {
	Phase      string `json:"phase,omitempty" yaml:"phase,omitempty"`
	ObjectKind string `json:"object_kind" yaml:"object_kind"`
	UID        string `json:"uid" yaml:"uid"`
	FolderUID  string `json:"folder_uid,omitempty" yaml:"folder_uid,omitempty"`
	Action     string `json:"action" yaml:"action"`
	Status     string `json:"status" yaml:"status"`
	Message    string `json:"message,omitempty" yaml:"message,omitempty"`
	ResultCode int    `json:"result_code,omitempty" yaml:"result_code,omitempty"`
}

type GrafanaPreferenceInfo struct {
	HomeDashboardUID string `json:"home_dashboard_uid,omitempty" yaml:"home_dashboard_uid,omitempty"`
	Theme            string `json:"theme,omitempty" yaml:"theme,omitempty"`
	Language         string `json:"language,omitempty" yaml:"language,omitempty"`
	Timezone         string `json:"timezone,omitempty" yaml:"timezone,omitempty"`
	WeekStart        string `json:"week_start,omitempty" yaml:"week_start,omitempty"`
}

type GrafanaInfoData struct {
	Kind                    string                 `json:"kind" yaml:"kind"`
	Endpoint                string                 `json:"endpoint" yaml:"endpoint"`
	Status                  string                 `json:"status" yaml:"status"`
	Database                string                 `json:"database,omitempty" yaml:"database,omitempty"`
	Version                 string                 `json:"version,omitempty" yaml:"version,omitempty"`
	Commit                  string                 `json:"commit,omitempty" yaml:"commit,omitempty"`
	AuthStatus              string                 `json:"auth_status" yaml:"auth_status"`
	Username                string                 `json:"username,omitempty" yaml:"username,omitempty"`
	OrganizationID          int64                  `json:"organization_id,omitempty" yaml:"organization_id,omitempty"`
	Organization            string                 `json:"organization,omitempty" yaml:"organization,omitempty"`
	DashboardCount          *int                   `json:"dashboard_count,omitempty" yaml:"dashboard_count,omitempty"`
	FolderCount             *int                   `json:"folder_count,omitempty" yaml:"folder_count,omitempty"`
	OrganizationPreferences *GrafanaPreferenceInfo `json:"organization_preferences,omitempty" yaml:"organization_preferences,omitempty"`
	UserPreferences         *GrafanaPreferenceInfo `json:"user_preferences,omitempty" yaml:"user_preferences,omitempty"`
}

func (d *GrafanaInfoData) Text() string {
	if d == nil {
		return ""
	}
	lines := []string{
		"  endpoint: " + d.Endpoint,
		"  status: " + emptyGrafanaText(d.Status),
		"  database: " + emptyGrafanaText(d.Database),
		"  version: " + emptyGrafanaText(d.Version),
		"  commit: " + emptyGrafanaText(d.Commit),
		"  authentication: " + emptyGrafanaText(d.AuthStatus),
	}
	if d.Username != "" {
		lines = append(lines, "  username: "+d.Username)
	}
	if d.Organization != "" {
		lines = append(lines, "  organization: "+d.Organization)
	}
	if d.DashboardCount != nil {
		lines = append(lines, fmt.Sprintf("  dashboards: %d", *d.DashboardCount))
	}
	if d.FolderCount != nil {
		lines = append(lines, fmt.Sprintf("  folders: %d", *d.FolderCount))
	}
	if d.OrganizationPreferences != nil {
		lines = append(lines, "  org preferences: "+formatGrafanaPreferenceInfo(*d.OrganizationPreferences))
	}
	if d.UserPreferences != nil {
		lines = append(lines, "  user preferences: "+formatGrafanaPreferenceInfo(*d.UserPreferences))
	}
	return strings.Join(lines, "\n")
}

type GrafanaDashboardListItem struct {
	UID         string `json:"uid" yaml:"uid"`
	Title       string `json:"title" yaml:"title"`
	FolderUID   string `json:"folder_uid,omitempty" yaml:"folder_uid,omitempty"`
	FolderTitle string `json:"folder_title,omitempty" yaml:"folder_title,omitempty"`
	URL         string `json:"url,omitempty" yaml:"url,omitempty"`
}

type GrafanaListData struct {
	Kind         string                     `json:"kind" yaml:"kind"`
	Endpoint     string                     `json:"endpoint" yaml:"endpoint"`
	Organization string                     `json:"organization,omitempty" yaml:"organization,omitempty"`
	Count        int                        `json:"count" yaml:"count"`
	Dashboards   []GrafanaDashboardListItem `json:"dashboards" yaml:"dashboards"`
}

func (d *GrafanaListData) Text() string {
	if d == nil {
		return ""
	}
	metadata := fmt.Sprintf("  endpoint: %s\n  organization: %s\n  dashboards: %d", d.Endpoint, emptyGrafanaText(d.Organization), d.Count)
	if len(d.Dashboards) == 0 {
		return metadata
	}
	rows := make([][]string, 0, len(d.Dashboards))
	for _, dashboard := range d.Dashboards {
		folder := dashboard.FolderTitle
		if folder == "" {
			folder = dashboard.FolderUID
		}
		if folder == "" {
			folder = "General"
		}
		rows = append(rows, []string{dashboard.UID, dashboard.Title, folder, dashboard.URL})
	}
	return metadata + "\n" + strings.TrimSuffix(output.RenderTable([]string{"UID", "TITLE", "FOLDER", "URL"}, rows), "\n")
}

type GrafanaActionData struct {
	Kind         string                `json:"kind" yaml:"kind"`
	Endpoint     string                `json:"endpoint" yaml:"endpoint"`
	Organization string                `json:"organization,omitempty" yaml:"organization,omitempty"`
	Scope        string                `json:"scope" yaml:"scope"`
	Path         string                `json:"path,omitempty" yaml:"path,omitempty"`
	All          bool                  `json:"all,omitempty" yaml:"all,omitempty"`
	DryRun       bool                  `json:"dry_run,omitempty" yaml:"dry_run,omitempty"`
	PlanDigest   string                `json:"plan_digest,omitempty" yaml:"plan_digest,omitempty"`
	Setting      string                `json:"setting,omitempty" yaml:"setting,omitempty"`
	Value        string                `json:"value,omitempty" yaml:"value,omitempty"`
	Results      []GrafanaObjectResult `json:"results" yaml:"results"`
	Failed       int                   `json:"failed" yaml:"failed"`
}

func (d *GrafanaActionData) Text() string {
	if d == nil {
		return ""
	}
	hasPhase := false
	for _, result := range d.Results {
		if result.Phase != "" {
			hasPhase = true
			break
		}
	}
	rows := make([][]string, 0, len(d.Results))
	for _, result := range d.Results {
		if hasPhase {
			rows = append(rows, []string{result.Phase, result.ObjectKind, result.UID, result.FolderUID, result.Action, result.Status, result.Message})
		} else {
			rows = append(rows, []string{result.ObjectKind, result.UID, result.FolderUID, result.Action, result.Status, result.Message})
		}
	}
	metadata := fmt.Sprintf("  endpoint: %s\n  organization: %s\n  scope: %s", d.Endpoint, emptyGrafanaText(d.Organization), d.Scope)
	if d.Path != "" {
		metadata += "\n  path: " + d.Path
	}
	if d.Setting != "" {
		metadata += "\n  setting: " + d.Setting + "\n  value: " + d.Value
	}
	if len(rows) == 0 {
		return metadata
	}
	headings := []string{"KIND", "UID", "FOLDER", "ACTION", "STATUS", "MESSAGE"}
	if hasPhase {
		headings = []string{"PHASE", "KIND", "UID", "FOLDER", "ACTION", "STATUS", "MESSAGE"}
	}
	return metadata + "\n" + strings.TrimSuffix(output.RenderTable(headings, rows), "\n")
}

type grafanaAPI interface {
	Endpoint() string
	Health(context.Context) (grafana.Health, error)
	CurrentOrganization(context.Context) (grafana.Organization, error)
	Search(context.Context) ([]grafana.SearchItem, error)
	GetDashboard(context.Context, string) (grafana.DashboardEnvelope, error)
	GetDashboardResource(context.Context, string, string) (map[string]interface{}, error)
	UpsertDashboard(context.Context, map[string]interface{}, string) error
	UpsertDashboardResource(context.Context, map[string]interface{}, string, string) error
	DeleteDashboard(context.Context, string) error
	CreateFolder(context.Context, string, string) error
	UpdateFolder(context.Context, string, string) error
	DeleteFolder(context.Context, string) error
	UpdateCurrentOrganization(context.Context, string) error
	StarDashboard(context.Context, string) error
	CurrentOrganizationPreferences(context.Context) (grafana.Preferences, error)
	CurrentUserPreferences(context.Context) (grafana.Preferences, error)
	PatchOrganizationPreferences(context.Context, grafana.PreferencesPatch) error
	PatchUserPreferences(context.Context, grafana.PreferencesPatch) error
}

type grafanaLoadAPI interface {
	Endpoint() string
	CreateFolder(context.Context, string, string) error
	UpdateFolder(context.Context, string, string) error
	UpsertDashboard(context.Context, map[string]interface{}, string) error
	UpsertDashboardResource(context.Context, map[string]interface{}, string, string) error
}

type grafanaPrepared struct {
	client               grafanaAPI
	username             string
	credentialConfigured bool
}

type grafanaLiveState struct {
	Dashboards map[string]grafana.SearchItem
	Folders    map[string]grafana.SearchItem
	Search     []grafana.SearchItem
}

type grafanaSetupError struct {
	code int
	err  error
}

func (e *grafanaSetupError) Error() string {
	if e == nil || e.err == nil {
		return "grafana setup failed"
	}
	return e.err.Error()
}

func (e *grafanaSetupError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.err
}

func grafanaInvalidArgsErr(err error) error {
	return &grafanaSetupError{code: output.CodeStyGrafanaInvalidArgs, err: err}
}

func grafanaMissingErr(err error) error {
	return &grafanaSetupError{code: output.CodeStyGrafanaResourceMissing, err: err}
}

func grafanaConfigErr(err error) error {
	return &grafanaSetupError{code: output.CodeStyGrafanaConfigInvalid, err: err}
}

func formatGrafanaPreferenceInfo(preference GrafanaPreferenceInfo) string {
	parts := make([]string, 0, 5)
	for _, pair := range [][2]string{
		{"home", preference.HomeDashboardUID},
		{"theme", preference.Theme},
		{"language", preference.Language},
		{"timezone", preference.Timezone},
		{"week_start", preference.WeekStart},
	} {
		if pair[1] != "" {
			parts = append(parts, pair[0]+"="+pair[1])
		}
	}
	if len(parts) == 0 {
		return "inherited defaults"
	}
	return strings.Join(parts, ", ")
}

func grafanaPreferenceInfo(preference grafana.Preferences) *GrafanaPreferenceInfo {
	return &GrafanaPreferenceInfo{
		HomeDashboardUID: preference.HomeDashboardUID,
		Theme:            preference.Theme,
		Language:         preference.Language,
		Timezone:         preference.Timezone,
		WeekStart:        preference.WeekStart,
	}
}

func newGrafanaActionData(kind string, client grafanaAPI, organization grafana.Organization, scope *grafanaScope) *GrafanaActionData {
	data := &GrafanaActionData{
		Kind: kind, Endpoint: client.Endpoint(), Organization: organization.Name,
		Results: []GrafanaObjectResult{},
	}
	if scope != nil {
		data.Scope = string(scope.Kind)
		data.Path = scope.Path
	}
	return data
}

func grafanaMutationResult(kind, uid, folderUID, action string, err error) GrafanaObjectResult {
	if err == nil {
		return GrafanaObjectResult{ObjectKind: kind, UID: uid, FolderUID: folderUID, Action: action, Status: "applied"}
	}
	return GrafanaObjectResult{
		ObjectKind: kind, UID: uid, FolderUID: folderUID, Action: action, Status: "failed",
		Message: "Grafana rejected or failed the object mutation", ResultCode: grafanaAPIResultCode(err),
	}
}

func grafanaInternalFailure(kind, uid, folderUID, action string, err error) GrafanaObjectResult {
	message := "object could not be processed safely"
	if err != nil && !strings.Contains(strings.ToLower(err.Error()), "password") {
		message = err.Error()
	}
	return GrafanaObjectResult{
		ObjectKind: kind, UID: uid, FolderUID: folderUID, Action: action, Status: "failed",
		Message: message, ResultCode: output.CodeStyGrafanaPartialFailure,
	}
}

func finishGrafanaAction(message string, data *GrafanaActionData) *output.Result {
	if data == nil {
		return output.Fail(output.CodeStyGrafanaPartialFailure, message)
	}
	sortGrafanaResults(data.Results)
	data.Failed = 0
	for _, result := range data.Results {
		if result.Status == "failed" {
			data.Failed++
		}
	}
	if data.Failed > 0 {
		return output.Fail(output.CodeStyGrafanaPartialFailure, message+" with per-object failures").WithData(data)
	}
	return output.OK(message, data)
}

func sortGrafanaResults(results []GrafanaObjectResult) {
	phaseRank := func(phase string) int {
		switch phase {
		case "load":
			return 0
		case "boot":
			return 1
		default:
			return 2
		}
	}
	rank := func(kind string) int {
		switch kind {
		case "organization":
			return 0
		case "folder":
			return 1
		case "dashboard":
			return 2
		case "preference":
			return 3
		default:
			return 4
		}
	}
	sort.SliceStable(results, func(i, j int) bool {
		if results[i].Phase != results[j].Phase {
			return phaseRank(results[i].Phase) < phaseRank(results[j].Phase)
		}
		if results[i].ObjectKind != results[j].ObjectKind {
			return rank(results[i].ObjectKind) < rank(results[j].ObjectKind)
		}
		if results[i].FolderUID != results[j].FolderUID {
			return results[i].FolderUID < results[j].FolderUID
		}
		if results[i].UID != results[j].UID {
			return results[i].UID < results[j].UID
		}
		return results[i].Action < results[j].Action
	})
}

func grafanaAPIResultCode(err error) int {
	status := grafana.StatusCode(err)
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return output.CodeStyGrafanaPermissionDenied
	}
	if status == http.StatusNotFound {
		return output.CodeStyGrafanaResourceMissing
	}
	var netError net.Error
	if errors.As(err, &netError) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return output.CodeStyGrafanaNetworkFailed
	}
	var requestError *grafana.RequestError
	if errors.As(err, &requestError) {
		return output.CodeStyGrafanaNetworkFailed
	}
	return output.CodeStyGrafanaPartialFailure
}

func grafanaAPIFailure(message string, client grafanaAPI, err error) *output.Result {
	detail := err.Error()
	if client != nil && client.Endpoint() != "" {
		detail += " (endpoint: " + client.Endpoint() + ")"
	}
	return output.Fail(grafanaAPIResultCode(err), message).WithDetail(detail)
}

func grafanaSetupFailure(message string, err error) *output.Result {
	if err == nil {
		return output.Fail(output.CodeStyGrafanaConfigInvalid, message)
	}
	var setupErr *grafanaSetupError
	if errors.As(err, &setupErr) && setupErr.code != 0 {
		return output.Fail(setupErr.code, message).WithDetail(err.Error())
	}
	if errors.Is(err, os.ErrNotExist) {
		return output.Fail(output.CodeStyGrafanaResourceMissing, message).WithDetail(err.Error())
	}
	return output.Fail(output.CodeStyGrafanaConfigInvalid, message).WithDetail(err.Error())
}

func emptyGrafanaText(value string) string {
	if value == "" {
		return "unknown"
	}
	return value
}
