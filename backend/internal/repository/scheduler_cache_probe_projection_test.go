package repository

import (
	"reflect"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

const probeTestForwardToken = "acct-forward-token-93"

const probeTestLeakTop = "zz-leak-marker-top-41"

const probeTestLeakNested = "zz-leak-marker-nested-52"

const probeTestLeakHeader = "zz-leak-marker-header-63"

// schedulerProbeTestPayload returns a fresh raw upstream billing probe that carries nested markers.
func schedulerProbeTestPayload(kind string) map[string]any {
	headers := map[string]any{"authorization": "Bearer " + probeTestLeakHeader}
	if kind == "nested_array" {
		return map[string]any{
			"status":      "ok",
			"received_at": "2026-12-25T04:00:00.123456789Z",
			"fresh_until": "2026-12-25T05:00:00Z",
			"api_key":     probeTestLeakTop,
			"data": map[string]any{
				"billing_scope":             "token",
				"effective_rate_multiplier": 0.4,
				"accounts": []any{
					map[string]any{"token": probeTestLeakNested},
					map[string]any{"headers": headers},
				},
			},
		}
	}
	return map[string]any{
		"status":       "ok",
		"received_at":  "2026-12-25T04:00:00.123456789Z",
		"fresh_until":  "2026-12-25T05:00:00Z",
		"secret":       probeTestLeakTop,
		"billing_body": "billing_body", "raw_response": "raw_response",
		"data": map[string]any{
			"billing_scope":             "token",
			"effective_rate_multiplier": 0.4,
			"api_key":                   probeTestLeakNested,
			"headers":                   headers,
		},
	}
}

func newSchedulerProbeTestAccount(probe any) service.Account {
	return service.Account{
		ID:       4201,
		Name:     "probe-test",
		Platform: service.PlatformOpenAI,
		Type:     service.AccountTypeAPIKey,
		Credentials: map[string]any{
			"api_key":       probeTestForwardToken,
			"model_mapping": map[string]any{"gpt-4o": "gpt-4o"},
		},
		Extra: map[string]any{
			service.UpstreamBillingProbeExtraKey: probe,
			"openai_passthrough":                 true,
		},
	}
}

func TestSchedulerCacheProbeProjectionNeverLeaksRawProbe(t *testing.T) {
	for _, kind := range []string{"nested_object", "nested_array"} {
		t.Run(kind, func(t *testing.T) {
			account := newSchedulerProbeTestAccount(schedulerProbeTestPayload(kind))
			pristine := newSchedulerProbeTestAccount(schedulerProbeTestPayload(kind))

			metadata := buildSchedulerMetadataAccount(account)
			fullPayload, metaPayload, err := marshalSchedulerCacheAccount(account)
			if err != nil {
				t.Fatalf("marshal scheduler cache account: %v", err)
			}

			if !reflect.DeepEqual(account, pristine) {
				t.Fatalf("input account was mutated")
			}

			want := service.OpenAISchedulingProbeProjection(&pristine)
			if want == nil {
				t.Fatalf("expected a scheduling projection for an ok probe")
			}
			if got := metadata.Extra[service.UpstreamBillingProbeExtraKey]; !reflect.DeepEqual(got, want) {
				t.Fatalf("metadata probe = %#v, want projection %#v", got, want)
			}

			for label, payload := range map[string][]byte{"metadata": metaPayload, "full": fullPayload} {
				body := string(payload)
				for _, forbidden := range []string{probeTestLeakTop, probeTestLeakNested, probeTestLeakHeader, "billing_scope", "raw_response", "billing_body"} {
					if strings.Contains(body, forbidden) {
						t.Fatalf("%s payload leaks raw probe content %q", label, forbidden)
					}
				}
			}

			if strings.Contains(string(metaPayload), probeTestForwardToken) {
				t.Fatal("metadata includes a credential")
			}
			if !strings.Contains(string(fullPayload), probeTestForwardToken) {
				t.Fatalf("full payload dropped account credentials needed for forwarding")
			}
		})
	}
}

func TestSchedulerCacheProbeProjectionDroppedWhenNoProjection(t *testing.T) {
	account := newSchedulerProbeTestAccount(nil)

	metadata := buildSchedulerMetadataAccount(account)
	if _, ok := metadata.Extra[service.UpstreamBillingProbeExtraKey]; ok {
		t.Fatalf("metadata carries a probe entry without a projection")
	}

	fullPayload, metaPayload, err := marshalSchedulerCacheAccount(account)
	if err != nil {
		t.Fatalf("marshal scheduler cache account: %v", err)
	}
	if strings.Contains(string(fullPayload), service.UpstreamBillingProbeExtraKey) ||
		strings.Contains(string(metaPayload), service.UpstreamBillingProbeExtraKey) {
		t.Fatalf("probe key leaked into a payload without a projection")
	}
	if metadata.Extra["openai_passthrough"] != true {
		t.Fatalf("non-probe extra flag was dropped from metadata")
	}
}

func TestSchedulerCacheProbeProjectionKeepsNonProbeExtraSemantics(t *testing.T) {
	account := newSchedulerProbeTestAccount(schedulerProbeTestPayload("nested_object"))
	account.Extra["session_window_utilization"] = 0.5
	account.Extra["unrelated_extra_marker"] = "zz-unrelated-marker-74"

	metadata := buildSchedulerMetadataAccount(account)
	if metadata.Extra["session_window_utilization"] != 0.5 {
		t.Fatalf("session_window_utilization missing from metadata")
	}
	if metadata.Extra["openai_passthrough"] != true {
		t.Fatalf("openai_passthrough missing from metadata")
	}
	if _, ok := metadata.Extra["unrelated_extra_marker"]; ok {
		t.Fatalf("non-allowlisted extra key leaked into metadata")
	}

	fullPayload, _, err := marshalSchedulerCacheAccount(account)
	if err != nil {
		t.Fatalf("marshal scheduler cache account: %v", err)
	}
	if !strings.Contains(string(fullPayload), "zz-unrelated-marker-74") {
		t.Fatalf("full payload dropped non-probe extra")
	}
}
