//go:build unit

package service

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestForwardGrokResponsesDropsChoiceWithoutMatchingEgressFunction(t *testing.T) {
	for _, name := range []string{"lookup", "discarded"} {
		t.Run(name, func(t *testing.T) {
			// The namespace container isn't a callable function, but its nested
			// declaration is supported after namespace normalization. The unknown
			// tool is genuinely unsupported and has no egress declaration.
			original := `{"model":"grok","input":"hi","tools":[{"type":"namespace","name":"lookup","tools":[{"type":"function","name":"nested","parameters":{"type":"object"}}]},{"type":"function","name":"inspect","parameters":{"type":"object"}},{"type":"fixture_unknown","name":"discarded"}],"tool_choice":{"type":"function","name":"` + name + `"}}`
			upstream := &httpUpstreamRecorder{resp: grokCompactWireReply(http.StatusOK, `{"id":"resp_unsupported_choice","object":"response","model":"grok-4.5","output":[],"usage":{"input_tokens":1,"output_tokens":1}}`)}
			_, c, svc, account := setupGrokCompactWire(t, upstream)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(original))
			_, err := svc.forwardGrokResponses(c.Request.Context(), c, account, []byte(original), "grok", false, time.Now())
			require.NoError(t, err)
			wire := gjson.ParseBytes(upstream.lastBody)
			require.Len(t, upstream.requests, 1)
			require.Equal(t, int64(2), wire.Get("tools.#").Int(), string(upstream.lastBody))
			require.Equal(t, "function", wire.Get("tools.0.type").String())
			require.Equal(t, "lookup__nested", wire.Get("tools.0.name").String())
			require.Equal(t, "function", wire.Get("tools.1.type").String())
			require.Equal(t, "inspect", wire.Get("tools.1.name").String())
			require.False(t, wire.Get("tool_choice").Exists(), string(upstream.lastBody))
		})
	}
}
