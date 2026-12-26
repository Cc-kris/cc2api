package service

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
)

// ollamaFetcherUpstreamStub records every request and answers with a canned
// response. It never opens a socket, so the official host stays offline.
type ollamaFetcherUpstreamStub struct {
	mu     sync.Mutex
	reqs   []*http.Request
	status int
	body   string
	err    error
}

func (s *ollamaFetcherUpstreamStub) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reqs = append(s.reqs, req)
	if s.err != nil {
		return nil, s.err
	}
	status := s.status
	if status == 0 {
		status = http.StatusOK
	}
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{},
		Body:       io.NopCloser(strings.NewReader(s.body)),
		Request:    req,
	}, nil
}

func (s *ollamaFetcherUpstreamStub) DoWithTLS(req *http.Request, proxyURL string, accountID int64, concurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return s.Do(req, proxyURL, accountID, concurrency)
}

func (s *ollamaFetcherUpstreamStub) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.reqs)
}

func ollamaFetcherTestAccount(sessionCookie string) *Account {
	account := ollamaProbeTestAccount(21, "key-fetch")
	account.Platform = PlatformOpenAI
	if sessionCookie != "" {
		account.Credentials[OllamaCloudSessionCookieCredential] = sessionCookie
	}
	return account
}

func TestHTTPOllamaCloudUsageFetcherParsesOfficialSettingsPage(t *testing.T) {
	page, err := os.ReadFile("testdata/ollama_settings_usage.html")
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	upstream := &ollamaFetcherUpstreamStub{body: string(page)}
	fetcher := NewHTTPOllamaCloudUsageFetcher(upstream)

	data, err := fetcher.FetchUsage(context.Background(), ollamaFetcherTestAccount("sess-abc"))
	if err != nil {
		t.Fatalf("FetchUsage: %v", err)
	}
	if !ollamaCloudUsageDataPresent(data) {
		t.Fatalf("expected parsed windows, got %+v", data)
	}
	if upstream.count() != 1 {
		t.Fatalf("expected exactly one upstream call, got %d", upstream.count())
	}
	req := upstream.reqs[0]
	if req.URL.Scheme != "https" || req.URL.Host != "ollama.com" || req.URL.Path != "/settings" {
		t.Fatalf("request must target the fixed official settings URL, got %s", req.URL.String())
	}
	if got := req.Header.Get("Cookie"); got != "sess-abc" {
		t.Fatalf("session cookie not sent, got %q", got)
	}
}

func TestHTTPOllamaCloudUsageFetcherSkipsIneligibleAccounts(t *testing.T) {
	upstream := &ollamaFetcherUpstreamStub{body: "<html></html>"}
	fetcher := NewHTTPOllamaCloudUsageFetcher(upstream)

	cn := ollamaFetcherTestAccount("sess-abc")
	cn.Credentials["base_url"] = "https://api.moonshot.cn"
	look := ollamaFetcherTestAccount("sess-abc")
	look.Credentials["base_url"] = "https://ollama.com.evil.example"
	oauth := ollamaFetcherTestAccount("sess-abc")
	oauth.Type = AccountTypeOAuth

	for name, account := range map[string]*Account{"cn": cn, "look-alike": look, "oauth": oauth} {
		if _, err := fetcher.FetchUsage(context.Background(), account); err == nil {
			t.Fatalf("%s account must be rejected", name)
		}
	}
	if upstream.count() != 0 {
		t.Fatalf("ineligible accounts reached the network %d times", upstream.count())
	}
}

func TestHTTPOllamaCloudUsageFetcherMissingSessionIsUnauthorized(t *testing.T) {
	upstream := &ollamaFetcherUpstreamStub{body: "<html></html>"}
	fetcher := NewHTTPOllamaCloudUsageFetcher(upstream)

	_, err := fetcher.FetchUsage(context.Background(), ollamaFetcherTestAccount(""))
	if !errors.Is(err, errOllamaCloudUsageUnauthorizedHTML) {
		t.Fatalf("missing session should map to unauthorized, got %v", err)
	}
	if upstream.count() != 0 {
		t.Fatal("request must not be sent without a session")
	}
}

func TestHTTPOllamaCloudUsageFetcherSignInPageIsUnauthorized(t *testing.T) {
	upstream := &ollamaFetcherUpstreamStub{body: "<html><body>Sign in to Ollama</body></html>"}
	fetcher := NewHTTPOllamaCloudUsageFetcher(upstream)

	_, err := fetcher.FetchUsage(context.Background(), ollamaFetcherTestAccount("sess-abc"))
	if !errors.Is(err, errOllamaCloudUsageUnauthorizedHTML) {
		t.Fatalf("sign-in page should map to unauthorized, got %v", err)
	}
}

func TestHTTPOllamaCloudUsageFetcherNon2xxIsError(t *testing.T) {
	upstream := &ollamaFetcherUpstreamStub{status: http.StatusTooManyRequests, body: "slow down"}
	fetcher := NewHTTPOllamaCloudUsageFetcher(upstream)

	data, err := fetcher.FetchUsage(context.Background(), ollamaFetcherTestAccount("sess-abc"))
	if err == nil || data != nil {
		t.Fatalf("non-2xx must fail without data, got data=%+v err=%v", data, err)
	}
	if errors.Is(err, errOllamaCloudUsageUnauthorizedHTML) {
		t.Fatal("non-2xx must not be reported as unauthorized")
	}
}

func TestHTTPOllamaCloudUsageFetcherTransportErrorPropagates(t *testing.T) {
	boom := errors.New("dial timeout")
	fetcher := NewHTTPOllamaCloudUsageFetcher(&ollamaFetcherUpstreamStub{err: boom})

	_, err := fetcher.FetchUsage(context.Background(), ollamaFetcherTestAccount("sess-abc"))
	if !errors.Is(err, boom) {
		t.Fatalf("transport error should propagate, got %v", err)
	}
}
