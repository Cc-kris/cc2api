package service

// Shared test helpers retained for the fork's pre-existing Codex identity and
// model-limit tests after the T12b port replaced the reduced local service test.

import (
	"context"
	"io"
	"net/http"
	"strings"
)

func codexModelsNativeTestManifest(slug string) string {
	return `{"models":[{` +
		`"slug":"` + slug + `",` +
		`"display_name":"` + slug + `",` +
		`"description":null,` +
		`"default_reasoning_level":"low",` +
		`"supported_reasoning_levels":[{"effort":"low","description":"Fast"}],` +
		`"shell_type":"shell_command",` +
		`"visibility":"list",` +
		`"supported_in_api":true,` +
		`"priority":1,` +
		`"availability_nux":null,` +
		`"upgrade":null,` +
		`"base_instructions":"You are Codex.",` +
		`"support_verbosity":false,` +
		`"default_verbosity":null,` +
		`"apply_patch_tool_type":null,` +
		`"truncation_policy":{"mode":"bytes","limit":10000},` +
		`"supports_parallel_tool_calls":true,` +
		`"experimental_supported_tools":[],` +
		`"input_modalities":["text","image"]` +
		`}]}`
}

func codexModelsTestResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Status:     http.StatusText(status),
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

// compositeRouteRepoStub provides the single repository method the Codex
// directory subsystem needs from a composite group.
type compositeRouteRepoStub struct {
	routes []CompositeModelRoute
}

func (s compositeRouteRepoStub) ListByGroup(_ context.Context, groupID int64, includeDisabled bool) ([]CompositeModelRoute, error) {
	routes := make([]CompositeModelRoute, 0, len(s.routes))
	for _, route := range s.routes {
		if route.GroupID != groupID {
			continue
		}
		if !includeDisabled && !route.Enabled {
			continue
		}
		routes = append(routes, route)
	}
	return routes, nil
}
