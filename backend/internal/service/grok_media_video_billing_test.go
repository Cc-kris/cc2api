package service

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestGrokVideoCompletionRequiresDeliverableMatchingStatus(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		want       bool
	}{
		{"done", `{"status":"done","request_id":"task-1","video":{"url":"https://vidgen.x.ai/fixture.mp4"}}`, true},
		{"completed relay", `{"status":"completed","video":{"url":"/v1/videos/task-1/content"}}`, true},
		{"pending", `{"status":"pending","video":{"url":"https://vidgen.x.ai/fixture.mp4"}}`, false},
		{"failed", `{"status":"failed","video":{"url":"https://vidgen.x.ai/fixture.mp4"}}`, false},
		{"missing content", `{"status":"done"}`, false},
		{"missing URL", `{"status":"done","video":{"url":" "}}`, false},
		{"invalid JSON", `{"status":"done","video":{"url":"https://vidgen.x.ai/fixture.mp4"}`, false},
		{"other task", `{"status":"done","request_id":"task-2","video":{"url":"https://vidgen.x.ai/fixture.mp4"}}`, false},
		{"other relay task", `{"status":"done","video":{"url":"/v1/videos/task-2/content"}}`, false},
		{"unsupported content host", `{"status":"done","video":{"url":"https://example.test/fixture.mp4"}}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := []byte(tc.body)
			url, relay, err := validateGrokVideoContentLocator(body, "task-1", "")
			result := &OpenAIForwardResult{grokVideoCompleted: grokVideoTaskCompleted(body, "task-1", err == nil && (url != "" || relay))}
			pending := &GrokVideoTaskBinding{Billing: &GrokVideoBillingSnapshot{}}
			require.Equal(t, tc.want, pending.NeedsSettlement(result))
			require.False(t, (&GrokVideoTaskBinding{}).NeedsSettlement(result), "legacy task must not settle")
		})
	}
}
