//go:build unit

package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

// upsertCapturingQuotaRepo 实现 service.UserPlatformQuotaRepository，捕获 UpsertForUser 调用。
type upsertCapturingQuotaRepo struct {
	service.UserPlatformQuotaRepository
	listRecords []service.UserPlatformQuotaRecord
	listErr     error
	upsertCalls []upsertCall
	upsertErr   error
	resetCalls  []resetCall
	resetErr    error
}

type upsertCall struct {
	userID  int64
	records []service.UserPlatformQuotaRecord
}
type resetCall struct {
	userID   int64
	platform string
	window   string
	newStart time.Time
}

func (r *upsertCapturingQuotaRepo) ListByUser(_ context.Context, _ int64) ([]service.UserPlatformQuotaRecord, error) {
	return r.listRecords, r.listErr
}
func (r *upsertCapturingQuotaRepo) UpsertForUser(_ context.Context, userID int64, records []service.UserPlatformQuotaRecord) error {
	cloned := make([]service.UserPlatformQuotaRecord, len(records))
	copy(cloned, records)
	r.upsertCalls = append(r.upsertCalls, upsertCall{userID: userID, records: cloned})
	return r.upsertErr
}
func (r *upsertCapturingQuotaRepo) ResetExpiredWindow(_ context.Context, userID int64, platform string, window string, newStart time.Time) error {
	r.resetCalls = append(r.resetCalls, resetCall{userID, platform, window, newStart})
	return r.resetErr
}

// billingCacheStub 实现 service.BillingCache 中本测试关心的 Delete 方法；其他方法 panic。
type billingCacheStub struct {
	service.BillingCache
	deleteCalls []deleteCall
	deleteErr   error
	onDelete    func()
}

type deleteCall struct {
	userID   int64
	platform string
}

func (b *billingCacheStub) DeleteUserPlatformQuotaCache(_ context.Context, userID int64, platform string) error {
	if b.onDelete != nil {
		b.onDelete()
	}
	b.deleteCalls = append(b.deleteCalls, deleteCall{userID, platform})
	return b.deleteErr
}

func buildTestHandler(repo service.UserPlatformQuotaRepository, cache service.BillingCache) *UserHandler {
	return &UserHandler{
		userPlatformQuotaRepo: repo,
		billingCache:          cache,
		adminService:          newStubAdminService(),
	}
}

func putReq(t *testing.T, body string) (*gin.Context, *httptest.ResponseRecorder) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	req, _ := http.NewRequest(http.MethodPut, "/", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	c.Request = req
	c.Params = []gin.Param{{Key: "id", Value: "42"}}
	return c, w
}

func TestUpdateUserPlatformQuotas_Success(t *testing.T) {
	repo := &upsertCapturingQuotaRepo{}
	cache := &billingCacheStub{}
	h := buildTestHandler(repo, cache)

	body := `{"quotas":[
		{"platform":"anthropic","daily_limit_usd":10.0,"weekly_limit_usd":null,"monthly_limit_usd":100.0},
		{"platform":"openai","daily_limit_usd":null,"weekly_limit_usd":null,"monthly_limit_usd":null}
	]}`
	c, w := putReq(t, body)
	h.UpdateUserPlatformQuotas(c)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
	if len(repo.upsertCalls) != 1 {
		t.Fatalf("UpsertForUser should be called once, got %d", len(repo.upsertCalls))
	}
	if repo.upsertCalls[0].userID != 42 || len(repo.upsertCalls[0].records) != 1 {
		t.Errorf("unexpected upsert call: %+v", repo.upsertCalls[0])
	}
	for _, rec := range repo.upsertCalls[0].records {
		if !rec.HasAnyLimit() {
			t.Errorf("platform %q has no limit and must not be upserted", rec.Platform)
		}
	}
	// 缓存失效覆盖全部允许的平台，包括新增的原生 Grok 平台。
	if len(cache.deleteCalls) != len(service.AllowedQuotaPlatforms) {
		t.Errorf("expected %d cache delete calls, got %d: %+v", len(service.AllowedQuotaPlatforms), len(cache.deleteCalls), cache.deleteCalls)
	}
}

func TestUpdateUserPlatformQuotas_RejectsDuplicatePlatform(t *testing.T) {
	h := buildTestHandler(&upsertCapturingQuotaRepo{}, &billingCacheStub{})
	body := `{"quotas":[
		{"platform":"anthropic","daily_limit_usd":1},
		{"platform":"anthropic","daily_limit_usd":2}
	]}`
	c, w := putReq(t, body)
	h.UpdateUserPlatformQuotas(c)
	if w.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d: %s", w.Code, w.Body.String())
	}
}

func TestUpdateUserPlatformQuotas_RejectsInvalidPlatform(t *testing.T) {
	for _, platform := range []string{"foo", "ollama"} {
		t.Run(platform, func(t *testing.T) {
			repo := &upsertCapturingQuotaRepo{}
			h := buildTestHandler(repo, &billingCacheStub{})
			body := `{"quotas":[{"platform":"` + platform + `","daily_limit_usd":1}]}`
			c, w := putReq(t, body)
			h.UpdateUserPlatformQuotas(c)
			if w.Code != http.StatusBadRequest || len(repo.upsertCalls) != 0 {
				t.Fatalf("expected 400 without repository writes, got %d and %d writes: %s", w.Code, len(repo.upsertCalls), w.Body.String())
			}
		})
	}
}

func TestUpdateUserPlatformQuotas_RejectsNegativeLimit(t *testing.T) {
	h := buildTestHandler(&upsertCapturingQuotaRepo{}, &billingCacheStub{})
	body := `{"quotas":[{"platform":"anthropic","daily_limit_usd":-1}]}`
	c, w := putReq(t, body)
	h.UpdateUserPlatformQuotas(c)
	if w.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d: %s", w.Code, w.Body.String())
	}
}

func TestUpdateUserPlatformQuotas_AcceptsAllCatalogPlatforms(t *testing.T) {
	repo := &upsertCapturingQuotaRepo{}
	h := buildTestHandler(repo, nil)
	platforms := service.AllowedQuotaPlatforms
	entries := make([]map[string]any, 0, len(platforms)+1)
	for _, platform := range platforms {
		entries = append(entries, map[string]any{"platform": platform, "daily_limit_usd": 0})
	}

	put := func(entries []map[string]any) *httptest.ResponseRecorder {
		body, err := json.Marshal(map[string]any{"quotas": entries})
		if err != nil {
			t.Fatal(err)
		}
		c, w := putReq(t, string(body))
		h.UpdateUserPlatformQuotas(c)
		return w
	}

	if w := put(entries); w.Code != http.StatusOK {
		t.Fatalf("expected 200 for full catalog, got %d: %s", w.Code, w.Body.String())
	}
	if len(repo.upsertCalls) != 1 || len(repo.upsertCalls[0].records) != len(platforms) {
		t.Fatalf("expected full catalog to reach the repository: %+v", repo.upsertCalls)
	}
	if w := put(append(entries, entries[0])); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "quotas length") {
		t.Errorf("expected size rejection over the catalog limit, got %d: %s", w.Code, w.Body.String())
	}
}

func TestUpdateUserPlatformQuotas_ReturnsLatestState(t *testing.T) {
	repo := &upsertCapturingQuotaRepo{
		listRecords: []service.UserPlatformQuotaRecord{
			{UserID: 42, Platform: "anthropic"},
		},
	}
	cache := &billingCacheStub{}
	h := buildTestHandler(repo, cache)

	body := `{"quotas":[{"platform":"anthropic","daily_limit_usd":10}]}`
	c, w := putReq(t, body)
	h.UpdateUserPlatformQuotas(c)
	if !strings.Contains(w.Body.String(), `"platform_quotas"`) {
		t.Errorf("response should contain platform_quotas array: %s", w.Body.String())
	}
}

// ───────── T4: Reset 测试 ─────────

func postReq(t *testing.T, body string) (*gin.Context, *httptest.ResponseRecorder) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	req, _ := http.NewRequest(http.MethodPost, "/", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	c.Request = req
	c.Params = []gin.Param{{Key: "id", Value: "42"}}
	return c, w
}

func TestResetUserPlatformQuotaWindow_Success(t *testing.T) {
	repo := &upsertCapturingQuotaRepo{}
	cache := &billingCacheStub{}
	h := buildTestHandler(repo, cache)
	body := `{"platform":"anthropic","window":"daily"}`
	c, w := postReq(t, body)
	h.ResetUserPlatformQuotaWindow(c)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
	if len(repo.resetCalls) != 1 {
		t.Fatalf("ResetExpiredWindow should be called once, got %d", len(repo.resetCalls))
	}
	if repo.resetCalls[0].userID != 42 ||
		repo.resetCalls[0].platform != "anthropic" ||
		repo.resetCalls[0].window != "daily" {
		t.Errorf("unexpected reset call: %+v", repo.resetCalls[0])
	}
	if len(cache.deleteCalls) != 1 ||
		cache.deleteCalls[0].userID != 42 ||
		cache.deleteCalls[0].platform != "anthropic" {
		t.Errorf("expected 1 cache delete for anthropic, got %+v", cache.deleteCalls)
	}
}

func TestAdminQuotaCacheInvalidationFailureAlertsWithoutUndoingMutation(t *testing.T) {
	for _, tc := range []struct {
		operation string
		platforms []string
	}{
		{operation: "UpsertForUser", platforms: service.AllowedQuotaPlatforms},
		{operation: "ResetExpiredWindow", platforms: []string{"anthropic"}},
	} {
		t.Run(tc.operation, func(t *testing.T) {
			var logs bytes.Buffer
			previous := slog.Default()
			previousOutput, previousFlags := log.Writer(), log.Flags()
			slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
			defer func() {
				slog.SetDefault(previous)
				log.SetOutput(previousOutput)
				log.SetFlags(previousFlags)
			}()

			repo := &upsertCapturingQuotaRepo{}
			cache := &billingCacheStub{
				deleteErr: errors.New("fixture cache delete unavailable"),
				onDelete: func() {
					if tc.operation == "UpsertForUser" {
						require.Len(t, repo.upsertCalls, 1)
					} else {
						require.Len(t, repo.resetCalls, 1)
					}
				},
			}
			h := buildTestHandler(repo, cache)
			if tc.operation == "UpsertForUser" {
				c, w := putReq(t, `{"quotas":[{"platform":"anthropic","daily_limit_usd":10}]}`)
				h.UpdateUserPlatformQuotas(c)
				require.Equal(t, http.StatusOK, w.Code, w.Body.String())
				require.Len(t, repo.upsertCalls, 1)
			} else {
				c, w := postReq(t, `{"platform":"anthropic","window":"daily"}`)
				h.ResetUserPlatformQuotaWindow(c)
				require.Equal(t, http.StatusOK, w.Code, w.Body.String())
				require.Len(t, repo.resetCalls, 1)
			}

			var alerted []string
			decoder := json.NewDecoder(&logs)
			for decoder.More() {
				var entry struct {
					Level    string `json:"level"`
					Message  string `json:"msg"`
					UserID   int64  `json:"user_id"`
					Platform string `json:"platform"`
					Error    string `json:"err"`
				}
				require.NoError(t, decoder.Decode(&entry))
				if !strings.HasPrefix(entry.Message, "ALERT: quota cache invalidation failed") {
					continue
				}
				require.Contains(t, entry.Message, "after "+tc.operation)
				require.Equal(t, "ERROR", entry.Level)
				require.EqualValues(t, 42, entry.UserID)
				require.Equal(t, cache.deleteErr.Error(), entry.Error)
				alerted = append(alerted, entry.Platform)
			}
			wantDeletes := make([]deleteCall, 0, len(tc.platforms))
			for _, platform := range tc.platforms {
				wantDeletes = append(wantDeletes, deleteCall{userID: 42, platform: platform})
			}
			require.ElementsMatch(t, wantDeletes, cache.deleteCalls)
			require.ElementsMatch(t, tc.platforms, alerted)
		})
	}
}

func TestResetUserPlatformQuotaWindow_RejectsInvalidWindow(t *testing.T) {
	h := buildTestHandler(&upsertCapturingQuotaRepo{}, &billingCacheStub{})
	c, w := postReq(t, `{"platform":"anthropic","window":"yearly"}`)
	h.ResetUserPlatformQuotaWindow(c)
	if w.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", w.Code)
	}
}

func TestResetUserPlatformQuotaWindow_RejectsInvalidPlatform(t *testing.T) {
	h := buildTestHandler(&upsertCapturingQuotaRepo{}, &billingCacheStub{})
	c, w := postReq(t, `{"platform":"unknown","window":"daily"}`)
	h.ResetUserPlatformQuotaWindow(c)
	if w.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", w.Code)
	}
}

func TestResetUserPlatformQuotaWindow_NotFound(t *testing.T) {
	// handler 检查 service.ErrUserPlatformQuotaNotFound（由 adapter 包装而来）
	repo := &upsertCapturingQuotaRepo{resetErr: service.ErrUserPlatformQuotaNotFound}
	h := buildTestHandler(repo, &billingCacheStub{})
	c, w := postReq(t, `{"platform":"anthropic","window":"daily"}`)
	h.ResetUserPlatformQuotaWindow(c)
	if w.Code != http.StatusNotFound {
		t.Errorf("expected 404, got %d: %s", w.Code, w.Body.String())
	}
}

func TestUpdateUserPlatformQuotas_JSONErrorOnRepoFailure(t *testing.T) {
	repo := &upsertCapturingQuotaRepo{upsertErr: errors.New("db down")}
	cache := &billingCacheStub{}
	h := buildTestHandler(repo, cache)
	body := `{"quotas":[{"platform":"anthropic","daily_limit_usd":10}]}`
	c, w := putReq(t, body)
	h.UpdateUserPlatformQuotas(c)
	if w.Code < 500 {
		t.Errorf("expected 5xx, got %d", w.Code)
	}
	// 返回 JSON 错误响应
	var body2 map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body2); err != nil {
		t.Errorf("expected JSON error body, got: %s", w.Body.String())
	}
}

func TestUpdateUserPlatformQuotas_UserNotFound(t *testing.T) {
	repo := &upsertCapturingQuotaRepo{}
	cache := &billingCacheStub{}
	adminSvc := newStubAdminService()
	adminSvc.getUserErr = service.ErrUserNotFound
	h := &UserHandler{
		userPlatformQuotaRepo: repo,
		billingCache:          cache,
		adminService:          adminSvc,
	}
	body := `{"quotas":[{"platform":"anthropic","daily_limit_usd":10}]}`
	c, w := putReq(t, body)
	h.UpdateUserPlatformQuotas(c)
	if w.Code != http.StatusNotFound {
		t.Errorf("expected 404 when user not found, got %d: %s", w.Code, w.Body.String())
	}
}

func TestResetUserPlatformQuotaWindow_UserNotFound(t *testing.T) {
	repo := &upsertCapturingQuotaRepo{}
	cache := &billingCacheStub{}
	adminSvc := newStubAdminService()
	adminSvc.getUserErr = service.ErrUserNotFound
	h := &UserHandler{
		userPlatformQuotaRepo: repo,
		billingCache:          cache,
		adminService:          adminSvc,
	}
	c, w := postReq(t, `{"platform":"anthropic","window":"daily"}`)
	h.ResetUserPlatformQuotaWindow(c)
	if w.Code != http.StatusNotFound {
		t.Errorf("expected 404 when user not found, got %d: %s", w.Code, w.Body.String())
	}
}

// TestUpdateUserPlatformQuotas_AllUnlimitedClearsRows 锁定：全部平台三档全空等价于清空，
// UpsertForUser 收到空列表（软删该用户所有活跃行），且 0 = 显式禁用仍算已配置。
func TestUpdateUserPlatformQuotas_AllUnlimitedClearsRows(t *testing.T) {
	repo := &upsertCapturingQuotaRepo{}
	cache := &billingCacheStub{}
	h := buildTestHandler(repo, cache)

	body := `{"quotas":[
		{"platform":"anthropic","daily_limit_usd":null,"weekly_limit_usd":null,"monthly_limit_usd":null},
		{"platform":"openai"}
	]}`
	c, w := putReq(t, body)
	h.UpdateUserPlatformQuotas(c)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
	if len(repo.upsertCalls) != 1 {
		t.Fatalf("UpsertForUser should be called once, got %d", len(repo.upsertCalls))
	}
	if len(repo.upsertCalls[0].records) != 0 {
		t.Errorf("all-unlimited input must upsert zero records, got %+v", repo.upsertCalls[0].records)
	}
	// Clearing every limit must still invalidate cache for all allowed platforms,
	// otherwise the previously cached limits remain enforced until expiry.
	var wantDeletes []deleteCall
	for _, platform := range service.AllowedQuotaPlatforms {
		wantDeletes = append(wantDeletes, deleteCall{userID: 42, platform: platform})
	}
	require.ElementsMatch(t, wantDeletes, cache.deleteCalls)

	repo = &upsertCapturingQuotaRepo{}
	h = buildTestHandler(repo, &billingCacheStub{})
	c, w = putReq(t, `{"quotas":[{"platform":"gemini","daily_limit_usd":0}]}`)
	h.UpdateUserPlatformQuotas(c)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
	if len(repo.upsertCalls) != 1 || len(repo.upsertCalls[0].records) != 1 {
		t.Fatalf("zero limit is a configured limit and must be upserted: %+v", repo.upsertCalls)
	}
	if r := repo.upsertCalls[0].records[0]; r.Platform != "gemini" || r.DailyLimitUSD == nil || *r.DailyLimitUSD != 0 {
		t.Errorf("unexpected record: %+v", r)
	}
}
