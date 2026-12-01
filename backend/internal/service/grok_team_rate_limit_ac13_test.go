//go:build unit

package service

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/Wei-Shaw/sub2api/internal/pkg/xai"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// V06-AC13 Grok team+model cooldown, end to end against the real non-stream
// Responses dispatch and the real compatible-platform selector. Synthetic
// transport, fixtures and in-process state only.
//
// Read/write surface under test:
//   - write: forwardGrokResponses -> handleGrokAccountUpstreamError /
//     rateLimitGrok fan a 429 or a model-scoped Free-usage rejection out to the
//     whole account team for exactly the upstream model that was used;
//   - read: selectCompatiblePlatformAccount drops sibling accounts of a cooled
//     team+model before admission, while the same team stays eligible for a
//     different upstream model and other teams stay eligible for both.

type ac13TeamUpstream struct {
	mu         sync.Mutex
	calls      int
	statusCode int
	header     http.Header
	body       string
}

func (u *ac13TeamUpstream) Do(_ *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.calls++
	return &http.Response{
		StatusCode: u.statusCode,
		Header:     u.header.Clone(),
		Body:       io.NopCloser(strings.NewReader(u.body)),
	}, nil
}

func (u *ac13TeamUpstream) DoWithTLS(req *http.Request, proxyURL string, accountID int64, accountConcurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxyURL, accountID, accountConcurrency)
}

func (u *ac13TeamUpstream) callCount() int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.calls
}

// ac13TeamRepo counts the durable writes a Grok error path attempts so the
// tests can prove the team overlay itself is process-local and adds none.
type ac13TeamRepo struct {
	*mockAccountRepoForPlatform
	mu                  sync.Mutex
	modelRateLimitCalls int
	rateLimitCalls      int
	updateExtraCalls    int
}

func (r *ac13TeamRepo) SetModelRateLimit(_ context.Context, _ int64, _ string, _ time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.modelRateLimitCalls++
	return nil
}

func (r *ac13TeamRepo) SetRateLimited(_ context.Context, _ int64, _ time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.rateLimitCalls++
	return nil
}

func (r *ac13TeamRepo) SetRateLimitedIfLater(ctx context.Context, id int64, resetAt time.Time) error {
	return r.SetRateLimited(ctx, id, resetAt)
}

func (r *ac13TeamRepo) UpdateExtra(_ context.Context, _ int64, _ map[string]any) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.updateExtraCalls++
	return nil
}

func (r *ac13TeamRepo) counts() (modelRateLimit, rateLimit, updateExtra int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.modelRateLimitCalls, r.rateLimitCalls, r.updateExtraCalls
}

func ac13TeamGatewayAccount(id int64, token, team string, priority int) *Account {
	account := healthyGrokOAuthGatewayTestAccount(id, token)
	account.Priority = priority
	account.Credentials["team_id"] = team
	account.Credentials["model_mapping"] = map[string]any{
		"gpt-5":   "grok-4.5",
		"gpt-4.8": "grok-4.3",
	}
	return account
}

func ac13TeamSelectionAccount(id int64, team string, priority int) Account {
	account := ac13TeamGatewayAccount(id, "synthetic-access-token-"+strconv.FormatInt(id, 10), team, priority)
	account.LastUsedAt = nil
	account.PrepareSharedSnapshot()
	return *account
}

func newAC13TeamGateway(repo AccountRepository, upstream *ac13TeamUpstream) *OpenAIGatewayService {
	return &OpenAIGatewayService{
		httpUpstream:      upstream,
		grokTokenProvider: NewGrokTokenProvider(repo, nil),
		accountRepo:       repo,
	}
}

func newAC13TeamContext(body []byte) *gin.Context {
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Set("api_key", &APIKey{ID: 5801})
	return c
}

func selectAC13TeamAccount(t *testing.T, gateway *OpenAIGatewayService, model string) (int64, error) {
	t.Helper()
	groupID := int64(11)
	selected, _, err := gateway.selectCompatiblePlatformAccount(
		context.Background(), &groupID, "", model, nil, OpenAIEndpointCapabilityResponses, PlatformGrok,
	)
	if err != nil {
		return 0, err
	}
	defer func() {
		if selected.ReleaseFunc != nil {
			selected.ReleaseFunc()
		}
	}()
	return selected.Account.ID, nil
}

func TestAC13TeamModelCooldown429MarksTeamAndMappedModel(t *testing.T) {
	gin.SetMode(gin.TestMode)
	team := uniqueGrokTeamForTest("ac13-429")
	otherTeam := uniqueGrokTeamForTest("ac13-429-other")
	body := []byte(`{"model":"gpt-5","input":"ac13 team cooldown","stream":false}`)

	account := ac13TeamGatewayAccount(5801, "synthetic-access-token-5801", team, 1)
	repo := &ac13TeamRepo{mockAccountRepoForPlatform: &mockAccountRepoForPlatform{
		accountsByID: map[int64]*Account{account.ID: account},
	}}
	upstream := &ac13TeamUpstream{
		statusCode: http.StatusTooManyRequests,
		header:     http.Header{"Content-Type": []string{"application/json"}},
		body:       `{"error":{"message":"fixture-only oauth 429"}}`,
	}
	svc := newAC13TeamGateway(repo, upstream)

	result, err := svc.forwardGrokResponses(context.Background(), newAC13TeamContext(body), account, body, "gpt-5", false, time.Now())
	require.Nil(t, result)
	var failover *UpstreamFailoverError
	require.ErrorAs(t, err, &failover)
	require.Equal(t, http.StatusTooManyRequests, failover.StatusCode)
	require.Equal(t, 1, upstream.callCount(), "one dispatch attempt; the request-level follow-up belongs to the outer handler")

	// Team fan-out is keyed on the mapped upstream model, not the client alias.
	require.True(t, isGrokTeamModelRateLimited(account, "grok-4.5", time.Now()))
	sibling := ac13TeamGatewayAccount(5802, "synthetic-access-token-5802", team, 2)
	require.True(t, isGrokTeamModelRateLimited(sibling, "grok-4.5", time.Now()), "same team, same upstream model must cool")
	require.False(t, isGrokTeamModelRateLimited(sibling, "grok-4.3", time.Now()), "same team, sibling upstream model must stay pickable")
	foreign := ac13TeamGatewayAccount(5803, "synthetic-access-token-5803", otherTeam, 3)
	require.False(t, isGrokTeamModelRateLimited(foreign, "grok-4.5", time.Now()), "another team must stay pickable")
	require.False(t, isGrokTeamModelRateLimited(ac13TeamGatewayAccount(5804, "tok", "", 4), "grok-4.5", time.Now()),
		"accounts without team_id must stay pickable")

	// The existing account-wide 429 cooldown is untouched by the overlay.
	require.True(t, svc.isOpenAIAccountRuntimeBlocked(account))

	_, rateLimitCalls, _ := repo.counts()
	require.GreaterOrEqual(t, rateLimitCalls, 1, "the pre-existing account-level 429 cooldown still persists")
}

func TestAC13TeamModelCooldownSelectorSkipsSiblingTeamOnlyForMappedModel(t *testing.T) {
	team := uniqueGrokTeamForTest("ac13-select")
	otherTeam := uniqueGrokTeamForTest("ac13-select-other")

	a := ac13TeamSelectionAccount(5901, team, 1)
	b := ac13TeamSelectionAccount(5902, team, 2)
	foreign := ac13TeamSelectionAccount(5903, otherTeam, 3)

	// One observed cool for the team + upstream model.
	markGrokTeamModelRateLimit(&a, "grok-4.5", time.Now().Add(10*time.Minute))

	repo := &mockAccountRepoForPlatform{
		accounts:     []Account{a, b, foreign},
		accountsByID: map[int64]*Account{5901: &a, 5902: &b, 5903: &foreign},
	}
	gateway := &OpenAIGatewayService{accountRepo: repo}

	// Same team's higher-priority accounts are skipped for the cooled upstream
	// model, so the other team wins the real selection.
	selected, err := selectAC13TeamAccount(t, gateway, "gpt-5")
	require.NoError(t, err)
	require.Equal(t, int64(5903), selected)

	// The client-visible sibling alias resolves to a different upstream model,
	// so the same team's priority-1 account stays selectable.
	selected, err = selectAC13TeamAccount(t, gateway, "gpt-4.8")
	require.NoError(t, err)
	require.Equal(t, int64(5901), selected)

	// When only the cooled team remains the selector reports no capacity, and
	// still serves the sibling model from the same team.
	onlyTeam := &mockAccountRepoForPlatform{
		accounts:     []Account{a, b},
		accountsByID: map[int64]*Account{5901: &a, 5902: &b},
	}
	onlyGateway := &OpenAIGatewayService{accountRepo: onlyTeam}
	_, err = selectAC13TeamAccount(t, onlyGateway, "gpt-5")
	require.ErrorIs(t, err, ErrNoAvailableAccounts)
	selected, err = selectAC13TeamAccount(t, onlyGateway, "gpt-4.8")
	require.NoError(t, err)
	require.Equal(t, int64(5901), selected)
}

func TestAC13TeamModelCooldownPoolAccountStaysEligible(t *testing.T) {
	team := uniqueGrokTeamForTest("ac13-pool")
	oauth := ac13TeamSelectionAccount(6001, team, 2)
	pool := ac13TeamSelectionAccount(6002, team, 1)
	pool.Type = AccountTypeAPIKey
	pool.Credentials = map[string]any{
		"api_key":       "synthetic-api-key",
		"team_id":       team,
		"pool_mode":     true,
		"model_mapping": map[string]any{"gpt-5": "grok-4.5"},
		"base_url":      xai.DefaultCLIBaseURL,
	}
	pool.PrepareSharedSnapshot()

	markGrokTeamModelRateLimit(&oauth, "grok-4.5", time.Now().Add(10*time.Minute))

	repo := &mockAccountRepoForPlatform{
		accounts:     []Account{oauth, pool},
		accountsByID: map[int64]*Account{6001: &oauth, 6002: &pool},
	}
	gateway := &OpenAIGatewayService{accountRepo: repo}

	selected, err := selectAC13TeamAccount(t, gateway, "gpt-5")
	require.NoError(t, err)
	require.Equal(t, int64(6002), selected, "pool (API key) accounts are not part of the OAuth team overlay")
}

func TestAC13TeamModelCooldownFreeUsageIsModelScopedAndKeepsAccountSchedulable(t *testing.T) {
	gin.SetMode(gin.TestMode)
	team := uniqueGrokTeamForTest("ac13-free")
	body := []byte(`{"model":"gpt-5","input":"ac13 free model quota","stream":false}`)

	account := ac13TeamGatewayAccount(6101, "synthetic-access-token-6101", team, 1)
	repo := &ac13TeamRepo{mockAccountRepoForPlatform: &mockAccountRepoForPlatform{
		accountsByID: map[int64]*Account{account.ID: account},
	}}
	upstream := &ac13TeamUpstream{
		statusCode: http.StatusPaymentRequired,
		header:     http.Header{"Content-Type": []string{"application/json"}},
		body:       `{"error":{"code":"free_usage_exhausted","message":"You have exhausted your free usage for the model 'grok-4.5'"}}`,
	}
	svc := newAC13TeamGateway(repo, upstream)

	result, err := svc.forwardGrokResponses(context.Background(), newAC13TeamContext(body), account, body, "gpt-5", false, time.Now())
	require.Nil(t, result)
	var failover *UpstreamFailoverError
	require.ErrorAs(t, err, &failover)
	require.Equal(t, http.StatusPaymentRequired, failover.StatusCode)
	require.Equal(t, 1, upstream.callCount())

	// Existing Free policy preserved: the account is NOT globally cooled and the
	// durable block stays model-scoped, but the team fans out for that model.
	require.False(t, svc.isOpenAIAccountRuntimeBlocked(account), "a Free model quota rejection must not cool the account")
	require.Positive(t, account.grokModelQuotaRemaining("grok-4.5"), "the account+model block still persists")
	sibling := ac13TeamGatewayAccount(6102, "synthetic-access-token-6102", team, 2)
	require.True(t, isGrokTeamModelRateLimited(sibling, "grok-4.5", time.Now()))
	require.False(t, isGrokTeamModelRateLimited(sibling, "grok-4.3", time.Now()))

	modelCalls, rateLimitCalls, _ := repo.counts()
	require.Equal(t, 1, modelCalls, "the model-scoped durable block is written once")
	require.Zero(t, rateLimitCalls, "no account-wide durable cooldown is written")
	require.Nil(t, account.RateLimitResetAt)
}

func TestAC13TeamModelCooldownTieringAndCancellationBoundary(t *testing.T) {
	gin.SetMode(gin.TestMode)

	// 429 capacity pressure describes upstream model load, not team quota, so it
	// must not fan out to the team and must keep the existing short account cool.
	capacityTeam := uniqueGrokTeamForTest("ac13-capacity")
	capacityAccount := ac13TeamGatewayAccount(6201, "synthetic-access-token-6201", capacityTeam, 1)
	capacityRepo := &ac13TeamRepo{mockAccountRepoForPlatform: &mockAccountRepoForPlatform{
		accountsByID: map[int64]*Account{capacityAccount.ID: capacityAccount},
	}}
	capacityUpstream := &ac13TeamUpstream{
		statusCode: http.StatusTooManyRequests,
		header:     http.Header{"Content-Type": []string{"application/json"}},
		body:       `{"error":{"code":"model_capacity","message":"model capacity temporarily unavailable"}}`,
	}
	capacitySvc := newAC13TeamGateway(capacityRepo, capacityUpstream)
	capacityBody := []byte(`{"model":"gpt-5","input":"capacity","stream":false}`)
	_, err := capacitySvc.forwardGrokResponses(context.Background(), newAC13TeamContext(capacityBody), capacityAccount, capacityBody, "gpt-5", false, time.Now())
	var capacityFailover *UpstreamFailoverError
	require.ErrorAs(t, err, &capacityFailover)
	require.False(t, isGrokTeamModelRateLimited(capacityAccount, "grok-4.5", time.Now()), "capacity 429 must not cool the team")
	capacityModelCalls, capacityRateLimitCalls, _ := capacityRepo.counts()
	require.Zero(t, capacityModelCalls)
	require.Zero(t, capacityRateLimitCalls, "capacity 429 keeps its existing non-durable short cool")

	// A plain 402 billing rejection is account-level, never a team+model cool.
	billingTeam := uniqueGrokTeamForTest("ac13-billing")
	billingAccount := ac13TeamGatewayAccount(6301, "synthetic-access-token-6301", billingTeam, 1)
	billingRepo := &ac13TeamRepo{mockAccountRepoForPlatform: &mockAccountRepoForPlatform{
		accountsByID: map[int64]*Account{billingAccount.ID: billingAccount},
	}}
	billingUpstream := &ac13TeamUpstream{
		statusCode: http.StatusPaymentRequired,
		header:     http.Header{"Content-Type": []string{"application/json"}},
		body:       `{"error":{"message":"payment required: billing account has no remaining balance"}}`,
	}
	billingSvc := newAC13TeamGateway(billingRepo, billingUpstream)
	billingBody := []byte(`{"model":"gpt-5","input":"billing","stream":false}`)
	_, err = billingSvc.forwardGrokResponses(context.Background(), newAC13TeamContext(billingBody), billingAccount, billingBody, "gpt-5", false, time.Now())
	var billingFailover *UpstreamFailoverError
	require.ErrorAs(t, err, &billingFailover)
	require.False(t, isGrokTeamModelRateLimited(billingAccount, "grok-4.5", time.Now()))

	// Cancellation boundary, part 1: a request cancelled before dispatch never
	// reaches xAI, so there is no observation to fan out and nothing is written.
	cancelTeam := uniqueGrokTeamForTest("ac13-cancel")
	cancelAccount := ac13TeamGatewayAccount(6401, "synthetic-access-token-6401", cancelTeam, 1)
	cancelRepo := &ac13TeamRepo{mockAccountRepoForPlatform: &mockAccountRepoForPlatform{
		accountsByID: map[int64]*Account{cancelAccount.ID: cancelAccount},
	}}
	cancelUpstream := &ac13TeamUpstream{
		statusCode: http.StatusPaymentRequired,
		header:     http.Header{"Content-Type": []string{"application/json"}},
		body:       `{"error":{"code":"free_usage_exhausted","message":"You have exhausted your free usage for the model 'grok-4.5'"}}`,
	}
	cancelSvc := newAC13TeamGateway(cancelRepo, cancelUpstream)
	cancelBody := []byte(`{"model":"gpt-5","input":"cancelled","stream":false}`)
	cancelledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	_, _ = cancelSvc.forwardGrokResponses(cancelledCtx, newAC13TeamContext(cancelBody), cancelAccount, cancelBody, "gpt-5", false, time.Now())
	require.Zero(t, cancelUpstream.callCount(), "a pre-cancelled request must not dispatch")
	require.False(t, isGrokTeamModelRateLimited(cancelAccount, "grok-4.5", time.Now()))

	// Cancellation boundary, part 2: xAI already answered when the client went
	// away. The team+model observation still fans out in process memory — it is
	// a real upstream fact — while no durable write is attempted for it.
	sinkUpstream := &ac13TeamUpstream{}
	sinkRepo := &ac13TeamRepo{mockAccountRepoForPlatform: &mockAccountRepoForPlatform{
		accountsByID: map[int64]*Account{cancelAccount.ID: cancelAccount},
	}}
	sinkSvc := newAC13TeamGateway(sinkRepo, sinkUpstream)
	sinkSvc.handleGrokAccountUpstreamError(cancelledCtx, cancelAccount, http.StatusPaymentRequired, http.Header{}, []byte(
		`{"error":{"code":"free_usage_exhausted","message":"You have exhausted your free usage for the model 'grok-4.5'"}}`,
	))
	require.True(t, isGrokTeamModelRateLimited(cancelAccount, "grok-4.5", time.Now()))
	cancelModelCalls, cancelRateLimitCalls, cancelUpdateExtraCalls := sinkRepo.counts()
	require.Zero(t, cancelModelCalls, "a cancelled request must not attempt the durable model write")
	require.Zero(t, cancelRateLimitCalls)
	require.Zero(t, cancelUpdateExtraCalls)
}
