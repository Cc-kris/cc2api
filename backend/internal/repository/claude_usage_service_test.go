package repository

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/httpclient"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
)

const (
	claudeUsageFixtureHost  = "claude-usage-fixture.invalid"
	claudeUsageFixtureURL   = "http://" + claudeUsageFixtureHost + "/api/oauth/usage"
	claudeUsageFixtureToken = "fixture-claude-usage-token"
)

type ClaudeUsageServiceSuite struct {
	suite.Suite
}

// newClaudeUsageFixture runs normal HTTP request/response handling on httptest's
// in-memory network. The adapter rejects unexpected requests without fallback.
func newClaudeUsageFixture(t *testing.T, handler http.HandlerFunc) *claudeUsageService {
	t.Helper()
	server := httptest.NewTestServer(t, handler)
	transport := server.Client().Transport
	return &claudeUsageService{
		usageURL: claudeUsageFixtureURL,
		httpClientFactory: func(opts httpclient.Options) (*http.Client, error) {
			if opts != (httpclient.Options{Timeout: 30 * time.Second, ValidateResolvedIP: true}) {
				return nil, errors.New("unexpected Claude usage fixture client options")
			}
			return &http.Client{
				Timeout: opts.Timeout,
				Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
					if r.Method != http.MethodGet || r.URL.String() != claudeUsageFixtureURL || r.Host != claudeUsageFixtureHost || r.Body != nil {
						if r.Body != nil {
							_ = r.Body.Close()
						}
						return nil, errors.New("unexpected Claude usage fixture request")
					}
					return transport.RoundTrip(r)
				}),
			}, nil
		},
	}
}

func (s *ClaudeUsageServiceSuite) TestFetchUsage_Success() {
	t := s.T()
	captured := make(chan http.Header, 1)
	fetcher := newClaudeUsageFixture(t, func(w http.ResponseWriter, r *http.Request) {
		captured <- r.Header.Clone()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{
  "five_hour": {"utilization": 12.5, "resets_at": "2025-01-01T00:00:00Z"},
  "seven_day": {"utilization": 34.0, "resets_at": "2025-01-08T00:00:00Z"},
  "seven_day_sonnet": {"utilization": 56.0, "resets_at": "2025-01-08T00:00:00Z"}
}`)
	})

	resp, err := fetcher.FetchUsage(t.Context(), claudeUsageFixtureToken, "")
	require.NoError(t, err, "FetchUsage")
	require.Equal(t, 12.5, resp.FiveHour.Utilization, "FiveHour utilization mismatch")
	require.Equal(t, 34.0, resp.SevenDay.Utilization, "SevenDay utilization mismatch")
	require.Equal(t, 56.0, resp.SevenDaySonnet.Utilization, "SevenDaySonnet utilization mismatch")

	select {
	case header := <-captured:
		require.True(t, header.Get("Authorization") == "Bearer "+claudeUsageFixtureToken, "Authorization header mismatch")
		require.Equal(t, "oauth-2025-04-20", header.Get("anthropic-beta"), "anthropic-beta header mismatch")
		require.Equal(t, "application/json, text/plain, */*", header.Get("Accept"))
		require.Equal(t, "application/json", header.Get("Content-Type"))
		require.Equal(t, defaultUsageUserAgent, header.Get("User-Agent"))
	default:
		t.Fatal("usage request did not reach the fixture")
	}
}

func (s *ClaudeUsageServiceSuite) TestFetchUsage_NonOK() {
	t := s.T()
	fetcher := newClaudeUsageFixture(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, "nope")
	})

	resp, err := fetcher.FetchUsage(t.Context(), claudeUsageFixtureToken, "")
	require.Nil(t, resp)
	require.ErrorContains(t, err, "status 401")
	require.ErrorContains(t, err, "nope")
	require.Equal(t, "UPSTREAM_ERROR", infraerrors.Reason(err))
	require.False(t, stringsContainsFixtureToken(err), "error includes fixture Authorization token")
}

func (s *ClaudeUsageServiceSuite) TestFetchUsage_BadJSON() {
	t := s.T()
	fetcher := newClaudeUsageFixture(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, "not-json")
	})

	resp, err := fetcher.FetchUsage(t.Context(), claudeUsageFixtureToken, "")
	require.Nil(t, resp)
	require.ErrorContains(t, err, "decode response failed")
	require.False(t, stringsContainsFixtureToken(err), "error includes fixture Authorization token")
}

func (s *ClaudeUsageServiceSuite) TestFetchUsage_ContextCancel() {
	t := s.T()
	watchdog, stop := context.WithTimeout(t.Context(), 5*time.Second)
	defer stop()
	started := make(chan struct{})
	serverErr := make(chan error, 1)
	fetcher := newClaudeUsageFixture(t, func(_ http.ResponseWriter, r *http.Request) {
		close(started)
		select {
		case <-r.Context().Done():
			serverErr <- r.Context().Err()
		case <-watchdog.Done():
			serverErr <- watchdog.Err()
		}
	})

	ctx, cancel := context.WithCancel(watchdog)
	defer cancel()
	type result struct {
		resp *service.ClaudeUsageResponse
		err  error
	}
	done := make(chan result, 1)
	go func() {
		resp, err := fetcher.FetchUsage(ctx, claudeUsageFixtureToken, "")
		done <- result{resp, err}
	}()

	select {
	case <-started:
		cancel()
	case <-done:
		t.Fatal("usage request returned before reaching the fixture")
	case <-watchdog.Done():
		t.Fatal("usage request did not reach the fixture")
	}
	select {
	case got := <-done:
		require.Nil(t, got.resp)
		require.ErrorIs(t, got.err, context.Canceled)
		require.ErrorContains(t, got.err, "request failed")
		require.False(t, stringsContainsFixtureToken(got.err), "error includes fixture Authorization token")
	case <-watchdog.Done():
		t.Fatal("usage request did not finish on cancellation")
	}
	select {
	case err := <-serverErr:
		require.ErrorIs(t, err, context.Canceled)
	case <-watchdog.Done():
		t.Fatal("fixture did not observe request cancellation")
	}
}

func (s *ClaudeUsageServiceSuite) TestFetchUsage_InvalidProxyReturnsError() {
	fetcher := &claudeUsageService{
		usageURL:          claudeUsageFixtureURL,
		allowPrivateHosts: true,
	}

	_, err := fetcher.FetchUsage(s.T().Context(), claudeUsageFixtureToken, "://bad-proxy-url")
	require.ErrorContains(s.T(), err, "create http client failed")
	require.False(s.T(), stringsContainsFixtureToken(err), "error includes fixture Authorization token")
}

// Report an accidental credential disclosure without reprinting the error.
func stringsContainsFixtureToken(err error) bool {
	return err != nil && strings.Contains(err.Error(), claudeUsageFixtureToken)
}

func TestClaudeUsageServiceSuite(t *testing.T) {
	suite.Run(t, new(ClaudeUsageServiceSuite))
}
