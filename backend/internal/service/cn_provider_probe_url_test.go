package service

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/stretchr/testify/require"
)

func TestCNProbeURLPolicy(t *testing.T) {
	cfg := &config.Config{}
	const allowed = "https://quota.example.test/probe"
	const private = "https://127.0.0.1/probe"
	cfg.Security.URLAllowlist.UpstreamHosts = []string{"quota.example.test", "127.0.0.1"}
	for _, tc := range []struct {
		name                       string
		endpoint                   string
		allowlist, private, httpOK bool
		valid                      bool
	}{
		{"allowed HTTPS", allowed, true, false, false, true},
		{"unlisted", "https://other.example.test/probe", true, false, false, false},
		{"private rejected", private, true, false, false, false},
		{"private explicitly allowed", private, true, true, false, true},
		{"allowlist requires HTTPS", "http://quota.example.test/probe", true, false, true, false},
		{"format-only HTTPS", allowed, false, false, false, true},
		{"insecure denied", "http://quota.example.test/probe", false, false, false, false},
		{"insecure enabled", "http://quota.example.test/probe", false, false, true, true},
		{"relative rejected", "/probe", false, false, true, false},
		{"credentials rejected", "https://sentinel-user:sentinel-pass@quota.example.test/probe", true, false, false, false},
		{"credentials rejected format-only", "https://sentinel-user:sentinel-pass@quota.example.test/probe", false, false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg.Security.URLAllowlist.Enabled = tc.allowlist
			cfg.Security.URLAllowlist.AllowPrivateHosts = tc.private
			cfg.Security.URLAllowlist.AllowInsecureHTTP = tc.httpOK
			out, err := cnValidateProbeURL(cfg, tc.endpoint)
			if tc.valid {
				require.NoError(t, err)
				require.Equal(t, tc.endpoint, out)
			} else {
				require.ErrorIs(t, err, errCNProbeURLRejected)
				require.Empty(t, out)
			}
		})
	}
	_, err := cnValidateProbeURL(nil, allowed)
	require.ErrorIs(t, err, errCNProbeURLRejected)
}

type cnProbeTransportSpy struct {
	HTTPUpstream
	requests []*http.Request
}

func (s *cnProbeTransportSpy) DoWithTLS(req *http.Request, _ string, _ int64, _ int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	s.requests = append(s.requests, req)
	return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"remaining":12}`))}, nil
}

func TestCNProbeURLRejectionNeverUsesTransport(t *testing.T) {
	cfg := &config.Config{}
	cfg.Security.URLAllowlist.Enabled = true
	cfg.Security.URLAllowlist.UpstreamHosts = []string{"quota.example.test"}
	spy := &cnProbeTransportSpy{}
	quota := NewCNProviderQuotaService(nil, NewHTTPCNProviderQuotaFetcher(spy, cfg, nil))
	balance := NewCNProviderBalanceService(quota)
	for idx, platform := range []string{PlatformKimi, PlatformZhipu, PlatformDeepSeek} {
		t.Run(platform, func(t *testing.T) {
			account := &Account{ID: int64(idx + 1), Platform: platform, Type: AccountTypeAPIKey, Credentials: map[string]any{
				"api_key": "test-key-not-for-output", "balance_url": "https://invalid.example.test/probe?secret=synthetic-query-secret",
			}}
			snap, err := quota.GetSnapshot(context.Background(), account, true)
			require.Equal(t, http.StatusForbidden, infraerrors.Code(err))
			require.Equal(t, cnQuotaURLRejected, infraerrors.Reason(err))
			require.Contains(t, snap.Error, errCNProbeURLRejected.Error())
			require.NotContains(t, snap.Error, "synthetic-query-secret")
			require.NotContains(t, err.Error(), "synthetic-query-secret")
			require.NotContains(t, err.Error(), "test-key-not-for-output")
			_, _, err = balance.GetBalance(context.Background(), account, false)
			require.Equal(t, http.StatusForbidden, infraerrors.Code(err))
			require.Equal(t, cnBalanceURLRejected, infraerrors.Reason(err))
			require.Len(t, spy.requests, idx)

			account.Credentials["balance_url"] = "https://quota.example.test/probe"
			remaining, _, err := balance.GetBalance(context.Background(), account, true)
			require.NoError(t, err)
			require.NotNil(t, remaining)
			require.Equal(t, float64(12), *remaining)
			require.Len(t, spy.requests, idx+1)
			require.True(t, HTTPUpstreamRedirectsDisabled(spy.requests[idx].Context()))
		})
	}
}
