package routes

import (
	"bytes"
	"context"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/domain"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	pkghttputil "github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

type compositeGateway interface {
	ResolveCompositeRoute(context.Context, *service.APIKey, string, string) (context.Context, error)
}

// resolveCompositeJSON runs after auth and route-specific body limits, but
// before the handler family is chosen. Ordinary groups never read the body here.
func resolveCompositeJSON(gateway compositeGateway, endpoint string, next gin.HandlerFunc) gin.HandlerFunc {
	return func(c *gin.Context) {
		key, _ := middleware.GetAPIKeyFromContext(c)
		if key == nil || key.Group == nil || key.Group.Platform != service.PlatformComposite {
			next(c)
			return
		}
		body := c.Request.Body
		data, err := pkghttputil.ReadRequestBodyWithPrealloc(c.Request)
		if err != nil {
			// Classify before closing body so any unread-body drain cancellation
			// triggered during Close() cannot mask a 413/400/408 as 499.
			failure := pkghttputil.DescribeRequestBodyReadFailure(c.Request, err)
			ctxErr := c.Request.Context().Err()
			if body != nil {
				_ = body.Close()
			}
			abortCompositeBodyReadFailure(c, endpoint, err, failure, ctxErr)
			return
		}
		if body != nil {
			_ = body.Close()
		}
		modelField := gjson.GetBytes(data, "model")
		model := strings.TrimSpace(modelField.String())
		if !gjson.ValidBytes(data) || modelField.Type != gjson.String || model == "" {
			writeCompositeRoutingError(c, endpoint, http.StatusBadRequest, "A valid JSON body with a model is required", "")
			return
		}
		ctx, err := gateway.ResolveCompositeRoute(c.Request.Context(), key, model, endpoint)
		if err != nil {
			writeCompositeResolutionError(c, endpoint, err)
			return
		}
		platform, _ := service.ResolvedTargetPlatformFromContext(ctx)
		if platform == service.PlatformTypeSafe {
			service.MarkOpsClientBusinessLimited(c, service.OpsClientBusinessLimitedReasonLocalFeatureGate)
			body := gin.H{"error": gin.H{"type": "not_found_error", "message": "TypeSafe models are only available through POST /v1/systemone"}}
			if endpoint == service.CompositeRouteEndpointMessages || endpoint == service.CompositeRouteEndpointCountTokens {
				body["type"] = "error"
			}
			c.AbortWithStatusJSON(http.StatusNotFound, body)
			return
		}
		if (endpoint == service.CompositeRouteEndpointEmbeddings && platform != service.PlatformOpenAI) ||
			(service.IsOpenAIResponsesInputTokensRequestPath(c) && !domain.UsesOpenAIGateway(platform)) {
			writeCompositeRoutingError(c, endpoint, http.StatusBadRequest, "The resolved provider does not support this endpoint", "")
			return
		}
		c.Request = c.Request.WithContext(ctx)
		c.Request.Body = pkghttputil.NewPrereadBody(data)
		c.Request.ContentLength = int64(len(data))
		next(c)
	}
}

func resolveCompositeImages(gateway compositeGateway, next gin.HandlerFunc) gin.HandlerFunc {
	return func(c *gin.Context) {
		key, _ := middleware.GetAPIKeyFromContext(c)
		if key == nil || key.Group == nil || key.Group.Platform != service.PlatformComposite {
			next(c)
			return
		}
		if !service.GroupAllowsImageGeneration(key.Group) {
			service.MarkOpsClientBusinessLimited(c, service.OpsClientBusinessLimitedReasonLocalFeatureGate)
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{
				"error": gin.H{
					"type":    "permission_error",
					"message": service.ImageGenerationPermissionMessage(),
				},
			})
			return
		}

		body := c.Request.Body
		data, err := pkghttputil.ReadRequestBodyWithPrealloc(c.Request)
		if err != nil {
			// Classify before closing body so any unread-body drain cancellation
			// triggered during Close() cannot mask a 413/400/408 as 499.
			failure := pkghttputil.DescribeRequestBodyReadFailure(c.Request, err)
			ctxErr := c.Request.Context().Err()
			if body != nil {
				_ = body.Close()
			}
			abortCompositeBodyReadFailure(c, service.CompositeRouteEndpointImages, err, failure, ctxErr)
			return
		}
		if body != nil {
			_ = body.Close()
		}
		model, err := compositeImagesRequestModel(data, c.GetHeader("Content-Type"))
		if err != nil {
			writeCompositeRoutingError(c, service.CompositeRouteEndpointImages, http.StatusBadRequest, err.Error(), "")
			return
		}
		ctx, err := gateway.ResolveCompositeRoute(c.Request.Context(), key, model, service.CompositeRouteEndpointImages)
		if err != nil {
			if infraerrors.Reason(err) == "COMPOSITE_IMAGES_UNSUPPORTED" {
				service.MarkOpsClientBusinessLimited(c, service.OpsClientBusinessLimitedReasonLocalFeatureGate)
				c.AbortWithStatusJSON(http.StatusNotFound, gin.H{"error": gin.H{"type": "not_found_error", "code": infraerrors.Reason(err), "message": infraerrors.Message(err)}})
				return
			}
			writeCompositeResolutionError(c, service.CompositeRouteEndpointImages, err)
			return
		}
		c.Request = c.Request.WithContext(ctx)
		c.Request.Body = pkghttputil.NewPrereadBody(data)
		c.Request.ContentLength = int64(len(data))
		next(c)
	}
}

func compositeImagesRequestModel(body []byte, contentType string) (string, error) {
	mediaType, params, err := mime.ParseMediaType(contentType)
	if err == nil && strings.EqualFold(mediaType, "multipart/form-data") {
		invalid := errors.New("A valid multipart body with a single model is required")
		boundary := strings.TrimSpace(params["boundary"])
		if boundary == "" {
			return "", invalid
		}
		// Scan only the model. NextPart drains uploads without staging a second copy.
		reader := multipart.NewReader(bytes.NewReader(body), boundary)
		var model string
		for {
			part, err := reader.NextPart()
			if err == io.EOF && model != "" {
				return model, nil
			}
			if err != nil {
				return "", invalid
			}
			if strings.TrimSpace(part.FormName()) != "model" {
				continue
			}
			if model != "" || part.FileName() != "" {
				return "", invalid
			}
			const maxModelBytes = 4096
			value, err := io.ReadAll(io.LimitReader(part, maxModelBytes+1))
			model = strings.TrimSpace(string(value))
			if err != nil || len(value) > maxModelBytes || model == "" {
				return "", invalid
			}
		}
	}
	invalid := errors.New("A valid JSON body with a single model is required")
	if !gjson.ValidBytes(body) {
		return "", invalid
	}
	var model gjson.Result
	gjson.ParseBytes(body).ForEach(func(key, value gjson.Result) bool {
		if key.String() == "model" {
			if model.Exists() || value.Type != gjson.String {
				model = gjson.Result{}
				return false
			}
			model = value
		}
		return true
	})
	if strings.TrimSpace(model.String()) == "" {
		return "", invalid
	}
	return strings.TrimSpace(model.String()), nil
}

func writeCompositeResolutionError(c *gin.Context, endpoint string, err error) {
	status, message := infraerrors.Code(err), infraerrors.Message(err)
	if status >= 500 {
		message = "Composite routing is unavailable"
	}
	writeCompositeRoutingError(c, endpoint, status, message, infraerrors.Reason(err))
}

func writeCompositeRoutingError(c *gin.Context, endpoint string, status int, message, reason string) {
	kind := "invalid_request_error"
	if status >= 500 {
		kind = "server_error"
	} else {
		service.MarkOpsClientBusinessLimited(c, service.OpsClientBusinessLimitedReasonLocalPolicyDenied)
	}
	detail := gin.H{"type": kind, "message": message}
	if reason != "" {
		detail["code"] = reason
	}
	body := gin.H{"error": detail}
	if endpoint == service.CompositeRouteEndpointMessages || endpoint == service.CompositeRouteEndpointCountTokens {
		body["type"] = "error"
	}
	c.AbortWithStatusJSON(status, body)
}

func abortCompositeBodyReadFailure(c *gin.Context, endpoint string, err error, failure pkghttputil.RequestBodyReadFailure, ctxErr error) {
	if err != nil && ctxErr != nil && !pkghttputil.IsDeterministicRequestBodyReadError(err) {
		middleware.LogRequestBodyReadFailure(c, "middleware.composite_route", failure)
		if c.Writer != nil && !c.Writer.Written() {
			c.Status(pkghttputil.StatusClientClosedRequest)
		}
		c.Abort()
		return
	}
	if middleware.RejectRequestBodyMemoryOverload(c, err) {
		return
	}
	if failure.Kind != pkghttputil.RequestBodyReadErrorMaxBytes {
		middleware.LogRequestBodyReadFailure(c, "middleware.composite_route", failure)
	}
	if failure.Status == pkghttputil.StatusClientClosedRequest {
		body := gin.H{
			"error": gin.H{
				"type":    "invalid_request_error",
				"message": failure.Message,
			},
		}
		if endpoint == service.CompositeRouteEndpointMessages || endpoint == service.CompositeRouteEndpointCountTokens {
			body["type"] = "error"
		}
		c.AbortWithStatusJSON(failure.Status, body)
		return
	}
	writeCompositeRoutingError(c, endpoint, failure.Status, failure.Message, "")
}
