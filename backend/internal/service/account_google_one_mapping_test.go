//go:build unit

package service

import (
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/geminicli"
)

func TestAccountGetModelMapping_NilCredentialsGeminiOAuthHasNoGoogleOneMapping(t *testing.T) {
	// nil Credentials carries no oauth_type, so IsGeminiGoogleOne is false and
	// the nil-credentials Google One branch is not reachable through a real Account.
	account := &Account{
		Platform:    PlatformGemini,
		Type:        AccountTypeOAuth,
		Credentials: nil,
	}
	if got := account.GetModelMapping(); len(got) != 0 {
		t.Fatalf("nil credentials: got %v, want empty mapping", got)
	}
}

func TestAccountGetModelMapping_GoogleOneEmptyMappingUsesConservativeDefaults(t *testing.T) {
	account := &Account{
		Platform: PlatformGemini,
		Type:     AccountTypeOAuth,
		Credentials: map[string]any{
			"oauth_type": "google_one",
		},
	}
	got := account.GetModelMapping()
	want := geminicli.GoogleOneModelMapping()
	if len(got) != len(want) {
		t.Fatalf("empty mapping: got %d models, want %d (%v)", len(got), len(want), got)
	}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("empty mapping: model %q got %q, want %q", k, got[k], v)
		}
	}
}

func TestAccountGetModelMapping_GoogleOneExplicitMappingWins(t *testing.T) {
	account := &Account{
		Platform: PlatformGemini,
		Type:     AccountTypeOAuth,
		Credentials: map[string]any{
			"oauth_type": "google_one",
			"model_mapping": map[string]any{
				"alias-pro": "gemini-2.5-pro",
			},
		},
	}
	got := account.GetModelMapping()
	if len(got) != 1 || got["alias-pro"] != "gemini-2.5-pro" {
		t.Fatalf("explicit mapping: got %v, want only alias-pro->gemini-2.5-pro", got)
	}
}

func TestAccountGetModelMapping_NonGoogleOneGeminiOAuthReturnsNil(t *testing.T) {
	// Control: Code Assist OAuth (oauth_type code_assist) must not receive the Google One whitelist.
	accounts := map[string]*Account{
		"nil credentials": {
			Platform: PlatformGemini,
			Type:     AccountTypeOAuth,
		},
		"empty mapping": {
			Platform: PlatformGemini,
			Type:     AccountTypeOAuth,
			Credentials: map[string]any{
				"oauth_type": "code_assist",
			},
		},
	}
	for name, account := range accounts {
		if got := account.GetModelMapping(); got != nil {
			t.Fatalf("%s: non-Google-One Gemini OAuth got mapping %v, want nil", name, got)
		}
	}
}

func TestAccountGetModelMapping_GoogleOneRequiresOAuthType(t *testing.T) {
	// Control: Gemini API key accounts with the same oauth_type field must not match.
	account := &Account{
		Platform: PlatformGemini,
		Type:     AccountTypeAPIKey,
		Credentials: map[string]any{
			"oauth_type": "google_one",
		},
	}
	if got := account.GetModelMapping(); got != nil {
		t.Fatalf("apikey account got mapping %v, want nil", got)
	}
}
