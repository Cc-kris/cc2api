package service

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// With an in-memory client wire, ctx_pool ingress (ProxyResponsesWebSocketFromClient, sendAndRelay)
// relays upstream text frames to the client. Partial image and terminal image frames
// are realistic inert fixtures. A non-image delta is the control.
func TestIngressCtxPoolImageFramesRelayBoundary(t *testing.T) {
	for _, terminalType := range []string{"response.completed", "response.done"} {
		t.Run(terminalType, func(t *testing.T) {
			verifyIngressCtxPoolImageFramesRelay(t, terminalType)
		})
	}
}

func verifyIngressCtxPoolImageFramesRelay(t *testing.T, terminalType string) {
	t.Helper()
	const (
		created  = `{"type":"response.created","response":{"id":"resp_ing_img","model":"gpt-5.4"}}`
		partial  = `{"type":"response.image_generation_call.partial_image","partial_image_b64":"inert-partial","partial_image_index":0,"output_format":"png"}`
		delta    = `{"type":"response.output_text.delta","delta":"inert-text"}`
		terminal = `{"type":"TERMINAL_TYPE","response":{"id":"resp_ing_img","model":"gpt-5.4","output":[{"id":"ig_ing_1","type":"image_generation_call","status":"in_progress","result":"inert-final"},{"id":"ig_ing_2","type":"image_generation_call","status":"in_progress"},{"id":"msg_ing_1","type":"message","status":"in_progress","content":[]}],"usage":{"input_tokens":1000,"output_tokens":1000}}}`
	)
	done := strings.Replace(terminal, "TERMINAL_TYPE", terminalType, 1)
	svc := newTierPathCtxPoolService([][]byte{[]byte(created), []byte(partial), []byte(delta), []byte(done)})
	account := tierPathAPIKeyAccount(map[string]any{"responses_websockets_v2_enabled": true})

	resultCh := make(chan *OpenAIForwardResult, 2)
	hooks := &OpenAIWSIngressHooks{AfterTurn: func(_ int, result *OpenAIForwardResult, turnErr error) {
		if turnErr == nil && result != nil {
			resultCh <- result
		}
	}}
	serverErrCh := make(chan error, 1)
	const ingressOrigin = "ws-image-ingress.invalid"
	wsClient := newWSSuccessWireClient(t, "http://"+ingressOrigin+"/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := coderws.Accept(w, r, &coderws.AcceptOptions{CompressionMode: coderws.CompressionContextTakeover})
		if err != nil {
			serverErrCh <- err
			return
		}
		defer func() { _ = conn.CloseNow() }()
		ginCtx, _ := gin.CreateTestContext(httptest.NewRecorder())
		req := r.Clone(r.Context())
		req.Header = req.Header.Clone()
		req.Header.Set("User-Agent", "unit-test-agent/1.0")
		ginCtx.Request = req

		readCtx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		msgType, firstMessage, readErr := conn.Read(readCtx)
		cancel()
		if readErr != nil {
			serverErrCh <- readErr
			return
		}
		if msgType != coderws.MessageText && msgType != coderws.MessageBinary {
			serverErrCh <- errors.New("unsupported websocket client message type")
			return
		}
		serverErrCh <- svc.ProxyResponsesWebSocketFromClient(r.Context(), ginCtx, conn, account, "sk-test", firstMessage, hooks)
	}))

	dialCtx, cancelDial := context.WithTimeout(context.Background(), 3*time.Second)
	clientConn, _, err := coderws.Dial(dialCtx, "ws://"+ingressOrigin+"/", &coderws.DialOptions{HTTPClient: wsClient})
	cancelDial()
	require.NoError(t, err)
	defer func() { _ = clientConn.CloseNow() }()

	writeCtx, cancelWrite := context.WithTimeout(context.Background(), 3*time.Second)
	require.NoError(t, clientConn.Write(writeCtx, coderws.MessageText, []byte(tierPathCreateRequest("", ""))))
	cancelWrite()

	var frames [][]byte
	for {
		readCtx, cancelRead := context.WithTimeout(context.Background(), 3*time.Second)
		_, event, readErr := clientConn.Read(readCtx)
		cancelRead()
		require.NoError(t, readErr)
		frames = append(frames, append([]byte(nil), event...))
		if gjson.GetBytes(event, "type").String() == terminalType {
			break
		}
	}
	select {
	case result := <-resultCh:
		require.Equal(t, "resp_ing_img", result.RequestID)
		require.Equal(t, 1000, result.Usage.InputTokens)
		require.Equal(t, 1000, result.Usage.OutputTokens)
	case <-time.After(3 * time.Second):
		t.Fatal("no turn result callback")
	}
	_ = clientConn.Close(coderws.StatusNormalClosure, "done")
	select {
	case <-serverErrCh:
	case <-time.After(5 * time.Second):
		t.Fatal("ingress websocket did not end")
	}

	require.Len(t, frames, 4)
	require.Equal(t, created, string(frames[0]))
	require.Equal(t, partial, string(frames[1]), "partial image frame must be byte-identical")
	require.Equal(t, delta, string(frames[2]), "non-image control must be byte-identical")
	wantTerminal := strings.Replace(done, `"status":"in_progress"`, `"status":"completed"`, 1)
	require.JSONEq(t, wantTerminal, string(frames[3]), "only the nested image status should change")
}
