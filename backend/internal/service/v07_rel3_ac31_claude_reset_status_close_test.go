//go:build unit

package service

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type closeTrackingBody struct {
	io.Reader
	closed bool
}

func (b *closeTrackingBody) Close() error {
	b.closed = true
	return nil
}

func TestAC31ClaudeResetStatusClosesResponseBody(t *testing.T) {
	cases := map[string]struct {
		status int
		body   string
		err    bool
	}{
		"ok":           {status: http.StatusOK, body: `{"cedar_ember":{"eligible":true,"grants":[]}}`},
		"upstream_5xx": {status: http.StatusInternalServerError, body: `{"error":"boom"}`, err: true},
		"invalid_json": {status: http.StatusOK, body: `not json`, err: true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			body := &closeTrackingBody{Reader: strings.NewReader(tc.body)}
			s := &ClaudeResetCreditService{
				accounts: resetAccountStub{&Account{Platform: PlatformAnthropic, Type: AccountTypeOAuth, Credentials: map[string]any{"scope": "user:profile"}}},
				tokens:   resetTokenStub{},
				now:      time.Now,
				do: func(*http.Request, string) (*http.Response, error) {
					return &http.Response{StatusCode: tc.status, Body: body}, nil
				},
			}
			_, err := s.fetchBlock(context.Background(), "synthetic-token", "")
			require.Equal(t, tc.err, err != nil)
			require.True(t, body.closed, "status response body must be closed")
		})
	}
}
