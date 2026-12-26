//go:build unit

package antigravity

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const quotaSummaryFixtureJSON = `{"groups":[{"displayName":"Gemini Models","description":"Shared windows","buckets":[{"bucketId":"gemini-weekly","window":"weekly","resetTime":"2026-11-11T15:52:48Z","remainingFraction":0.75},{"bucketId":"gemini-5h","displayName":"Five Hour Limit Remaining","window":"5h","remainingFraction":0.4}]}],"description":"Quota groups"}`

func TestClient_RetrieveUserQuotaSummaryFromURL(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1internal:retrieveUserQuotaSummary" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer token" {
			t.Errorf("Authorization = %q", got)
		}
		var request FetchAvailableModelsRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil || request.Project != "project" {
			t.Errorf("request body = %+v, err=%v", request, err)
		}
		_, _ = w.Write([]byte(quotaSummaryFixtureJSON))
	}))
	defer server.Close()

	client := &Client{httpClient: server.Client()}
	summary, err := client.RetrieveUserQuotaSummaryFromURL(context.Background(), server.URL+"/", "token", "project")
	if err != nil {
		t.Fatal(err)
	}
	if len(summary.Groups) != 1 || summary.Groups[0].DisplayName != "Gemini Models" || len(summary.Groups[0].Buckets) != 2 {
		t.Fatalf("unexpected summary: %+v", summary)
	}
	if got := summary.Groups[0].Buckets[0]; got.BucketID != "gemini-weekly" || got.Window != "weekly" || got.RemainingFraction != 0.75 {
		t.Fatalf("unexpected bucket: %+v", got)
	}
}

func TestClient_RetrieveUserQuotaSummaryFromURL_HTTPErrorAndTruncation(t *testing.T) {
	body := strings.Repeat("x", 350)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte(body))
	}))
	defer server.Close()

	_, err := (&Client{httpClient: server.Client()}).RetrieveUserQuotaSummaryFromURL(context.Background(), server.URL, "token", "project")
	if err == nil || !strings.Contains(err.Error(), strings.Repeat("x", 300)+"...") {
		t.Fatalf("expected truncated HTTP error, got %v", err)
	}
}

func TestClient_RetrieveUserQuotaSummaryFromURL_InvalidJSON(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("not json"))
	}))
	defer server.Close()

	if _, err := (&Client{httpClient: server.Client()}).RetrieveUserQuotaSummaryFromURL(context.Background(), server.URL, "token", "project"); err == nil {
		t.Fatal("invalid JSON must return an error")
	}
}

func TestClient_RetrieveUserQuotaSummary_URLFallback(t *testing.T) {
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) }))
	defer first.Close()
	second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(quotaSummaryFixtureJSON)) }))
	defer second.Close()

	original := BaseURLs
	originalAvailability := DefaultURLAvailability
	BaseURLs = []string{first.URL, second.URL}
	DefaultURLAvailability = NewURLAvailability(URLAvailabilityTTL)
	t.Cleanup(func() {
		BaseURLs = original
		DefaultURLAvailability = originalAvailability
	})

	summary, err := (&Client{httpClient: http.DefaultClient}).RetrieveUserQuotaSummary(context.Background(), "token", "project")
	if err != nil || len(summary.Groups) != 1 {
		t.Fatalf("fallback summary=%+v err=%v", summary, err)
	}
}

func TestTruncateQuotaSummaryBody(t *testing.T) {
	if got := truncateQuotaSummaryBody([]byte("short")); got != "short" {
		t.Fatalf("short body = %q", got)
	}
	if got := truncateQuotaSummaryBody([]byte(strings.Repeat("x", 301))); got != strings.Repeat("x", 300)+"..." {
		t.Fatalf("long body was not truncated: len=%d", len(got))
	}
}
