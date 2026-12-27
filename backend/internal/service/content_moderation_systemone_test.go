package service

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/require"
)

func TestExtractContentModerationInputTypeSafeSystemOne(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
		want string
	}{
		{"string", `{"state":"plain text"}`, "plain text"},
		{"object", `{"state":{"title":"hello","nested":{"body":"world"}}}`, "nested body world title hello"},
		{"array", `{"state":["first",{"text":"second"},3]}`, "first text second"},
		{"questions", `{"state":"state text","questions":{"c":{"type":"choice","instructions":"pick one","criteria":{"label a":{"description":"desc a"},"label b":null}},"s":{"type":"score","criteria":["low",{"text":"high"}]},"n":{"type":"noul","instructions":["judge"],"criteria":{"true":"yes"},"ext":"extra"}},"top":{"k":"v"}}`, "c label a description desc a label b pick one n true yes ext extra judge s low text high top k v state text"},
		{"key only payload", `{"state":{"hidden state key":1},"questions":{"hidden question id":{"type":"noul"}}}`, "hidden question id hidden state key"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := ExtractContentModerationInput(ContentModerationProtocolTypeSafeSystemOne, []byte(tc.body))
			require.Equal(t, tc.want, input.Text)
			require.Empty(t, input.Images)
		})
	}
}

func TestExtractContentModerationInputTypeSafeSystemOneKeepsReminderText(t *testing.T) {
	body := `{"state":"<system-reminder>hidden payload</system-reminder>","questions":{"q":{"type":"noul","instructions":"<system-reminder>hidden instructions</system-reminder>"}}}`
	input := ExtractContentModerationInput(ContentModerationProtocolTypeSafeSystemOne, []byte(body))
	require.Contains(t, input.Text, "hidden payload")
	require.Contains(t, input.Text, "hidden instructions")
}

func TestTypeSafeSystemOneKeyOrderInvarianceForModeration(t *testing.T) {
	bodyA := []byte(`{
		"model": "jev-latest",
		"stream": false,
		"state": {"z": "tail", "a": ["item1", {"k2": "v2", "k1": "v1"}, "item2"]},
		"questions": {
			"q2": {"type": "choice", "instructions": "pick", "criteria": {"b": "beta", "a": "alpha"}, "x_ext": "extra"},
			"q1": {"type": "noul", "criteria": {"true": "yes", "false": "no"}, "instructions": "judge"}
		},
		"ext_z": {"b": "2", "a": "1"},
		"ext_a": "first-ext"
	}`)
	bodyB := []byte(`{
		"ext_a": "first-ext",
		"ext_z": {"a": "1", "b": "2"},
		"questions": {
			"q1": {"instructions": "judge", "criteria": {"false": "no", "true": "yes"}, "type": "noul"},
			"q2": {"x_ext": "extra", "criteria": {"a": "alpha", "b": "beta"}, "instructions": "pick", "type": "choice"}
		},
		"state": {"a": ["item1", {"k1": "v1", "k2": "v2"}, "item2"], "z": "tail"},
		"stream": false,
		"model": "jev-latest"
	}`)

	modA := ExtractContentModerationInput(ContentModerationProtocolTypeSafeSystemOne, bodyA)
	modB := ExtractContentModerationInput(ContentModerationProtocolTypeSafeSystemOne, bodyB)
	require.Equal(t, modA.Text, modB.Text)
	require.Equal(t, modA.Hash(), modB.Hash())
}

func TestContentModerationCheck_TypeSafeSystemOneOver12000RunesAuditsTailState(t *testing.T) {
	const sensitiveMarker = "TAIL_SENSITIVE_PAYLOAD_MARKER"
	longPadding := strings.Repeat("benignword ", 1400) // >15,000 runes
	bodyFlagged := []byte(`{"model":"jev-latest","questions":{"q":{"type":"noul","instructions":"` + longPadding + `"}},"state":"safe prefix ` + sensitiveMarker + `"}`)
	bodyCleanSamePrefix := []byte(`{"model":"jev-latest","questions":{"q":{"type":"noul","instructions":"` + longPadding + `"}},"state":"safe prefix CLEAN_TAIL_MARKER"}`)

	extractedFlagged := ExtractContentModerationInput(ContentModerationProtocolTypeSafeSystemOne, bodyFlagged)
	extractedClean := ExtractContentModerationInput(ContentModerationProtocolTypeSafeSystemOne, bodyCleanSamePrefix)
	require.Greater(t, utf8.RuneCountInString(extractedFlagged.Text), maxModerationInputRunes)
	require.Contains(t, extractedFlagged.Text, sensitiveMarker)
	// Full untruncated hashing ensures differences past 12000 runes produce distinct hashes.
	require.NotEqual(t, extractedFlagged.Hash(), extractedClean.Hash())

	var seenInputs []string
	client := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			raw, err := io.ReadAll(req.Body)
			require.NoError(t, err)
			var payload struct {
				Input string `json:"input"`
			}
			require.NoError(t, json.Unmarshal(raw, &payload))
			seenInputs = append(seenInputs, payload.Input)

			flagged := strings.Contains(payload.Input, sensitiveMarker)
			score := 0.01
			if flagged {
				score = 0.98
			}
			respBody, err := json.Marshal(map[string]any{
				"results": []map[string]any{{
					"flagged": flagged,
					"category_scores": map[string]float64{
						"violence": score,
					},
				}},
			})
			require.NoError(t, err)
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(string(respBody))),
			}, nil
		}),
	}

	cfg := defaultContentModerationConfig()
	cfg.Enabled = true
	cfg.Mode = ContentModerationModePreBlock
	cfg.PreHashCheckEnabled = true
	cfg.BaseURL = contentModerationTestBaseURL
	cfg.APIKeys = []string{"sk-test"}
	cfg.BlockStatus = http.StatusForbidden
	cfg.BlockMessage = "blocked by moderation"
	rawCfg, err := json.Marshal(cfg)
	require.NoError(t, err)

	repo := &contentModerationTestRepo{}
	hashCache := &contentModerationTestHashCache{}
	svc := NewContentModerationServiceWithHTTPClient(
		&contentModerationTestSettingRepo{values: map[string]string{
			SettingKeyRiskControlEnabled:      "true",
			SettingKeyContentModerationConfig: string(rawCfg),
		}},
		repo,
		hashCache,
		nil, nil, nil, nil, nil,
		client,
	)

	// 1. Long request with sensitive content in trailing state past 12000 runes must be chunked and blocked.
	decision, err := svc.Check(context.Background(), ContentModerationCheckInput{
		Protocol: ContentModerationProtocolTypeSafeSystemOne,
		Endpoint: "/v1/systemone",
		Model:    "jev-latest",
		Body:     bodyFlagged,
	})
	require.NoError(t, err)
	require.True(t, decision.Blocked)
	require.Equal(t, ContentModerationActionBlock, decision.Action)
	require.Equal(t, "violence", decision.HighestCategory)
	require.GreaterOrEqual(t, len(seenInputs), 2, "expected multi-chunk moderation for >12000 runes")
	require.NotContains(t, seenInputs[0], sensitiveMarker)
	require.Contains(t, seenInputs[len(seenInputs)-1], sensitiveMarker)
	require.Equal(t, []string{extractedFlagged.Hash()}, hashCache.recorded)
	require.Len(t, repo.logs, 1)
	require.LessOrEqual(t, utf8.RuneCountInString(repo.logs[0].InputExcerpt), maxModerationExcerptRunes)

	// 2. Repeating the exact flagged long request hits pre-hash block without extra moderation API calls.
	callsBeforeRepeat := len(seenInputs)
	repeatDecision, err := svc.Check(context.Background(), ContentModerationCheckInput{
		Protocol: ContentModerationProtocolTypeSafeSystemOne,
		Endpoint: "/v1/systemone",
		Model:    "jev-latest",
		Body:     bodyFlagged,
	})
	require.NoError(t, err)
	require.True(t, repeatDecision.Blocked)
	require.Equal(t, ContentModerationActionHashBlock, repeatDecision.Action)
	require.Equal(t, extractedFlagged.Hash(), repeatDecision.InputHash)
	require.Equal(t, callsBeforeRepeat, len(seenInputs))

	// 3. Same >12000-rune prefix with a clean trailing state must not falsely hash-block and must pass.
	cleanDecision, err := svc.Check(context.Background(), ContentModerationCheckInput{
		Protocol: ContentModerationProtocolTypeSafeSystemOne,
		Endpoint: "/v1/systemone",
		Model:    "jev-latest",
		Body:     bodyCleanSamePrefix,
	})
	require.NoError(t, err)
	require.True(t, cleanDecision.Allowed)
	require.False(t, cleanDecision.Blocked)
	require.Equal(t, ContentModerationActionAllow, cleanDecision.Action)
}
