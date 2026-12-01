//go:build unit

package service

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type grokAccountTestResponseBody struct {
	io.Reader
	reads  int
	closed bool
}

func (b *grokAccountTestResponseBody) Read(p []byte) (int, error) {
	b.reads++
	return b.Reader.Read(p)
}

func (b *grokAccountTestResponseBody) Close() error {
	b.closed = true
	return nil
}

func TestGrokTestResponseErrorAC84BoundedReplay(t *testing.T) {
	t.Run("oversized body keeps unread suffix", func(t *testing.T) {
		payload := `{"error":{"code":"new_sensitive","message":"` + strings.Repeat("x", 2*grokTestTextLimit) + `"}}`
		reader := strings.NewReader(payload)
		original := &grokAccountTestResponseBody{Reader: reader}
		resp := &http.Response{StatusCode: http.StatusForbidden, Body: original}

		require.EqualError(t, grokTestResponseError(resp, "fixture"), "fixture returned 403")
		require.Equal(t, len(payload)-grokTestTextLimit-1, reader.Len())
		replayed, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		require.Equal(t, payload, string(replayed))
		require.NoError(t, resp.Body.Close())
		require.True(t, original.closed)
	})
	t.Run("read error remains visible to response owner", func(t *testing.T) {
		const prefix = `{"error":{"code":"new_sensitive"}}`
		readErr := errors.New("synthetic upstream read error")
		original := &grokAccountTestResponseBody{Reader: io.MultiReader(strings.NewReader(prefix), prefixTerminalErrorReader{err: readErr})}
		resp := &http.Response{StatusCode: http.StatusForbidden, Body: original}

		require.EqualError(t, grokTestResponseError(resp, "fixture"), "fixture returned 403")
		replayed, err := io.ReadAll(resp.Body)
		require.ErrorIs(t, err, readErr)
		require.Equal(t, prefix, string(replayed))
		require.NoError(t, resp.Body.Close())
		require.True(t, original.closed)
	})
}

func TestAccountTestServiceAC84NonSuccessBodyReplayAndCooldownPreserved(t *testing.T) {
	cases := []struct {
		name   string
		mode   string
		status int
		body   string
		want   string
	}{
		{"bad-request", "text", http.StatusBadRequest, `{"error":{"message":"fixture-body-secret"}}`, "Grok Responses API returned 400"},
		{"unauthorized", "text", http.StatusUnauthorized, `{"error":{"message":"fixture-body-secret"}}`, "Grok Responses API returned 401"},
		{"free-limit", "text", http.StatusPaymentRequired, `{"error":{"code":"subscription:free-usage-exhausted","message":"fixture-body-secret credits exhausted"}}`, "Grok Responses API returned 402 (free usage exhausted)"},
		{"policy", "image", http.StatusForbidden, `{"error":{"code":"new_sensitive","message":"fixture-body-secret"}}`, "Grok image test returned 403 (content policy rejected)"},
		{"entitlement", "image", http.StatusForbidden, `{"error":{"code":"entitlement_required","message":"fixture-body-secret policy"}}`, "Grok image test returned 403"},
		{"spending-limit", "video", http.StatusPaymentRequired, `{"error":{"code":"personal-team-blocked:spending-limit","message":"fixture-body-secret"}}`, "Grok video test returned 402 (billing limit reached)"},
		{"ordinary-rate-limit", "search", http.StatusTooManyRequests, `{"error":{"message":"fixture-body-secret"}}`, "Grok Responses API returned 429"},
		{"server-error", "text", http.StatusInternalServerError, `{"error":{"message":"fixture-body-secret"}}`, "Grok Responses API returned 500"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			longCooldown := time.Now().Add(3 * time.Hour)
			account := &Account{
				ID:                     884,
				Name:                   "grok-oauth-ac84",
				Platform:               PlatformGrok,
				Type:                   AccountTypeOAuth,
				Status:                 StatusActive,
				Schedulable:            true,
				Concurrency:            1,
				TempUnschedulableUntil: &longCooldown,
				Credentials: map[string]any{
					"access_token":  "grok-access-token",
					"refresh_token": "grok-refresh-token",
					"expires_at":    time.Now().Add(2 * time.Hour).UTC().Format(time.RFC3339),
				},
			}
			baseRepo := &mockAccountRepoForGemini{accountsByID: map[int64]*Account{account.ID: account}}
			repo := &grokAccountTestRateLimitRepo{mockAccountRepoForGemini: baseRepo}
			body := &grokAccountTestResponseBody{Reader: strings.NewReader(tc.body)}
			upstreamResp := &http.Response{
				StatusCode: tc.status,
				Header:     make(http.Header),
				Body:       body,
			}
			upstream := &httpUpstreamRecorder{resp: upstreamResp}
			svc := &AccountTestService{
				accountRepo:       repo,
				grokTokenProvider: NewGrokTokenProvider(repo, nil),
				httpUpstream:      upstream,
			}
			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)
			c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/admin/accounts/884/test", nil)

			err := svc.TestAccountConnection(c, account.ID, "grok", "", tc.mode)
			require.ErrorContains(t, err, tc.want)
			require.Contains(t, recorder.Body.String(), tc.want)

			require.Positive(t, body.reads)
			require.True(t, body.closed)
			replayed, err := io.ReadAll(upstreamResp.Body)
			require.NoError(t, err)
			require.Equal(t, tc.body, string(replayed))

			require.Zero(t, repo.tempUnschedCalls)
			require.Zero(t, repo.rateLimitedCalls)
			require.Zero(t, repo.updateExtraCalls)
			require.NotNil(t, account.TempUnschedulableUntil)
			require.Equal(t, longCooldown, *account.TempUnschedulableUntil)

			require.NotContains(t, recorder.Body.String(), "fixture-body-secret")
		})
	}
}
