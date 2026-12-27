package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

const testWithdrawIdempotencyKey = "affiliate-withdraw-1-5d0c7a2e"

type withdrawQuotaCall struct {
	userID      int64
	amount      float64
	operationID string
}

type withdrawQuotaRepoStub struct {
	service.AffiliateRepository
	calls       []withdrawQuotaCall
	lastFilter  service.AffiliateRecordFilter
	result      *service.AffiliateWithdrawResult
	err         error
}

func (s *withdrawQuotaRepoStub) WithdrawQuota(_ context.Context, userID int64, amount float64, operationID string) (*service.AffiliateWithdrawResult, error) {
	s.calls = append(s.calls, withdrawQuotaCall{userID: userID, amount: amount, operationID: operationID})
	return s.result, s.err
}

func (s *withdrawQuotaRepoStub) ListAffiliateTransferRecords(_ context.Context, filter service.AffiliateRecordFilter) ([]service.AffiliateTransferRecord, int64, error) {
	s.lastFilter = filter
	return []service.AffiliateTransferRecord{{LedgerID: 1, Action: service.AffiliateLedgerActionOfflineWithdraw, Amount: 10}}, 1, nil
}

type withdrawQuotaResponse struct {
	Code   int             `json:"code"`
	Reason string          `json:"reason"`
	Data   json.RawMessage `json:"data"`
}

func performWithdrawQuota(t *testing.T, repo *withdrawQuotaRepoStub, userID, idempotencyKey, body string) (*httptest.ResponseRecorder, withdrawQuotaResponse) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	router := gin.New()
	handler := NewAffiliateHandler(service.NewAffiliateService(repo, nil, nil, nil), nil)
	router.POST("/api/v1/admin/affiliates/users/:user_id/offline-withdrawals", handler.WithdrawQuota)

	req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/affiliates/users/"+userID+"/offline-withdrawals", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	if idempotencyKey != "" {
		req.Header.Set("Idempotency-Key", idempotencyKey)
	}
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	var resp withdrawQuotaResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	return rec, resp
}

func TestAffiliateHandlerOfflineWithdrawal_SuccessReplayAndErrors(t *testing.T) {
	// Success + rounding to 8 decimals + SHA-256 operation_id
	repo := &withdrawQuotaRepoStub{result: &service.AffiliateWithdrawResult{LedgerID: 9, UserID: 42, Amount: 12.34567891}}
	rec, resp := performWithdrawQuota(t, repo, "42", testWithdrawIdempotencyKey, `{"amount":12.3456789149}`)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Empty(t, rec.Header().Get("X-Idempotency-Replayed"))
	require.Len(t, repo.calls, 1)
	require.Equal(t, 12.34567891, repo.calls[0].amount)
	require.Regexp(t, `^[0-9a-f]{64}$`, repo.calls[0].operationID)

	// Replay header set when Replayed=true
	repoReplay := &withdrawQuotaRepoStub{result: &service.AffiliateWithdrawResult{
		LedgerID: 9, UserID: 42, Amount: 10, AvailableQuotaAfter: 90, HistoryQuotaAfter: 100, Replayed: true,
	}}
	rec, resp = performWithdrawQuota(t, repoReplay, "42", testWithdrawIdempotencyKey, `{"amount":10}`)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, "true", rec.Header().Get("X-Idempotency-Replayed"))
	require.JSONEq(t, `{"ledger_id":9,"user_id":42,"amount":10,"available_quota_after":90,"frozen_quota_after":0,"history_quota_after":100}`, string(resp.Data))

	// Missing key -> 400 IDEMPOTENCY_KEY_REQUIRED
	rec, resp = performWithdrawQuota(t, &withdrawQuotaRepoStub{}, "42", "", `{"amount":10}`)
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Equal(t, "IDEMPOTENCY_KEY_REQUIRED", resp.Reason)

	// Conflict -> 409 IDEMPOTENCY_KEY_CONFLICT
	rec, resp = performWithdrawQuota(t, &withdrawQuotaRepoStub{err: service.ErrIdempotencyKeyConflict}, "42", testWithdrawIdempotencyKey, `{"amount":10}`)
	require.Equal(t, http.StatusConflict, rec.Code)
	require.Equal(t, "IDEMPOTENCY_KEY_CONFLICT", resp.Reason)

	// Insufficient -> 400 AFFILIATE_QUOTA_INSUFFICIENT
	rec, resp = performWithdrawQuota(t, &withdrawQuotaRepoStub{err: service.ErrAffiliateQuotaInsufficient}, "42", testWithdrawIdempotencyKey, `{"amount":10}`)
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Equal(t, "AFFILIATE_QUOTA_INSUFFICIENT", resp.Reason)
}

func TestAffiliateHandlerListTransferRecords_ParsesTypeFilter(t *testing.T) {
	gin.SetMode(gin.TestMode)
	repo := &withdrawQuotaRepoStub{}
	h := NewAffiliateHandler(service.NewAffiliateService(repo, nil, nil, nil), nil)
	r := gin.New()
	r.GET("/api/v1/admin/affiliates/transfers", h.ListTransferRecords)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/affiliates/transfers?type=offline_withdraw", nil)
	r.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, service.AffiliateLedgerActionOfflineWithdraw, repo.lastFilter.Action)
}
