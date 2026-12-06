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
