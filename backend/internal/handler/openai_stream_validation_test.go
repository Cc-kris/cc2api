package handler

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestOpenAICompatibleStreamTypes(t *testing.T) {
	cases := []struct {
		name, field string
		want, valid bool
	}{
		{"missing", "", false, true},
		{"true", `,"stream":true`, true, true},
		{"false", `,"stream":false`, false, true},
		{"string", `,"stream":"true"`, false, false},
		{"number", `,"stream":1`, false, false},
		{"null", `,"stream":null`, false, false},
		{"array", `,"stream":[true]`, false, false},
		{"object", `,"stream":{"value":true}`, false, false},
	}
	gin.SetMode(gin.TestMode)
	openAI := newOpenAIHandlerForPreviousResponseIDValidation(t, nil)
	unified := &GatewayHandler{gatewayService: &service.GatewayService{}}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			body := `{"model":"gpt-5","input":"hello"` + tt.field + `}`
			stream, valid := parseOpenAICompatibleStream([]byte(body))
			require.Equal(t, tt.want, stream)
			require.Equal(t, tt.valid, valid)
			for _, route := range []struct {
				name, path string
				run        func(*gin.Context)
				unified    bool
			}{
				{"unified responses", "/v1/responses", unified.Responses, true},
				{"unified chat", "/v1/chat/completions", unified.ChatCompletions, true},
				{"openai responses", "/openai/v1/responses", openAI.Responses, false},
				{"openai chat", "/openai/v1/chat/completions", openAI.ChatCompletions, false},
				{"openai compact", "/openai/v1/responses/compact", openAI.Responses, false},
			} {
				if tt.valid && !route.unified {
					continue // The parser covers valid values; avoid making upstream requests.
				}
				t.Run(route.name, func(t *testing.T) {
					recorder := httptest.NewRecorder()
					c, _ := gin.CreateTestContext(recorder)
					c.Request = httptest.NewRequest(http.MethodPost, route.path, strings.NewReader(body))
					groupID := int64(7)
					c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{
						ID: 11, GroupID: &groupID, User: &service.User{ID: 13},
						Group: &service.Group{ID: groupID, ClaudeCodeOnly: true},
					})
					c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 13, Concurrency: 1})
					route.run(c)
					if tt.valid {
						require.Equal(t, http.StatusForbidden, recorder.Code)
						require.Contains(t, recorder.Body.String(), "This group is restricted to Claude Code clients")
						return
					}
					require.Equal(t, http.StatusBadRequest, recorder.Code)
					field := "error.type"
					if route.path == "/v1/responses" {
						field = "error.code"
					}
					require.Equal(t, "invalid_request_error", gjson.Get(recorder.Body.String(), field).String())
					require.Equal(t, invalidStreamFieldTypeMessage, gjson.Get(recorder.Body.String(), "error.message").String())
				})
			}
		})
	}
}
