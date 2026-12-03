package service

import (
	"net/http"
	"testing"
)

func TestSetOpenAIChatGPTAccountHeadersFedRAMPTrue(t *testing.T) {
	account := &Account{
		Platform:    PlatformOpenAI,
		Type:        AccountTypeOAuth,
		Credentials: map[string]any{"chatgpt_account_is_fedramp": true},
	}
	h := make(http.Header)
	setOpenAIChatGPTAccountHeaders(h, account)

	if got := h.Get("x-openai-fedramp"); got != "true" {
		t.Fatalf("expected x-openai-fedramp=true, got %q", got)
	}
}

func TestSetOpenAIChatGPTAccountHeadersFedRAMPFalse(t *testing.T) {
	account := &Account{
		Platform:    PlatformOpenAI,
		Type:        AccountTypeOAuth,
		Credentials: map[string]any{"chatgpt_account_is_fedramp": false},
	}
	h := make(http.Header)
	setOpenAIChatGPTAccountHeaders(h, account)

	if got := h.Get("x-openai-fedramp"); got != "" {
		t.Fatalf("expected x-openai-fedramp to be absent, got %q", got)
	}
}

func TestSetOpenAIChatGPTAccountHeadersDeletesHeaderWhenFedRAMPFalse(t *testing.T) {
	account := &Account{
		Platform:    PlatformOpenAI,
		Type:        AccountTypeOAuth,
		Credentials: map[string]any{"chatgpt_account_is_fedramp": false},
	}
	h := make(http.Header)
	h.Set("x-openai-fedramp", "true") // Simulate pre-existing header

	setOpenAIChatGPTAccountHeaders(h, account)

	if got := h.Get("x-openai-fedramp"); got != "" {
		t.Fatalf("expected x-openai-fedramp to be deleted, got %q", got)
	}
}

func TestSetOpenAIChatGPTAccountHeadersDeletesHeaderForNonOpenAIOAuth(t *testing.T) {
	account := &Account{
		Platform:    PlatformAnthropic,
		Type:        AccountTypeOAuth,
		Credentials: map[string]any{"chatgpt_account_is_fedramp": true},
	}
	h := make(http.Header)
	h.Set("x-openai-fedramp", "true")

	setOpenAIChatGPTAccountHeaders(h, account)

	if got := h.Get("x-openai-fedramp"); got != "" {
		t.Fatalf("expected x-openai-fedramp to be deleted for non-OpenAI account, got %q", got)
	}
}

func TestSetOpenAIChatGPTAccountHeadersNilAccount(t *testing.T) {
	h := make(http.Header)
	h.Set("x-openai-fedramp", "true")

	setOpenAIChatGPTAccountHeaders(h, nil)

	// nil account means no account info available; header is left unchanged
	if got := h.Get("x-openai-fedramp"); got != "true" {
		t.Fatalf("expected x-openai-fedramp unchanged for nil account, got %q", got)
	}
}

func TestSetOpenAIChatGPTAccountHeadersNilHeader(t *testing.T) {
	account := &Account{
		Platform:    PlatformOpenAI,
		Type:        AccountTypeOAuth,
		Credentials: map[string]any{"chatgpt_account_is_fedramp": true},
	}
	// Should not panic with nil header
	setOpenAIChatGPTAccountHeaders(nil, account)
}

func TestSetOpenAIChatGPTAccountHeadersMissingFedRAMPField(t *testing.T) {
	account := &Account{
		Platform:    PlatformOpenAI,
		Type:        AccountTypeOAuth,
		Credentials: map[string]any{},
	}
	h := make(http.Header)
	setOpenAIChatGPTAccountHeaders(h, account)

	if got := h.Get("x-openai-fedramp"); got != "" {
		t.Fatalf("expected x-openai-fedramp to be absent when field missing, got %q", got)
	}
}

func TestSetOpenAIChatGPTAccountHeadersFedRAMPStringTrue(t *testing.T) {
	account := &Account{
		Platform:    PlatformOpenAI,
		Type:        AccountTypeOAuth,
		Credentials: map[string]any{"chatgpt_account_is_fedramp": "true"},
	}
	h := make(http.Header)
	setOpenAIChatGPTAccountHeaders(h, account)

	if got := h.Get("x-openai-fedramp"); got != "true" {
		t.Fatalf("expected x-openai-fedramp=true for string 'true', got %q", got)
	}
}

func TestSetOpenAIChatGPTAccountHeadersFedRAMPStringFalse(t *testing.T) {
	account := &Account{
		Platform:    PlatformOpenAI,
		Type:        AccountTypeOAuth,
		Credentials: map[string]any{"chatgpt_account_is_fedramp": "false"},
	}
	h := make(http.Header)
	setOpenAIChatGPTAccountHeaders(h, account)

	if got := h.Get("x-openai-fedramp"); got != "" {
		t.Fatalf("expected x-openai-fedramp to be absent for string 'false', got %q", got)
	}
}

func TestGetCredentialAsBoolHandlesBoolType(t *testing.T) {
	account := &Account{
		Credentials: map[string]any{"flag": true},
	}
	if got := account.GetCredentialAsBool("flag"); !got {
		t.Fatalf("expected true, got false")
	}

	account.Credentials["flag"] = false
	if got := account.GetCredentialAsBool("flag"); got {
		t.Fatalf("expected false, got true")
	}
}

func TestGetCredentialAsBoolHandlesStringType(t *testing.T) {
	account := &Account{
		Credentials: map[string]any{"flag": "true"},
	}
	if got := account.GetCredentialAsBool("flag"); !got {
		t.Fatalf("expected true for string 'true', got false")
	}

	account.Credentials["flag"] = "True"
	if got := account.GetCredentialAsBool("flag"); !got {
		t.Fatalf("expected true for string 'True', got false")
	}

	account.Credentials["flag"] = "false"
	if got := account.GetCredentialAsBool("flag"); got {
		t.Fatalf("expected false for string 'false', got true")
	}

	account.Credentials["flag"] = "  true  "
	if got := account.GetCredentialAsBool("flag"); !got {
		t.Fatalf("expected true for whitespace-padded 'true', got false")
	}
}

func TestGetCredentialAsBoolHandlesMissingField(t *testing.T) {
	account := &Account{
		Credentials: map[string]any{},
	}
	if got := account.GetCredentialAsBool("missing"); got {
		t.Fatalf("expected false for missing field, got true")
	}
}

func TestGetCredentialAsBoolHandlesNilAccount(t *testing.T) {
	var account *Account
	if got := account.GetCredentialAsBool("flag"); got {
		t.Fatalf("expected false for nil account, got true")
	}
}

func TestGetCredentialAsBoolHandlesNilCredentials(t *testing.T) {
	account := &Account{}
	if got := account.GetCredentialAsBool("flag"); got {
		t.Fatalf("expected false for nil credentials, got true")
	}
}

func TestGetCredentialAsBoolInvalidType(t *testing.T) {
	account := &Account{
		Credentials: map[string]any{"flag": 123},
	}
	if got := account.GetCredentialAsBool("flag"); got {
		t.Fatalf("expected false for non-bool/non-string type, got true")
	}
}
