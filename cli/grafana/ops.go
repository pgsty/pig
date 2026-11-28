package grafana

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"

	"pig/internal/grafana"
	"pig/internal/output"
)

// GrafanaInfo separates public endpoint health from authenticated API health.
// This makes it useful both as a readiness probe and as a credential check.
func GrafanaInfo(options GrafanaOptions) *output.Result {
	healthClient, prepared, err := prepareGrafanaInfoHealth(options)
	if err != nil {
		return grafanaSetupFailure("Grafana info setup failed", err)
	}
	data := &GrafanaInfoData{
		Kind: GrafanaInfoKind, Endpoint: healthClient.Endpoint(), Status: "unknown",
		AuthStatus: "not_configured",
	}
	ctx := grafanaContext(options)
	health, err := healthClient.Health(ctx)
	if err != nil {
		data.Status = "unreachable"
		return grafanaAPIFailure("Grafana health check failed", healthClient, err).WithData(data)
	}
	data.Database, data.Version, data.Commit = health.Database, health.Version, health.Commit
	if strings.EqualFold(strings.TrimSpace(health.Database), "ok") {
		data.Status = "healthy"
	} else {
		data.Status = "unhealthy"
		return output.Fail(output.CodeStyGrafanaPartialFailure, "Grafana reported an unhealthy database").WithData(data)
	}
	if prepared == nil {
		prepared, err = prepareGrafanaInfo(options)
		if err != nil {
			data.AuthStatus = "error"
			return grafanaSetupFailure("Grafana is healthy but authentication setup failed", err).WithData(data)
		}
	}
	data.Username = prepared.username
	if !prepared.credentialConfigured {
		return output.OK("Grafana is healthy; authentication is not configured", data)
	}

	organization, err := prepared.client.CurrentOrganization(ctx)
	if err != nil {
		data.AuthStatus = grafanaAuthenticationStatus(err)
		return grafanaAPIFailure("Grafana authentication check failed", prepared.client, err).WithData(data)
	}
	data.AuthStatus = "authenticated"
	data.OrganizationID, data.Organization = organization.ID, organization.Name
	state, err := fetchGrafanaLiveState(ctx, prepared.client)
	if err != nil {
		return grafanaAPIFailure("Grafana dashboard inventory check failed", prepared.client, err).WithData(data)
	}
	dashboardCount, folderCount := len(state.Dashboards), len(state.Folders)
	data.DashboardCount, data.FolderCount = &dashboardCount, &folderCount
	organizationPreferences, err := prepared.client.CurrentOrganizationPreferences(ctx)
	if err != nil {
		return grafanaAPIFailure("Grafana organization preferences check failed", prepared.client, err).WithData(data)
	}
	data.OrganizationPreferences = grafanaPreferenceInfo(organizationPreferences)
	userPreferences, err := prepared.client.CurrentUserPreferences(ctx)
	if err != nil {
		return grafanaAPIFailure("Grafana user preferences check failed", prepared.client, err).WithData(data)
	}
	data.UserPreferences = grafanaPreferenceInfo(userPreferences)
	return output.OK("Grafana is healthy and authentication succeeded", data)
}

func grafanaAuthenticationStatus(err error) string {
	switch grafana.StatusCode(err) {
	case http.StatusUnauthorized:
		return "unauthorized"
	case http.StatusForbidden:
		return "forbidden"
	default:
		return "error"
	}
}

// GrafanaList returns a stable, read-only inventory of all dashboards visible
// in the active Grafana organization.
func GrafanaList(options GrafanaOptions) *output.Result {
	prepared, err := prepareGrafana(options)
	if err != nil {
		return grafanaSetupFailure("Grafana list setup failed", err)
	}
	organization, state, err := preflightGrafana(grafanaContext(options), prepared.client)
	if err != nil {
		return grafanaAPIFailure("Grafana list preflight failed", prepared.client, err)
	}
	dashboards := make([]GrafanaDashboardListItem, 0, len(state.Dashboards))
	for _, item := range state.Dashboards {
		dashboards = append(dashboards, GrafanaDashboardListItem{
			UID: item.UID, Title: item.Title, FolderUID: item.FolderUID,
			FolderTitle: item.FolderTitle, URL: item.URL,
		})
	}
	sort.Slice(dashboards, func(i, j int) bool {
		if dashboards[i].FolderUID != dashboards[j].FolderUID {
			return dashboards[i].FolderUID < dashboards[j].FolderUID
		}
		if dashboards[i].Title != dashboards[j].Title {
			return dashboards[i].Title < dashboards[j].Title
		}
		return dashboards[i].UID < dashboards[j].UID
	})
	data := &GrafanaListData{
		Kind: GrafanaListKind, Endpoint: prepared.client.Endpoint(),
		Organization: organization.Name, Count: len(dashboards), Dashboards: dashboards,
	}
	return output.OK("Grafana dashboards listed", data)
}

// GrafanaLoad is the pure dashboard/folder loader. Its API surface is narrowed
// at compile time so loading cannot rename an organization, star a dashboard,
// or alter preferences.
func GrafanaLoad(options GrafanaOptions) *output.Result {
	scope, err := resolveGrafanaScope(options, grafanaActionLoad)
	if err != nil {
		return grafanaSetupFailure("Grafana load scope is invalid", err)
	}
	if err := loadGrafanaScopeAssets(scope); err != nil {
		return grafanaSetupFailure("Grafana load source is invalid", err)
	}
	prepared, err := prepareGrafana(options)
	if err != nil {
		return grafanaSetupFailure("Grafana load setup failed", err)
	}
	ctx := grafanaContext(options)
	organization, state, err := preflightGrafana(ctx, prepared.client)
	if err != nil {
		return grafanaAPIFailure("Grafana load preflight failed", prepared.client, err)
	}
	data := newGrafanaActionData(GrafanaLoadKind, prepared.client, organization, scope)
	applyGrafanaLoad(ctx, prepared.client, state, scope, data, "load")
	return finishGrafanaAction("Grafana dashboards loaded", data)
}

func applyGrafanaLoad(ctx context.Context, client grafanaLoadAPI, state *grafanaLiveState, scope *grafanaScope, data *GrafanaActionData, phase string) {
	failedFolders := make(map[string]struct{})
	for _, folderUID := range scope.Folders {
		action := "create"
		var mutationErr error
		if _, exists := state.Folders[folderUID]; exists {
			action = "update"
			mutationErr = client.UpdateFolder(ctx, folderUID, strings.ToUpper(folderUID))
		} else {
			mutationErr = client.CreateFolder(ctx, folderUID, strings.ToUpper(folderUID))
			if status := grafana.StatusCode(mutationErr); status == http.StatusConflict || status == http.StatusPreconditionFailed {
				action = "update"
				mutationErr = client.UpdateFolder(ctx, folderUID, strings.ToUpper(folderUID))
			}
		}
		data.Results = append(data.Results, withGrafanaPhase(grafanaMutationResult("folder", folderUID, folderUID, action, mutationErr), phase))
		if mutationErr != nil {
			failedFolders[folderUID] = struct{}{}
		}
	}

	for _, asset := range scope.Assets {
		if _, failed := failedFolders[asset.FolderUID]; failed && asset.FolderUID != "" {
			data.Results = append(data.Results, GrafanaObjectResult{
				Phase:      phase,
				ObjectKind: "dashboard", UID: asset.UID, FolderUID: asset.FolderUID,
				Action: "upsert", Status: "skipped", Message: "target folder could not be prepared",
			})
			continue
		}
		var mutationErr error
		if asset.Format == grafanaDashboardV2 {
			var resource map[string]interface{}
			resource, mutationErr = dashboardResourceForGrafanaInit(asset.Dashboard, asset.Namespace, asset.UID, asset.FolderUID)
			if mutationErr == nil {
				mutationErr = client.UpsertDashboardResource(ctx, resource, asset.Namespace, asset.UID)
			}
		} else {
			dashboard := dashboardForGrafanaInit(asset.Dashboard)
			mutationErr = client.UpsertDashboard(ctx, dashboard, asset.FolderUID)
		}
		data.Results = append(data.Results, withGrafanaPhase(grafanaMutationResult("dashboard", asset.UID, asset.FolderUID, "upsert", mutationErr), phase))
	}
}

// GrafanaBoot applies only the instance-level Pigsty bootstrap. It verifies the
// home dashboard before making any mutation and PATCHes only the home UID.
func GrafanaBoot(options GrafanaOptions) *output.Result {
	prepared, err := prepareGrafana(options)
	if err != nil {
		return grafanaSetupFailure("Grafana boot setup failed", err)
	}
	ctx := grafanaContext(options)
	organization, err := preflightGrafanaOrganization(ctx, prepared.client)
	if err != nil {
		return grafanaAPIFailure("Grafana boot preflight failed", prepared.client, err)
	}
	data := newGrafanaActionData(GrafanaBootKind, prepared.client, organization, nil)
	data.Scope = "instance"
	if err := verifyGrafanaHomeDashboard(ctx, prepared.client); err != nil {
		return grafanaAPIFailure("Grafana boot requires dashboard UID pigsty", prepared.client, err).WithData(data)
	}
	applyGrafanaBoot(ctx, prepared.client, organization, data, "boot")
	return finishGrafanaAction("Grafana instance bootstrapped", data)
}

func verifyGrafanaHomeDashboard(ctx context.Context, client grafanaAPI) error {
	_, err := client.GetDashboard(ctx, "pigsty")
	return err
}

func applyGrafanaBoot(ctx context.Context, client grafanaAPI, organization grafana.Organization, data *GrafanaActionData, phase string) {
	if organization.Name == "Pigsty" {
		data.Results = append(data.Results, GrafanaObjectResult{
			Phase: phase, ObjectKind: "organization", UID: fmt.Sprint(organization.ID),
			Action: "rename", Status: "unchanged",
		})
		data.Organization = organization.Name
	} else {
		err := client.UpdateCurrentOrganization(ctx, "Pigsty")
		data.Results = append(data.Results, withGrafanaPhase(grafanaMutationResult("organization", fmt.Sprint(organization.ID), "", "rename", err), phase))
		if err == nil {
			data.Organization = "Pigsty"
		}
	}
	starErr := client.StarDashboard(ctx, "pigsty")
	data.Results = append(data.Results, withGrafanaPhase(grafanaMutationResult("preference", "pigsty", "", "star", starErr), phase))
	homeUID := "pigsty"
	patch := grafana.PreferencesPatch{HomeDashboardUID: &homeUID}
	orgErr := client.PatchOrganizationPreferences(ctx, patch)
	data.Results = append(data.Results, withGrafanaPhase(grafanaMutationResult("preference", "org", "", "set-home", orgErr), phase))
	userErr := client.PatchUserPreferences(ctx, patch)
	data.Results = append(data.Results, withGrafanaPhase(grafanaMutationResult("preference", "user", "", "set-home", userErr), phase))
}

// GrafanaInit is the root-only composition load then boot. A failed or skipped
// load phase prevents every boot mutation.
func GrafanaInit(options GrafanaOptions) *output.Result {
	scope, err := resolveGrafanaScope(options, grafanaActionLoad)
	if err != nil {
		return grafanaSetupFailure("Grafana init scope is invalid", err)
	}
	if scope.Kind != grafanaScopeRoot {
		return grafanaSetupFailure("Grafana init scope is invalid", grafanaInvalidArgsErr(errors.New("init requires a complete grafana root; use load for a folder or dashboard")))
	}
	if err := loadGrafanaScopeAssets(scope); err != nil {
		return grafanaSetupFailure("Grafana init source is invalid", err)
	}
	prepared, err := prepareGrafana(options)
	if err != nil {
		return grafanaSetupFailure("Grafana init setup failed", err)
	}
	ctx := grafanaContext(options)
	organization, state, err := preflightGrafana(ctx, prepared.client)
	if err != nil {
		return grafanaAPIFailure("Grafana init preflight failed", prepared.client, err)
	}
	data := newGrafanaActionData(GrafanaInitKind, prepared.client, organization, scope)
	applyGrafanaLoad(ctx, prepared.client, state, scope, data, "load")
	if grafanaResultsPreventBoot(data.Results) {
		data.Results = append(data.Results, GrafanaObjectResult{
			Phase: "boot", ObjectKind: "instance", UID: "pigsty", Action: "boot", Status: "skipped",
			Message: "load phase did not complete successfully",
		})
		return finishGrafanaAction("Grafana init stopped before boot", data)
	}
	if err := verifyGrafanaHomeDashboard(ctx, prepared.client); err != nil {
		data.Results = append(data.Results, withGrafanaPhase(grafanaMutationResult("preference", "pigsty", "", "verify-home", err), "boot"))
		return finishGrafanaAction("Grafana dashboards loaded but boot failed", data)
	}
	applyGrafanaBoot(ctx, prepared.client, organization, data, "boot")
	return finishGrafanaAction("Grafana dashboards initialized", data)
}

func grafanaResultsPreventBoot(results []GrafanaObjectResult) bool {
	for _, result := range results {
		if result.Phase == "load" && (result.Status == "failed" || result.Status == "skipped") {
			return true
		}
	}
	return false
}

func withGrafanaPhase(result GrafanaObjectResult, phase string) GrafanaObjectResult {
	result.Phase = phase
	return result
}

// GrafanaLang changes only the organization and current-user language fields.
func GrafanaLang(options GrafanaOptions, language string) *output.Result {
	canonical, err := normalizeGrafanaLanguage(language)
	if err != nil {
		return grafanaSetupFailure("Grafana language is invalid", err)
	}
	return patchGrafanaPreference(options, GrafanaLangKind, "language", canonical, func(value string) grafana.PreferencesPatch {
		return grafana.PreferencesPatch{Language: &value}
	})
}

// GrafanaStyle changes only the organization and current-user theme fields.
// Grafana calls its automatic light/dark mode "system" at the API boundary.
func GrafanaStyle(options GrafanaOptions, style string) *output.Result {
	canonical, err := normalizeGrafanaStyle(style)
	if err != nil {
		return grafanaSetupFailure("Grafana style is invalid", err)
	}
	return patchGrafanaPreference(options, GrafanaStyleKind, "style", canonical, func(value string) grafana.PreferencesPatch {
		return grafana.PreferencesPatch{Theme: &value}
	})
}

func patchGrafanaPreference(options GrafanaOptions, kind, setting, value string, patch func(string) grafana.PreferencesPatch) *output.Result {
	prepared, err := prepareGrafana(options)
	if err != nil {
		return grafanaSetupFailure("Grafana "+setting+" setup failed", err)
	}
	ctx := grafanaContext(options)
	organization, err := preflightGrafanaOrganization(ctx, prepared.client)
	if err != nil {
		return grafanaAPIFailure("Grafana "+setting+" preflight failed", prepared.client, err)
	}
	data := newGrafanaActionData(kind, prepared.client, organization, nil)
	data.Scope, data.Setting, data.Value = "instance", setting, value
	payload := patch(value)
	orgErr := prepared.client.PatchOrganizationPreferences(ctx, payload)
	data.Results = append(data.Results, grafanaMutationResult("preference", "org", "", "set-"+setting, orgErr))
	userErr := prepared.client.PatchUserPreferences(ctx, payload)
	data.Results = append(data.Results, grafanaMutationResult("preference", "user", "", "set-"+setting, userErr))
	return finishGrafanaAction("Grafana "+setting+" updated", data)
}

func normalizeGrafanaStyle(value string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "dark":
		return "dark", nil
	case "light":
		return "light", nil
	case "auto":
		return "system", nil
	default:
		return "", grafanaInvalidArgsErr(errors.New("style must be dark, light, or auto"))
	}
}

func normalizeGrafanaLanguage(value string) (string, error) {
	normalized := strings.ToLower(strings.TrimSpace(value))
	aliases := map[string]string{
		"en": "en-US", "en-us": "en-US",
		"zh": "zh-Hans", "zh-cn": "zh-Hans", "zh-hans": "zh-Hans",
		"zh-tw": "zh-Hant", "zh-hk": "zh-Hant", "zh-hant": "zh-Hant",
	}
	if canonical, exists := aliases[normalized]; exists {
		return canonical, nil
	}
	languages := []string{
		"cs-CZ", "de-DE", "es-ES", "fr-FR", "hu-HU", "id-ID", "it-IT", "ja-JP",
		"ko-KR", "nl-NL", "pl-PL", "pt-BR", "pt-PT", "ru-RU", "sv-SE", "tr-TR",
	}
	for _, language := range languages {
		if strings.EqualFold(language, normalized) {
			return language, nil
		}
	}
	return "", grafanaInvalidArgsErr(fmt.Errorf("unsupported language code for %s", grafanaLanguageSet))
}
