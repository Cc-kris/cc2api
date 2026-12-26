package handler

import (
	"context"
	"net/http"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/service"
	coderws "github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

func compositeGatewayError(err error) (status int, message, reason string) {
	if status := infraerrors.Code(err); status < 500 {
		return status, infraerrors.Message(err), infraerrors.Reason(err)
	}
	return http.StatusInternalServerError, "Composite routing is unavailable", infraerrors.Reason(err)
}

func writeCompositeWSRoutingError(ctx context.Context, conn *coderws.Conn, status int, message, reason string) {
	kind, closeCode := "invalid_request_error", coderws.StatusPolicyViolation
	if status >= 500 {
		kind, closeCode = "server_error", coderws.StatusInternalError
	}
	detail := map[string]string{"type": kind, "message": message}
	if reason != "" {
		detail["code"] = reason
	}
	_ = wsjson.Write(ctx, conn, map[string]any{
		"type": "error", "status": status, "error": detail,
	})
	closeOpenAIClientWS(conn, closeCode, "composite routing rejected")
}

func effectiveGatewayGroupPlatform(ctx context.Context, key *service.APIKey) string {
	if key == nil || key.Group == nil {
		return ""
	}
	if key.Group.Platform == service.PlatformComposite {
		if platform, ok := service.ResolvedTargetPlatformFromContext(ctx); ok {
			return platform
		}
		return ""
	}
	return key.Group.Platform
}

// ResolveCompositeRoute returns an unchanged context for ordinary groups.
func (h *GatewayHandler) ResolveCompositeRoute(ctx context.Context, key *service.APIKey, model, endpoint string) (context.Context, error) {
	if key == nil || key.Group == nil || key.Group.Platform != service.PlatformComposite {
		return ctx, nil
	}
	if key.GroupID == nil || key.Group.ID != *key.GroupID || *key.GroupID <= 0 {
		return ctx, infraerrors.New(http.StatusInternalServerError, "COMPOSITE_GROUP_MISSING", "Composite group is not configured")
	}
	decision, err := h.gatewayService.ResolveCompositeGatewayRoute(ctx, *key.GroupID, model, endpoint)
	if err != nil {
		return ctx, err
	}
	if endpoint == service.CompositeRouteEndpointImages &&
		(decision == nil || decision.MatchedRoute == nil || decision.TargetPlatform != service.PlatformOpenAI) {
		return ctx, infraerrors.New(http.StatusNotFound, "COMPOSITE_IMAGES_UNSUPPORTED", "Images API is not supported for this platform")
	}
	if !decision.Matched {
		return ctx, infraerrors.New(http.StatusBadRequest, "COMPOSITE_ROUTE_REQUIRED", "No provider matches this model; configure an explicit composite route")
	}
	return service.WithCompositeRouteDecision(ctx, *key.GroupID, model, *decision), nil
}
