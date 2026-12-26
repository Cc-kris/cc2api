package admin

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

// The HTTP whitelist deliberately excludes ownership and internal resolver fields.
type compositeRouteFields struct {
	PublicModel    string `json:"public_model"`
	MatchType      string `json:"match_type"`
	TargetPlatform string `json:"target_platform"`
	UpstreamModel  string `json:"upstream_model"`
	Endpoint       string `json:"endpoint"`
	Priority       int    `json:"priority"`
	Enabled        bool   `json:"enabled"`
	Notes          string `json:"notes"`
}

type compositeRouteResponse struct {
	ID int64 `json:"id"`
	compositeRouteFields
}

func compositeRouteView(route service.CompositeModelRoute) compositeRouteResponse {
	return compositeRouteResponse{ID: route.ID, compositeRouteFields: compositeRouteFields{
		PublicModel: route.PublicModel, MatchType: route.MatchType, TargetPlatform: route.TargetPlatform,
		UpstreamModel: route.UpstreamModel, Endpoint: route.Endpoint, Priority: route.Priority,
		Enabled: route.Enabled, Notes: route.Notes,
	}}
}

func (fields compositeRouteFields) route() service.CompositeModelRoute {
	return service.CompositeModelRoute{PublicModel: fields.PublicModel, MatchType: fields.MatchType,
		TargetPlatform: fields.TargetPlatform, UpstreamModel: fields.UpstreamModel, Endpoint: fields.Endpoint,
		Priority: fields.Priority, Enabled: fields.Enabled, Notes: fields.Notes}
}

var compositeRouteFieldNames = []string{"public_model", "match_type", "target_platform", "upstream_model", "endpoint", "priority", "enabled", "notes"}

// Decode into an initialized value to preserve omitted fields on PUT. A raw
// object pass rejects nulls and exact-name mismatches before Go's JSON decoder
// can coerce null or accept case-insensitive field names.
func decodeCompositeObject(c *gin.Context, target any, allowed []string) error {
	body, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, 65536))
	if err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		return err
	}
	if fields == nil {
		return fmt.Errorf("request must be a JSON object")
	}
	for name, value := range fields {
		known := false
		for _, candidate := range allowed {
			if name == candidate {
				known = true
				break
			}
		}
		if !known {
			return fmt.Errorf("unknown field %q", name)
		}
		if bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return fmt.Errorf("field %q must not be null", name)
		}
	}
	return json.Unmarshal(body, target)
}

type compositePreviewResponse struct {
	Matched            bool                    `json:"matched"`
	Rule               *compositeRouteResponse `json:"rule"`
	TargetPlatform     *string                 `json:"target_platform"`
	UpstreamModel      *string                 `json:"upstream_model"`
	Source             string                  `json:"source"`
	Ambiguous          bool                    `json:"ambiguous,omitempty"`
	CandidatePlatforms []string                `json:"candidate_platforms,omitempty"`
}

func compositePreviewView(decision *service.CompositeRouteDecision) compositePreviewResponse {
	out := compositePreviewResponse{Source: "none"}
	if decision != nil && decision.Ambiguous {
		return compositePreviewResponse{Source: "ambiguity", Ambiguous: true, CandidatePlatforms: decision.CandidatePlatforms}
	}
	if decision == nil || !decision.Matched {
		return out
	}
	out.Matched, out.Source = true, decision.Source
	out.TargetPlatform, out.UpstreamModel = &decision.TargetPlatform, &decision.UpstreamModel
	if decision.MatchedRoute != nil {
		rule := compositeRouteView(*decision.MatchedRoute)
		out.Rule = &rule
	}
	return out
}
