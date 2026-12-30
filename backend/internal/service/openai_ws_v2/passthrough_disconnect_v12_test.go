package openai_ws_v2

import (
	"errors"
	"fmt"
	"io"
	"net"
	"syscall"
	"testing"

	coderws "github.com/coder/websocket"
	"github.com/stretchr/testify/require"
)

func TestIsDisconnectError_V12R67ExactClassification(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{
			name: "nil error",
			err:  nil,
			want: false,
		},
		{
			name: "normal closure 1000",
			err:  coderws.CloseError{Code: coderws.StatusNormalClosure, Reason: "bye"},
			want: true,
		},
		{
			name: "going away 1001",
			err:  coderws.CloseError{Code: coderws.StatusGoingAway, Reason: "navigating"},
			want: true,
		},
		{
			name: "abnormal closure 1006",
			err:  coderws.CloseError{Code: coderws.StatusAbnormalClosure},
			want: true,
		},
		{
			name: "policy violation 1008 is never a benign disconnect",
			err:  coderws.CloseError{Code: coderws.StatusPolicyViolation, Reason: "invalid payload"},
			want: false,
		},
		{
			name: "policy violation 1008 with windows disconnect text in reason stays protocol error",
			err:  coderws.CloseError{Code: coderws.StatusPolicyViolation, Reason: "An existing connection was forcibly closed by the remote host"},
			want: false,
		},
		{
			name: "internal error 1011 is not a client disconnect",
			err:  coderws.CloseError{Code: coderws.StatusInternalError, Reason: "connection reset by peer"},
			want: false,
		},
		{
			name: "windows WSAECONNRESET forcibly closed message",
			err:  errors.New("read tcp 127.0.0.1:8080->127.0.0.1:51234: wsarecv: An existing connection was forcibly closed by the remote host."),
			want: true,
		},
		{
			name: "windows WSAECONNABORTED established connection aborted",
			err:  errors.New("write tcp 127.0.0.1:8080->127.0.0.1:51234: wsasend: An established connection was aborted by the software in your host machine."),
			want: true,
		},
		{
			name: "windows explicit WSAECONNRESET code",
			err:  errors.New("wsarecv: WSAECONNRESET"),
			want: true,
		},
		{
			name: "windows explicit WSAECONNABORTED code",
			err:  errors.New("wsasend: WSAECONNABORTED"),
			want: true,
		},
		{
			name: "posix ECONNRESET",
			err:  fmt.Errorf("read: %w", syscall.ECONNRESET),
			want: true,
		},
		{
			name: "posix EPIPE",
			err:  fmt.Errorf("write: %w", syscall.EPIPE),
			want: true,
		},
		{
			name: "net.ErrClosed",
			err:  fmt.Errorf("conn: %w", net.ErrClosed),
			want: true,
		},
		{
			name: "io.EOF",
			err:  io.EOF,
			want: true,
		},
		{
			name: "generic upstream error",
			err:  errors.New("upstream websocket handshake failed: 502"),
			want: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, isDisconnectError(tc.err))
		})
	}
}
