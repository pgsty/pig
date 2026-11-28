package grafana

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"pig/internal/grafana"
	"pig/internal/output"
)

type grafanaDumpFile struct {
	target string
	raw    []byte
	uid    string
	folder string
}

// GrafanaDump exports the selected remote scope without deleting local files.
// Callers should treat this as a local write operation; it is deliberately
// separate from init/clean validation.
func GrafanaDump(options GrafanaOptions) *output.Result {
	scope, err := resolveGrafanaDumpScope(options)
	if err != nil {
		return grafanaSetupFailure("Grafana dump scope is invalid", err)
	}
	prepared, err := prepareGrafana(options)
	if err != nil {
		return grafanaSetupFailure("Grafana dump setup failed", err)
	}
	ctx := grafanaContext(options)
	organization, state, err := preflightGrafana(ctx, prepared.client)
	if err != nil {
		return grafanaAPIFailure("Grafana dump preflight failed", prepared.client, err)
	}
	data := newGrafanaActionData(GrafanaDumpKind, prepared.client, organization, scope)
	items, err := selectGrafanaDumpItems(ctx, prepared.client, state, scope)
	if err != nil {
		return grafanaAPIFailure("Grafana dump selection failed", prepared.client, err).WithData(data)
	}
	staged := make([]grafanaDumpFile, 0, len(items))
	remoteUIDs := make(map[string]struct{}, len(items))
	targets := make(map[string]string, len(items))
	for _, item := range items {
		file, changed, failure := prepareGrafanaDumpFile(ctx, prepared.client, scope, item, targets, data)
		if failure != nil {
			return failure
		}
		remoteUIDs[item.UID] = struct{}{}
		if changed {
			staged = append(staged, file)
		}
	}
	if failure := preserveLocalGrafanaDumpAssets(scope, remoteUIDs, data); failure != nil {
		return failure
	}
	if failure := applyGrafanaDumpFiles(staged, data); failure != nil {
		return failure
	}
	return finishGrafanaAction("Grafana dashboards dumped; local-only files were preserved", data)
}

func prepareGrafanaDumpFile(ctx context.Context, client grafanaAPI, scope *grafanaScope, item grafana.SearchItem, targets map[string]string, data *GrafanaActionData) (grafanaDumpFile, bool, *output.Result) {
	if err := validateGrafanaUID("dashboard", item.UID); err != nil {
		return grafanaDumpFile{}, false, grafanaSetupFailure("Grafana dump returned an unsafe UID", err).WithData(data)
	}
	if item.FolderUID != "" {
		if err := validateGrafanaUID("folder", item.FolderUID); err != nil {
			return grafanaDumpFile{}, false, grafanaSetupFailure("Grafana dump returned an unsafe folder UID", err).WithData(data)
		}
	}
	envelope, err := client.GetDashboard(ctx, item.UID)
	if err != nil {
		return grafanaDumpFile{}, false, grafanaAPIFailure("Grafana dashboard could not be fetched for dump", client, err).WithData(data)
	}
	remoteFolder := envelope.Meta.FolderUID
	if failure := validateGrafanaDumpTarget(scope, item, remoteFolder, targets, data); failure != nil {
		return grafanaDumpFile{}, false, failure
	}
	target := grafanaDumpTarget(scope, item.UID, remoteFolder)
	dashboard, failure := loadGrafanaDumpDashboard(ctx, client, item.UID, remoteFolder, target, envelope.Dashboard, data)
	if failure != nil {
		return grafanaDumpFile{}, false, failure
	}
	raw, err := marshalGrafanaDashboard(dashboard)
	if err != nil {
		return grafanaDumpFile{}, false, grafanaSetupFailure("Grafana dashboard could not be encoded for dump", err).WithData(data)
	}
	existing, readErr := os.ReadFile(target)
	if readErr == nil && bytes.Equal(existing, raw) {
		data.Results = append(data.Results, GrafanaObjectResult{ObjectKind: "dashboard", UID: item.UID, FolderUID: remoteFolder, Action: "dump", Status: "unchanged"})
		return grafanaDumpFile{}, false, nil
	}
	if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
		return grafanaDumpFile{}, false, grafanaSetupFailure("Grafana dump target could not be read", readErr).WithData(data)
	}
	data.Results = append(data.Results, GrafanaObjectResult{ObjectKind: "dashboard", UID: item.UID, FolderUID: remoteFolder, Action: "dump", Status: "staged"})
	return grafanaDumpFile{target: target, raw: raw, uid: item.UID, folder: remoteFolder}, true, nil
}

func validateGrafanaDumpTarget(scope *grafanaScope, item grafana.SearchItem, remoteFolder string, targets map[string]string, data *GrafanaActionData) *output.Result {
	if remoteFolder != item.FolderUID {
		return grafanaSetupFailure("Grafana dump state changed during export", grafanaConfigErr(fmt.Errorf("dashboard %s moved from folder %q to %q", item.UID, item.FolderUID, remoteFolder))).WithData(data)
	}
	if scope.Kind == grafanaScopeFile && remoteFolder != scope.FolderUID {
		return grafanaSetupFailure("Grafana dump target folder does not match the live dashboard", grafanaConfigErr(fmt.Errorf("dashboard %s is in folder %q", item.UID, remoteFolder))).WithData(data)
	}
	target := grafanaDumpTarget(scope, item.UID, remoteFolder)
	if !pathWithin(scope.Root, target) {
		return grafanaSetupFailure("Grafana dump target escapes its root", grafanaInvalidArgsErr(errors.New("unsafe dump target"))).WithData(data)
	}
	if previous, exists := targets[target]; exists {
		return grafanaSetupFailure("Grafana dump target collision", grafanaConfigErr(fmt.Errorf("dashboards %s and %s map to %s", previous, item.UID, target))).WithData(data)
	}
	targets[target] = item.UID
	if err := rejectGrafanaSymlinkPath(scope.Root, target); err != nil {
		return grafanaSetupFailure("Grafana dump target is unsafe", err).WithData(data)
	}
	return nil
}

func loadGrafanaDumpDashboard(ctx context.Context, client grafanaAPI, uid, remoteFolder, target string, legacy map[string]interface{}, data *GrafanaActionData) (map[string]interface{}, *output.Result) {
	format, namespace, failure := localGrafanaDumpFormat(target, remoteFolder, data)
	if failure != nil {
		return nil, failure
	}
	if format != grafanaDashboardV2 {
		dashboard, err := dashboardForGrafanaDump(legacy)
		if err != nil {
			return nil, grafanaSetupFailure("Grafana dashboard could not be normalized for dump", err).WithData(data)
		}
		actualUID, _ := dashboard["uid"].(string)
		if actualUID != uid {
			return nil, grafanaSetupFailure("Grafana dump returned inconsistent dashboard identity", grafanaConfigErr(fmt.Errorf("search UID %q differs from dashboard UID %q", uid, actualUID))).WithData(data)
		}
		return dashboard, nil
	}
	resource, err := client.GetDashboardResource(ctx, namespace, uid)
	if err != nil {
		return nil, grafanaAPIFailure("Grafana dashboard resource could not be fetched for dump", client, err).WithData(data)
	}
	actualFormat, actualUID, actualNamespace, identityErr := grafanaDashboardIdentity(resource)
	if identityErr == nil && (actualFormat != grafanaDashboardV2 || actualUID != uid || actualNamespace != namespace) {
		identityErr = grafanaConfigErr(fmt.Errorf("resource identity %q/%q differs from expected %q/%q", actualNamespace, actualUID, namespace, uid))
	}
	if identityErr != nil {
		return nil, grafanaSetupFailure("Grafana dump returned inconsistent dashboard resource identity", identityErr).WithData(data)
	}
	dashboard, err := dashboardResourceForGrafanaInit(resource, namespace, uid, remoteFolder)
	if err != nil {
		return nil, grafanaSetupFailure("Grafana dashboard resource could not be normalized for dump", err).WithData(data)
	}
	return dashboard, nil
}

func localGrafanaDumpFormat(target, remoteFolder string, data *GrafanaActionData) (grafanaDashboardFormat, string, *output.Result) {
	if _, err := os.Lstat(target); errors.Is(err, os.ErrNotExist) {
		return grafanaDashboardLegacy, "", nil
	} else if err != nil {
		return 0, "", grafanaSetupFailure("Grafana dump target could not be inspected", err).WithData(data)
	}
	asset, err := readGrafanaAsset(target, remoteFolder)
	if err != nil {
		return 0, "", grafanaSetupFailure("Grafana dump target is invalid", err).WithData(data)
	}
	return asset.Format, asset.Namespace, nil
}

func preserveLocalGrafanaDumpAssets(scope *grafanaScope, remoteUIDs map[string]struct{}, data *GrafanaActionData) *output.Result {
	if _, err := os.Lstat(scope.Path); err != nil {
		return nil
	}
	localScope := *scope
	if err := loadGrafanaScopeAssets(&localScope); err != nil {
		return grafanaSetupFailure("Grafana dump local scope is invalid", err).WithData(data)
	}
	for _, asset := range localScope.Assets {
		if _, exists := remoteUIDs[asset.UID]; !exists {
			data.Results = append(data.Results, GrafanaObjectResult{
				ObjectKind: "dashboard", UID: asset.UID, FolderUID: asset.FolderUID,
				Action: "dump", Status: "kept", Message: "local-only dashboard is never deleted by dump",
			})
		}
	}
	return nil
}

func applyGrafanaDumpFiles(files []grafanaDumpFile, data *GrafanaActionData) *output.Result {
	for _, file := range files {
		if err := writeAtomicGrafanaFile(file.target, file.raw); err != nil {
			data.Results = append(data.Results, grafanaInternalFailure("dashboard", file.uid, file.folder, "dump", err))
			return finishGrafanaAction("Grafana dump stopped after a local write failure", data)
		}
		for index := range data.Results {
			result := &data.Results[index]
			if result.UID == file.uid && result.FolderUID == file.folder && result.Status == "staged" {
				result.Status = "exported"
				break
			}
		}
	}
	return nil
}

func selectGrafanaDumpItems(ctx context.Context, client grafanaAPI, state *grafanaLiveState, scope *grafanaScope) ([]grafana.SearchItem, error) {
	if scope.Kind == grafanaScopeFile {
		envelope, err := client.GetDashboard(ctx, scope.UID)
		if err != nil {
			return nil, err
		}
		return []grafana.SearchItem{{UID: scope.UID, Type: "dash-db", FolderUID: envelope.Meta.FolderUID}}, nil
	}
	items := make([]grafana.SearchItem, 0)
	for _, item := range state.Search {
		if item.Type != "dash-db" {
			continue
		}
		if scope.Kind == grafanaScopeFolder && item.FolderUID != scope.FolderUID {
			continue
		}
		items = append(items, item)
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].FolderUID != items[j].FolderUID {
			return items[i].FolderUID < items[j].FolderUID
		}
		return items[i].UID < items[j].UID
	})
	return items, nil
}

func grafanaDumpTarget(scope *grafanaScope, uid, folderUID string) string {
	if scope.Kind == grafanaScopeFile {
		return scope.Path
	}
	if scope.Kind == grafanaScopeFolder {
		return filepath.Join(scope.Path, uid+".json")
	}
	if folderUID == "" {
		return filepath.Join(scope.Root, uid+".json")
	}
	return filepath.Join(scope.Root, folderUID, uid+".json")
}
