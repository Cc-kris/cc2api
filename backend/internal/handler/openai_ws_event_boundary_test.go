package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	coderws "github.com/coder/websocket"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestResponsesNativeWSMalformedUpstreamEventBoundary(t *testing.T) {
	const delta = `{"type":"response.output_text.delta","delta":"ok","sequence_number":1}`
	const completion = `{"type":"response.completed","response":{"id":"resp_fresh","model":"gpt-5.4","usage":{"input_tokens":2,"output_tokens":1}}}`
	for _, tc := range []struct {
		name      string
		first     []string
		want      []string
		alternate int32
	}{
		{"before_output", []string{"fixture-not-json"}, []string{"response.completed"}, 1},
		{"after_output", []string{delta, `{"type":"response.in_progress"}fixture-tail`}, []string{"response.output_text.delta", "response.failed"}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var firstHits, alternateHits, firstFrames, alternateFrames atomic.Int32
			primaryReadFinished := make(chan error, 1)
			upstream := func(hits, frames *atomic.Int32, messages []string, readFinished chan<- error) *inMemoryHTTPServer {
				return newInMemoryHTTPServerHandle(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					hits.Add(1)
					conn, err := coderws.Accept(w, r, nil)
					if err != nil {
						t.Error(err)
						return
					}
					defer conn.CloseNow()
					ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
					defer cancel()
					if _, _, err := conn.Read(ctx); err != nil {
						t.Error(err)
						return
					}
					frames.Add(1)
					for _, message := range messages {
						if err := conn.Write(ctx, coderws.MessageText, []byte(message)); err != nil {
							t.Error(err)
							return
						}
					}
					if readFinished != nil {
						// Observe writes on the original connection until the gateway
						// closes it. Counting only new handshakes misses those writes.
						for {
							if _, _, err := conn.Read(ctx); err != nil {
								readFinished <- ctx.Err()
								return
							}
							frames.Add(1)
						}
					}
				}))
			}
			var observe chan<- error
			if tc.alternate == 0 {
				observe = primaryReadFinished
			}
			first := upstream(&firstHits, &firstFrames, tc.first, observe)
			alternate := upstream(&alternateHits, &alternateFrames, []string{completion}, nil)
			accounts := []service.Account{
				newOpenAIWSSilentRetryAccount(9801, "fixture-first", wsRetryFirstUpstreamURL, 0),
				newOpenAIWSSilentRetryAccount(9802, "fixture-alternate", wsRetrySecondUpstreamURL, 1),
			}
			for i := range accounts {
				accounts[i].Extra["openai_apikey_responses_websockets_v2_mode"] = service.OpenAIWSIngressModeCtxPool
			}
			server := newSocketlessOpenAIWSSilentRetryHandlerTestServer(t, accounts, &openAIWSUsageHandlerUsageLogRepoStub{}, first, alternate)
			client := dialOpenAIWSTestClientWithHTTP(t, server.URL, server.Client)
			defer client.CloseNow()
			writeOpenAIWSTestPayload(t, client, `{"type":"response.create","model":"gpt-5.4","input":"hello","stream":true}`)
			for _, want := range tc.want {
				_, event, err := readOpenAIWSTestMessage(t, client)
				require.NoError(t, err)
				require.True(t, json.Valid(event))
				require.NotContains(t, string(event), "fixture-")
				require.Equal(t, want, gjson.GetBytes(event, "type").String())
			}
			if tc.alternate == 0 {
				_, _, err := readOpenAIWSTestMessage(t, client)
				require.Equal(t, coderws.StatusInternalError, coderws.CloseStatus(err), "the failure must be followed by close, not a second terminal event")
				select {
				case err := <-primaryReadFinished:
					require.NoError(t, err, "upstream should close rather than stop the observation on deadline")
				case <-time.After(4 * time.Second):
					t.Fatal("upstream frame observation did not finish")
				}
			}
			require.Equal(t, int32(1), firstHits.Load())
			require.Equal(t, tc.alternate, alternateHits.Load())
			require.Equal(t, int32(1), firstFrames.Load())
			require.Equal(t, tc.alternate, alternateFrames.Load())
		})
	}
}
