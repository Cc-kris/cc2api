package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"golang.org/x/net/http/httpguts"
)

// OllamaCloudSessionCookieCredential holds the browser session cookie that the
// official settings page needs. The API key cannot read the settings page, so
// the session is a separate credential.
const OllamaCloudSessionCookieCredential = "session_cookie"

// ollamaCloudUsageBodyLimit caps the settings page read. Usage pages are small,
// so a larger body is treated as unexpected and cut off.
const ollamaCloudUsageBodyLimit = 1 << 20

const ollamaCloudUsageRequestTimeout = 15 * time.Second

// HTTPOllamaCloudUsageFetcher pulls https://ollama.com/settings through the
// shared HTTP upstream port. Requests go only to the fixed official URL, and
// redirects are disabled so credentials never follow a Location header.
type HTTPOllamaCloudUsageFetcher struct {
	httpUpstream HTTPUpstream
}

// NewHTTPOllamaCloudUsageFetcher builds the production fetcher.
func NewHTTPOllamaCloudUsageFetcher(httpUpstream HTTPUpstream) *HTTPOllamaCloudUsageFetcher {
	return &HTTPOllamaCloudUsageFetcher{httpUpstream: httpUpstream}
}

// FetchUsage fetches and parses the official usage page for one account. It
// refuses every account that IsOllamaCloudUsageAccount rejects, so CN or
// look-alike accounts never reach the network.
func (f *HTTPOllamaCloudUsageFetcher) FetchUsage(ctx context.Context, account *Account) (*OllamaCloudUsageData, error) {
	if f == nil || f.httpUpstream == nil || account == nil {
		return nil, errors.New("ollama usage fetcher unavailable")
	}
	if !IsOllamaCloudUsageAccount(account) {
		return nil, errors.New("account is not an official Ollama Cloud API key account")
	}
	target, err := url.Parse(ollamaCloudUsageSettingsURL)
	if err != nil || !isExactOllamaCloudSettingsURL(target) {
		return nil, errors.New("ollama usage target is invalid")
	}
	session, _ := account.Credentials[OllamaCloudSessionCookieCredential].(string)
	session = strings.TrimSpace(session)
	if session == "" || !httpguts.ValidHeaderFieldValue(session) {
		return nil, errOllamaCloudUsageUnauthorizedHTML
	}

	ctx, cancel := context.WithTimeout(ctx, ollamaCloudUsageRequestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(WithHTTPUpstreamRedirectsDisabled(ctx), http.MethodGet, target.String(), nil)
	if err != nil {
		return nil, fmt.Errorf("build ollama usage request: %w", err)
	}
	req.Header.Set("Accept", "text/html")
	req.Header.Set("Cookie", session)

	proxyURL := ""
	if account.Proxy != nil {
		proxyURL = account.Proxy.URL()
	}
	resp, err := f.httpUpstream.Do(req, proxyURL, account.ID, account.Concurrency)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return nil, errOllamaCloudUsageUnauthorizedHTML
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("ollama settings endpoint returned %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, ollamaCloudUsageBodyLimit+1))
	if err != nil {
		return nil, err
	}
	if len(body) > ollamaCloudUsageBodyLimit {
		return nil, errors.New("ollama settings response exceeds the body limit")
	}
	return parseOllamaCloudUsageHTML(body)
}
