package service

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestFinalizeProxyQualityResult_ScoreAndGrade(t *testing.T) {
	result := &ProxyQualityCheckResult{
		PassedCount:    2,
		WarnCount:      1,
		FailedCount:    1,
		ChallengeCount: 1,
	}

	finalizeProxyQualityResult(result)

	require.Equal(t, 38, result.Score)
	require.Equal(t, "F", result.Grade)
	require.Contains(t, result.Summary, "通过 2 项")
	require.Contains(t, result.Summary, "告警 1 项")
	require.Contains(t, result.Summary, "失败 1 项")
	require.Contains(t, result.Summary, "挑战 1 项")
}

// proxyQualityStubClient returns an http.Client whose transport serves handler
// in memory, so tests never open a socket.
func proxyQualityStubClient(handler http.HandlerFunc) *http.Client {
	return &http.Client{Transport: proxyQualityStubTransport{handler: handler}}
}

type proxyQualityStubTransport struct {
	handler http.HandlerFunc
}

func (s proxyQualityStubTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Body != nil {
		defer req.Body.Close()
	}
	if req.URL.Scheme != "https" || req.URL.Host != "proxy-quality.invalid" || req.Method != http.MethodGet {
		return nil, fmt.Errorf("unexpected proxy quality fixture request: %s %s", req.Method, req.URL.Redacted())
	}
	if err := req.Context().Err(); err != nil {
		return nil, err
	}
	rec := httptest.NewRecorder()
	s.handler(rec, req)
	resp := rec.Result()
	resp.Request = req
	return resp, nil
}

func TestRunProxyQualityTarget_CloudflareChallenge(t *testing.T) {
	client := proxyQualityStubClient(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Header().Set("cf-ray", "test-ray-123")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte("<!DOCTYPE html><title>Just a moment...</title><script>window._cf_chl_opt={};</script>"))
	})

	target := proxyQualityTarget{
		Target: "openai",
		URL:    "https://proxy-quality.invalid/v1/models",
		Method: http.MethodGet,
		AllowedStatuses: map[int]struct{}{
			http.StatusUnauthorized: {},
		},
	}

	item := runProxyQualityTarget(context.Background(), client, target)
	require.Equal(t, "challenge", item.Status)
	require.Equal(t, http.StatusForbidden, item.HTTPStatus)
	require.Equal(t, "test-ray-123", item.CFRay)
}

func TestRunProxyQualityTarget_AllowedStatuses(t *testing.T) {
	target := proxyQualityTarget{
		Target: "test",
		URL:    "https://proxy-quality.invalid/v1/models",
		Method: http.MethodGet,
		AllowedStatuses: map[int]struct{}{
			http.StatusOK:               {},
			http.StatusUnauthorized:     {},
			http.StatusMethodNotAllowed: {},
		},
	}
	for _, tc := range []struct {
		code            int
		status, message string
	}{
		{http.StatusOK, "pass", "HTTP 200"},
		{http.StatusUnauthorized, "pass", "HTTP 401（目标可达）"},
		{http.StatusMethodNotAllowed, "pass", "HTTP 405（目标可达）"},
		{http.StatusNoContent, "warn", "非预期状态码: 204"},
		{http.StatusForbidden, "warn", "非预期状态码: 403"},
		{http.StatusTooManyRequests, "warn", "目标返回 429，可能存在频控"},
	} {
		t.Run(http.StatusText(tc.code), func(t *testing.T) {
			client := proxyQualityStubClient(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.code)
			})
			item := runProxyQualityTarget(context.Background(), client, target)
			require.Equal(t, tc.code, item.HTTPStatus)
			require.Equal(t, tc.status, item.Status)
			require.Equal(t, tc.message, item.Message)
		})
	}
}

func TestProxyQualityTargetsIncludesGrok(t *testing.T) {
	var grokTarget *proxyQualityTarget
	for i := range proxyQualityTargets {
		if proxyQualityTargets[i].Target == "grok" {
			grokTarget = &proxyQualityTargets[i]
			break
		}
	}
	require.NotNil(t, grokTarget)
	require.Equal(t, "https://api.x.ai/v1/models", grokTarget.URL)
	require.Equal(t, http.MethodGet, grokTarget.Method)
	require.Contains(t, grokTarget.AllowedStatuses, http.StatusUnauthorized)
}
