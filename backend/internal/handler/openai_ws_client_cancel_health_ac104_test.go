package handler

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	coderws "github.com/coder/websocket"
	"github.com/stretchr/testify/require"
)

// V04-T56 AC104: client-side WebSocket cancellation and normal 1000 closes must
// not charge account health, while every other failure keeps its attribution.
func TestIsOpenAIWSClientCancellation_AC104(t *testing.T) {
	liveCtx := context.Background()

	canceledCtx, cancelReq := context.WithCancel(context.Background())
	cancelReq()

	deadlineCtx, cancelDeadline := context.WithTimeout(context.Background(), 0)
	defer cancelDeadline()
	<-deadlineCtx.Done()

	clientNormal := coderws.CloseError{Code: coderws.StatusNormalClosure, Reason: "client done"}
	clientGoingAway := coderws.CloseError{Code: coderws.StatusGoingAway, Reason: "client going away"}
	policy := coderws.CloseError{Code: coderws.StatusPolicyViolation, Reason: "invalid payload"}
	upstreamNormal := coderws.CloseError{Code: coderws.StatusNormalClosure, Reason: "upstream done"}

	tests := []struct {
		name string
		ctx  context.Context
		err  error
		want bool
	}{
		{
			name: "nil error is not a cancellation",
			ctx:  liveCtx,
			err:  nil,
			want: false,
		},
		{
			name: "client context canceled with context.Canceled is client cancellation",
			ctx:  canceledCtx,
			err:  fmt.Errorf("proxy: %w", context.Canceled),
			want: true,
		},
		{
			name: "context.Canceled while client context is live keeps attribution",
			ctx:  liveCtx,
			err:  fmt.Errorf("proxy: %w", context.Canceled),
			want: false,
		},
		{
			name: "client 1000 close from client read is client cancellation",
			ctx:  liveCtx,
			err:  fmt.Errorf("read client websocket request: %w", clientNormal),
			want: true,
		},
		{
			name: "gateway client idle timeout deliberately closes with 1000",
			ctx:  liveCtx,
			err:  service.NewOpenAIWSClientCloseError(coderws.StatusNormalClosure, "idle", context.DeadlineExceeded),
			want: true,
		},
		{
			name: "bare 1000 close without upstream marker is client cancellation",
			ctx:  liveCtx,
			err:  clientNormal,
			want: true,
		},
		{
			name: "upstream 1000 close keeps attribution",
			ctx:  liveCtx,
			err:  fmt.Errorf("read upstream websocket event: %w", upstreamNormal),
			want: false,
		},
		{
			name: "1001 going away without cancellation keeps attribution",
			ctx:  liveCtx,
			err:  fmt.Errorf("read client websocket request: %w", clientGoingAway),
			want: false,
		},
		{
			name: "policy violation keeps attribution",
			ctx:  liveCtx,
			err:  fmt.Errorf("read client websocket request: %w", policy),
			want: false,
		},
		{
			name: "deadline error keeps attribution",
			ctx:  liveCtx,
			err:  fmt.Errorf("proxy: %w", context.DeadlineExceeded),
			want: false,
		},
		{
			name: "deadline on request context overrides cancellation",
			ctx:  deadlineCtx,
			err:  fmt.Errorf("proxy: %w", context.Canceled),
			want: false,
		},
		{
			name: "deadline wrapped in a 1000 close keeps attribution",
			ctx:  deadlineCtx,
			err:  fmt.Errorf("read client websocket request: %w", clientNormal),
			want: false,
		},
		{
			name: "generic upstream failure keeps attribution",
			ctx:  liveCtx,
			err:  errors.New("upstream websocket proxy failed"),
			want: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, isOpenAIWSClientCancellation(tt.ctx, tt.err))
		})
	}
}
