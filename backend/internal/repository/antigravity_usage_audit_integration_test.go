//go:build integration

package repository

import (
	"database/sql"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

type antigravityAuditTransport struct{ response *http.Response }

func (u antigravityAuditTransport) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	defer req.Body.Close()
	_, err := io.Copy(io.Discard, req.Body)
	return u.response, err
}

func (u antigravityAuditTransport) DoWithTLS(req *http.Request, proxy string, accountID int64, concurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxy, accountID, concurrency)
}

func TestAntigravityAC143ForwardAuditPersists(t *testing.T) {
	ctx := t.Context()
	client := testEntClient(t)
	cfg := &config.Config{RunMode: config.RunModeSimple}
	cfg.Default.RateMultiplier = 1
	repo := NewUsageLogRepository(client, integrationDB)
	gateway := service.NewGatewayService(nil, nil, repo, nil, nil, nil, nil, nil, cfg, nil, nil,
		service.NewBillingService(cfg, nil), nil, nil, nil, nil, service.NewDeferredService(nil, nil, time.Minute),
		nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	user := mustCreateUser(t, client, &service.User{Email: "fixture-" + uuid.NewString() + "@example.invalid"})
	account := mustCreateAccount(t, client, &service.Account{Name: "fixture-" + uuid.NewString()})
	account.Platform = service.PlatformAntigravity
	account.Type = service.AccountTypeUpstream
	account.Credentials = map[string]any{"api_key": "fixture-only", "base_url": "https://antigravity.fixture.invalid"}

	for _, tc := range []struct {
		name, header, value, want string
		stream                    bool
	}{
		{"unary default", "X-Request-Id", "fixture-default", "fixture-default", false},
		{"SSE default", "X-Request-Id", "fixture-default", "fixture-default", true},
		{"unary custom", "X-Fixture-Id", "fixture-custom", "fixture-custom", false},
		{"SSE custom Unicode", "X-Fixture-Id", "a" + strings.Repeat("😀", 32), "a" + strings.Repeat("😀", 31), true},
		{"unary rejects control", "X-Fixture-Id", "before\x01after", "", false},
		{"SSE blank custom", "X-Fixture-Id", "   ", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			key := mustCreateApiKey(t, client, &service.APIKey{UserID: user.ID, Key: "fixture-" + uuid.NewString(), Name: "audit"})
			account.Extra = map[string]any{}
			if tc.header != "X-Request-Id" {
				account.Extra[service.AccountExtraUpstreamRequestIDHeader] = tc.header
			}
			headers := make(http.Header)
			headers.Set("X-Request-Id", "fixture-default")
			headers.Set(tc.header, tc.value)
			request := `{"model":"claude-sonnet-4","max_tokens":16,"messages":[{"role":"user","content":"hello"}]}`
			wire := `{"type":"message","content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":17,"output_tokens":8}}`
			headers.Set("Content-Type", "application/json")
			if tc.stream {
				request = strings.TrimSuffix(request, "}") + `,"stream":true}`
				wire = "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_fixture\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"claude-sonnet-4\",\"content\":[],\"usage\":{\"input_tokens\":17,\"output_tokens\":0}}}\n\n" +
					"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"input_tokens\":17,\"output_tokens\":8}}\n\n" +
					"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
				headers.Set("Content-Type", "text/event-stream")
			}
			upstream := antigravityAuditTransport{&http.Response{StatusCode: http.StatusOK, Header: headers, Body: io.NopCloser(strings.NewReader(wire))}}
			forwarder := service.NewAntigravityGatewayService(nil, nil, nil, nil, nil, upstream, &service.SettingService{}, nil)
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/antigravity/v1/messages", strings.NewReader(request)).WithContext(ctx)
			result, err := forwarder.ForwardUpstream(ctx, c, account, []byte(request))
			require.NoError(t, err)
			require.Equal(t, tc.value, result.UpstreamHeaders.Get(tc.header))
			require.Equal(t, wire, rec.Body.String())
			require.Empty(t, rec.Header().Get(tc.header))
			require.Empty(t, rec.Header().Get("X-Request-Id"))
			require.NoError(t, gateway.RecordUsage(ctx, &service.RecordUsageInput{Result: result, APIKey: key, User: user, Account: account}))
			var got sql.NullString
			var input, output int
			var stream bool
			require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT upstream_request_id,input_tokens,output_tokens,stream FROM usage_logs WHERE api_key_id=$1`, key.ID).Scan(&got, &input, &output, &stream))
			require.Equal(t, sql.NullString{String: tc.want, Valid: tc.want != ""}, got)
			require.Equal(t, 17, input)
			require.Equal(t, 8, output)
			require.Equal(t, tc.stream, stream)
		})
	}
}
