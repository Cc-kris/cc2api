package service

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestZhipuCodingPlanWindows(t *testing.T) {
	body := []byte(`{"data":{"limits":[
		{"type":"TOKENS_LIMIT","unit":3,"percentage":14,"nextResetTime":1900000000000},
		{"type":"TOKENS_LIMIT","unit":6,"percentage":90,"nextResetTime":1800000000000},
		{"type":"CREDIT_LIMIT","unit":3,"percentage":99,"nextResetTime":1700000000000}
	]}}`)
	tiers := parseZhipuTokenTiers(gjson.GetBytes(body, "data"))
	require.Len(t, tiers, 2)
	require.Equal(t, "5h", tiers[0].Window)
	require.Equal(t, 14.0, tiers[0].UsedPercent)
	require.Equal(t, time.UnixMilli(1900000000000).UTC(), *tiers[0].ResetAt)
	require.Equal(t, "weekly", tiers[1].Window)
	require.Equal(t, 90.0, tiers[1].UsedPercent)
	info := &UsageInfo{}
	applyCNCodingUsage(info, tiers)
	require.Equal(t, 14.0, info.FiveHour.Utilization)
	require.Equal(t, 90.0, info.SevenDay.Utilization)
}

type t24QuotaTransport struct {
	request    *http.Request
	body       string
	statusCode int
	calls      int
}

func (f *t24QuotaTransport) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	return f.DoWithTLS(req, "", 0, 1, nil)
}

func (f *t24QuotaTransport) DoWithTLS(req *http.Request, _ string, _ int64, _ int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	f.calls++
	f.request = req.Clone(req.Context())
	statusCode := f.statusCode
	if statusCode == 0 {
		statusCode = http.StatusOK
	}
	return &http.Response{StatusCode: statusCode, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(f.body))}, nil
}

func TestCNQuotaFetcherClassifiesHTTPFailures(t *testing.T) {
	for _, tc := range []struct {
		name        string
		status      int
		body, state string
	}{
		{"unauthorized", 401, "", "failed"}, {"forbidden", 403, "", "failed"},
		{"throttled", 429, "", "error"}, {"unavailable", 500, "", "error"},
		{"business failure", 200, `{"success":false,"remaining":12}`, "error"},
		{"business code is not HTTP status", 200, `{"code":401,"remaining":12}`, "error"},
		{"malformed", 200, `{`, "error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			transport := &t24QuotaTransport{statusCode: tc.status, body: tc.body}
			cfg := &config.Config{}
			cfg.Security.URLAllowlist.Enabled = true
			cfg.Security.URLAllowlist.UpstreamHosts = []string{"open.bigmodel.cn"}
			account := &Account{ID: 88, Platform: PlatformZhipu, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true, Credentials: map[string]any{"account_mode": AccountModeCoding, "api_key": "mock"}}
			repo := &t69MonitorRepo{account: account}
			quota := NewCNProviderQuotaService(repo, NewHTTPCNProviderQuotaFetcher(transport, cfg, nil))
			svc := NewChannelMonitorService(nil, nil, repo, &AccountUsageService{accountRepo: repo, cnQuotaService: quota})
			for i := 0; i < 2; i++ {
				result := svc.quotaUsage(context.Background(), account.Platform, account.ID)
				require.Error(t, result.err)
				require.Equal(t, tc.state, result.usage.Source)
				if tc.state == "failed" {
					require.ErrorIs(t, result.err, errCNQuotaCredential)
				} else {
					require.NotErrorIs(t, result.err, errCNQuotaCredential)
				}
				got := svc.GetQuotaSnapshot(context.Background(), &ChannelMonitor{AccountID: &account.ID, Mode: MonitorModeQuota, Provider: account.Platform})
				require.Equal(t, tc.state, got.State)
				require.Empty(t, got.QuotaSummary)
			}
			require.Equal(t, 1, transport.calls)
			require.Equal(t, int32(1), repo.loads.Load())
			require.Empty(t, quota.cache)
			require.Equal(t, StatusActive, account.Status)
			require.True(t, account.Schedulable)
			require.Nil(t, account.Extra)
		})
	}
}

func TestCNQuotaFetcherUsesOfficialBuiltInEndpoints(t *testing.T) {
	for _, tc := range []struct {
		name, platform, base, wantURL, body string
		credentials                         map[string]any
		wantAuth                            string
	}{
		{
			name: "international kimi", platform: PlatformKimi, base: "https://api.kimi.ai/coding/v1/",
			wantURL:     "https://api.kimi.ai/coding/v1/usages",
			body:        `{"limits":[{"detail":{"limit":100,"remaining":60}}]}`,
			credentials: map[string]any{"account_mode": AccountModeCoding, "base_url": "https://api.kimi.ai/coding/v1/", "api_key": "fake-key"},
			wantAuth:    "Bearer fake-key",
		},
		{
			name: "zhipu team", platform: PlatformZhipu, base: "https://open.bigmodel.cn/api/coding/paas/v4",
			wantURL:     "https://open.bigmodel.cn/api/monitor/usage/quota/limit?type=2",
			body:        `{"success":true,"data":{"level":"team","limits":[{"type":"TOKENS_LIMIT","unit":3,"percentage":14},{"type":"TOKENS_LIMIT","unit":6,"percentage":90}]}}`,
			credentials: map[string]any{"account_mode": AccountModeCoding, "base_url": "https://open.bigmodel.cn/api/coding/paas/v4", "api_key": "fake-key", "zhipu_organization": "org-test", "zhipu_project": "project-test"},
			wantAuth:    "fake-key",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			transport := &t24QuotaTransport{body: tc.body}
			cfg := &config.Config{}
			cfg.Security.URLAllowlist.Enabled = true
			cfg.Security.URLAllowlist.UpstreamHosts = []string{"api.kimi.ai", "open.bigmodel.cn"}
			fetcher := NewHTTPCNProviderQuotaFetcher(transport, cfg, nil)
			account := &Account{ID: 1, Platform: tc.platform, Type: AccountTypeAPIKey, Credentials: tc.credentials}
			snapshot, err := fetcher.FetchQuota(context.Background(), account)
			require.NoError(t, err)
			require.Equal(t, tc.wantURL, transport.request.URL.String())
			require.Equal(t, tc.wantAuth, transport.request.Header.Get("Authorization"))
			require.True(t, HTTPUpstreamRedirectsDisabled(transport.request.Context()))
			if tc.platform == PlatformZhipu {
				require.Equal(t, "org-test", transport.request.Header.Get("bigmodel-organization"))
				require.Equal(t, "project-test", transport.request.Header.Get("bigmodel-project"))
				require.Len(t, snapshot.Tiers, 2)
				require.Equal(t, "5h", snapshot.Tiers[0].Window)
				require.Equal(t, "weekly", snapshot.Tiers[1].Window)
			} else {
				require.Len(t, snapshot.Tiers, 1)
				require.Equal(t, 40.0, snapshot.Tiers[0].UsedPercent)
			}
		})
	}
}

func TestCNQuotaFetcherManualURLOverridesBuiltIn(t *testing.T) {
	transport := &t24QuotaTransport{body: `{"remaining":8}`}
	cfg := &config.Config{}
	cfg.Security.URLAllowlist.Enabled = true
	cfg.Security.URLAllowlist.UpstreamHosts = []string{"custom.example.test"}
	fetcher := NewHTTPCNProviderQuotaFetcher(transport, cfg, nil)
	account := &Account{Platform: PlatformKimi, Type: AccountTypeAPIKey, Credentials: map[string]any{
		"account_mode": AccountModeCoding, "base_url": "https://api.kimi.ai/coding/v1", "api_key": "fake-key",
		"quota_url": "https://custom.example.test/manual-quota", "balance_url": "https://ignored.example.test/balance",
	}}
	snapshot, err := fetcher.FetchQuota(context.Background(), account)
	require.NoError(t, err)
	require.Equal(t, "https://custom.example.test/manual-quota", transport.request.URL.String())
	require.Equal(t, float64(8), *snapshot.Remaining)
}

func TestCNQuotaFetcherSSRFChecksBuiltInEndpoint(t *testing.T) {
	transport := &t24QuotaTransport{body: `{"limits":[]}`}
	cfg := &config.Config{}
	cfg.Security.URLAllowlist.Enabled = true
	cfg.Security.URLAllowlist.UpstreamHosts = []string{"api.kimi.com"}
	fetcher := NewHTTPCNProviderQuotaFetcher(transport, cfg, nil)
	account := &Account{Platform: PlatformKimi, Type: AccountTypeAPIKey, Credentials: map[string]any{
		"account_mode": AccountModeCoding, "base_url": "https://api.kimi.ai/coding/v1", "api_key": "fake-key",
	}}
	_, err := fetcher.FetchQuota(context.Background(), account)
	require.Equal(t, http.StatusForbidden, infraerrors.Code(err))
	require.Equal(t, cnQuotaURLRejected, infraerrors.Reason(err))
	require.Nil(t, transport.request)
}

func TestCNQuotaTierParsingAndURLDerivation(t *testing.T) {
	for _, tc := range []struct{ base, want string }{
		{"https://api.kimi.ai/coding", "https://api.kimi.ai/coding/v1/usages"},
		{"https://api.kimi.ai/coding/", "https://api.kimi.ai/coding/v1/usages"},
		{"https://api.kimi.ai/coding/v1", "https://api.kimi.ai/coding/v1/usages"},
		{"https://api.kimi.ai/coding/v1/", "https://api.kimi.ai/coding/v1/usages"},
	} {
		require.Equal(t, tc.want, kimiQuotaURL(tc.base))
	}
	body := []byte(`{"limits":[{"detail":{"limit":100,"remaining":25,"resetTime":"2026-12-11T00:00:00Z"}}],"usage":{"limit":400,"remaining":100,"resetTime":"2026-12-18T00:00:00Z"}}`)
	tiers := parseCNCodingTiers(PlatformKimi, body)
	require.Len(t, tiers, 2)
	require.Equal(t, "5h", tiers[0].Window)
	require.Equal(t, 75.0, tiers[0].UsedPercent)
	require.Equal(t, "weekly", tiers[1].Window)
	require.Equal(t, 75.0, tiers[1].UsedPercent)
}

func TestZhipuCodingPlanCreditWindowsAndFallback(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		want       []float64
	}{
		{"credit units before reset order", `{"limits":[{"type":"CREDIT_LIMIT","unit":6,"percentage":90,"nextResetTime":1800000000000},{"type":"CREDIT_LIMIT","unit":3,"percentage":14,"nextResetTime":1900000000000}]}`, []float64{14, 90}},
		{"tokens exclude credits", `{"limits":[{"type":"CREDIT_LIMIT","unit":6,"percentage":90},{"type":"TOKENS_LIMIT","unit":3,"percentage":14}]}`, []float64{14}},
		{"unknown units sort by reset", `{"limits":[{"type":"CREDIT_LIMIT","percentage":90,"nextResetTime":1900000000000},{"type":"CREDIT_LIMIT","percentage":14,"nextResetTime":1800000000000}]}`, []float64{14, 90}},
		{"explicit unit keeps slot", `{"limits":[{"type":"TOKENS_LIMIT","unit":6,"percentage":90,"nextResetTime":1800000000000},{"type":"TOKENS_LIMIT","percentage":14,"nextResetTime":1900000000000}]}`, []float64{14, 90}},
		{"duplicate unit is not weekly", `{"limits":[{"type":"TOKENS_LIMIT","unit":3,"percentage":14},{"type":"TOKENS_LIMIT","unit":3,"percentage":90}]}`, []float64{14}},
		{"string percentage", `{"limits":[{"type":"CREDIT_LIMIT","unit":3,"percentage":"14"},{"type":"CREDIT_LIMIT","unit":6,"percentage":"90"}]}`, []float64{14, 90}},
		{"malformed percentages are unknown", `{"limits":[{"type":"CREDIT_LIMIT","unit":3,"percentage":"invalid"},{"type":"CREDIT_LIMIT","unit":6,"percentage":"NaN"}]}`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tiers := parseZhipuTokenTiers(gjson.Parse(tc.body))
			require.Len(t, tiers, len(tc.want))
			for i, percent := range tc.want {
				require.Equal(t, []string{"5h", "weekly"}[i], tiers[i].Window)
				require.Equal(t, percent, tiers[i].UsedPercent)
			}
		})
	}
}

func TestCNCodingResetFormats(t *testing.T) {
	want := time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)
	for _, raw := range []string{`"2026-12-11T00:00:00Z"`, `"2026-12-11T08:00:00+08:00"`, `1796947200`, `1796947200000`, `"1796947200000"`} {
		reset := cnCodingReset(gjson.Parse(raw))
		require.NotNil(t, reset, raw)
		require.Equal(t, want, *reset, raw)
	}
	for _, raw := range []string{`null`, `true`, `0`, `-1`, `"not-a-date"`} {
		require.Nil(t, cnCodingReset(gjson.Parse(raw)), raw)
	}
}

func TestCNQuotaFetcherDefaultPlansAndPersonalZhipu(t *testing.T) {
	for _, tc := range []struct{ platform, base, wantURL, wantAuth, body string }{
		{PlatformKimi, "", "https://api.kimi.com/coding/v1/usages", "Bearer fake-key", `{"usage":{"limit":100,"remaining":80}}`},
		{PlatformZhipu, "", "https://open.bigmodel.cn/api/monitor/usage/quota/limit", "fake-key", `{"success":true,"data":{"limits":[{"type":"CREDIT_LIMIT","unit":3,"percentage":20}]}}`},
		{PlatformZhipu, "https://api.z.ai/api/coding/paas/v4/", "https://api.z.ai/api/monitor/usage/quota/limit", "fake-key", `{"data":{"limits":[{"type":"TOKENS_LIMIT","unit":3,"percentage":20}]}}`},
	} {
		t.Run(tc.platform+tc.base, func(t *testing.T) {
			transport := &t24QuotaTransport{body: tc.body}
			cfg := &config.Config{}
			cfg.Security.URLAllowlist.Enabled = true
			cfg.Security.URLAllowlist.UpstreamHosts = []string{"api.kimi.com", "open.bigmodel.cn", "api.z.ai"}
			account := &Account{Platform: tc.platform, Type: AccountTypeAPIKey, Credentials: map[string]any{
				"account_mode": AccountModeCoding, "api_key": "fake-key", "base_url": tc.base,
				"zhipu_project": "ignored-without-organization",
			}}
			snapshot, err := NewHTTPCNProviderQuotaFetcher(transport, cfg, nil).FetchQuota(context.Background(), account)
			require.NoError(t, err)
			require.Equal(t, tc.wantURL, transport.request.URL.String())
			require.Equal(t, tc.wantAuth, transport.request.Header.Get("Authorization"))
			require.Empty(t, transport.request.Header.Get("bigmodel-organization"))
			require.Empty(t, transport.request.Header.Get("bigmodel-project"))
			require.Len(t, snapshot.Tiers, 1)
		})
	}
}

func TestCNQuotaFetcherManualBalanceRetainsGenericContract(t *testing.T) {
	transport := &t24QuotaTransport{body: `{"remaining":8}`}
	cfg := &config.Config{}
	cfg.Security.URLAllowlist.Enabled = true
	cfg.Security.URLAllowlist.UpstreamHosts = []string{"custom.example.test"}
	account := &Account{Platform: PlatformZhipu, Type: AccountTypeAPIKey, Credentials: map[string]any{
		"account_mode": AccountModeCoding, "api_key": "fake-key", "quota_url": " ",
		"balance_url": "https://custom.example.test/balance", "zhipu_organization": "org-test", "zhipu_project": "proj-test",
	}}
	_, err := NewHTTPCNProviderQuotaFetcher(transport, cfg, nil).FetchQuota(context.Background(), account)
	require.NoError(t, err)
	require.Equal(t, "https://custom.example.test/balance", transport.request.URL.String())
	require.Equal(t, "Bearer fake-key", transport.request.Header.Get("Authorization"))
	require.Empty(t, transport.request.Header.Get("bigmodel-organization"))
	require.Empty(t, transport.request.Header.Get("bigmodel-project"))
}

func TestCNQuotaFetcherInvalidManualURLDoesNotFallBack(t *testing.T) {
	transport := &t24QuotaTransport{body: `{"remaining":8}`}
	cfg := &config.Config{}
	cfg.Security.URLAllowlist.Enabled = true
	cfg.Security.URLAllowlist.UpstreamHosts = []string{"api.kimi.com", "127.0.0.1"}
	account := &Account{Platform: PlatformKimi, Type: AccountTypeAPIKey, Credentials: map[string]any{
		"account_mode": AccountModeCoding, "api_key": "fake-key", "quota_url": "https://127.0.0.1/quota",
	}}
	_, err := NewHTTPCNProviderQuotaFetcher(transport, cfg, nil).FetchQuota(context.Background(), account)
	require.Equal(t, http.StatusForbidden, infraerrors.Code(err))
	require.Equal(t, cnQuotaURLRejected, infraerrors.Reason(err))
	require.Nil(t, transport.request)
	account.ID = 100
	repo := &t69MonitorRepo{account: account}
	quota := NewCNProviderQuotaService(repo, NewHTTPCNProviderQuotaFetcher(transport, cfg, nil))
	monitor := NewChannelMonitorService(nil, nil, repo, &AccountUsageService{accountRepo: repo, cnQuotaService: quota})
	got := monitor.GetQuotaSnapshot(context.Background(), &ChannelMonitor{Provider: account.Platform, Mode: MonitorModeQuota, AccountID: &account.ID})
	require.Equal(t, "error", got.State, "local URL policy rejection is not an upstream HTTP 403")
	require.Zero(t, transport.calls)
}

func TestCNCodingUsagePreservesWindowsThroughQuotaCache(t *testing.T) {
	transport := &t24QuotaTransport{body: `{"success":true,"data":{"limits":[{"type":"CREDIT_LIMIT","unit":6,"percentage":90,"nextResetTime":1800000000000},{"type":"CREDIT_LIMIT","unit":3,"percentage":14,"nextResetTime":1900000000000}]}}`}
	cfg := &config.Config{}
	cfg.Security.URLAllowlist.Enabled = true
	cfg.Security.URLAllowlist.UpstreamHosts = []string{"open.bigmodel.cn"}
	quota := NewCNProviderQuotaService(nil, NewHTTPCNProviderQuotaFetcher(transport, cfg, nil))
	usage := &AccountUsageService{cnQuotaService: quota, cnBalanceService: NewCNProviderBalanceService(quota)}
	account := &Account{ID: 24, Platform: PlatformZhipu, Type: AccountTypeAPIKey, Credentials: map[string]any{
		"account_mode": AccountModeCoding, "api_key": "fake-key", "zhipu_organization": "org-test",
	}}
	info, err := usage.getUsageForAccount(context.Background(), account, true, false)
	require.NoError(t, err)
	require.Equal(t, "fresh", info.Source)
	require.Equal(t, 14.0, info.FiveHour.Utilization)
	require.Equal(t, 90.0, info.SevenDay.Utilization)
	require.True(t, info.SevenDay.ResetsAt.Before(*info.FiveHour.ResetsAt))
	// Rehydrate the durable JSON representation, as after a process restart.
	snapshot, err := quota.GetSnapshot(context.Background(), account, false)
	require.NoError(t, err)
	account.Extra = map[string]any{CNQuotaSnapshotExtraKey: decodeCNQuotaSnapshot(snapshot)}
	usage.cnBalanceService = nil
	usage.cnQuotaService = NewCNProviderQuotaService(nil, nil)
	cached, err := usage.getUsageForAccount(context.Background(), account, false, false)
	require.NoError(t, err)
	require.Equal(t, info.FiveHour, cached.FiveHour)
	require.Equal(t, info.SevenDay, cached.SevenDay)
}

func TestCNQuotaFetcherRejectsZhipuBusinessError(t *testing.T) {
	transport := &t24QuotaTransport{body: `{"success":false,"data":{"limits":[{"type":"TOKENS_LIMIT","unit":3,"percentage":20}]}}`}
	account := &Account{Platform: PlatformZhipu, Type: AccountTypeAPIKey, Credentials: map[string]any{"account_mode": AccountModeCoding}}
	_, err := NewHTTPCNProviderQuotaFetcher(transport, &config.Config{}, nil).FetchQuota(context.Background(), account)
	require.EqualError(t, err, "zhipu quota response reported failure")
}
