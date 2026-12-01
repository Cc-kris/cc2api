package service

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestOpenAIStreamingEventTypePreservesWireAndTerminalDecision(t *testing.T) {
	for _, tc := range []struct {
		name, wire, want string
		terminal         bool
	}{
		{"done whitespace", "data: \t[DONE]  \n\n", "data: [DONE]  \n\n", true},
		{"unknown event before done", "event: vendor.ext\ndata:  {\"type\":\"vendor.ext\",\"extra\":1}  \n\ndata: [DONE]\n\n", "event: vendor.ext\ndata: {\"type\":\"vendor.ext\",\"extra\":1}  \n\ndata: [DONE]\n\n", true},
		{"first duplicate is terminal", "data: {\"type\":\"response.done\",\"type\":\"vendor.ext\"}\n\n", "data: {\"type\":\"response.done\",\"type\":\"vendor.ext\",\"response\":{\"output\":[]}}\n\n", true},
		{"padded type is not a terminal", "data: {\"type\":\" response.done \"}\n\n", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			svc := &OpenAIGatewayService{}
			resp := &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(tc.wire)), Header: make(http.Header)}
			result, err := svc.handleStreamingResponse(c.Request.Context(), resp, c, &Account{ID: 1, Platform: PlatformOpenAI}, time.Now(), "fixture", "fixture")
			if tc.terminal {
				require.NoError(t, err)
				require.NotNil(t, result)
				require.Equal(t, tc.want, rec.Body.String())
			} else {
				require.Error(t, err)
			}
		})
	}
}

func TestOpenAIStreamingRawTypeParity(t *testing.T) {
	for _, data := range []string{
		"", "   ", " [DONE]\t", `{"type":"response.completed"}`, `{"type":"response.done"}`, `{"type":"response.failed"}`,
		`{"type":"response.incomplete"}`, `{"type":"response.cancelled"}`, `{"type":"response.canceled"}`,
		`{"type":" response.completed "}`, `{"type":"response.completed"} trailing`, `{"type":`,
		`{"type":"custom","type":"response.completed"}`, " \t{\"type\":\"response.done\"} \n",
	} {
		typ := gjson.Get(data, "type").String()
		require.Equal(t, openAIStreamEventIsTerminal(data), strings.TrimSpace(data) == "[DONE]" || openAIStreamEventTypeIsTerminal(typ), "payload %q", data)
	}
}

var benchmarkSSEType string
var benchmarkSSETerminal bool

func BenchmarkOpenAIStreamingTypeReuse(b *testing.B) {
	data := `{"sequence_number":42,"delta":"` + strings.Repeat("fixture ", 64) + `","type":"response.output_text.delta"}`
	b.Run("separate", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			benchmarkSSEType = strings.TrimSpace(gjson.Get(data, "type").String())
			benchmarkSSETerminal = openAIStreamEventIsTerminal(data)
		}
	})
	b.Run("shared", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			typ := gjson.Get(data, "type").String()
			benchmarkSSEType = strings.TrimSpace(typ)
			benchmarkSSETerminal = strings.TrimSpace(data) == "[DONE]" || openAIStreamEventTypeIsTerminal(typ)
		}
	})
}
