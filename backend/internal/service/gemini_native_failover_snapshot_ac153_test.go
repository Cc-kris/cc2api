//go:build unit

package service

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type geminiSnapshotRecordedAttempt struct {
	accountID int64
	path, key string
	wire      []byte
}

// Record exact wire bytes from ForwardNative without opening a socket.
type geminiSnapshotUpstreamStub struct {
	attempts []geminiSnapshotRecordedAttempt
}

func (s *geminiSnapshotUpstreamStub) Do(req *http.Request, _ string, id int64, _ int) (*http.Response, error) {
	defer req.Body.Close()
	wire, err := io.ReadAll(req.Body)
	if err != nil {
		return nil, err
	}
	s.attempts = append(s.attempts, geminiSnapshotRecordedAttempt{id, req.URL.Path, req.Header.Get("x-goog-api-key"), wire})
	status, body := http.StatusOK, `{"candidates":[]}`
	switch len(s.attempts) {
	case 1:
		status, body = http.StatusTooManyRequests, `{"error":{"message":"fixture rate limited"}}`
	case 2:
	default:
		return nil, fmt.Errorf("unexpected Gemini fixture attempt %d", len(s.attempts))
	}
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
}

func (s *geminiSnapshotUpstreamStub) DoWithTLS(req *http.Request, p string, id int64, c int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return s.Do(req, p, id, c)
}

// AC153 (Gemini native): a 429 failover attempt must not change the caller's
// request bytes, and the next account attempt must send the identical body.
func TestGeminiForwardNative_AC153FailoverAttemptsSendUnchangedBody(t *testing.T) {
	gin.SetMode(gin.TestMode)
	repo := &errorPolicyRepoStub{}
	upstream := &geminiSnapshotUpstreamStub{}
	svc := &GeminiMessagesCompatService{
		accountRepo:      repo,
		httpUpstream:     upstream,
		rateLimitService: NewRateLimitService(repo, nil, &config.Config{}, nil, nil),
		cfg:              &config.Config{},
	}
	const originalModel = "gemini-2.5-flash"
	newAccount := func(id int64, key, mapped string) *Account {
		return &Account{
			ID: id, Platform: PlatformGemini, Type: AccountTypeAPIKey,
			Credentials: map[string]any{
				"api_key": key, "base_url": "https://ac153-gemini.invalid",
				"model_mapping": map[string]any{originalModel: mapped},
			},
		}
	}
	first := newAccount(9301, "fixture-primary", "gemini-2.5-pro")
	second := newAccount(9302, "fixture-secondary", "gemini-2.0-flash")
	original := []byte(`{"contents":[{"role":"user","parts":[{"text":"fixture\/` + strings.Repeat("界", 32<<10) + `"}]}], "generationConfig" : {"temperature":1.00e-1}, "opaque":9007199254740993}`)
	input := bytes.Clone(original)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1beta/models/"+originalModel+":generateContent", nil)
	forward := func(account *Account) (*ForwardResult, error) {
		return svc.ForwardNative(c.Request.Context(), c, account, originalModel, "generateContent", false, input)
	}

	_, err := forward(first)
	var failoverErr *UpstreamFailoverError
	require.ErrorAs(t, err, &failoverErr)
	require.Equal(t, http.StatusTooManyRequests, failoverErr.StatusCode)
	require.False(t, c.Writer.Written())
	require.True(t, bytes.Equal(original, input), "failed attempt mutated the caller's body")

	result, err := forward(second)
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, originalModel, result.Model)
	require.Equal(t, "gemini-2.0-flash", result.UpstreamModel)
	require.Len(t, upstream.attempts, 2)
	for i, expected := range []struct {
		accountID int64
		path, key string
	}{
		{first.ID, "/v1beta/models/gemini-2.5-pro:generateContent", "fixture-primary"},
		{second.ID, "/v1beta/models/gemini-2.0-flash:generateContent", "fixture-secondary"},
	} {
		got := upstream.attempts[i]
		require.Equal(t, expected.accountID, got.accountID)
		require.Equal(t, expected.path, got.path)
		require.Equal(t, expected.key, got.key)
		require.True(t, bytes.Equal(original, got.wire), "attempt %d changed the original body", i+1)
	}
	require.True(t, bytes.Equal(original, input), "successful attempt mutated the caller's body")
}
