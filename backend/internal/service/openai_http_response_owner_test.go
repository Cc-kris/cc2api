package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// V06-AC135: same-user cross-key continuation is allowed, different-user
// continuation is rejected. Uses an in-memory state store (nil cache) and
// synthetic IDs only.
func TestValidateOpenAIHTTPResponseOwner_SameUserCrossKeyAllowedDifferentUserRejected(t *testing.T) {
	ctx := context.Background()
	const (
		groupID    = int64(1)
		responseID = "resp_synthetic_ac135"
		ownerUser  = int64(101)
		ownerKey   = int64(201)
		sameUser   = int64(101)
		otherKey   = int64(202)
		otherUser  = int64(102)
	)
	svc := &OpenAIGatewayService{openaiWSStateStore: NewOpenAIWSStateStore(nil)}

	require.NoError(t, svc.BindOpenAIHTTPResponseOwner(ctx, groupID, responseID, ownerUser, ownerKey))

	owned, err := svc.ValidateOpenAIHTTPResponseOwner(ctx, groupID, responseID, sameUser, otherKey)
	require.NoError(t, err)
	require.True(t, owned, "same user with a different API key must continue")

	owned, err = svc.ValidateOpenAIHTTPResponseOwner(ctx, groupID, responseID, otherUser, ownerKey)
	require.NoError(t, err)
	require.False(t, owned, "different user must be rejected even with the bound API key")

	owned, err = svc.ValidateOpenAIHTTPResponseOwner(ctx, groupID, "resp_synthetic_unknown_ac135", sameUser, ownerKey)
	require.NoError(t, err)
	require.False(t, owned, "unknown response ID must not be authorized")
}

type responseBindContextProbeCache struct {
	stubGatewayCache
	setContextErrors []error
	setDeadlines     []time.Time
}

func (c *responseBindContextProbeCache) SetSessionAccountID(ctx context.Context, groupID int64, sessionHash string, accountID int64, ttl time.Duration) error {
	c.setContextErrors = append(c.setContextErrors, ctx.Err())
	if deadline, ok := ctx.Deadline(); ok {
		c.setDeadlines = append(c.setDeadlines, deadline)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return c.stubGatewayCache.SetSessionAccountID(ctx, groupID, sessionHash, accountID, ttl)
}

func TestOpenAIGatewayService_BindHTTPResponseAccount_DetachesCanceledRequestContext(t *testing.T) {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/openai/v1/responses", nil)
	groupID := int64(4201)
	c.Set("api_key", &APIKey{ID: 501, GroupID: &groupID})
	SetOpenAIHTTPResponseOwner(c, 601, 501)

	cache := &responseBindContextProbeCache{}
	svc := &OpenAIGatewayService{cache: cache}
	account := &Account{ID: 37001, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
	requestCtx, cancelRequest := context.WithCancel(context.Background())
	cancelRequest()
	startedAt := time.Now()

	svc.bindHTTPResponseAccount(requestCtx, c, account, "resp_http_canceled_001")

	require.Len(t, cache.setContextErrors, 3)
	for _, contextErr := range cache.setContextErrors {
		require.NoError(t, contextErr, "response affinity writes must survive downstream cancellation")
	}
	require.Len(t, cache.setDeadlines, 3)
	for _, deadline := range cache.setDeadlines {
		require.True(t, deadline.After(startedAt))
		require.LessOrEqual(t, deadline.Sub(startedAt), openAIWSStateStoreRedisTimeout+100*time.Millisecond)
	}
	require.Len(t, cache.sessionBindings, 3)
	require.Contains(t, cache.sessionBindings, openAIWSResponseAccountCacheKey("resp_http_canceled_001"))
}

type slowFirstBindProbeCache struct {
	stubGatewayCache
	firstDelay time.Duration
	calls      int
	ctxErrs    []error
	deadlines  []time.Time
}

func (c *slowFirstBindProbeCache) SetSessionAccountID(ctx context.Context, groupID int64, sessionHash string, accountID int64, ttl time.Duration) error {
	c.calls++
	if c.calls == 1 && c.firstDelay > 0 {
		time.Sleep(c.firstDelay)
	}
	c.ctxErrs = append(c.ctxErrs, ctx.Err())
	if dl, ok := ctx.Deadline(); ok {
		c.deadlines = append(c.deadlines, dl)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return c.stubGatewayCache.SetSessionAccountID(ctx, groupID, sessionHash, accountID, ttl)
}

func TestOpenAIGatewayService_BindHTTPResponseAccount_ExhaustedBudgetNotRenewedForOwnerWrite(t *testing.T) {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/openai/v1/responses", nil)
	groupID := int64(4202)
	c.Set("api_key", &APIKey{ID: 502, GroupID: &groupID})
	SetOpenAIHTTPResponseOwner(c, 602, 502)

	cache := &slowFirstBindProbeCache{firstDelay: 40 * time.Millisecond}
	svc := &OpenAIGatewayService{cache: cache}
	account := &Account{ID: 37002, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}

	budgetCtx, cancelBudget := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancelBudget()

	svc.bindHTTPResponseAccount(budgetCtx, c, account, "resp_http_exhausted_001")

	require.GreaterOrEqual(t, len(cache.ctxErrs), 2)
	require.ErrorIs(t, cache.ctxErrs[0], context.DeadlineExceeded)
	require.ErrorIs(t, cache.ctxErrs[1], context.DeadlineExceeded, "second owner write must not renew an exhausted budget")
	require.Equal(t, cache.deadlines[0], cache.deadlines[1], "both writes must share the exact original absolute deadline")
}
