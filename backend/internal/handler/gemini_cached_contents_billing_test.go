//go:build unit

package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	middleware "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"
)

const (
	cachedBillingInputPrice        = 0.00000125
	cachedBillingStoragePrice      = 0.0000045
	cachedBillingAliasStoragePrice = 0.000009
	cachedBillingTokens            = 1_000_000
)

type cachedBillingRepo struct {
	mu           sync.Mutex
	records      map[string]*service.GeminiCachedContent
	// mutations 按记录 id 保存修改意图。
	mutations    map[int64]cachedBillingMutation
	failCreate   int
	failCommit   bool
	nextID       int64
	deleted      []int64
}

type cachedBillingMutation struct {
	token      string
	leaseUntil time.Time
}

func (r *cachedBillingRepo) Create(_ context.Context, record *service.GeminiCachedContent) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.failCreate > 0 {
		r.failCreate--
		return errors.New("transient cached content save error")
	}
	r.nextID++
	record.ID = r.nextID
	cp := *record
	r.records[record.PublicID] = &cp
	return nil
}

func (r *cachedBillingRepo) GetForOwner(_ context.Context, apiKeyID int64, publicID string) (*service.GeminiCachedContent, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	record, ok := r.records[publicID]
	if !ok || record.APIKeyID != apiKeyID || r.liveLocked(record.ID) == nil {
		return nil, service.ErrGeminiCachedContentNotFound
	}
	cp := *record
	return &cp, nil
}

func (r *cachedBillingRepo) ListForOwner(_ context.Context, apiKeyID, groupID int64, activeAt time.Time, beforeID int64, limit int) ([]*service.GeminiCachedContent, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []*service.GeminiCachedContent
	for _, record := range r.records {
		if record.APIKeyID != apiKeyID || record.GroupID != groupID || r.liveLocked(record.ID) == nil {
			continue
		}
		if !record.ExpireTime.After(activeAt) {
			continue
		}
		if beforeID > 0 && record.ID >= beforeID {
			continue
		}
		cp := *record
		out = append(out, &cp)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out, nil
}

// liveLocked 返回未删除的记录；调用方须持有 mu。
func (r *cachedBillingRepo) liveLocked(id int64) *service.GeminiCachedContent {
	for _, deleted := range r.deleted {
		if deleted == id {
			return nil
		}
	}
	for _, record := range r.records {
		if record.ID == id {
			return record
		}
	}
	return nil
}

func (r *cachedBillingRepo) BeginMutation(_ context.Context, id int64, baseline time.Time, token string, lease time.Duration) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	record := r.liveLocked(id)
	if record == nil {
		return false, service.ErrGeminiCachedContentNotFound
	}
	if _, pending := r.mutations[id]; pending || !record.ExpireTime.Equal(baseline) {
		return false, nil
	}
	r.mutations[id] = cachedBillingMutation{token: token, leaseUntil: time.Now().Add(lease)}
	return true, nil
}

func (r *cachedBillingRepo) TakeOverStaleMutation(_ context.Context, id int64, token string, lease time.Duration) (*service.GeminiCachedContent, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	record := r.liveLocked(id)
	mutation, pending := r.mutations[id]
	if record == nil || !pending || mutation.leaseUntil.After(time.Now()) {
		return nil, nil
	}
	r.mutations[id] = cachedBillingMutation{token: token, leaseUntil: time.Now().Add(lease)}
	cp := *record
	return &cp, nil
}

func (r *cachedBillingRepo) CommitMutation(_ context.Context, id int64, token string, expireTime time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.failCommit {
		return errors.New("db unavailable")
	}
	record := r.liveLocked(id)
	mutation, pending := r.mutations[id]
	if record == nil || !pending || mutation.token != token {
		return service.ErrGeminiCachedContentMutationConflict
	}
	record.ExpireTime = expireTime
	delete(r.mutations, id)
	return nil
}

func (r *cachedBillingRepo) ReleaseMutation(_ context.Context, id int64, token string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if mutation, pending := r.mutations[id]; pending && mutation.token == token {
		delete(r.mutations, id)
	}
	return nil
}

func (r *cachedBillingRepo) ListStaleMutations(_ context.Context, limit int) ([]int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var ids []int64
	for id, mutation := range r.mutations {
		if len(ids) < limit && mutation.leaseUntil.Before(time.Now()) && r.liveLocked(id) != nil {
			ids = append(ids, id)
		}
	}
	return ids, nil
}

func (r *cachedBillingRepo) SoftDelete(_ context.Context, id int64) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.deleted = append(r.deleted, id)
	delete(r.mutations, id)
	return nil
}

func (r *cachedBillingRepo) SoftDeleteWithMutation(_ context.Context, id int64, token string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.liveLocked(id) == nil {
		return nil
	}
	mutation, pending := r.mutations[id]
	if !pending || mutation.token != token {
		return service.ErrGeminiCachedContentMutationConflict
	}
	r.deleted = append(r.deleted, id)
	delete(r.mutations, id)
	return nil
}

// pendingMutation 返回记录是否有未清除的修改意图。
func (r *cachedBillingRepo) pendingMutation(id int64) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, pending := r.mutations[id]
	return pending
}

// expireLease 让记录上的修改意图租约立即过期。
func (r *cachedBillingRepo) expireLease(id int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	mutation := r.mutations[id]
	mutation.leaseUntil = time.Now().Add(-time.Second)
	r.mutations[id] = mutation
}

type cachedBillingAccountRepo struct {
	service.AccountRepository
	accounts map[int64]*service.Account
}

func (r *cachedBillingAccountRepo) GetByID(_ context.Context, id int64) (*service.Account, error) {
	account, ok := r.accounts[id]
	if !ok {
		return nil, service.ErrAccountNotFound
	}
	cp := *account
	return &cp, nil
}

type cachedBillingUpstream struct {
	service.HTTPUpstream
	mu         sync.Mutex
	createBody string
	patchBody  string
	calls      []string
	// patchTTLs 按顺序记录 PATCH 请求体中的 ttl。
	patchTTLs  []string
	beforePost func(n int)
	// failures 按请求方法返回上游错误响应；transportErrors 按请求方法返回传输层错误（上游结果未知）；
	// deleteResponses 按次序返回每次 DELETE 的响应（用于验证重试、404 视为成功与异步恢复）。
	failures        map[string]cachedBillingUpstreamFailure
	deleteResponses []cachedBillingUpstreamFailure
	deleteIdx       int
	transportErrors map[string]error
}

type cachedBillingUpstreamFailure struct {
	status int
	body   string
}

func (u *cachedBillingUpstream) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	var patch struct {
		TTL string `json:"ttl"`
	}
	if req.Method == http.MethodPatch {
		_ = json.NewDecoder(req.Body).Decode(&patch)
	}
	u.mu.Lock()
	u.calls = append(u.calls, req.Method+" "+req.URL.Path)
	n := len(u.calls)
	if req.Method == http.MethodPatch {
		u.patchTTLs = append(u.patchTTLs, patch.TTL)
	}
	var failure cachedBillingUpstreamFailure
	var failed bool
	if req.Method == http.MethodDelete && len(u.deleteResponses) > 0 {
		idx := u.deleteIdx
		if idx >= len(u.deleteResponses) {
			idx = len(u.deleteResponses) - 1
		}
		u.deleteIdx++
		respSpec := u.deleteResponses[idx]
		if respSpec.status != 0 && respSpec.status != http.StatusOK {
			failure = respSpec
			failed = true
		}
	} else {
		failure, failed = u.failures[req.Method]
	}
	transportErr := u.transportErrors[req.Method]
	u.mu.Unlock()
	if transportErr != nil {
		return nil, transportErr
	}
	if failed {
		return &http.Response{StatusCode: failure.status, Header: http.Header{"Content-Type": []string{"application/json"}},
			Body: io.NopCloser(strings.NewReader(failure.body))}, nil
	}
	body := "{}"
	switch req.Method {
	case http.MethodPost:
		if u.beforePost != nil {
			u.beforePost(n)
		}
		body = u.createBody
	case http.MethodPatch:
		if u.beforePost != nil {
			u.beforePost(n)
		}
		if u.patchBody != "" {
			body = u.patchBody
		} else {
			seconds, _ := strconv.ParseInt(strings.TrimSuffix(patch.TTL, "s"), 10, 64)
			body = fmt.Sprintf(`{"name":"cachedContents/up1","expireTime":%q}`, time.Now().Add(time.Duration(seconds)*time.Second).UTC().Format(time.RFC3339Nano))
		}
	}
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}},
		Body: io.NopCloser(strings.NewReader(body))}, nil
}

func (u *cachedBillingUpstream) methodCalls(method string) int {
	u.mu.Lock()
	defer u.mu.Unlock()
	n := 0
	for _, call := range u.calls {
		if strings.HasPrefix(call, method+" ") {
			n++
		}
	}
	return n
}

type cachedBillingUserRepo struct {
	service.UserRepository
	mu             sync.Mutex
	balance        float64
	failNextDeduct int
	deductCalls    int
}

func (r *cachedBillingUserRepo) GetByID(_ context.Context, id int64) (*service.User, error) {
	return &service.User{ID: id, Balance: r.balance}, nil
}

func (r *cachedBillingUserRepo) DeductBalance(context.Context, int64, float64) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.deductCalls++
	if r.failNextDeduct > 0 {
		r.failNextDeduct--
		return errors.New("transient billing deduct error")
	}
	return nil
}

type cachedBillingUsageRepo struct {
	service.UsageLogRepository
	mu          sync.Mutex
	logs        []*service.UsageLog
	seenKeys    map[string]struct{}
	failNext    int
	createCalls int
}

// Create 真实模拟生产 usage_logs 唯一约束 ON CONFLICT (request_id, api_key_id) DO NOTHING：
// 若先写入了同键的 actual_cost=0 占位行，后续重试将因冲突被静默忽略。
func (r *cachedBillingUsageRepo) Create(_ context.Context, log *service.UsageLog) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.createCalls++
	if r.failNext > 0 {
		r.failNext--
		return false, errors.New("transient usage db write error")
	}
	if log != nil && log.RequestID != "" {
		if r.seenKeys == nil {
			r.seenKeys = map[string]struct{}{}
		}
		key := fmt.Sprintf("%s#%d", log.RequestID, log.APIKeyID)
		if _, dup := r.seenKeys[key]; dup {
			return false, nil
		}
		r.seenKeys[key] = struct{}{}
	}
	cp := *log
	r.logs = append(r.logs, &cp)
	return true, nil
}

func (r *cachedBillingUsageRepo) first() *service.UsageLog {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.logs[0]
}

func (r *cachedBillingUsageRepo) all() []*service.UsageLog {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]*service.UsageLog, len(r.logs))
	copy(out, r.logs)
	return out
}

func (r *cachedBillingUsageRepo) totals() []float64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]float64, 0, len(r.logs))
	for _, log := range r.logs {
		out = append(out, log.TotalCost)
	}
	return out
}

type cachedBillingEnv struct {
	h         *GatewayHandler
	repo      *cachedBillingRepo
	upstream  *cachedBillingUpstream
	userRepo  *cachedBillingUserRepo
	applyRepo *cachedBillingRetryApplyRepo
	usage     *cachedBillingUsageRepo
	apiKey    *service.APIKey
	group     *service.Group
	// accounts 是调度快照桩直接返回的账号对象，测试可改其凭据。
	accounts map[int64]*service.Account
}

func newCachedBillingEnv(t *testing.T, balance float64, accountIDs ...int64) *cachedBillingEnv {
	t.Helper()
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "model_pricing.json"), []byte(fmt.Sprintf(`{"gemini-2.5-pro":{
		"litellm_provider":"gemini","mode":"chat","input_cost_per_token":%g,"output_cost_per_token":0.00001,
		"cache_storage_cost_per_token_per_hour":%g},"gemini-alias":{
		"litellm_provider":"gemini","mode":"chat","input_cost_per_token":%g,"output_cost_per_token":0.00001,
		"cache_storage_cost_per_token_per_hour":%g}}`,
		cachedBillingInputPrice, cachedBillingStoragePrice, cachedBillingInputPrice, cachedBillingAliasStoragePrice)), 0o644))
	cfg := &config.Config{}
	cfg.Pricing.DataDir = dir
	cfg.Pricing.UpdateIntervalHours = 100000
	cfg.Default.RateMultiplier = 1
	pricing := service.NewPricingService(cfg, nil)
	require.NoError(t, pricing.Initialize())
	t.Cleanup(pricing.Stop)
	billing := service.NewBillingService(cfg, pricing)

	groupID := int64(42)
	group := &service.Group{ID: groupID, Hydrated: true, Platform: service.PlatformGemini, Status: service.StatusActive, RateMultiplier: 1}
	accounts := map[int64]*service.Account{}
	var scheduled []*service.Account
	for _, id := range accountIDs {
		account := &service.Account{ID: id, Platform: service.PlatformGemini, Type: service.AccountTypeAPIKey,
			Credentials: map[string]any{"api_key": "k"}, Status: service.StatusActive, Schedulable: true,
			Concurrency: 5, Priority: 1, AccountGroups: []service.AccountGroup{{AccountID: id, GroupID: groupID}}}
		accounts[id] = account
		scheduled = append(scheduled, account)
	}
	userRepo := &cachedBillingUserRepo{balance: balance}
	applyRepo := &cachedBillingRetryApplyRepo{}
	usage := &cachedBillingUsageRepo{}
	bcs := service.NewBillingCacheService(nil, userRepo, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(bcs.Stop)
	snapshot := service.NewSchedulerSnapshotService(&fakeSchedulerCache{accounts: scheduled}, nil, nil, nil, nil)
	gw := service.NewGatewayService(nil, &fakeGroupRepo{group: group}, usage, applyRepo, userRepo, nil, nil, nil, cfg, snapshot, nil,
		billing, nil, &service.BillingCacheService{}, nil, nil, &service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	upstream := &cachedBillingUpstream{}
	compat := service.NewGeminiMessagesCompatService(&cachedBillingAccountRepo{accounts: accounts}, nil, nil, nil, nil, nil, upstream, nil, cfg)
	repo := &cachedBillingRepo{records: map[string]*service.GeminiCachedContent{}, mutations: map[int64]cachedBillingMutation{}}
	h := &GatewayHandler{
		gatewayService:             gw,
		billingCacheService:        bcs,
		concurrencyHelper:          NewConcurrencyHelper(service.NewConcurrencyService(&fakeConcurrencyCache{}), SSEPingFormatNone, 0),
		geminiCachedContentService: service.NewGeminiCachedContentService(repo, compat, cfg),
	}
	apiKey := &service.APIKey{ID: 7, UserID: 3, GroupID: &groupID, Group: group, Status: service.StatusActive,
		User: &service.User{ID: 3, Concurrency: 10, Balance: balance}}
	return &cachedBillingEnv{h: h, repo: repo, upstream: upstream, userRepo: userRepo, applyRepo: applyRepo, usage: usage, apiKey: apiKey, group: group, accounts: accounts}
}

// TestGeminiExplicitCacheExclusions_FiltersUnsupportedAccountsFromSnapshot 候选过滤直接按快照里的凭据判定：
// 第三方地址且未声明上游显式缓存的 Key 账号在选号前就被排除，官方地址与声明了上游显式缓存的账号保留。
func TestGeminiExplicitCacheExclusions_FiltersUnsupportedAccountsFromSnapshot(t *testing.T) {
	env := newCachedBillingEnv(t, 500, 900, 901, 902)
	env.accounts[901].Credentials["base_url"] = "https://third.example.com"
	env.accounts[902].Credentials["base_url"] = "https://gw.example.com"
	env.accounts[902].Credentials[service.GeminiExplicitCacheUpstreamCredentialKey] = true

	groupID := env.group.ID
	excluded, err := env.h.gatewayService.GeminiExplicitCacheExclusions(context.Background(), &groupID, 0)
	require.NoError(t, err)
	require.Equal(t, map[int64]struct{}{901: {}}, excluded)

	excluded, err = env.h.gatewayService.GeminiExplicitCacheExclusions(context.Background(), &groupID, 902)
	require.NoError(t, err)
	require.Equal(t, map[int64]struct{}{900: {}, 901: {}}, excluded, "绑定缓存的请求只保留持有账号")
}

var cachedBillingGinModeOnce sync.Once

func (e *cachedBillingEnv) serve(method, target, body string, params gin.Params, call func(*gin.Context)) *httptest.ResponseRecorder {
	cachedBillingGinModeOnce.Do(func() { gin.SetMode(gin.TestMode) })
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	c.Request = req.WithContext(context.WithValue(req.Context(), ctxkey.Group, e.group))
	c.Params = params
	c.Set(string(middleware.ContextKeyAPIKey), e.apiKey)
	c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: e.apiKey.UserID, Concurrency: 10})
	call(c)
	return rec
}

// waitForUsage 等待异步计费任务落库（无 worker 池时同步执行，直接返回）。
func (e *cachedBillingEnv) waitForUsage(t *testing.T, n int) []float64 {
	t.Helper()
	require.Eventually(t, func() bool { return len(e.usage.totals()) >= n }, time.Second, 10*time.Millisecond)
	return e.usage.totals()
}

func (e *cachedBillingEnv) create() *httptest.ResponseRecorder {
	return e.serve(http.MethodPost, "/v1beta/cachedContents",
		`{"model":"models/gemini-2.5-pro","ttl":"86400s","contents":[{"role":"user","parts":[{"text":"doc"}]}]}`,
		nil, e.h.GeminiCachedContentsCreate)
}

func (e *cachedBillingEnv) seed(expire time.Time) {
	e.repo.records["abc"] = &service.GeminiCachedContent{
		ID: 100, PublicID: "abc", UserID: 3, APIKeyID: 7, GroupID: 42, AccountID: 900,
		UpstreamName: "cachedContents/up1", Model: "gemini-2.5-pro", UpstreamModel: "models/gemini-2.5-pro",
		TotalTokenCount: cachedBillingTokens, ExpireTime: expire,
	}
}

func (e *cachedBillingEnv) patch() *httptest.ResponseRecorder {
	return e.serve(http.MethodPatch, "/v1beta/cachedContents/abc?updateMask=ttl", `{"ttl":"86400s"}`,
		gin.Params{{Key: "cacheID", Value: "abc"}}, e.h.GeminiCachedContentsPatch)
}

// TestGeminiCachedContentsPatch_UsesChannelUsageRecordedAtCreate 延长有效期沿用创建时的渠道计费口径：
// 计费模型来源为请求模型时按别名定价，用量记录带渠道 ID。
func TestGeminiCachedContentsPatch_UsesChannelUsageRecordedAtCreate(t *testing.T) {
	env := newCachedBillingEnv(t, 500, 900)
	env.seed(time.Now().Add(time.Hour))
	env.repo.records["abc"].ChannelUsage = service.ChannelUsageFields{
		ChannelID: 5, OriginalModel: "gemini-alias", ChannelMappedModel: "gemini-2.5-pro",
		BillingModelSource: service.BillingModelSourceRequested,
	}

	rec := env.patch()
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	totals := env.waitForUsage(t, 1)
	require.Len(t, totals, 1)
	require.InDelta(t, cachedBillingTokens*cachedBillingAliasStoragePrice*23, totals[0], 0.01, "按创建时的计费模型（请求模型别名）计存储费")
	usageLog := env.usage.first()
	require.NotNil(t, usageLog.ChannelID)
	require.Equal(t, int64(5), *usageLog.ChannelID)
	require.True(t, strings.HasPrefix(usageLog.RequestID, "gcache:patch:abc:"), usageLog.RequestID)
	require.LessOrEqual(t, len(usageLog.RequestID), 64, "PATCH request_id 不得超过 usage_logs.request_id VARCHAR(64) 上限")
}

func cachedBillingCreateBody(expire time.Time) string {
	return fmt.Sprintf(`{"name":"cachedContents/up1","usageMetadata":{"totalTokenCount":%d},"expireTime":%q}`,
		cachedBillingTokens, expire.UTC().Format(time.RFC3339Nano))
}

func TestGeminiCachedContentsCreate_ChargesInputAndStorage(t *testing.T) {
	env := newCachedBillingEnv(t, 500, 900)
	env.upstream.createBody = cachedBillingCreateBody(time.Now().Add(100 * time.Hour))

	rec := env.create()
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	totals := env.waitForUsage(t, 1)
	require.Len(t, totals, 1)
	require.InDelta(t, cachedBillingTokens*cachedBillingInputPrice+cachedBillingTokens*cachedBillingStoragePrice*24, totals[0], 1e-9)
	require.Len(t, env.repo.records, 1)
	for _, record := range env.repo.records {
		require.False(t, record.ExpireTime.After(time.Now().Add(24*time.Hour)), "本地到期时间不超过请求的有效期")
		require.Equal(t, "gcache:create:"+record.PublicID, env.usage.first().RequestID, "费用行按缓存 ID 可检索")
	}
}

// TestGeminiCachedContents_PropagatesUpstreamCostMultiplier 验证 CCAI 本地 UpstreamCostMultiplier 与财务证据在创建与续期均完整写入 usage_logs。
func TestGeminiCachedContents_PropagatesUpstreamCostMultiplier(t *testing.T) {
	env := newCachedBillingEnv(t, 1000, 900)
	mult := decimal.RequireFromString("0.75")
	changeID := int64(77)
	env.accounts[900].UpstreamCostMultiplier = &mult
	env.accounts[900].UpstreamCostMultiplierChangeID = &changeID
	env.accounts[900].UpstreamCostMultiplierSource = "upstream_finance_sync"
	env.upstream.createBody = cachedBillingCreateBody(time.Now().Add(2 * time.Hour))

	createRec := env.create()
	require.Equal(t, http.StatusOK, createRec.Code, createRec.Body.String())
	env.waitForUsage(t, 1)

	var createdPublicID string
	for pubID := range env.repo.records {
		createdPublicID = pubID
	}
	require.NotEmpty(t, createdPublicID)

	patchRec := env.patchTTL(createdPublicID, "86400s")
	require.Equal(t, http.StatusOK, patchRec.Code, patchRec.Body.String())
	env.waitForUsage(t, 2)

	logs := env.usage.all()
	require.Len(t, logs, 2)
	for i, ul := range logs {
		require.NotNil(t, ul.AccountStatsCost, "usage log %d should explicitly write non-nil AccountStatsCost", i)
		require.Positive(t, *ul.AccountStatsCost)
		require.NotNil(t, ul.UpstreamCostMultiplier, "usage log %d should snapshot UpstreamCostMultiplier", i)
		require.True(t, ul.UpstreamCostMultiplier.Equal(mult), "usage log %d multiplier=%s want=%s", i, ul.UpstreamCostMultiplier, mult)
		require.NotNil(t, ul.UpstreamMultiplierChangeID)
		require.Equal(t, changeID, *ul.UpstreamMultiplierChangeID)
		require.Equal(t, "upstream_finance_sync", ul.UpstreamMultiplierSource)
	}
}

// P0-01 + V11-AC16: 创建缓存前按请求体估算输入 token + 目标 TTL 计算完整预计费用（输入费 + 存储费）并三维度原子预占；
// 任一适用维度（余额 / API Key 额度 / 订阅日限）不足时直接拒绝，0 次上游调用。
func TestGeminiCachedContentsCreate_UnaffordableEstimatedChargeRejectedBeforeUpstream(t *testing.T) {
	largeBody := fmt.Sprintf(`{"model":"models/gemini-2.5-pro","ttl":"86400s","contents":[{"role":"user","parts":[{"text":%q}]}]}`,
		strings.Repeat("a", 80_000)) // ~20,000 tokens -> 24h storage ~$2.16 + input ~$0.025

	t.Run("insufficient balance rejected with zero upstream calls", func(t *testing.T) {
		env := newCachedBillingEnv(t, 1.0, 900)
		env.upstream.createBody = cachedBillingCreateBody(time.Now().Add(24 * time.Hour))

		rec := env.serve(http.MethodPost, "/v1beta/cachedContents", largeBody, nil, env.h.GeminiCachedContentsCreate)
		require.NotEqual(t, http.StatusOK, rec.Code)
		require.Zero(t, env.upstream.methodCalls(http.MethodPost), "余额不足覆盖前置估算费时不得调用上游")
		require.Zero(t, env.upstream.methodCalls(http.MethodDelete))
		require.Empty(t, env.repo.records)
		require.Empty(t, env.usage.totals())
	})

	t.Run("insufficient api key quota rejected with zero upstream calls", func(t *testing.T) {
		env := newCachedBillingEnv(t, 500, 900)
		env.apiKey.Quota = 1.0
		env.upstream.createBody = cachedBillingCreateBody(time.Now().Add(24 * time.Hour))

		rec := env.serve(http.MethodPost, "/v1beta/cachedContents", largeBody, nil, env.h.GeminiCachedContentsCreate)
		require.NotEqual(t, http.StatusOK, rec.Code)
		require.Zero(t, env.upstream.methodCalls(http.MethodPost), "API Key 额度不足时不得调用上游")
		require.Empty(t, env.repo.records)
		require.Empty(t, env.usage.totals())
	})

	t.Run("insufficient subscription daily limit rejected with zero upstream calls", func(t *testing.T) {
		env := newCachedBillingEnv(t, 500, 900)
		dailyLimit := 1.0
		env.group.SubscriptionType = service.SubscriptionTypeSubscription
		env.group.DailyLimitUSD = &dailyLimit
		enableCachedBillingReservations(t, env, &cachedBillingReservationCache{
			balance: 500,
			sub:     &service.SubscriptionCacheData{Status: service.SubscriptionStatusActive, ExpiresAt: time.Now().Add(time.Hour)},
		})
		sub := &service.UserSubscription{ID: 1, UserID: env.apiKey.UserID, GroupID: env.group.ID, Status: service.SubscriptionStatusActive,
			ExpiresAt: time.Now().Add(time.Hour)}

		gin.SetMode(gin.TestMode)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		req := httptest.NewRequest(http.MethodPost, "/v1beta/cachedContents", strings.NewReader(largeBody))
		c.Request = req.WithContext(context.WithValue(req.Context(), ctxkey.Group, env.group))
		c.Set(string(middleware.ContextKeyAPIKey), env.apiKey)
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: env.apiKey.UserID, Concurrency: 10})
		c.Set(string(middleware.ContextKeySubscription), sub)
		env.h.GeminiCachedContentsCreate(c)

		require.NotEqual(t, http.StatusOK, rec.Code)
		require.Zero(t, env.upstream.methodCalls(http.MethodPost), "订阅日限不足时不得调用上游")
		require.Empty(t, env.repo.records)
		require.Empty(t, env.usage.totals())
	})
}

// P0-01: 前置预占在调用上游与补差期间持续持有（不先释放旧预留），消除无覆盖空窗。
func TestGeminiCachedContentsCreate_NoUncoveredReservationGapOnTopUp(t *testing.T) {
	env := newCachedBillingEnv(t, 500, 900)
	resCache := &cachedBillingReservationCache{balance: 500}
	enableCachedBillingReservations(t, env, resCache)
	env.upstream.createBody = cachedBillingCreateBody(time.Now().Add(24 * time.Hour))

	heldDuringUpstream := 0
	env.upstream.beforePost = func(int) {
		resCache.mu.Lock()
		heldDuringUpstream = len(resCache.reserved[fmt.Sprintf("user:%d", env.apiKey.UserID)])
		resCache.mu.Unlock()
	}

	rec := env.create()
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, 1, heldDuringUpstream, "调用上游前必须已经登记并持有前置预占")
	resCache.mu.Lock()
	remainingAfterDone := len(resCache.reserved[fmt.Sprintf("user:%d", env.apiKey.UserID)])
	resCache.mu.Unlock()
	require.Zero(t, remainingAfterDone, "落账且 handler 返回后所有预占（含补差）均已释放")
}

// P1-11: 创建前同时校验输入 token 价与存储价，缺少输入 token 定价时直接拒绝且 0 次上游调用。
func TestGeminiCachedContentsCreate_MissingInputTokenPricingRejectedBeforeUpstream(t *testing.T) {
	env := newCachedBillingEnv(t, 500, 900)
	rec := env.serve(http.MethodPost, "/v1beta/cachedContents",
		`{"model":"models/gemini-99-flash-unpriced","ttl":"3600s","contents":[{"role":"user","parts":[{"text":"doc"}]}]}`,
		nil, env.h.GeminiCachedContentsCreate)
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Zero(t, env.upstream.methodCalls(http.MethodPost), "缺少输入 token 价时不得调用上游")
	require.Empty(t, env.repo.records)
}

// 当请求体极小使前置估算可通过（例如引用外部文件），但上游返回真实 token 数远超剩余余额时：
// 原地补差失败后删除上游缓存，仅按已发生的输入 token 落账。
func TestGeminiCachedContentsCreate_ActualTokensExceedBudgetDeletesUpstreamAndBillsInputOnly(t *testing.T) {
	env := newCachedBillingEnv(t, 1, 900)
	env.upstream.createBody = cachedBillingCreateBody(time.Now().Add(24 * time.Hour))

	rec := env.create()
	require.NotEqual(t, http.StatusOK, rec.Code)
	require.Contains(t, rec.Body.String(), "error")
	require.Equal(t, 1, env.upstream.methodCalls(http.MethodDelete), "删除已创建的上游缓存，避免产生存储费")
	require.Empty(t, env.repo.records, "不登记缓存")
	totals := env.waitForUsage(t, 1)
	require.Len(t, totals, 1)
	require.InDelta(t, cachedBillingTokens*cachedBillingInputPrice, totals[0], 1e-9, "只收已发生的缓存 token 输入费")
}

func withFastCachedContentRetryBackoffs(t *testing.T, syncBackoff, asyncBackoff, retryBackoff time.Duration) {
	t.Helper()
	origSync := geminiCachedContentCleanupSyncBackoff
	origAsync := geminiCachedContentCleanupAsyncBackoff
	origRetry := geminiCachedContentRetryBaseBackoff
	geminiCachedContentCleanupSyncBackoff = syncBackoff
	geminiCachedContentCleanupAsyncBackoff = asyncBackoff
	geminiCachedContentRetryBaseBackoff = retryBackoff
	t.Cleanup(func() {
		geminiCachedContentCleanupSyncBackoff = origSync
		geminiCachedContentCleanupAsyncBackoff = origAsync
		geminiCachedContentRetryBaseBackoff = origRetry
	})
}

// Create 正常路径落账失败时绝不吞错返回 200：先落账再 Save（从未落库）、有界重试清理上游缓存、不暴露缓存名、不写 $0 毒化行、释放预占并返回 503；
// 首次失败但立即同步重试成功时正常返回 200 且在 ON CONFLICT DO NOTHING 下仅 1 条非零账单；Save 首次瞬时失败也会重试恢复。
func TestGeminiCachedContentsCreate_BillingFailureAbortsCleansUpAndNeverReturns200(t *testing.T) {
	withFastCachedContentRetryBackoffs(t, time.Millisecond, 5*time.Millisecond, time.Millisecond)

	t.Run("persistent billing failure never saves binding cleans upstream and returns 503", func(t *testing.T) {
		env := newCachedBillingEnv(t, 500, 900)
		resCache := &cachedBillingReservationCache{balance: 500}
		enableCachedBillingReservations(t, env, resCache)
		env.upstream.createBody = cachedBillingCreateBody(time.Now().Add(24 * time.Hour))
		env.applyRepo.failNext = 2 // 首次 + 立即同步重试均失败

		rec := env.create()
		require.Equal(t, http.StatusServiceUnavailable, rec.Code, rec.Body.String())
		require.NotContains(t, rec.Body.String(), "cachedContents/", "计费失败绝不向客户端暴露缓存资源名")
		require.Equal(t, 1, env.upstream.methodCalls(http.MethodDelete), "计费失败必须清理刚创建的上游缓存")
		require.Empty(t, env.repo.records, "先落账后 Save：计费失败时绑定绝不写入本地库")
		require.Empty(t, env.usage.all(), "扣费失败绝不写入 actual_cost=0 占位行")
		reqIDs := env.applyRepo.snapshotRequestIDs()
		require.Len(t, reqIDs, 2, "首次落账失败须立即同步重试一次")
		require.Equal(t, reqIDs[0], reqIDs[1], "重试必须复用同一确定性 request_id")
		require.True(t, strings.HasPrefix(reqIDs[0], "gcache:create:"))
		publicID := strings.TrimPrefix(reqIDs[0], "gcache:create:")

		getRec := env.serve(http.MethodGet, "/v1beta/cachedContents/"+publicID, "",
			gin.Params{{Key: "cacheID", Value: publicID}}, env.h.GeminiCachedContentsGet)
		require.Equal(t, http.StatusNotFound, getRec.Code, "未落账缓存对 GET 始终返回 404")
		listRec := env.serve(http.MethodGet, "/v1beta/cachedContents", "", nil, env.h.GeminiCachedContentsList)
		require.Equal(t, http.StatusOK, listRec.Code)
		require.NotContains(t, listRec.Body.String(), publicID, "未落账缓存绝不出现在 LIST 中")
		_, resolveErr := env.h.geminiCachedContentService.Resolve(context.Background(), env.apiKey.ID, env.apiKey.GroupID, publicID)
		require.ErrorIs(t, resolveErr, service.ErrGeminiCachedContentNotFound, "未落账缓存对 Resolve 始终不可见")

		resCache.mu.Lock()
		remaining := len(resCache.reserved[fmt.Sprintf("user:%d", env.apiKey.UserID)])
		resCache.mu.Unlock()
		require.Zero(t, remaining, "handler 返回后在途预占全部释放")
	})

	t.Run("persistent billing failure with upstream delete failure exhausts bounded retries without saving binding", func(t *testing.T) {
		env := newCachedBillingEnv(t, 500, 900)
		env.upstream.createBody = cachedBillingCreateBody(time.Now().Add(24 * time.Hour))
		env.upstream.failures = map[string]cachedBillingUpstreamFailure{
			http.MethodDelete: {status: http.StatusInternalServerError, body: `{"error":{"code":500,"message":"upstream delete failed"}}`},
		}
		env.applyRepo.failNext = 2

		rec := env.create()
		require.Equal(t, http.StatusServiceUnavailable, rec.Code, rec.Body.String())
		require.NotContains(t, rec.Body.String(), "cachedContents/")
		require.Equal(t, geminiCachedContentCleanupSyncMaxAttempts, env.upstream.methodCalls(http.MethodDelete), "上游 DELETE 失败须有界同步重试")
		require.Empty(t, env.repo.records, "即使上游清理失败，本地绑定也从未落库，绝不暴露免费缓存")
		require.Empty(t, env.usage.all())
	})

	t.Run("transient first billing error recovers on sync retry without zero poison row", func(t *testing.T) {
		env := newCachedBillingEnv(t, 500, 900)
		env.upstream.createBody = cachedBillingCreateBody(time.Now().Add(24 * time.Hour))
		env.applyRepo.failNext = 1 // 首次失败、立即同步重试成功

		rec := env.create()
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		require.Zero(t, env.upstream.methodCalls(http.MethodDelete))
		require.Len(t, env.repo.records, 1)
		reqIDs := env.applyRepo.snapshotRequestIDs()
		require.Len(t, reqIDs, 2)
		require.Equal(t, reqIDs[0], reqIDs[1])
		logs := env.usage.all()
		require.Len(t, logs, 1, "首次失败不写 $0 占位行，同步重试后仅 1 条有效账单")
		require.InDelta(t, cachedBillingTokens*cachedBillingInputPrice+cachedBillingTokens*cachedBillingStoragePrice*24, logs[0].ActualCost, 1e-9)
	})

	t.Run("save failure inside billing tx rolls back full charge atomically without billing storage", func(t *testing.T) {
		// 首次 TxHook(SaveInTx) 失败会回滚首次扣费，二次同步重试成功时仅扣费 1 次、落库 1 条绑定。
		env := newCachedBillingEnv(t, 500, 900)
		env.upstream.createBody = cachedBillingCreateBody(time.Now().Add(24 * time.Hour))
		env.repo.failCreate = 1

		rec := env.create()
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		require.Zero(t, env.upstream.methodCalls(http.MethodDelete))
		require.Len(t, env.repo.records, 1)
		require.Len(t, env.applyRepo.snapshotAppliedCosts(), 1, "首次 SaveInTx 失败回滚，重试成功最终仅扣费 1 次")

		// 两次 SaveInTx 均失败：整笔全额事务原子回滚，净扣费严格为 0（绝不扣未交付的存储费），上游清理并返回 503。
		env2 := newCachedBillingEnv(t, 500, 900)
		env2.upstream.createBody = cachedBillingCreateBody(time.Now().Add(24 * time.Hour))
		env2.repo.failCreate = 2

		rec2 := env2.create()
		require.Equal(t, http.StatusServiceUnavailable, rec2.Code, rec2.Body.String())
		require.Equal(t, 1, env2.upstream.methodCalls(http.MethodDelete))
		require.Empty(t, env2.repo.records)
		require.Empty(t, env2.applyRepo.snapshotAppliedCosts(), "P1-R5-03: Save 永久失败时全额扣费必须原子回滚，净扣费严格为 0")
		require.Empty(t, env2.usage.all(), "回滚后不得写入全额存储费账单")

		// 若配置异步工作池，回滚后（原全额未入 dedup）仅按 gcache:create-input: 补偿输入费，绝不收存储费。
		env3 := newCachedBillingEnv(t, 500, 900)
		pool := service.NewUsageRecordWorkerPoolWithOptions(service.UsageRecordWorkerPoolOptions{
			WorkerCount:    2,
			QueueSize:      16,
			TaskTimeout:    2 * time.Second,
			OverflowPolicy: config.UsageRecordOverflowPolicySync,
		})
		t.Cleanup(pool.Stop)
		env3.h.usageRecordWorkerPool = pool
		env3.upstream.createBody = cachedBillingCreateBody(time.Now().Add(24 * time.Hour))
		env3.repo.failCreate = 2

		rec3 := env3.create()
		require.Equal(t, http.StatusServiceUnavailable, rec3.Code, rec3.Body.String())
		totals3 := env3.waitForUsage(t, 1)
		require.Len(t, totals3, 1)
		require.InDelta(t, cachedBillingTokens*cachedBillingInputPrice, totals3[0], 1e-9, "Save 失败回滚后只补偿输入费，绝不收未交付存储费")
		require.Empty(t, env3.repo.records)
	})
}

// P0-01 并发可见性：在同步落账阻塞期间并发发起 GET / LIST / Resolve，未付费绑定绝对不可见；
// 落账成功后才可见；落账失败后始终不可见。
func TestGeminiCachedContentsCreate_BindingInvisibleUntilBillingSucceeds(t *testing.T) {
	withFastCachedContentRetryBackoffs(t, time.Millisecond, 5*time.Millisecond, time.Millisecond)

	for _, tc := range []struct {
		name        string
		failBilling bool
	}{
		{name: "invisible while billing blocked then visible after billing succeeds", failBilling: false},
		{name: "invisible while billing blocked and stays invisible after billing fails", failBilling: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newCachedBillingEnv(t, 500, 900)
			env.upstream.createBody = cachedBillingCreateBody(time.Now().Add(24 * time.Hour))
			if tc.failBilling {
				env.applyRepo.failNext = 2
			}
			entered := make(chan string, 1)
			release := make(chan struct{})
			var once sync.Once
			env.applyRepo.onApply = func(cmd *service.UsageBillingCommand) {
				once.Do(func() {
					entered <- strings.TrimPrefix(cmd.RequestID, "gcache:create:")
					<-release
				})
			}

			done := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				done <- env.create()
			}()

			publicID := <-entered
			require.Len(t, publicID, 40)

			// 同步落账阻塞期间，并发 GET / LIST / Resolve 绝对不可见未付费缓存。
			getRec := env.serve(http.MethodGet, "/v1beta/cachedContents/"+publicID, "",
				gin.Params{{Key: "cacheID", Value: publicID}}, env.h.GeminiCachedContentsGet)
			require.Equal(t, http.StatusNotFound, getRec.Code, "落账未完成前 GET 必须返回 404")

			listRec := env.serve(http.MethodGet, "/v1beta/cachedContents", "", nil, env.h.GeminiCachedContentsList)
			require.Equal(t, http.StatusOK, listRec.Code)
			require.NotContains(t, listRec.Body.String(), publicID, "落账未完成前 LIST 必须为空/不包含该缓存")

			_, resolveErr := env.h.geminiCachedContentService.Resolve(context.Background(), env.apiKey.ID, env.apiKey.GroupID, publicID)
			require.ErrorIs(t, resolveErr, service.ErrGeminiCachedContentNotFound, "落账未完成前 Resolve 必须返回 NotFound")

			close(release)
			createRec := <-done

			if tc.failBilling {
				require.Equal(t, http.StatusServiceUnavailable, createRec.Code, createRec.Body.String())
				getAfter := env.serve(http.MethodGet, "/v1beta/cachedContents/"+publicID, "",
					gin.Params{{Key: "cacheID", Value: publicID}}, env.h.GeminiCachedContentsGet)
				require.Equal(t, http.StatusNotFound, getAfter.Code)
				listAfter := env.serve(http.MethodGet, "/v1beta/cachedContents", "", nil, env.h.GeminiCachedContentsList)
				require.NotContains(t, listAfter.Body.String(), publicID)
				_, resolveAfter := env.h.geminiCachedContentService.Resolve(context.Background(), env.apiKey.ID, env.apiKey.GroupID, publicID)
				require.ErrorIs(t, resolveAfter, service.ErrGeminiCachedContentNotFound)
			} else {
				require.Equal(t, http.StatusOK, createRec.Code, createRec.Body.String())
				getAfter := env.serve(http.MethodGet, "/v1beta/cachedContents/"+publicID, "",
					gin.Params{{Key: "cacheID", Value: publicID}}, env.h.GeminiCachedContentsGet)
				require.Equal(t, http.StatusOK, getAfter.Code, getAfter.Body.String())
				listAfter := env.serve(http.MethodGet, "/v1beta/cachedContents", "", nil, env.h.GeminiCachedContentsList)
				require.Contains(t, listAfter.Body.String(), publicID)
				resolved, resolveAfter := env.h.geminiCachedContentService.Resolve(context.Background(), env.apiKey.ID, env.apiKey.GroupID, publicID)
				require.NoError(t, resolveAfter)
				require.Equal(t, publicID, resolved.PublicID)
			}
		})
	}
}

// P1-01 指纹安全与防双扣输入费补偿：
//   - 验证 stub 真实复现 usage_billing_repo 指纹冲突（同 request_id 不同金额返回 ErrUsageBillingRequestConflict）；
//   - 原全额失败未入账 → 异步查重确认未落账后，用独立 gcache:create-input:<publicID> 补扣输入费，零指纹冲突；
//   - 原全额结果未知但实际已提交 → 异步查重命中已落账，跳过输入费补偿，零双扣、零指纹冲突。
func TestGeminiCachedContentsCreate_NormalBillingFailureInputCompensationFingerprintSafe(t *testing.T) {
	withFastCachedContentRetryBackoffs(t, time.Millisecond, 5*time.Millisecond, time.Millisecond)

	t.Run("stub enforces real fingerprint conflict on mismatched amount for same request_id", func(t *testing.T) {
		repo := &cachedBillingRetryApplyRepo{}
		_, err := repo.Apply(context.Background(), &service.UsageBillingCommand{
			RequestID: "gcache:create:same", APIKeyID: 7, UserID: 3, BalanceCost: 100.0,
		})
		require.NoError(t, err)
		_, err = repo.Apply(context.Background(), &service.UsageBillingCommand{
			RequestID: "gcache:create:same", APIKeyID: 7, UserID: 3, BalanceCost: 1.25,
		})
		require.ErrorIs(t, err, service.ErrUsageBillingRequestConflict)
	})

	t.Run("unbilled full failure compensates input-only via distinct deterministic request_id without fingerprint conflict", func(t *testing.T) {
		env := newCachedBillingEnv(t, 500, 900)
		resCache := &cachedBillingReservationCache{balance: 500}
		enableCachedBillingReservations(t, env, resCache)
		pool := service.NewUsageRecordWorkerPoolWithOptions(service.UsageRecordWorkerPoolOptions{
			WorkerCount:    2,
			QueueSize:      16,
			TaskTimeout:    2 * time.Second,
			OverflowPolicy: config.UsageRecordOverflowPolicySync,
		})
		t.Cleanup(pool.Stop)
		env.h.usageRecordWorkerPool = pool
		env.upstream.createBody = cachedBillingCreateBody(time.Now().Add(24 * time.Hour))
		env.applyRepo.failNext = 2 // 原全额两次同步尝试均真正失败、未入 usage_billing_dedup

		rec := env.create()
		require.Equal(t, http.StatusServiceUnavailable, rec.Code, rec.Body.String())
		require.Empty(t, env.repo.records)
		require.Equal(t, 1, env.upstream.methodCalls(http.MethodDelete))

		totals := env.waitForUsage(t, 1)
		require.Len(t, totals, 1)
		require.InDelta(t, cachedBillingTokens*cachedBillingInputPrice, totals[0], 1e-9, "仅补扣已发生的输入 token 费")

		reqIDs := env.applyRepo.snapshotRequestIDs()
		require.Len(t, reqIDs, 3)
		require.True(t, strings.HasPrefix(reqIDs[0], "gcache:create:"))
		require.Equal(t, reqIDs[0], reqIDs[1])
		publicID := strings.TrimPrefix(reqIDs[0], "gcache:create:")
		require.Equal(t, "gcache:create-input:"+publicID, reqIDs[2], "输入费补偿须使用独立确定性 request_id 避免指纹冲突")
		require.LessOrEqual(t, len(reqIDs[2]), 64)
		require.Zero(t, env.applyRepo.conflictCount(), "绝不触发金额指纹冲突")

		require.Eventually(t, func() bool {
			resCache.mu.Lock()
			defer resCache.mu.Unlock()
			return len(resCache.reserved[fmt.Sprintf("user:%d", env.apiKey.UserID)]) == 0
		}, time.Second, 10*time.Millisecond)
	})

	t.Run("ambiguous full timeout that actually committed skips input compensation without double charge", func(t *testing.T) {
		env := newCachedBillingEnv(t, 500, 900)
		resCache := &cachedBillingReservationCache{balance: 500}
		enableCachedBillingReservations(t, env, resCache)
		pool := service.NewUsageRecordWorkerPoolWithOptions(service.UsageRecordWorkerPoolOptions{
			WorkerCount:    2,
			QueueSize:      16,
			TaskTimeout:    2 * time.Second,
			OverflowPolicy: config.UsageRecordOverflowPolicySync,
		})
		t.Cleanup(pool.Stop)
		env.h.usageRecordWorkerPool = pool
		env.upstream.createBody = cachedBillingCreateBody(time.Now().Add(24 * time.Hour))
		// 首次 Apply 实际已写入 usage_billing_dedup 并扣费但返回超时错误；二次同步重试因连接故障也报错。
		env.applyRepo.failAfterCommitNext = 1
		env.applyRepo.failNext = 1

		rec := env.create()
		require.Equal(t, http.StatusServiceUnavailable, rec.Code, rec.Body.String())

		// 等待异步补偿任务完成查重（HasApplied 被调用、残留本地绑定软删且在途预占释放）。
		require.Eventually(t, func() bool {
			return env.applyRepo.hasAppliedCallCount() >= 1
		}, time.Second, 10*time.Millisecond, "异步补偿任务必须先只读查重原全额 request_id")
		require.Eventually(t, func() bool {
			resCache.mu.Lock()
			defer resCache.mu.Unlock()
			return len(resCache.reserved[fmt.Sprintf("user:%d", env.apiKey.UserID)]) == 0
		}, time.Second, 10*time.Millisecond)

		reqIDs := env.applyRepo.snapshotRequestIDs()
		require.Len(t, reqIDs, 2, "原全额已落账时不得再发起 gcache:create-input 补扣")
		for _, id := range reqIDs {
			require.False(t, strings.HasPrefix(id, "gcache:create-input:"), id)
		}
		require.Len(t, env.applyRepo.snapshotAppliedCosts(), 1, "只存在首次实际提交的那 1 笔扣费，绝不双扣")
		require.Zero(t, env.applyRepo.conflictCount(), "绝不触发金额指纹冲突")

		publicID := strings.TrimPrefix(reqIDs[0], "gcache:create:")
		getAfter := env.serve(http.MethodGet, "/v1beta/cachedContents/"+publicID, "",
			gin.Params{{Key: "cacheID", Value: publicID}}, env.h.GeminiCachedContentsGet)
		require.Equal(t, http.StatusNotFound, getAfter.Code, "超时已提交但客户端收到 503 且上游已清理时，本地残留绑定也应被软删")
	})

	t.Run("P1-R5-01 TOCTOU: delayed full commit blocks compensation via tx mutex and skips double charge", func(t *testing.T) {
		env := newCachedBillingEnv(t, 500, 900)
		publicID := "1234567890123456789012345678901234567890"
		fullReqID := service.GeminiCachedContentCreateUsageRequestID(publicID)
		inputReqID := service.GeminiCachedContentCreateInputUsageRequestID(publicID)
		pricingAt := time.Now()
		account := env.accounts[900]

		fullEntered := make(chan struct{})
		releaseFull := make(chan struct{})
		env.applyRepo.beforeCommit = func(cmd *service.UsageBillingCommand) error {
			if cmd.RequestID == fullReqID {
				close(fullEntered)
				<-releaseFull
			}
			return nil
		}

		// Goroutine 1: 原全额事务持 MutexKey 锁但在提交前阻塞（此时 HasApplied 仍返回 false）。
		fullDone := make(chan error, 1)
		go func() {
			fullDone <- env.h.gatewayService.RecordUsage(context.Background(), &service.RecordUsageInput{
				Result: &service.ForwardResult{
					RequestID: fullReqID, Model: "gemini-2.5-pro",
					Usage:                  service.ClaudeUsage{InputTokens: cachedBillingTokens},
					CacheStorageTokenHours: cachedBillingTokens * 24,
				},
				APIKey: env.apiKey, User: env.apiKey.User, Account: account, PricingAt: pricingAt,
				BillingMutexKey: fullReqID,
			})
		}()

		<-fullEntered
		appliedBeforeCommit, err := env.h.gatewayService.HasAppliedUsageBilling(context.Background(), fullReqID, env.apiKey.ID)
		require.NoError(t, err)
		require.False(t, appliedBeforeCommit, "模拟 TOCTOU 窗口：原全额事务尚未提交，HasApplied 返回 false")

		// Goroutine 2: 在 HasApplied==false 的 TOCTOU 窗口内发起输入费补偿，须在事务互斥锁上等待原事务提交并跳过扣费。
		var skipped bool
		compDone := make(chan error, 1)
		go func() {
			compDone <- env.h.gatewayService.RecordUsage(context.Background(), &service.RecordUsageInput{
				Result: &service.ForwardResult{
					RequestID: inputReqID, Model: "gemini-2.5-pro",
					Usage: service.ClaudeUsage{InputTokens: cachedBillingTokens},
				},
				APIKey: env.apiKey, User: env.apiKey.User, Account: account, PricingAt: pricingAt,
				BillingMutexKey:               fullReqID,
				BillingSkipIfAppliedRequestID: fullReqID,
				BillingSkippedByPrerequisite:  &skipped,
			})
		}()

		// 确认补偿在原全额事务提交前被事务锁阻塞，未提前落账。
		select {
		case err := <-compDone:
			t.Fatalf("input compensation must wait for delayed full tx mutex, got early return: %v", err)
		case <-time.After(40 * time.Millisecond):
		}

		// 放行原全额事务提交。
		close(releaseFull)
		require.NoError(t, <-fullDone)
		require.NoError(t, <-compDone)
		require.True(t, skipped, "持锁后同事务查重必须观测到原全额已提交并原子跳过输入费补扣")
		require.Len(t, env.applyRepo.snapshotAppliedCosts(), 1, "绝不双扣：仅原全额扣费 1 次")
		require.Len(t, env.usage.all(), 1, "被跳过的输入费补偿不得写入额外 usage_logs 行")
		require.Equal(t, fullReqID, env.usage.all()[0].RequestID)
	})

	t.Run("P1-R5-01 TOCTOU: delayed full rollback unblocks compensation which charges input fee once", func(t *testing.T) {
		env := newCachedBillingEnv(t, 500, 900)
		publicID := "abcdefabcdefabcdefabcdefabcdefabcdefabcd"
		fullReqID := service.GeminiCachedContentCreateUsageRequestID(publicID)
		inputReqID := service.GeminiCachedContentCreateInputUsageRequestID(publicID)
		pricingAt := time.Now()
		account := env.accounts[900]

		fullEntered := make(chan struct{})
		releaseFull := make(chan struct{})
		env.applyRepo.beforeCommit = func(cmd *service.UsageBillingCommand) error {
			if cmd.RequestID == fullReqID {
				close(fullEntered)
				<-releaseFull
				return errors.New("simulated full tx rollback")
			}
			return nil
		}

		fullDone := make(chan error, 1)
		go func() {
			fullDone <- env.h.gatewayService.RecordUsage(context.Background(), &service.RecordUsageInput{
				Result: &service.ForwardResult{
					RequestID: fullReqID, Model: "gemini-2.5-pro",
					Usage:                  service.ClaudeUsage{InputTokens: cachedBillingTokens},
					CacheStorageTokenHours: cachedBillingTokens * 24,
				},
				APIKey: env.apiKey, User: env.apiKey.User, Account: account, PricingAt: pricingAt,
				BillingMutexKey: fullReqID,
			})
		}()

		<-fullEntered
		var skipped bool
		compDone := make(chan error, 1)
		go func() {
			compDone <- env.h.gatewayService.RecordUsage(context.Background(), &service.RecordUsageInput{
				Result: &service.ForwardResult{
					RequestID: inputReqID, Model: "gemini-2.5-pro",
					Usage: service.ClaudeUsage{InputTokens: cachedBillingTokens},
				},
				APIKey: env.apiKey, User: env.apiKey.User, Account: account, PricingAt: pricingAt,
				BillingMutexKey:               fullReqID,
				BillingSkipIfAppliedRequestID: fullReqID,
				BillingSkippedByPrerequisite:  &skipped,
			})
		}()

		select {
		case err := <-compDone:
			t.Fatalf("input compensation must wait for full tx lock, got early return: %v", err)
		case <-time.After(40 * time.Millisecond):
		}

		close(releaseFull)
		require.Error(t, <-fullDone)
		require.NoError(t, <-compDone)
		require.False(t, skipped, "原全额最终回滚时，补偿必须正确执行输入费扣费")
		costs := env.applyRepo.snapshotAppliedCosts()
		require.Len(t, costs, 1)
		require.InDelta(t, cachedBillingTokens*cachedBillingInputPrice, costs[0], 1e-9)
		logs := env.usage.all()
		require.Len(t, logs, 1)
		require.Equal(t, inputReqID, logs[0].RequestID)
	})
}

// P1-02 上游 DELETE 失败有界同步重试（404 视为清理成功）与异步补偿（直至成功/404 或超过 expireTime）。
func TestGeminiCachedContentsCreate_UpstreamCleanupRetryAndAsyncCompensation(t *testing.T) {
	t.Run("sync retry treats HTTP 404 as cleanup success and stops immediately", func(t *testing.T) {
		withFastCachedContentRetryBackoffs(t, time.Millisecond, 5*time.Millisecond, time.Millisecond)
		env := newCachedBillingEnv(t, 500, 900)
		env.upstream.createBody = cachedBillingCreateBody(time.Now().Add(24 * time.Hour))
		env.upstream.deleteResponses = []cachedBillingUpstreamFailure{
			{status: http.StatusInternalServerError, body: `{"error":{"code":500,"message":"temporary error"}}`},
			{status: http.StatusNotFound, body: `{"error":{"code":404,"message":"not found"}}`},
		}
		env.applyRepo.failNext = 2

		rec := env.create()
		require.Equal(t, http.StatusServiceUnavailable, rec.Code)
		require.Equal(t, 2, env.upstream.methodCalls(http.MethodDelete), "第 2 次返回 404 视为清理成功并立即停止重试")
	})

	t.Run("sync retries exhausted triggers async worker cleanup until 404 on normal and top-up paths", func(t *testing.T) {
		withFastCachedContentRetryBackoffs(t, time.Millisecond, 5*time.Millisecond, time.Millisecond)
		for _, tc := range []struct {
			name    string
			balance float64
		}{
			{name: "normal billing failure path", balance: 500},
			{name: "top-up reserve failure path", balance: 1},
		} {
			t.Run(tc.name, func(t *testing.T) {
				env := newCachedBillingEnv(t, tc.balance, 900)
				pool := service.NewUsageRecordWorkerPoolWithOptions(service.UsageRecordWorkerPoolOptions{
					WorkerCount:    2,
					QueueSize:      16,
					TaskTimeout:    2 * time.Second,
					OverflowPolicy: config.UsageRecordOverflowPolicySync,
				})
				t.Cleanup(pool.Stop)
				env.h.usageRecordWorkerPool = pool
				env.upstream.createBody = cachedBillingCreateBody(time.Now().Add(24 * time.Hour))
				env.upstream.deleteResponses = []cachedBillingUpstreamFailure{
					{status: http.StatusInternalServerError, body: `{}`},
					{status: http.StatusInternalServerError, body: `{}`},
					{status: http.StatusInternalServerError, body: `{}`},
					{status: http.StatusNotFound, body: `{"error":{"code":404,"message":"gone"}}`},
				}
				env.applyRepo.failNext = 2

				rec := env.create()
				require.Equal(t, http.StatusServiceUnavailable, rec.Code)
				require.Eventually(t, func() bool {
					return env.upstream.methodCalls(http.MethodDelete) == 4
				}, time.Second, 10*time.Millisecond, "同步 3 次失败后须由异步任务继续重试并在 404 时成功结束")
			})
		}
	})

	t.Run("async cleanup stops once expireTime has passed", func(t *testing.T) {
		withFastCachedContentRetryBackoffs(t, time.Millisecond, 80*time.Millisecond, time.Millisecond)
		env := newCachedBillingEnv(t, 500, 900)
		pool := service.NewUsageRecordWorkerPoolWithOptions(service.UsageRecordWorkerPoolOptions{
			WorkerCount:    2,
			QueueSize:      16,
			TaskTimeout:    2 * time.Second,
			OverflowPolicy: config.UsageRecordOverflowPolicySync,
		})
		t.Cleanup(pool.Stop)
		env.h.usageRecordWorkerPool = pool
		// 缓存将在 35ms 后过期：同步 3 次尝试（总退避 3ms）在过期前执行完毕，异步首次退避（80ms）后已过期应直接停止。
		env.upstream.createBody = cachedBillingCreateBody(time.Now().Add(35 * time.Millisecond))
		env.upstream.failures = map[string]cachedBillingUpstreamFailure{
			http.MethodDelete: {status: http.StatusInternalServerError, body: `{}`},
		}
		env.applyRepo.failNext = 2

		rec := env.create()
		require.Equal(t, http.StatusServiceUnavailable, rec.Code)
		require.Equal(t, geminiCachedContentCleanupSyncMaxAttempts, env.upstream.methodCalls(http.MethodDelete))

		time.Sleep(150 * time.Millisecond)
		require.Equal(t, geminiCachedContentCleanupSyncMaxAttempts, env.upstream.methodCalls(http.MethodDelete),
			"超过 expireTime 后异步清理任务应直接结束，不再继续调用上游 DELETE")
	})

	t.Run("uses unclamped upstream expireTime rather than shorter clamped local expireTime", func(t *testing.T) {
		// 本地请求 ttl=1s 导致本地裁剪 expireTime 在 1s 后即到期，但上游返回 expireTime 为 2 小时后；
		// 异步退避 1.1s 超过本地裁剪 expireTime 后仍未超过上游原始 expireTime，必须继续执行上游 DELETE。
		withFastCachedContentRetryBackoffs(t, time.Millisecond, 1100*time.Millisecond, time.Millisecond)
		env := newCachedBillingEnv(t, 500, 900)
		pool := service.NewUsageRecordWorkerPoolWithOptions(service.UsageRecordWorkerPoolOptions{
			WorkerCount:    2,
			QueueSize:      16,
			TaskTimeout:    4 * time.Second,
			OverflowPolicy: config.UsageRecordOverflowPolicySync,
		})
		t.Cleanup(pool.Stop)
		env.h.usageRecordWorkerPool = pool
		env.upstream.createBody = cachedBillingCreateBody(time.Now().Add(2 * time.Hour))
		env.upstream.deleteResponses = []cachedBillingUpstreamFailure{
			{status: http.StatusInternalServerError, body: `{}`},
			{status: http.StatusInternalServerError, body: `{}`},
			{status: http.StatusInternalServerError, body: `{}`},
			{status: http.StatusOK, body: `{}`},
		}
		env.applyRepo.failNext = 2

		rec := env.serve(http.MethodPost, "/v1beta/cachedContents",
			`{"model":"models/gemini-2.5-pro","ttl":"1s","contents":[{"role":"user","parts":[{"text":"doc"}]}]}`,
			nil, env.h.GeminiCachedContentsCreate)
		require.Equal(t, http.StatusServiceUnavailable, rec.Code)
		require.Eventually(t, func() bool {
			return env.upstream.methodCalls(http.MethodDelete) == 4
		}, 3*time.Second, 20*time.Millisecond, "必须按上游原始 expireTime 判定，不能因本地裁剪 expireTime 已过而误跳过清理")
	})
}

// inflight 预占生命周期：异步补偿任务阻塞期间预占持续被持有，任务完成后释放；
// 当工作池返回 Dropped 时立即 abandon() 释放预占，绝不泄漏。
func TestGeminiCachedContentsCreate_AsyncCompensationInflightReservationLifecycle(t *testing.T) {
	withFastCachedContentRetryBackoffs(t, time.Millisecond, 5*time.Millisecond, time.Millisecond)

	t.Run("reservation stays held while async compensation is blocked and releases on finish", func(t *testing.T) {
		env := newCachedBillingEnv(t, 500, 900)
		resCache := &cachedBillingReservationCache{balance: 500}
		enableCachedBillingReservations(t, env, resCache)
		pool := service.NewUsageRecordWorkerPoolWithOptions(service.UsageRecordWorkerPoolOptions{
			WorkerCount:    2,
			QueueSize:      16,
			TaskTimeout:    2 * time.Second,
			OverflowPolicy: config.UsageRecordOverflowPolicySync,
		})
		t.Cleanup(pool.Stop)
		env.h.usageRecordWorkerPool = pool
		env.upstream.createBody = cachedBillingCreateBody(time.Now().Add(24 * time.Hour))
		env.applyRepo.failNext = 2

		compEntered := make(chan struct{}, 1)
		compRelease := make(chan struct{})
		env.applyRepo.onApply = func(cmd *service.UsageBillingCommand) {
			if strings.HasPrefix(cmd.RequestID, "gcache:create-input:") {
				compEntered <- struct{}{}
				<-compRelease
			}
		}

		rec := env.create()
		require.Equal(t, http.StatusServiceUnavailable, rec.Code)

		// Handler 已返回并执行了 defer reservationDones，但异步补偿任务仍在阻塞中，预占必须继续被持有。
		<-compEntered
		resCache.mu.Lock()
		heldWhileBlocked := len(resCache.reserved[fmt.Sprintf("user:%d", env.apiKey.UserID)])
		resCache.mu.Unlock()
		require.Positive(t, heldWhileBlocked, "异步补偿任务阻塞期间 inflight 预占必须持续被持有")

		close(compRelease)
		require.Eventually(t, func() bool {
			resCache.mu.Lock()
			defer resCache.mu.Unlock()
			return len(resCache.reserved[fmt.Sprintf("user:%d", env.apiKey.UserID)]) == 0
		}, time.Second, 10*time.Millisecond, "异步补偿完成后预占应全部释放")
	})

	t.Run("dropped async compensation immediately abandons and releases reservation", func(t *testing.T) {
		env := newCachedBillingEnv(t, 500, 900)
		resCache := &cachedBillingReservationCache{balance: 500}
		enableCachedBillingReservations(t, env, resCache)
		// 1 worker + 1 queue slot + drop 策略：先占满 worker 与队列，保证补偿任务确定收到 UsageRecordSubmitModeDropped。
		pool := service.NewUsageRecordWorkerPoolWithOptions(service.UsageRecordWorkerPoolOptions{
			WorkerCount:    1,
			QueueSize:      1,
			TaskTimeout:    2 * time.Second,
			OverflowPolicy: config.UsageRecordOverflowPolicyDrop,
		})
		unblockPool := make(chan struct{})
		workerBusy := make(chan struct{})
		t.Cleanup(func() {
			close(unblockPool)
			pool.Stop()
		})
		require.Equal(t, service.UsageRecordSubmitModeEnqueued, pool.Submit(func(context.Context) {
			close(workerBusy)
			<-unblockPool
		}))
		<-workerBusy
		require.Equal(t, service.UsageRecordSubmitModeEnqueued, pool.Submit(func(context.Context) {
			<-unblockPool
		}))

		env.h.usageRecordWorkerPool = pool
		env.upstream.createBody = cachedBillingCreateBody(time.Now().Add(24 * time.Hour))
		env.applyRepo.failNext = 2

		rec := env.create()
		require.Equal(t, http.StatusServiceUnavailable, rec.Code)
		require.Equal(t, uint64(1), pool.Stats().DroppedQueueFull, "补偿任务应被满队列丢弃")

		resCache.mu.Lock()
		remaining := len(resCache.reserved[fmt.Sprintf("user:%d", env.apiKey.UserID)])
		resCache.mu.Unlock()
		require.Zero(t, remaining, "补偿任务被 Dropped 时必须立即 abandon() 并释放全部 inflight 预占")
	})
}

// Create 补差失败且输入费同步落账也失败时：绝不吞错掩盖在额度错误后面；
// 清理上游缓存、返回 503、记录确定性 request_id，且在配置工作池时异步补偿落账并延续/释放预留。
func TestGeminiCachedContentsCreate_TopUpFailureInputBillingErrorSurfaces503AndCompensates(t *testing.T) {
	withFastCachedContentRetryBackoffs(t, time.Millisecond, 5*time.Millisecond, time.Millisecond)

	t.Run("without worker pool returns 503 and does not swallow billing error", func(t *testing.T) {
		env := newCachedBillingEnv(t, 1, 900)
		resCache := &cachedBillingReservationCache{balance: 1}
		enableCachedBillingReservations(t, env, resCache)
		env.upstream.createBody = cachedBillingCreateBody(time.Now().Add(24 * time.Hour))
		env.applyRepo.failNext = 2 // 首次 + 立即同步重试均失败

		rec := env.create()
		require.Equal(t, http.StatusServiceUnavailable, rec.Code, rec.Body.String())
		require.NotContains(t, rec.Body.String(), "cachedContents/")
		require.Equal(t, 1, env.upstream.methodCalls(http.MethodDelete), "补差失败必须删除上游缓存")
		require.Empty(t, env.repo.records, "不登记本地绑定")
		require.Empty(t, env.usage.all(), "输入费落账失败时不写 $0 占位行")
		reqIDs := env.applyRepo.snapshotRequestIDs()
		require.Len(t, reqIDs, 2)
		require.Equal(t, reqIDs[0], reqIDs[1])
		require.True(t, strings.HasPrefix(reqIDs[0], "gcache:create:"))
		require.LessOrEqual(t, len(reqIDs[0]), 64)

		resCache.mu.Lock()
		remaining := len(resCache.reserved[fmt.Sprintf("user:%d", env.apiKey.UserID)])
		resCache.mu.Unlock()
		require.Zero(t, remaining, "无补偿池时预占立即释放")
	})

	t.Run("with worker pool returns 503 and asynchronously settles deterministic input-only charge", func(t *testing.T) {
		env := newCachedBillingEnv(t, 1, 900)
		resCache := &cachedBillingReservationCache{balance: 1}
		enableCachedBillingReservations(t, env, resCache)
		pool := service.NewUsageRecordWorkerPoolWithOptions(service.UsageRecordWorkerPoolOptions{
			WorkerCount:    2,
			QueueSize:      16,
			TaskTimeout:    2 * time.Second,
			OverflowPolicy: config.UsageRecordOverflowPolicySync,
		})
		t.Cleanup(pool.Stop)
		env.h.usageRecordWorkerPool = pool
		env.upstream.createBody = cachedBillingCreateBody(time.Now().Add(24 * time.Hour))
		env.applyRepo.failNext = 2 // 前两次同步尝试失败，第三次异步补偿成功

		rec := env.create()
		require.Equal(t, http.StatusServiceUnavailable, rec.Code, rec.Body.String())
		require.Equal(t, 1, env.upstream.methodCalls(http.MethodDelete))
		require.Empty(t, env.repo.records)

		totals := env.waitForUsage(t, 1)
		require.Len(t, totals, 1)
		require.InDelta(t, cachedBillingTokens*cachedBillingInputPrice, totals[0], 1e-9, "异步补偿按同一确定性 request_id 补齐输入费")
		reqIDs := env.applyRepo.snapshotRequestIDs()
		require.Len(t, reqIDs, 3)
		require.Equal(t, reqIDs[0], reqIDs[1])
		require.Equal(t, reqIDs[0], reqIDs[2], "异步补偿必须复用完全相同的确定性 request_id 保持幂等")
		require.Zero(t, env.applyRepo.conflictCount())

		require.Eventually(t, func() bool {
			resCache.mu.Lock()
			defer resCache.mu.Unlock()
			return len(resCache.reserved[fmt.Sprintf("user:%d", env.apiKey.UserID)]) == 0
		}, time.Second, 10*time.Millisecond, "异步补偿完成后在途预占自动释放")
	})
}

func TestGeminiCachedContentsCreate_UnusableUpstreamResponseCleansUpWithoutRetry(t *testing.T) {
	env := newCachedBillingEnv(t, 500, 900, 901)
	env.upstream.createBody = `{"name":"cachedContents/up1","expireTime":"2099-01-01T00:00:00Z"}`

	rec := env.create()
	require.Equal(t, http.StatusBadGateway, rec.Code)
	require.Equal(t, 1, env.upstream.methodCalls(http.MethodPost), "不换号重建")
	require.Equal(t, 1, env.upstream.methodCalls(http.MethodDelete), "删除已创建的上游缓存")
	require.Empty(t, env.repo.records)
	require.Empty(t, env.usage.totals())
}

func (e *cachedBillingEnv) patchTTL(id, ttl string) *httptest.ResponseRecorder {
	return e.serve(http.MethodPatch, "/v1beta/cachedContents/"+id+"?updateMask=ttl", fmt.Sprintf(`{"ttl":%q}`, ttl),
		gin.Params{{Key: "cacheID", Value: id}}, e.h.GeminiCachedContentsPatch)
}

// requireTTLNear 断言发往上游的 ttl（"Ns"）与 want 相差不超过 5 秒。
func requireTTLNear(t *testing.T, ttl string, want time.Duration) {
	t.Helper()
	seconds, err := strconv.ParseInt(strings.TrimSuffix(ttl, "s"), 10, 64)
	require.NoError(t, err, ttl)
	require.InDelta(t, want.Seconds(), float64(seconds), 5, ttl)
}

// 同一缓存的修改串行执行：第一个 PATCH 的上游调用返回前，第二个 PATCH 直接得到 409 且不调用上游，
// 本地到期时间与上游最后生效的修改一致，只按第一个 PATCH 实际推进的时长收费。
func TestGeminiCachedContentsPatch_ConcurrentUpdateConflictsAndKeepsUpstreamInSync(t *testing.T) {
	env := newCachedBillingEnv(t, 1000, 900)
	env.seed(time.Now().Add(time.Hour))
	env.upstream.beforePost = func(n int) {
		if n == 1 {
			rec := env.patchTTL("abc", "86400s")
			require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
			require.Contains(t, rec.Body.String(), `"ABORTED"`)
		}
	}

	rec := env.patchTTL("abc", "7200s")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, 1, env.upstream.methodCalls(http.MethodPatch), "冲突的修改不调用上游")
	require.WithinDuration(t, time.Now().Add(2*time.Hour), env.repo.records["abc"].ExpireTime, 5*time.Second, "本地到期时间与上游一致")
	require.False(t, env.repo.pendingMutation(100))
	totals := env.waitForUsage(t, 1)
	require.Len(t, totals, 1)
	require.InDelta(t, cachedBillingTokens*cachedBillingStoragePrice, totals[0], cachedBillingTokens*cachedBillingStoragePrice*time.Minute.Hours(), "只收推进的 1 小时")
}

// P0-03: 上游 PATCH 成功后先同步计费落账，计费失败时绝不提交本地 expiry 且保留修改意图（不写 0 金额占位日志）；
// 租约内的并发修改返回 409，租约过期后后台恢复把上游有效期回滚到修改前的到期时间并清除意图。
func TestGeminiCachedContentsPatch_BillingFailureKeepsMutationAndRollsBackWithoutCharge(t *testing.T) {
	env := newCachedBillingEnv(t, 1000, 900)
	baseline := time.Now().Add(time.Hour)
	env.seed(baseline)
	env.applyRepo.failNext = 2 // 首次 + 立即同步重试均失败

	require.Equal(t, http.StatusInternalServerError, env.patch().Code)
	require.Equal(t, 1, env.upstream.methodCalls(http.MethodPatch))
	require.True(t, env.repo.pendingMutation(100), "计费失败不得清空 lease，必须保留修改意图待恢复")
	require.True(t, env.repo.records["abc"].ExpireTime.Equal(baseline), "计费失败不得推进本地到期时间")
	require.Empty(t, env.usage.totals(), "扣费失败绝不写入 actual_cost=0 占位日志")

	env.applyRepo.failNext = 0
	require.Equal(t, http.StatusConflict, env.patch().Code, "租约内的修改被拒绝")
	require.Equal(t, 1, env.upstream.methodCalls(http.MethodPatch))

	env.repo.expireLease(100)
	recovered, err := env.h.geminiCachedContentService.RecoverStaleMutations(context.Background())
	require.NoError(t, err)
	require.Equal(t, 1, recovered)
	require.Equal(t, 2, env.upstream.methodCalls(http.MethodPatch))
	requireTTLNear(t, env.upstream.patchTTLs[1], time.Until(baseline))
	require.False(t, env.repo.pendingMutation(100))
	require.True(t, env.repo.records["abc"].ExpireTime.Equal(baseline), "本地到期时间保持修改前的值")
	require.Empty(t, env.usage.totals())
}

// 租约过期的遗留修改意图在下一次修改前先回滚，随后的修改按修改前的到期时间计费。
func TestGeminiCachedContentsPatch_StaleMutationRolledBackBeforeNextUpdate(t *testing.T) {
	env := newCachedBillingEnv(t, 1000, 900)
	baseline := time.Now().Add(time.Hour)
	env.seed(baseline)
	env.applyRepo.failNext = 2
	require.Equal(t, http.StatusInternalServerError, env.patch().Code)
	env.applyRepo.failNext = 0
	env.repo.expireLease(100)

	rec := env.patch()
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, 3, env.upstream.methodCalls(http.MethodPatch), "失败的修改、回滚、本次修改")
	requireTTLNear(t, env.upstream.patchTTLs[1], time.Until(baseline))
	require.Equal(t, "86400s", env.upstream.patchTTLs[2])
	totals := env.waitForUsage(t, 1)
	require.Len(t, totals, 1)
	require.InDelta(t, cachedBillingTokens*cachedBillingStoragePrice*23, totals[0], 0.01)
}

// P0-04: PATCH 严格区分三类结果：
//   - 明确业务拒绝（400/422）→ 清除修改意图，不收费；
//   - 未知结果（传输层错误、5xx、2xx 但缺失或畸形 expireTime）→ 保留修改意图等待后台恢复，不推进本地 expiry，不收费。
func TestGeminiCachedContentsPatch_MutationKeptOnlyWhenUpstreamOutcomeUnknown(t *testing.T) {
	t.Run("transport error keeps mutation", func(t *testing.T) {
		env := newCachedBillingEnv(t, 1000, 900)
		baseline := time.Now().Add(time.Hour)
		env.seed(baseline)
		env.upstream.transportErrors = map[string]error{http.MethodPatch: errors.New("connection reset")}

		require.Equal(t, http.StatusBadGateway, env.patch().Code)
		require.True(t, env.repo.pendingMutation(100))
		require.True(t, env.repo.records["abc"].ExpireTime.Equal(baseline))
		require.Empty(t, env.usage.totals())
	})
	t.Run("upstream 500 keeps mutation", func(t *testing.T) {
		env := newCachedBillingEnv(t, 1000, 900)
		baseline := time.Now().Add(time.Hour)
		env.seed(baseline)
		env.upstream.failures = map[string]cachedBillingUpstreamFailure{http.MethodPatch: {status: http.StatusInternalServerError,
			body: `{"error":{"code":500,"message":"internal error","status":"INTERNAL"}}`}}

		require.Equal(t, http.StatusBadGateway, env.patch().Code)
		require.True(t, env.repo.pendingMutation(100), "5xx 上游可能已提交，必须保留恢复意图")
		require.True(t, env.repo.records["abc"].ExpireTime.Equal(baseline))
		require.Empty(t, env.usage.totals())
	})
	t.Run("2xx missing expireTime keeps mutation without charging", func(t *testing.T) {
		env := newCachedBillingEnv(t, 1000, 900)
		baseline := time.Now().Add(time.Hour)
		env.seed(baseline)
		env.upstream.patchBody = `{"name":"cachedContents/up1"}`

		require.Equal(t, http.StatusBadGateway, env.patch().Code)
		require.True(t, env.repo.pendingMutation(100), "2xx 缺失 expireTime 按未知结果保留恢复意图")
		require.True(t, env.repo.records["abc"].ExpireTime.Equal(baseline), "不得用本地时间静默推进到期时间")
		require.Empty(t, env.usage.totals(), "未知结果不得收费")
	})
	t.Run("2xx malformed expireTime keeps mutation without charging", func(t *testing.T) {
		env := newCachedBillingEnv(t, 1000, 900)
		baseline := time.Now().Add(time.Hour)
		env.seed(baseline)
		env.upstream.patchBody = `{"name":"cachedContents/up1","expireTime":"not-a-timestamp"}`

		require.Equal(t, http.StatusBadGateway, env.patch().Code)
		require.True(t, env.repo.pendingMutation(100), "2xx 畸形 expireTime 按未知结果保留恢复意图")
		require.True(t, env.repo.records["abc"].ExpireTime.Equal(baseline))
		require.Empty(t, env.usage.totals())
	})
	t.Run("upstream 400 client rejection releases mutation", func(t *testing.T) {
		env := newCachedBillingEnv(t, 1000, 900)
		env.seed(time.Now().Add(time.Hour))
		env.upstream.failures = map[string]cachedBillingUpstreamFailure{http.MethodPatch: {status: http.StatusBadRequest,
			body: `{"error":{"code":400,"message":"invalid ttl","status":"INVALID_ARGUMENT"}}`}}

		require.Equal(t, http.StatusBadRequest, env.patch().Code)
		require.False(t, env.repo.pendingMutation(100))
		require.Empty(t, env.usage.totals())
	})
}

// cachedBillingRetryApplyRepo 真实模拟生产 usage_billing_dedup 的金额指纹去重、
// pg_advisory_xact_lock 事务级互斥、同事务 SkipIfAppliedRequestID 查重、TxHook 原子提交/回滚与只读 HasApplied 能力。
type cachedBillingRetryApplyRepo struct {
	mu                  sync.Mutex
	mutexMap            map[string]*sync.Mutex
	failNext            int
	failAfterCommitNext int
	dedup               map[string]string
	requestIDs          []string
	appliedCosts        []float64
	conflicts           int
	hasAppliedCalls     int
	onApply             func(cmd *service.UsageBillingCommand)
	beforeCommit        func(cmd *service.UsageBillingCommand) error
}

var _ service.UsageBillingDedupChecker = (*cachedBillingRetryApplyRepo)(nil)

func (r *cachedBillingRetryApplyRepo) lockTxMutex(key string) func() {
	key = strings.TrimSpace(key)
	if key == "" {
		return func() {}
	}
	r.mu.Lock()
	if r.mutexMap == nil {
		r.mutexMap = map[string]*sync.Mutex{}
	}
	m, ok := r.mutexMap[key]
	if !ok {
		m = &sync.Mutex{}
		r.mutexMap[key] = m
	}
	r.mu.Unlock()
	m.Lock()
	return m.Unlock
}

func (r *cachedBillingRetryApplyRepo) Apply(ctx context.Context, cmd *service.UsageBillingCommand) (*service.UsageBillingApplyResult, error) {
	if cmd == nil {
		return &service.UsageBillingApplyResult{}, nil
	}
	cmd.Normalize()
	if cmd.RequestID == "" {
		return nil, service.ErrUsageBillingRequestIDRequired
	}

	// 1. 模拟 PostgreSQL pg_advisory_xact_lock：锁作用域覆盖整个事务直至提交或回滚。
	unlockTx := r.lockTxMutex(cmd.MutexKey)
	defer unlockTx()

	// 2. 持锁后同事务检查 SkipIfAppliedRequestID。
	r.mu.Lock()
	if skipID := strings.TrimSpace(cmd.SkipIfAppliedRequestID); skipID != "" {
		if _, already := r.dedup[fmt.Sprintf("%s#%d", skipID, cmd.APIKeyID)]; already {
			r.mu.Unlock()
			return &service.UsageBillingApplyResult{Applied: false, Duplicate: true, SkippedByPrerequisite: true}, nil
		}
	}
	hook := r.onApply
	beforeCommit := r.beforeCommit
	r.mu.Unlock()

	if hook != nil {
		hook(cmd)
	}
	if beforeCommit != nil {
		if err := beforeCommit(cmd); err != nil {
			r.mu.Lock()
			r.requestIDs = append(r.requestIDs, cmd.RequestID)
			r.mu.Unlock()
			return nil, err
		}
	}

	r.mu.Lock()
	r.requestIDs = append(r.requestIDs, cmd.RequestID)
	if r.dedup == nil {
		r.dedup = map[string]string{}
	}
	key := fmt.Sprintf("%s#%d", cmd.RequestID, cmd.APIKeyID)
	if r.failAfterCommitNext > 0 {
		r.failAfterCommitNext--
		if existing, ok := r.dedup[key]; ok {
			if strings.TrimSpace(existing) != strings.TrimSpace(cmd.RequestFingerprint) {
				r.conflicts++
				r.mu.Unlock()
				return nil, service.ErrUsageBillingRequestConflict
			}
			r.mu.Unlock()
			return nil, errors.New("simulated commit ack timeout after db write")
		}
		r.mu.Unlock()
		if cmd.TxHook != nil {
			if err := cmd.TxHook(ctx, nil); err != nil {
				return nil, err
			}
		}
		r.mu.Lock()
		r.dedup[key] = cmd.RequestFingerprint
		r.appliedCosts = append(r.appliedCosts, cmd.BalanceCost)
		r.mu.Unlock()
		return nil, errors.New("simulated commit ack timeout after db write")
	}
	if r.failNext > 0 {
		r.failNext--
		r.mu.Unlock()
		return nil, errors.New("transient billing apply error")
	}
	if existing, ok := r.dedup[key]; ok {
		if strings.TrimSpace(existing) != strings.TrimSpace(cmd.RequestFingerprint) {
			r.conflicts++
			r.mu.Unlock()
			return nil, service.ErrUsageBillingRequestConflict
		}
		r.mu.Unlock()
		return &service.UsageBillingApplyResult{Applied: false, Duplicate: true}, nil
	}
	r.mu.Unlock()

	// 3. 模拟同事务 TxHook：若失败则整笔事务回滚（不写入 dedup、不计入 appliedCosts）。
	if cmd.TxHook != nil {
		if err := cmd.TxHook(ctx, nil); err != nil {
			return nil, err
		}
	}

	r.mu.Lock()
	r.dedup[key] = cmd.RequestFingerprint
	r.appliedCosts = append(r.appliedCosts, cmd.BalanceCost)
	r.mu.Unlock()
	return &service.UsageBillingApplyResult{Applied: true}, nil
}

func (r *cachedBillingRetryApplyRepo) HasApplied(_ context.Context, requestID string, apiKeyID int64) (bool, error) {
	requestID = strings.TrimSpace(requestID)
	if requestID == "" {
		return false, service.ErrUsageBillingRequestIDRequired
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.hasAppliedCalls++
	_, ok := r.dedup[fmt.Sprintf("%s#%d", requestID, apiKeyID)]
	return ok, nil
}

func (r *cachedBillingRetryApplyRepo) snapshotRequestIDs() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.requestIDs...)
}

func (r *cachedBillingRetryApplyRepo) snapshotAppliedCosts() []float64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]float64(nil), r.appliedCosts...)
}

func (r *cachedBillingRetryApplyRepo) conflictCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.conflicts
}

func (r *cachedBillingRetryApplyRepo) hasAppliedCallCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.hasAppliedCalls
}

// P0-03: 同步计费首次 Apply 失败时绝不写入 actual_cost=0 占位行（防止生产 ON CONFLICT DO NOTHING 毒化账单），
// 立即同步重试以同一确定性 mutation request_id（<=64 字符）完成落账，最终仅 1 条非零账单记录。
func TestGeminiCachedContentsPatch_SyncBillingRetryFallback(t *testing.T) {
	env := newCachedBillingEnv(t, 1000, 900)
	env.seed(time.Now().Add(time.Hour))
	env.applyRepo.failNext = 1

	rec := env.patch()
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Len(t, env.applyRepo.requestIDs, 2, "首次 Apply 失败后须立即同步重试")
	require.Equal(t, env.applyRepo.requestIDs[0], env.applyRepo.requestIDs[1], "重试必须复用与 mutation_token 确定的同一个 request_id")
	require.True(t, strings.HasPrefix(env.applyRepo.requestIDs[1], "gcache:patch:abc:"))
	require.LessOrEqual(t, len(env.applyRepo.requestIDs[1]), 64, "PATCH request_id 长度不得超过 64")
	require.Len(t, env.applyRepo.appliedCosts, 1)
	require.Positive(t, env.applyRepo.appliedCosts[0])

	logs := env.usage.all()
	require.Len(t, logs, 1, "首次失败不写 0 金额占位行，重试成功后最终仅 1 条有效账单（ON CONFLICT DO NOTHING 模拟）")
	require.Equal(t, env.applyRepo.requestIDs[1], logs[0].RequestID)
	require.NotNil(t, logs[0].AccountStatsCost)
	require.Positive(t, *logs[0].AccountStatsCost)
	require.InDelta(t, cachedBillingTokens*cachedBillingStoragePrice*23, logs[0].ActualCost, 0.01)
}

// P1-07: DELETE 纳入 mutation lease 串行化（并发 PATCH 返回 409），且区分账号已删除（软删本地）与账号暂不支持显式缓存（返回 503 保留记录）。
func TestGeminiCachedContentsDelete_SerializedWithMutationLeaseAndDistinguishesAccountState(t *testing.T) {
	t.Run("concurrent delete while patch in flight conflicts with 409", func(t *testing.T) {
		env := newCachedBillingEnv(t, 1000, 900)
		env.seed(time.Now().Add(time.Hour))
		env.upstream.beforePost = func(n int) {
			if n == 1 {
				delRec := env.serve(http.MethodDelete, "/v1beta/cachedContents/abc", "",
					gin.Params{{Key: "cacheID", Value: "abc"}}, env.h.GeminiCachedContentsDelete)
				require.Equal(t, http.StatusConflict, delRec.Code, delRec.Body.String())
				require.Contains(t, delRec.Body.String(), `"ABORTED"`)
			}
		}

		require.Equal(t, http.StatusOK, env.patchTTL("abc", "7200s").Code)
		require.Zero(t, env.upstream.methodCalls(http.MethodDelete), "冲突的 DELETE 不调用上游")
	})

	t.Run("unsupported account returns 503 without dropping record", func(t *testing.T) {
		env := newCachedBillingEnv(t, 1000, 900)
		env.seed(time.Now().Add(time.Hour))
		env.accounts[900].Credentials["base_url"] = "https://gw.example.com"
		env.accounts[900].Credentials[service.GeminiExplicitCacheUpstreamCredentialKey] = false

		rec := env.serve(http.MethodDelete, "/v1beta/cachedContents/abc", "",
			gin.Params{{Key: "cacheID", Value: "abc"}}, env.h.GeminiCachedContentsDelete)
		require.Equal(t, http.StatusServiceUnavailable, rec.Code)
		require.Empty(t, env.repo.deleted)
		require.False(t, env.repo.pendingMutation(100))
	})

	t.Run("deleted account soft-deletes locally with 200", func(t *testing.T) {
		env := newCachedBillingEnv(t, 1000, 900)
		env.seed(time.Now().Add(time.Hour))
		delete(env.accounts, 900)

		rec := env.serve(http.MethodDelete, "/v1beta/cachedContents/abc", "",
			gin.Params{{Key: "cacheID", Value: "abc"}}, env.h.GeminiCachedContentsDelete)
		require.Equal(t, http.StatusOK, rec.Code)
		require.Equal(t, []int64{100}, env.repo.deleted)
		require.Zero(t, env.upstream.methodCalls(http.MethodDelete))
	})
}

// 修改前的到期时间已过：恢复时删除上游缓存与本地记录。
func TestGeminiCachedContentMutationRecovery_DeletesUpstreamWhenBaselineExpired(t *testing.T) {
	env := newCachedBillingEnv(t, 1000, 900)
	env.seed(time.Now().Add(-time.Minute))
	env.repo.mutations[100] = cachedBillingMutation{token: "stale", leaseUntil: time.Now().Add(-time.Second)}

	recovered, err := env.h.geminiCachedContentService.RecoverStaleMutations(context.Background())
	require.NoError(t, err)
	require.Equal(t, 1, recovered)
	require.Equal(t, 1, env.upstream.methodCalls(http.MethodDelete))
	require.Zero(t, env.upstream.methodCalls(http.MethodPatch))
	require.Equal(t, []int64{100}, env.repo.deleted)
}

// cachedBillingReservationCache 是启用在途预留时的计费缓存桩：余额与订阅用量取固定值，各维度预留按 key 记账。
type cachedBillingReservationCache struct {
	service.BillingCache
	mu       sync.Mutex
	balance  float64
	sub      *service.SubscriptionCacheData
	reserved map[string]map[string]float64
}

func (c *cachedBillingReservationCache) GetUserBalance(context.Context, int64) (float64, error) {
	return c.balance, nil
}

func (c *cachedBillingReservationCache) GetSubscriptionCache(context.Context, int64, int64) (*service.SubscriptionCacheData, error) {
	return c.sub, nil
}

func (c *cachedBillingReservationCache) reserveLocked(key, requestID string, amount float64) float64 {
	if c.reserved == nil {
		c.reserved = map[string]map[string]float64{}
	}
	if c.reserved[key] == nil {
		c.reserved[key] = map[string]float64{}
	}
	others := 0.0
	for _, v := range c.reserved[key] {
		others += v
	}
	c.reserved[key][requestID] = amount
	return others
}

func (c *cachedBillingReservationCache) ReserveInflightBalance(_ context.Context, userID int64, requestID string, amount, balance float64, _ time.Duration) (bool, float64, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	key := fmt.Sprintf("user:%d", userID)
	others := c.reserveLocked(key, requestID, amount)
	if len(c.reserved[key]) > 1 && balance-others < amount {
		delete(c.reserved[key], requestID)
		return false, others, nil
	}
	return true, others, nil
}

func (c *cachedBillingReservationCache) ReserveInflightBalanceCovered(_ context.Context, userID int64, requestID string, amount, balance float64, _ time.Duration) (bool, float64, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	key := fmt.Sprintf("user:%d", userID)
	others := c.reserveLocked(key, requestID, amount)
	if balance-others < amount {
		delete(c.reserved[key], requestID)
		return false, others, nil
	}
	return true, others, nil
}

func (c *cachedBillingReservationCache) ReserveInflightBalancePending(_ context.Context, userID int64, requestID string, amount float64, _ time.Duration) (float64, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	key := fmt.Sprintf("user:%d", userID)
	return c.reserveLocked(key, requestID, amount), nil
}

func (c *cachedBillingReservationCache) ReleaseInflightBalance(_ context.Context, userID int64, requestID string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.reserved[fmt.Sprintf("user:%d", userID)], requestID)
	return nil
}

func (c *cachedBillingReservationCache) ReserveInflightScope(_ context.Context, scope, requestID string, amount float64, _ time.Duration) (float64, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.reserveLocked(scope, requestID, amount), nil
}

func (c *cachedBillingReservationCache) ReleaseInflightScope(_ context.Context, scope, requestID string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.reserved[scope], requestID)
	return nil
}

func enableCachedBillingReservations(t *testing.T, env *cachedBillingEnv, cache *cachedBillingReservationCache) {
	t.Helper()
	cfg := &config.Config{}
	cfg.Billing.InflightReservation.Enabled = true
	bcs := service.NewBillingCacheService(cache, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(bcs.Stop)
	env.h.billingCacheService = bcs
}

// 确定金额的续期费按 API Key 与余额维度预留：第一笔续期（约 $103.5）尚未入账时，
// 第二个缓存的续期超出 Key 剩余额度或余额，在调用上游前被拒绝。
func TestGeminiCachedContentsPatch_UnsettledChargeHoldsKeyQuotaAndBalance(t *testing.T) {
	for _, tc := range []struct {
		name           string
		balance, quota float64
	}{
		{name: "api key quota", balance: 1000, quota: 110},
		{name: "balance", balance: 110},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newCachedBillingEnv(t, tc.balance, 900)
			env.seed(time.Now().Add(time.Hour))
			second := *env.repo.records["abc"]
			second.ID, second.PublicID, second.UpstreamName = 101, "def", "cachedContents/up2"
			env.repo.records["def"] = &second
			env.apiKey.Quota = tc.quota
			enableCachedBillingReservations(t, env, &cachedBillingReservationCache{balance: tc.balance})
			env.upstream.beforePost = func(n int) {
				if n == 1 {
					rec := env.patchTTL("def", "86400s")
					require.NotEqual(t, http.StatusOK, rec.Code, rec.Body.String())
				}
			}

			require.Equal(t, http.StatusOK, env.patch().Code)
			require.Equal(t, 1, env.upstream.methodCalls(http.MethodPatch), "第二笔续期没有到达上游")
		})
	}
}

// 订阅模式的确定金额费用按订阅维度预留：第一笔未入账时第二笔超出日剩余额度被拒绝，释放后放行。
func TestReserveGeminiCachedContentCharge_UnsettledChargeHoldsSubscriptionHeadroom(t *testing.T) {
	env := newCachedBillingEnv(t, 1000, 900)
	limit := 110.0
	env.group.SubscriptionType = service.SubscriptionTypeSubscription
	env.group.DailyLimitUSD = &limit
	enableCachedBillingReservations(t, env, &cachedBillingReservationCache{balance: 1000,
		sub: &service.SubscriptionCacheData{Status: service.SubscriptionStatusActive, ExpiresAt: time.Now().Add(time.Hour)}})
	sub := &service.UserSubscription{ID: 1, UserID: env.apiKey.UserID, GroupID: env.group.ID, Status: service.SubscriptionStatusActive,
		ExpiresAt: time.Now().Add(time.Hour)}
	reserve := func() (func(), error) {
		var done func()
		var err error
		env.serve(http.MethodPatch, "/", `{}`, nil, func(c *gin.Context) {
			done, err = env.h.reserveGeminiCachedContentCharge(c, env.apiKey, sub, 103.5)
		})
		return done, err
	}

	firstDone, err := reserve()
	require.NoError(t, err)
	_, err = reserve()
	require.ErrorIs(t, err, service.ErrDailyLimitExceeded)
	firstDone()
	secondDone, err := reserve()
	require.NoError(t, err)
	secondDone()
}

func TestGeminiCachedContentsPatch_UnaffordableExtensionRejectedBeforeUpstream(t *testing.T) {
	env := newCachedBillingEnv(t, 1, 900)
	env.seed(time.Now().Add(time.Hour))

	rec := env.patch()
	require.NotEqual(t, http.StatusOK, rec.Code)
	require.Zero(t, env.upstream.methodCalls(http.MethodPatch), "余额不足以支付延长部分时不调用上游")
	require.Empty(t, env.usage.totals())
}

// 上游对缓存不存在的响应：AI Studio 403；Vertex 缓存资源接口 404，文案含上游缓存数字 ID。
var cachedBillingUpstreamNotFoundCases = []struct {
	name    string
	failure cachedBillingUpstreamFailure
}{
	{name: "ai studio 403", failure: cachedBillingUpstreamFailure{status: http.StatusForbidden,
		body: `{"error":{"code":403,"message":"CachedContent not found (or permission denied)","status":"PERMISSION_DENIED"}}`}},
	{name: "vertex 404", failure: cachedBillingUpstreamFailure{status: http.StatusNotFound,
		body: `{"error":{"code":404,"message":"Cached content 8079767076522164224 is not found.","status":"NOT_FOUND"}}`}},
}

func TestGeminiCachedContentsPatch_UpstreamNotFoundForgetsAndReturnsStandardForbidden(t *testing.T) {
	for _, tc := range cachedBillingUpstreamNotFoundCases {
		t.Run(tc.name, func(t *testing.T) {
			env := newCachedBillingEnv(t, 1000, 900)
			env.seed(time.Now().Add(time.Hour))
			env.upstream.failures = map[string]cachedBillingUpstreamFailure{http.MethodPatch: tc.failure}

			rec := env.patch()
			require.Equal(t, http.StatusForbidden, rec.Code)
			require.Equal(t, service.GeminiCachedContentNotFoundResponse, rec.Body.String())
			require.NotContains(t, rec.Body.String(), "8079767076522164224", "不应暴露上游缓存 ID")
			require.Equal(t, []int64{100}, env.repo.deleted, "上游已不存在的缓存应从本地移除")
			require.Empty(t, env.usage.totals(), "上游未延长不收费")
		})
	}
}

func TestGeminiCachedContentsDelete_UpstreamNotFoundStillForgets(t *testing.T) {
	for _, tc := range cachedBillingUpstreamNotFoundCases {
		t.Run(tc.name, func(t *testing.T) {
			env := newCachedBillingEnv(t, 1000, 900)
			env.seed(time.Now().Add(time.Hour))
			env.upstream.failures = map[string]cachedBillingUpstreamFailure{http.MethodDelete: tc.failure}

			rec := env.serve(http.MethodDelete, "/v1beta/cachedContents/abc", "",
				gin.Params{{Key: "cacheID", Value: "abc"}}, env.h.GeminiCachedContentsDelete)
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			require.JSONEq(t, `{}`, rec.Body.String())
			require.Equal(t, []int64{100}, env.repo.deleted)
		})
	}
}

// 持有账号暂时不支持显式缓存（能力被关闭）时，恢复流程不能把修改意图当作已回滚而清除；
// 能力恢复后再回滚上游并清除意图。
func TestGeminiCachedContentMutationRecovery_KeepsIntentWhileAccountCannotCache(t *testing.T) {
	env := newCachedBillingEnv(t, 1000, 900)
	env.accounts[900].Credentials["base_url"] = "https://gw.example.com"
	env.accounts[900].Credentials[service.GeminiExplicitCacheUpstreamCredentialKey] = true
	baseline := time.Now().Add(time.Hour)
	env.seed(baseline)
	env.applyRepo.failNext = 2
	require.Equal(t, http.StatusInternalServerError, env.patch().Code)
	require.True(t, env.repo.pendingMutation(100))
	require.Equal(t, 1, env.upstream.methodCalls(http.MethodPatch))
	env.applyRepo.failNext = 0
	env.repo.expireLease(100)

	env.accounts[900].Credentials[service.GeminiExplicitCacheUpstreamCredentialKey] = false
	recovered, err := env.h.geminiCachedContentService.RecoverStaleMutations(context.Background())
	require.Error(t, err, "账号暂不支持缓存时恢复失败")
	require.Zero(t, recovered)
	require.True(t, env.repo.pendingMutation(100), "未回滚上游前保留修改意图")
	require.Equal(t, 1, env.upstream.methodCalls(http.MethodPatch), "不改动上游")
	require.Empty(t, env.repo.deleted)

	env.accounts[900].Credentials[service.GeminiExplicitCacheUpstreamCredentialKey] = true
	env.repo.expireLease(100)
	recovered, err = env.h.geminiCachedContentService.RecoverStaleMutations(context.Background())
	require.NoError(t, err)
	require.Equal(t, 1, recovered)
	require.Equal(t, 2, env.upstream.methodCalls(http.MethodPatch))
	requireTTLNear(t, env.upstream.patchTTLs[1], time.Until(baseline))
	require.False(t, env.repo.pendingMutation(100))
	require.True(t, env.repo.records["abc"].ExpireTime.Equal(baseline))
	require.Empty(t, env.usage.totals())
}

// 持有账号长期不支持显式缓存，且修改前到期时间加上单次最长有效期都已过去：上游缓存必已自行过期，
// 恢复流程不再保留意图，直接移除本地记录。
func TestGeminiCachedContentMutationRecovery_AbandonsIntentOnceUpstreamMustHaveExpired(t *testing.T) {
	env := newCachedBillingEnv(t, 1000, 900)
	env.accounts[900].Credentials["base_url"] = "https://gw.example.com"
	env.accounts[900].Credentials[service.GeminiExplicitCacheUpstreamCredentialKey] = true
	env.seed(time.Now().Add(time.Hour))
	env.applyRepo.failNext = 2
	require.Equal(t, http.StatusInternalServerError, env.patch().Code)
	env.applyRepo.failNext = 0
	env.repo.expireLease(100)
	env.accounts[900].Credentials[service.GeminiExplicitCacheUpstreamCredentialKey] = false

	// 修改前到期时间 + 24h 上限 + 1h 容忍仍未过去：保留意图。
	env.repo.records["abc"].ExpireTime = time.Now().Add(-20 * time.Hour)
	recovered, err := env.h.geminiCachedContentService.RecoverStaleMutations(context.Background())
	require.Error(t, err)
	require.Zero(t, recovered)
	require.True(t, env.repo.pendingMutation(100))
	require.Empty(t, env.repo.deleted)

	env.repo.expireLease(100)
	env.repo.records["abc"].ExpireTime = time.Now().Add(-26 * time.Hour)
	recovered, err = env.h.geminiCachedContentService.RecoverStaleMutations(context.Background())
	require.NoError(t, err)
	require.Equal(t, 1, recovered)
	require.Equal(t, 1, env.upstream.methodCalls(http.MethodPatch), "不改动上游")
	require.Zero(t, env.upstream.methodCalls(http.MethodDelete))
	require.Equal(t, []int64{100}, env.repo.deleted)
	require.Empty(t, env.usage.totals())

	recovered, err = env.h.geminiCachedContentService.RecoverStaleMutations(context.Background())
	require.NoError(t, err)
	require.Zero(t, recovered, "作废的记录不再被选中")
}

// 作废判定的边界：默认上限 24h 加 1h 容忍；配置上限低于 24h 时仍按 24h 兜底。
func TestGeminiCachedContentMutationRecovery_AbandonBoundary(t *testing.T) {
	disableCache := func(env *cachedBillingEnv) {
		env.accounts[900].Credentials["base_url"] = "https://gw.example.com"
		env.accounts[900].Credentials[service.GeminiExplicitCacheUpstreamCredentialKey] = false
	}
	t.Run("within grace keeps intent", func(t *testing.T) {
		env := newCachedBillingEnv(t, 1000, 900)
		env.seed(time.Now().Add(-25*time.Hour + time.Minute))
		env.repo.mutations[100] = cachedBillingMutation{token: "stale", leaseUntil: time.Now().Add(-time.Second)}
		disableCache(env)

		recovered, err := env.h.geminiCachedContentService.RecoverStaleMutations(context.Background())
		require.Error(t, err)
		require.Zero(t, recovered)
		require.True(t, env.repo.pendingMutation(100))
		require.Empty(t, env.repo.deleted)
	})
	t.Run("configured max ttl below default still waits a day", func(t *testing.T) {
		env := newCachedBillingEnv(t, 1000, 900)
		env.seed(time.Now().Add(-12 * time.Hour))
		env.repo.mutations[100] = cachedBillingMutation{token: "stale", leaseUntil: time.Now().Add(-time.Second)}
		disableCache(env)
		cfg := &config.Config{}
		cfg.Gateway.GeminiCachedContentMaxTTLSeconds = 3600
		compat := service.NewGeminiMessagesCompatService(&cachedBillingAccountRepo{accounts: env.accounts}, nil, nil, nil, nil, nil, env.upstream, nil, cfg)
		svc := service.NewGeminiCachedContentService(env.repo, compat, cfg)

		recovered, err := svc.RecoverStaleMutations(context.Background())
		require.Error(t, err)
		require.Zero(t, recovered)
		require.True(t, env.repo.pendingMutation(100))

		env.repo.expireLease(100)
		env.repo.records["abc"].ExpireTime = time.Now().Add(-26 * time.Hour)
		recovered, err = svc.RecoverStaleMutations(context.Background())
		require.NoError(t, err)
		require.Equal(t, 1, recovered)
		require.Equal(t, []int64{100}, env.repo.deleted)
	})
}

// 持有账号可用但上游回滚持续失败（如 Key 已失效）：上游缓存必已自行过期后不再重试，移除本地记录。
func TestGeminiCachedContentMutationRecovery_AbandonsIntentWhenRollbackKeepsFailing(t *testing.T) {
	env := newCachedBillingEnv(t, 1000, 900)
	env.seed(time.Now().Add(-time.Minute))
	env.repo.mutations[100] = cachedBillingMutation{token: "stale", leaseUntil: time.Now().Add(-time.Second)}
	env.upstream.failures = map[string]cachedBillingUpstreamFailure{http.MethodDelete: {status: http.StatusUnauthorized,
		body: `{"error":{"code":401,"message":"API key not valid","status":"UNAUTHENTICATED"}}`}}

	recovered, err := env.h.geminiCachedContentService.RecoverStaleMutations(context.Background())
	require.Error(t, err, "上游缓存可能仍存活：保留意图等待重试")
	require.Zero(t, recovered)
	require.Equal(t, 1, env.upstream.methodCalls(http.MethodDelete))
	require.True(t, env.repo.pendingMutation(100))
	require.Empty(t, env.repo.deleted)

	env.repo.expireLease(100)
	env.repo.records["abc"].ExpireTime = time.Now().Add(-26 * time.Hour)
	recovered, err = env.h.geminiCachedContentService.RecoverStaleMutations(context.Background())
	require.NoError(t, err)
	require.Equal(t, 1, recovered)
	require.Equal(t, 1, env.upstream.methodCalls(http.MethodDelete), "P1-08: 超过 old_expiry+maxTTL+1h 直接本地作废，0 次新增上游调用")
	require.Equal(t, []int64{100}, env.repo.deleted)
	require.Empty(t, env.usage.totals())
}

// 持有账号已删除时没有凭据可回滚上游：恢复流程移除本地记录并清除意图，不再重试。
func TestGeminiCachedContentMutationRecovery_ForgetsRecordWhenAccountDeleted(t *testing.T) {
	env := newCachedBillingEnv(t, 1000, 900)
	env.seed(time.Now().Add(time.Hour))
	env.applyRepo.failNext = 2
	require.Equal(t, http.StatusInternalServerError, env.patch().Code)
	require.True(t, env.repo.pendingMutation(100))
	env.applyRepo.failNext = 0
	env.repo.expireLease(100)

	delete(env.accounts, 900)
	recovered, err := env.h.geminiCachedContentService.RecoverStaleMutations(context.Background())
	require.NoError(t, err)
	require.Equal(t, 1, recovered)
	require.Equal(t, 1, env.upstream.methodCalls(http.MethodPatch), "无凭据，不改动上游")
	require.Zero(t, env.upstream.methodCalls(http.MethodDelete))
	require.Equal(t, []int64{100}, env.repo.deleted, "本地记录作废")
	require.Empty(t, env.usage.totals())
	require.Equal(t, http.StatusNotFound, env.serve(http.MethodGet, "/v1beta/cachedContents/abc", "", gin.Params{{Key: "cacheID", Value: "abc"}}, env.h.GeminiCachedContentsGet).Code, "作废的记录对客户端返回 404")

	recovered, err = env.h.geminiCachedContentService.RecoverStaleMutations(context.Background())
	require.NoError(t, err)
	require.Zero(t, recovered, "不再重复处理")
}
