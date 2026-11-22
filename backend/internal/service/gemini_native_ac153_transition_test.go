//go:build unit

package service

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// Across Gemini native retry mappings, the model in the destination path can
// change, but neither attempt may modify the caller's request bytes.
func TestGeminiForwardNative_AC153MappingTransitionsSendOriginalBody(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const originalModel = "gemini-2.5-flash"
	const mappedA = "gemini-2.5-pro"
	const mappedB = "gemini-2.0-flash"

	for _, tc := range []struct {
		name           string
		firstMap, next string
		wantFirstModel string
		wantNextModel  string
	}{
		{name: "same_mapping", firstMap: mappedA, next: mappedA, wantFirstModel: mappedA, wantNextModel: mappedA},
		{name: "mapping_to_none", firstMap: mappedA, next: "", wantFirstModel: mappedA, wantNextModel: originalModel},
		{name: "none_to_mapping", firstMap: "", next: mappedB, wantFirstModel: originalModel, wantNextModel: mappedB},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := &errorPolicyRepoStub{}
			upstream := &geminiSnapshotUpstreamStub{}
			svc := &GeminiMessagesCompatService{
				accountRepo:      repo,
				httpUpstream:     upstream,
				rateLimitService: NewRateLimitService(repo, nil, &config.Config{}, nil, nil),
				cfg:              &config.Config{},
			}
			newAccount := func(id int64, key, mapped string) *Account {
				credentials := map[string]any{"api_key": key, "base_url": "https://ac153-gemini.invalid"}
				if mapped != "" {
					credentials["model_mapping"] = map[string]any{originalModel: mapped}
				}
				return &Account{ID: id, Platform: PlatformGemini, Type: AccountTypeAPIKey, Credentials: credentials}
			}
			first := newAccount(9401, "fixture-primary", tc.firstMap)
			second := newAccount(9402, "fixture-secondary", tc.next)
			original := []byte(`{"contents":[{"role":"user","parts":[{"text":"fixture\/` + strings.Repeat("界", 4<<10) + `"}]}], "generationConfig" : {"temperature":1.00e-1}, "opaque":9007199254740993}`)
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
			require.Equal(t, tc.wantNextModel, result.UpstreamModel)
			require.Len(t, upstream.attempts, 2)
			for i, expected := range []struct {
				accountID int64
				path, key string
			}{
				{first.ID, "/v1beta/models/" + tc.wantFirstModel + ":generateContent", "fixture-primary"},
				{second.ID, "/v1beta/models/" + tc.wantNextModel + ":generateContent", "fixture-secondary"},
			} {
				got := upstream.attempts[i]
				require.Equal(t, expected.accountID, got.accountID)
				require.Equal(t, expected.path, got.path)
				require.Equal(t, expected.key, got.key)
				require.True(t, bytes.Equal(original, got.wire), "attempt %d changed the original body", i+1)
			}
			require.True(t, bytes.Equal(original, input), "successful attempt mutated the caller's body")
		})
	}
}
