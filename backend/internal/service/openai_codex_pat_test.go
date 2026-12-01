package service

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

type codexPATFakeTransport struct {
	status  int
	body    string
	err     error
	lastReq *http.Request
	calls   int
}

func (f *codexPATFakeTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	f.calls++
	f.lastReq = req
	if f.err != nil {
		return nil, f.err
	}
	return &http.Response{
		StatusCode: f.status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(f.body)),
		Request:    req,
	}, nil
}

const codexPATValidBody = `{"email":"user@example.com","chatgpt_user_id":"user-1","chatgpt_account_id":"acct-1","chatgpt_plan_type":"plus","chatgpt_account_is_fedramp":false}`

func newCodexPATValidatorForTest(t *testing.T, transport http.RoundTripper) *CodexPATValidator {
	t.Helper()
	v, err := NewCodexPATValidator(transport)
	if err != nil {
		t.Fatalf("NewCodexPATValidator: %v", err)
	}
	return v
}

func TestCodexPATValidatorAcceptsFalseFedRAMPAndUsesFixedEndpoint(t *testing.T) {
	transport := &codexPATFakeTransport{status: http.StatusOK, body: codexPATValidBody}
	v := newCodexPATValidatorForTest(t, transport)

	got, err := v.Validate(context.Background(), "  at-test-token  ")
	if err != nil {
		t.Fatalf("Validate returned error: %v", err)
	}
	if got.ChatGPTAccountFedRAMP {
		t.Fatalf("expected fedramp false, got true")
	}
	if got.Email != "user@example.com" || got.ChatGPTAccountID != "acct-1" || got.ChatGPTUserID != "user-1" || got.PlanType != "plus" {
		t.Fatalf("unexpected identity: %+v", got)
	}
	if transport.calls != 1 {
		t.Fatalf("expected one round trip, got %d", transport.calls)
	}
	if transport.lastReq.URL.String() != openAICodexPATWhoamiURL {
		t.Fatalf("unexpected URL %q", transport.lastReq.URL.String())
	}
	if transport.lastReq.Header.Get("Authorization") != "Bearer at-test-token" {
		t.Fatalf("authorization header not set from trimmed token")
	}
}

func TestCodexPATValidatorRejectsMissingFedRAMPField(t *testing.T) {
	body := `{"email":"user@example.com","chatgpt_user_id":"user-1","chatgpt_account_id":"acct-1","chatgpt_plan_type":"plus"}`
	v := newCodexPATValidatorForTest(t, &codexPATFakeTransport{status: http.StatusOK, body: body})

	if _, err := v.Validate(context.Background(), "at-test-token"); err == nil {
		t.Fatalf("expected error for missing chatgpt_account_is_fedramp")
	}
}

func TestCodexPATValidatorRejectsMissingRequiredStringField(t *testing.T) {
	body := `{"email":"  ","chatgpt_user_id":"user-1","chatgpt_account_id":"acct-1","chatgpt_plan_type":"plus","chatgpt_account_is_fedramp":false}`
	v := newCodexPATValidatorForTest(t, &codexPATFakeTransport{status: http.StatusOK, body: body})

	if _, err := v.Validate(context.Background(), "at-test-token"); err == nil {
		t.Fatalf("expected error for blank email")
	}
}

func TestCodexPATValidatorRejectsBadPrefixWithoutCallingTransport(t *testing.T) {
	transport := &codexPATFakeTransport{status: http.StatusOK, body: codexPATValidBody}
	v := newCodexPATValidatorForTest(t, transport)

	if _, err := v.Validate(context.Background(), "sk-not-a-pat"); err == nil {
		t.Fatalf("expected prefix error")
	}
	if transport.calls != 0 {
		t.Fatalf("transport must not be called for bad prefix, got %d calls", transport.calls)
	}
}

func TestCodexPATValidatorDoesNotFollowRedirects(t *testing.T) {
	transport := &codexPATFakeTransport{status: http.StatusFound, body: codexPATValidBody}
	v := newCodexPATValidatorForTest(t, transport)

	if _, err := v.Validate(context.Background(), "at-test-token"); err == nil {
		t.Fatalf("expected redirect response to be rejected")
	}
	if transport.calls != 1 {
		t.Fatalf("expected a single request without redirect follow, got %d", transport.calls)
	}
}

func TestCodexPATValidatorErrorsDoNotEchoTokenOrBody(t *testing.T) {
	const secret = "at-super-secret-value"
	cases := []struct {
		name      string
		transport *codexPATFakeTransport
	}{
		{"server error", &codexPATFakeTransport{status: http.StatusInternalServerError, body: "leak " + secret}},
		{"bad json", &codexPATFakeTransport{status: http.StatusOK, body: "{not json " + secret}},
		{"transport error", &codexPATFakeTransport{err: errors.New("dial failed for " + secret)}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v := newCodexPATValidatorForTest(t, tc.transport)
			_, err := v.Validate(context.Background(), secret)
			if err == nil {
				t.Fatalf("expected error")
			}
			if strings.Contains(err.Error(), secret) {
				t.Fatalf("error leaks token or body: %q", err.Error())
			}
		})
	}
}

func TestCodexPATValidatorUnauthorizedMapsToInvalid(t *testing.T) {
	v := newCodexPATValidatorForTest(t, &codexPATFakeTransport{status: http.StatusUnauthorized})
	_, err := v.Validate(context.Background(), "at-test-token")
	if err == nil {
		t.Fatalf("expected error")
	}
	var appErr *infraerrors.ApplicationError
	if errors.As(err, &appErr) && appErr.Reason != "OPENAI_CODEX_PAT_INVALID" {
		t.Fatalf("unexpected reason %q", appErr.Reason)
	}
}

func TestCodexPATValidatorRejectsTrailingSecondJSONValue(t *testing.T) {
	v := newCodexPATValidatorForTest(t, &codexPATFakeTransport{status: http.StatusOK, body: codexPATValidBody + ` {"email":"other@example.com"}`})
	if _, err := v.Validate(context.Background(), "at-test-token"); err == nil {
		t.Fatalf("expected error for a second JSON value after a valid record")
	}
}

func TestCodexPATValidatorRejectsOverLimitBodyEvenWithValidPrefix(t *testing.T) {
	body := codexPATValidBody + strings.Repeat(" ", openAICodexPATMaxResponseBytes)
	v := newCodexPATValidatorForTest(t, &codexPATFakeTransport{status: http.StatusOK, body: body})
	if _, err := v.Validate(context.Background(), "at-test-token"); err == nil {
		t.Fatalf("expected error for a body over the cap, even though it starts with a valid record")
	}
}

func TestCodexPATValidatorSendsUpstreamOriginatorAndUserAgent(t *testing.T) {
	transport := &codexPATFakeTransport{status: http.StatusOK, body: codexPATValidBody}
	v := newCodexPATValidatorForTest(t, transport)
	if _, err := v.Validate(context.Background(), "at-test-token"); err != nil {
		t.Fatalf("Validate returned error: %v", err)
	}
	if got := transport.lastReq.Header.Get("originator"); got != "codex_cli_rs" {
		t.Fatalf("originator header %q", got)
	}
	if got := transport.lastReq.Header.Get("user-agent"); got != codexCLIUserAgent {
		t.Fatalf("user-agent header %q", got)
	}
}

func TestNewCodexPATValidatorRejectsNilTransport(t *testing.T) {
	if _, err := NewCodexPATValidator(nil); err == nil {
		t.Fatalf("expected error for nil transport")
	}
}

func TestIsOpenAIPersonalAccessTokenRequiresOpenAIOAuth(t *testing.T) {
	marked := map[string]any{openAIAuthModeCredentialKey: OpenAIAuthModePersonalAccessToken}
	cases := []struct {
		name    string
		account *Account
		want    bool
	}{
		{"openai oauth pat", &Account{Platform: PlatformOpenAI, Type: AccountTypeOAuth, Credentials: marked}, true},
		{"openai apikey with marker", &Account{Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Credentials: marked}, false},
		{"anthropic oauth with marker", &Account{Platform: PlatformAnthropic, Type: AccountTypeOAuth, Credentials: marked}, false},
		{"nil account", nil, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.account.IsOpenAIPersonalAccessToken(); got != tc.want {
				t.Fatalf("got %v want %v", got, tc.want)
			}
		})
	}
}

func TestNormalizePATCredentialsStripsOAuthFieldsOnlyForOpenAIOAuth(t *testing.T) {
	newCreds := func() map[string]any {
		return map[string]any{
			"access_token":              "at-x",
			"refresh_token":             "rt-x",
			"id_token":                  "id-x",
			"expires_at":                "2030-01-01T00:00:00Z",
			"client_id":                 "client",
			openAIAuthModeCredentialKey: OpenAIAuthModePersonalAccessToken,
		}
	}

	pat := &Account{Platform: PlatformOpenAI, Type: AccountTypeOAuth, Credentials: newCreds()}
	got := NormalizeOpenAIPersonalAccessTokenCredentials(pat, newCreds())
	for _, key := range []string{"refresh_token", "id_token", "expires_at", "client_id"} {
		if _, ok := got[key]; ok {
			t.Fatalf("OAuth field %q not stripped", key)
		}
	}
	if got["access_token"] != "at-x" || got["token_type"] != "Bearer" {
		t.Fatalf("access_token or token_type not preserved/set: %+v", got)
	}
	if got[openAIAuthModeLegacyCredentialKey] != "personal_access_token" {
		t.Fatalf("legacy marker not set")
	}

	// A non-OpenAI OAuth account that carries the marker must keep its fields.
	other := &Account{Platform: PlatformAnthropic, Type: AccountTypeOAuth, Credentials: newCreds()}
	kept := NormalizeOpenAIPersonalAccessTokenCredentials(other, newCreds())
	if kept["refresh_token"] != "rt-x" {
		t.Fatalf("non-OpenAI OAuth credentials were modified: %+v", kept)
	}

	// Nil account must not be normalized.
	nilAcct := NormalizeOpenAIPersonalAccessTokenCredentials(nil, newCreds())
	if nilAcct["refresh_token"] != "rt-x" {
		t.Fatalf("nil account credentials were modified")
	}
}
