package antigravity

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

type ac151ModelsTransport func(*http.Request) (*http.Response, error)

func (f ac151ModelsTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestAntigravityModelsListAC151ConfiguredResponseLimit(t *testing.T) {
	const body = `{"models":{"fixture-model":{}}}`
	for _, tc := range []struct {
		name, suffix string
	}{
		{name: "at_limit"},
		{name: "over_limit", suffix: "\n "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reader := strings.NewReader(body + tc.suffix)
			calls := 0
			client := &Client{httpClient: &http.Client{Transport: ac151ModelsTransport(func(req *http.Request) (*http.Response, error) {
				calls++
				require.Equal(t, http.MethodPost, req.Method)
				require.Equal(t, "/v1internal:fetchAvailableModels", req.URL.Path)
				rec := httptest.NewRecorder()
				rec.Header().Set("Content-Type", "application/json")
				rec.WriteHeader(http.StatusOK)
				resp := rec.Result()
				_ = resp.Body.Close()
				resp.Body = io.NopCloser(reader)
				return resp, nil
			})}}

			models, raw, err := client.FetchAvailableModelsWithLimit(context.Background(), "fixture-only", "fixture-project", int64(len(body)))
			require.Equal(t, 1, calls)
			if tc.suffix == "" {
				require.NoError(t, err)
				require.NotNil(t, models)
				require.Contains(t, models.Models, "fixture-model")
				require.Contains(t, raw, "models")
				require.Zero(t, reader.Len())
				return
			}
			require.EqualError(t, err, fmt.Sprintf("响应超过 %d 字节", len(body)))
			require.Nil(t, models)
			require.Nil(t, raw)
			require.Equal(t, 1, reader.Len(), "read only one byte beyond the limit")
		})
	}
}
