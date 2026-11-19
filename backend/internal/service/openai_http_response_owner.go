package service

import (
	"context"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/gin-gonic/gin"
)

const openAIHTTPResponseOwnerContextKey = "openai_http_response_owner"

type openAIHTTPResponseOwner struct {
	userID   int64
	apiKeyID int64
}

// SetOpenAIHTTPResponseOwner marks the authenticated downstream owner whose
// successful Responses IDs may be used for later HTTP continuations.
func SetOpenAIHTTPResponseOwner(c *gin.Context, userID, apiKeyID int64) {
	if c == nil || userID <= 0 || apiKeyID <= 0 {
		return
	}
	c.Set(openAIHTTPResponseOwnerContextKey, openAIHTTPResponseOwner{userID: userID, apiKeyID: apiKeyID})
}

// ValidateOpenAIHTTPResponseOwner authorizes continuations by downstream user.
// API key ownership is retained for legacy bindings, but keys of the same user
// are intentionally interoperable.
func (s *OpenAIGatewayService) ValidateOpenAIHTTPResponseOwner(ctx context.Context, groupID int64, responseID string, userID, apiKeyID int64) (bool, error) {
	if s == nil || strings.TrimSpace(responseID) == "" || userID <= 0 || apiKeyID <= 0 {
		return false, nil
	}
	ownerUserID, ownerAPIKeyID, found, err := s.getOpenAIWSStateStore().GetHTTPResponseOwner(ctx, groupID, responseID)
	if err != nil || !found {
		return false, err
	}
	return ownerUserID == userID || (ownerUserID <= 0 && ownerAPIKeyID == apiKeyID), nil
}

func (s *OpenAIGatewayService) BindOpenAIHTTPResponseOwner(ctx context.Context, groupID int64, responseID string, userID, apiKeyID int64) error {
	if s == nil || strings.TrimSpace(responseID) == "" || userID <= 0 || apiKeyID <= 0 {
		return nil
	}
	return s.getOpenAIWSStateStore().BindHTTPResponseOwner(ctx, groupID, responseID, userID, apiKeyID, s.openAIWSResponseStickyTTL())
}

func (s *OpenAIGatewayService) bindHTTPResponseOwnerForContext(ctx context.Context, c *gin.Context, responseID string) {
	if s == nil || c == nil || strings.TrimSpace(responseID) == "" {
		return
	}
	raw, ok := c.Get(openAIHTTPResponseOwnerContextKey)
	if !ok {
		return
	}
	owner, ok := raw.(openAIHTTPResponseOwner)
	if !ok || owner.userID <= 0 || owner.apiKeyID <= 0 {
		return
	}
	if err := s.BindOpenAIHTTPResponseOwner(ctx, getOpenAIGroupIDFromContext(c), responseID, owner.userID, owner.apiKeyID); err != nil {
		// Owner write failure must not turn a completed upstream response into a
		// failed request, but subsequent continuation lookup remains fail-closed.
		logger.LegacyPrintf("service.openai_gateway", "HTTP response owner bind failed: user_id=%d api_key_id=%d err=%v", owner.userID, owner.apiKeyID, err)
	}
}
