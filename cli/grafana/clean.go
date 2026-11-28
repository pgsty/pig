package grafana

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"sort"
	"strings"

	"pig/internal/grafana"
	"pig/internal/output"
)

// GrafanaClean deletes only UIDs declared by the selected local scope. All=true
// is the sole path to instance-wide deletion and is intentionally incompatible
// with an explicit positional path.
func GrafanaClean(options GrafanaOptions) *output.Result {
	if options.All && strings.TrimSpace(options.Path) != "" {
		return grafanaSetupFailure("Grafana clean arguments are invalid", grafanaInvalidArgsErr(errors.New("--all and PATH are mutually exclusive")))
	}
	var scope *grafanaScope
	var err error
	if !options.All {
		scope, err = resolveGrafanaScope(options, grafanaActionClean)
		if err != nil {
			return grafanaSetupFailure("Grafana clean scope is invalid", err)
		}
		if err := loadGrafanaScopeAssets(scope); err != nil {
			return grafanaSetupFailure("Grafana clean source is invalid", err)
		}
	}
	prepared, err := prepareGrafana(options)
	if err != nil {
		return grafanaSetupFailure("Grafana clean setup failed", err)
	}
	ctx := grafanaContext(options)
	organization, state, err := preflightGrafana(ctx, prepared.client)
	if err != nil {
		return grafanaAPIFailure("Grafana clean preflight failed", prepared.client, err)
	}
	data := grafanaCleanPlan(prepared.client, organization, state, scope, options.All)
	data.DryRun = options.DryRun || !options.Yes
	data.PlanDigest = digestGrafanaPlan(data)
	if options.DryRun {
		return output.OK("Grafana clean plan generated; no changes applied", data)
	}
	if !options.Yes {
		return output.Fail(output.CodeStyGrafanaConfirmationRequired, "Grafana clean requires explicit confirmation").
			WithData(data)
	}
	if options.PlanDigest != "" && options.PlanDigest != data.PlanDigest {
		return output.Fail(output.CodeStyGrafanaPlanChanged, "Grafana clean plan changed before confirmation could be applied").WithData(data)
	}
	data.DryRun = false
	if result := applyGrafanaClean(ctx, prepared.client, state, data); result != nil {
		return result
	}
	return finishGrafanaAction("Grafana dashboards cleaned", data)
}

func grafanaCleanPlan(client grafanaAPI, organization grafana.Organization, state *grafanaLiveState, scope *grafanaScope, all bool) *GrafanaActionData {
	data := newGrafanaActionData(GrafanaCleanKind, client, organization, scope)
	data.All = all
	if all {
		data.Scope = "all"
		data.Path = ""
		uids := make([]string, 0, len(state.Dashboards))
		for uid := range state.Dashboards {
			uids = append(uids, uid)
		}
		sort.Strings(uids)
		for _, uid := range uids {
			item := state.Dashboards[uid]
			data.Results = append(data.Results, GrafanaObjectResult{ObjectKind: "dashboard", UID: uid, FolderUID: item.FolderUID, Action: "delete", Status: "planned"})
		}
		for _, uid := range orderGrafanaFoldersForDelete(state, mapKeysGrafanaFolders(state.Folders)) {
			data.Results = append(data.Results, GrafanaObjectResult{ObjectKind: "folder", UID: uid, FolderUID: uid, Action: "delete-if-empty", Status: "planned"})
		}
		return data
	}

	for _, asset := range scope.Assets {
		if item, exists := state.Dashboards[asset.UID]; exists {
			data.Results = append(data.Results, GrafanaObjectResult{ObjectKind: "dashboard", UID: asset.UID, FolderUID: item.FolderUID, Action: "delete", Status: "planned"})
		} else {
			data.Results = append(data.Results, GrafanaObjectResult{ObjectKind: "dashboard", UID: asset.UID, FolderUID: asset.FolderUID, Action: "delete", Status: "missing"})
		}
	}
	for _, folderUID := range scope.Folders {
		if _, exists := state.Folders[folderUID]; exists {
			data.Results = append(data.Results, GrafanaObjectResult{ObjectKind: "folder", UID: folderUID, FolderUID: folderUID, Action: "delete-if-empty", Status: "planned"})
		}
	}
	sortGrafanaResults(data.Results)
	return data
}

func applyGrafanaClean(ctx context.Context, client grafanaAPI, state *grafanaLiveState, data *GrafanaActionData) *output.Result {
	for index := range data.Results {
		item := &data.Results[index]
		if item.ObjectKind != "dashboard" || item.Status != "planned" {
			continue
		}
		err := client.DeleteDashboard(ctx, item.UID)
		if grafana.IsNotFound(err) {
			item.Status = "missing"
			item.Message = "dashboard disappeared after planning"
			delete(state.Dashboards, item.UID)
			continue
		}
		if err != nil {
			item.Status = "failed"
			item.Message = "Grafana rejected or failed the deletion"
			item.ResultCode = grafanaAPIResultCode(err)
			return finishGrafanaAction("Grafana clean stopped after a dashboard deletion failure", data)
		}
		item.Status = "deleted"
		delete(state.Dashboards, item.UID)
		state.Search = removeGrafanaSearchItem(state.Search, "dash-db", item.UID)
	}

	refreshed, err := fetchGrafanaLiveState(ctx, client)
	if err != nil {
		data.Results = append(data.Results, grafanaInternalFailure("folder", "selected-folders", "", "inspect", err))
		return finishGrafanaAction("Grafana clean could not verify folder contents", data)
	}
	state = refreshed
	candidates := make([]string, 0)
	for _, item := range data.Results {
		if item.ObjectKind == "folder" && item.Status == "planned" {
			candidates = append(candidates, item.UID)
		}
	}
	ordered := orderGrafanaFoldersForDelete(state, candidates)
	for _, uid := range ordered {
		index := grafanaResultIndex(data.Results, "folder", uid, "planned")
		if index < 0 {
			continue
		}
		item := &data.Results[index]
		if _, exists := state.Folders[uid]; !exists {
			item.Status = "missing"
			continue
		}
		if grafanaFolderHasContents(state.Search, uid) {
			item.Status = "kept"
			item.Message = "folder contains unmanaged or remaining resources"
			continue
		}
		deleteErr := client.DeleteFolder(ctx, uid)
		if grafana.IsNotFound(deleteErr) {
			item.Status = "missing"
			delete(state.Folders, uid)
			continue
		}
		if deleteErr != nil {
			item.Status = "failed"
			item.Message = "Grafana rejected or failed the folder deletion"
			item.ResultCode = grafanaAPIResultCode(deleteErr)
			return finishGrafanaAction("Grafana clean stopped after a folder deletion failure", data)
		}
		item.Status = "deleted"
		delete(state.Folders, uid)
		state.Search = removeGrafanaSearchItem(state.Search, "dash-folder", uid)
	}
	return nil
}

func orderGrafanaFoldersForDelete(state *grafanaLiveState, candidates []string) []string {
	unique := make(map[string]struct{}, len(candidates))
	for _, uid := range candidates {
		unique[uid] = struct{}{}
	}
	ordered := make([]string, 0, len(unique))
	for uid := range unique {
		ordered = append(ordered, uid)
	}
	depth := func(uid string) int {
		seen := make(map[string]struct{})
		value := 0
		for uid != "" {
			if _, exists := seen[uid]; exists {
				break
			}
			seen[uid] = struct{}{}
			item, exists := state.Folders[uid]
			if !exists || item.ParentUID == "" {
				break
			}
			uid = item.ParentUID
			value++
		}
		return value
	}
	sort.Slice(ordered, func(i, j int) bool {
		left, right := depth(ordered[i]), depth(ordered[j])
		if left != right {
			return left > right
		}
		return ordered[i] < ordered[j]
	})
	return ordered
}

func mapKeysGrafanaFolders(values map[string]grafana.SearchItem) []string {
	keys := make([]string, 0, len(values))
	for uid := range values {
		keys = append(keys, uid)
	}
	return keys
}

func grafanaFolderHasContents(search []grafana.SearchItem, folderUID string) bool {
	for _, item := range search {
		if item.Type == "dash-db" && item.FolderUID == folderUID {
			return true
		}
		if item.Type == "dash-folder" && item.ParentUID == folderUID {
			return true
		}
	}
	return false
}

func removeGrafanaSearchItem(search []grafana.SearchItem, kind, uid string) []grafana.SearchItem {
	filtered := search[:0]
	for _, item := range search {
		if item.Type == kind && item.UID == uid {
			continue
		}
		filtered = append(filtered, item)
	}
	return filtered
}

func grafanaResultIndex(results []GrafanaObjectResult, kind, uid, status string) int {
	for index := range results {
		if results[index].ObjectKind == kind && results[index].UID == uid && results[index].Status == status {
			return index
		}
	}
	return -1
}

func digestGrafanaPlan(data *GrafanaActionData) string {
	if data == nil {
		return ""
	}
	projection := struct {
		Endpoint string
		Org      string
		Scope    string
		Path     string
		All      bool
		Results  []GrafanaObjectResult
	}{data.Endpoint, data.Organization, data.Scope, data.Path, data.All, data.Results}
	raw, _ := json.Marshal(projection)
	digest := sha256.Sum256(raw)
	return hex.EncodeToString(digest[:])
}
