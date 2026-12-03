package admin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type fakeClaudeResetReader struct {
	queryID     int64
	redeemID    int64
	redeemKey   string
	queryCalls  int
	redeemCalls int
	status      *service.ClaudeResetCredits
	outcome     *service.ClaudeResetOutcome
	err         error
}

func (f *fakeClaudeResetReader) Query(_ context.Context, id int64) (*service.ClaudeResetCredits, error) {
	f.queryCalls++
	f.queryID = id
	return f.status, f.err
}

func (f *fakeClaudeResetReader) Redeem(_ context.Context, id int64, key string) (*service.ClaudeResetOutcome, error) {
	f.redeemCalls++
	f.redeemID = id
	f.redeemKey = key
	return f.outcome, f.err
}

func claudeResetTestContext(method, path, key string) (*gin.Context, *httptest.ResponseRecorder) {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(method, path, nil)
	if key != "" {
		c.Request.Header.Set("Idempotency-Key", key)
	}
	c.Params = gin.Params{{Key: "id", Value: pathID(path)}}
	return c, rec
}

func pathID(path string) string {
	// Paths in these tests are /api/v1/admin/accounts/<id>/claude/reset-credits[/redeem].
	start := len("/api/v1/admin/accounts/")
	end := start
	for end < len(path) && path[end] != '/' {
		end++
	}
	return path[start:end]
}

func decodeData(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var body struct {
		Code int            `json:"code"`
		Data map[string]any `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	require.Equal(t, 0, body.Code)
	return body.Data
}

func TestClaudeResetQueryReturnsStatus(t *testing.T) {
	reader := &fakeClaudeResetReader{status: &service.ClaudeResetCredits{Eligible: true, AvailableCount: 1}}
	h := &AccountHandler{claudeResetCredits: reader}
	c, rec := claudeResetTestContext(http.MethodGet, "/api/v1/admin/accounts/7/claude/reset-credits", "")

	h.ClaudeResetCredits(c)

	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, 1, reader.queryCalls)
	require.Equal(t, int64(7), reader.queryID)
	require.Equal(t, 0, reader.redeemCalls)
	data := decodeData(t, rec)
	require.Equal(t, true, data["eligible"])
}

func TestClaudeResetRedeemPassesIdempotencyKeyAndNoBody(t *testing.T) {
	reader := &fakeClaudeResetReader{outcome: &service.ClaudeResetOutcome{Outcome: "reset"}}
	h := &AccountHandler{claudeResetCredits: reader}
	c, rec := claudeResetTestContext(http.MethodPost, "/api/v1/admin/accounts/9/claude/reset-credits/redeem", "op-123")

	h.RedeemClaudeResetCredit(c)

	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, 1, reader.redeemCalls)
	require.Equal(t, int64(9), reader.redeemID)
	require.Equal(t, "op-123", reader.redeemKey)
	require.Equal(t, 0, reader.queryCalls)
}

func TestClaudeResetRedeemWithoutKeyStillForwardsEmptyKey(t *testing.T) {
	// The service rejects an empty key (CLAUDE_RESET_KEY_REQUIRED path); the handler must not invent one.
	reader := &fakeClaudeResetReader{err: context.Canceled}
	h := &AccountHandler{claudeResetCredits: reader}
	c, _ := claudeResetTestContext(http.MethodPost, "/api/v1/admin/accounts/9/claude/reset-credits/redeem", "")

	h.RedeemClaudeResetCredit(c)

	require.Equal(t, 1, reader.redeemCalls)
	require.Equal(t, "", reader.redeemKey)
}

func TestClaudeResetRejectsInvalidAccountID(t *testing.T) {
	reader := &fakeClaudeResetReader{}
	h := &AccountHandler{claudeResetCredits: reader}

	for _, id := range []string{"0", "-3", "abc"} {
		c, rec := claudeResetTestContext(http.MethodGet, "/api/v1/admin/accounts/"+id+"/claude/reset-credits", "")
		c.Params = gin.Params{{Key: "id", Value: id}}
		h.ClaudeResetCredits(c)
		require.Equal(t, http.StatusBadRequest, rec.Code, "id=%s", id)

		c2, rec2 := claudeResetTestContext(http.MethodPost, "/api/v1/admin/accounts/"+id+"/claude/reset-credits/redeem", "k")
		c2.Params = gin.Params{{Key: "id", Value: id}}
		h.RedeemClaudeResetCredit(c2)
		require.Equal(t, http.StatusBadRequest, rec2.Code, "id=%s", id)
	}
	require.Equal(t, 0, reader.queryCalls)
	require.Equal(t, 0, reader.redeemCalls)
}

func TestClaudeResetUnavailableWhenServiceNotWired(t *testing.T) {
	h := &AccountHandler{}
	c, rec := claudeResetTestContext(http.MethodGet, "/api/v1/admin/accounts/7/claude/reset-credits", "")
	h.ClaudeResetCredits(c)
	require.Equal(t, 503, rec.Code)

	c2, rec2 := claudeResetTestContext(http.MethodPost, "/api/v1/admin/accounts/7/claude/reset-credits/redeem", "k")
	h.RedeemClaudeResetCredit(c2)
	require.Equal(t, 503, rec2.Code)
}

func TestSetClaudeResetCreditServiceNilStaysUnwired(t *testing.T) {
	// A typed-nil *ClaudeResetCreditService must not produce a non-nil interface.
	h := &AccountHandler{}
	h.SetClaudeResetCreditService(nil)
	require.Nil(t, h.claudeResetCredits)
}
