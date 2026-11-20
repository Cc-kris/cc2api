package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

func TestT68GrokCountTokensNormalizesJSONWithoutRepairingStructure(t *testing.T) {
	const marker = "inert-request-text"
	const bom = "\xef\xbb\xbf"
	const base = `{"model":"grok-test","messages":[{"role":"user","content":"` + marker
	const tail = `"}]}`
	const normal = base + `\u0009` + tail
	const raw = bom + base + "\t" + tail
	for _, tc := range []struct {
		name, body, normalized string
		limit, status          int
	}{
		{"canonical at configured limit", normal, normal, len(normal), http.StatusOK},
		{"BOM and string tab normalize at configured limit", raw, normal, len(normal), http.StatusOK},
		{"normalized body exceeds configured limit by one byte", raw, normal, len(normal) - 1, http.StatusRequestEntityTooLarge},
		{"missing brace remains invalid", strings.TrimSuffix(raw, "}"), strings.TrimSuffix(normal, "}"), len(normal), http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			core, logs := observer.New(zap.WarnLevel)
			req := httptest.NewRequest(http.MethodPost, "/v1/messages/count_tokens", strings.NewReader(tc.body))
			req = req.WithContext(logger.IntoContext(req.Context(), zap.New(core)))
			router := gin.New()
			router.POST("/v1/messages/count_tokens", middleware.RequestBodyLimit(int64(tc.limit)), (&OpenAIGatewayHandler{}).GrokCountTokens)
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			require.Equal(t, tc.status, rec.Code, rec.Body.String())
			require.NotContains(t, rec.Body.String(), marker)
			if tc.status == http.StatusOK {
				require.Positive(t, gjson.Get(rec.Body.String(), "input_tokens").Int())
				require.Empty(t, logs.All())
				return
			}
			if tc.status == http.StatusRequestEntityTooLarge {
				require.Equal(t, "invalid_request_error", gjson.Get(rec.Body.String(), "error.type").String())
				require.Empty(t, logs.All(), "size rejection happens before JSON parsing")
				return
			}
			require.Equal(t, "Failed to parse request body", gjson.Get(rec.Body.String(), "error.message").String())
			var expected *json.SyntaxError
			require.ErrorAs(t, json.Unmarshal([]byte(tc.normalized), new(any)), &expected)
			entries := logs.All()
			require.Len(t, entries, 1)
			require.Equal(t, "parse request body failed", entries[0].Message)
			require.Equal(t, map[string]any{
				"component": "handler.openai_gateway.grok_count_tokens", "error_kind": "invalid_json",
				"body_len": int64(len(tc.normalized)), "error_offset": expected.Offset,
			}, entries[0].ContextMap())
		})
	}
}
