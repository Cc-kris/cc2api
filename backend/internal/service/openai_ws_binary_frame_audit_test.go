package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	coderws "github.com/coder/websocket"
	"github.com/stretchr/testify/require"
)

// Loopback-only: one real client/server websocket pair on the approved profile.
// The partial image_generation_call completed-normalizer must rewrite text frames
// but must leave binary frames byte-identical.
func TestOpenAIWSClientFrameConn_WriteFrameBinaryUnchangedTextNormalized(t *testing.T) {
	const partialImage = `{"type":"response.completed","response":{"id":"resp_bin_1","output":[{"id":"ig_bin_1","type":"image_generation_call","status":"in_progress","result":"img-bytes"}]}}`
	binaryPayload := []byte(partialImage)

	accepted := make(chan *coderws.Conn, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := coderws.Accept(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		accepted <- conn
	}))
	t.Cleanup(srv.Close)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	clientConn, _, err := coderws.Dial(ctx, "ws"+srv.URL[len("http"):]+"/", nil)
	require.NoError(t, err)
	defer clientConn.CloseNow()

	serverConn := <-accepted
	defer serverConn.CloseNow()
	frameConn := &openAIWSClientFrameConn{conn: serverConn}

	require.NoError(t, frameConn.WriteFrame(ctx, coderws.MessageBinary, binaryPayload))
	require.NoError(t, frameConn.WriteFrame(ctx, coderws.MessageText, binaryPayload))

	msgType, got, err := clientConn.Read(ctx)
	require.NoError(t, err)
	require.Equal(t, coderws.MessageBinary, msgType)
	require.Equal(t, binaryPayload, got, "binary frame must not be normalized")

	msgType, got, err = clientConn.Read(ctx)
	require.NoError(t, err)
	require.Equal(t, coderws.MessageText, msgType)
	require.Contains(t, string(got), `"status":"completed"`, "text frame must be normalized")
	require.NotContains(t, string(got), `"status":"in_progress"`)
}
