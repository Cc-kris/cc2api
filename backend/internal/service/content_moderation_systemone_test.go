package service

import (
	"context"
	"encoding/json"
	"errors"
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

func TestContentModerationTypeSafeSystemOneLargeNumberAndDecodeError(t *testing.T) {
	const marker = "LARGE_NUM_FORBIDDEN_TEXT"
	largeNumBody := []byte(`{"model":"jev-latest","state":{"huge":1e400,"text":"` + marker + `"},"questions":{"q":{"type":"noul","instructions":"judge"}}}`)

	extracted, err := ExtractContentModerationInputE(ContentModerationProtocolTypeSafeSystemOne, largeNumBody)
	require.NoError(t, err)
	require.Contains(t, extracted.Text, marker)

	_, err = ExtractContentModerationInputE(ContentModerationProtocolTypeSafeSystemOne, []byte(`{"state":`))
	require.Error(t, err)

	calls := 0
	client := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			calls++
			raw, err := io.ReadAll(req.Body)
			require.NoError(t, err)
			var payload struct {
				Input string `json:"input"`
			}
			require.NoError(t, json.Unmarshal(raw, &payload))
			score := 0.01
			flagged := strings.Contains(payload.Input, marker)
			if flagged {
				score = 0.95
			}
			respBody, err := json.Marshal(map[string]any{
				"results": []map[string]any{{"flagged": flagged, "category_scores": map[string]float64{"violence": score}}},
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
	cfg.RecordNonHits = true
	cfg.BaseURL = contentModerationTestBaseURL
	cfg.APIKeys = []string{"sk-test"}
	cfg.BlockStatus = http.StatusForbidden
	cfg.BlockMessage = "blocked"
	rawCfg, err := json.Marshal(cfg)
	require.NoError(t, err)

	repo := &contentModerationTestRepo{}
	svc := NewContentModerationServiceWithHTTPClient(
		&contentModerationTestSettingRepo{values: map[string]string{
			SettingKeyRiskControlEnabled:      "true",
			SettingKeyContentModerationConfig: string(rawCfg),
		}},
		repo, nil, nil, nil, nil, nil, nil, client,
	)

	// Valid JSON containing 1e400 must be decoded via UseNumber and audited/blocked.
	dec, err := svc.Check(context.Background(), ContentModerationCheckInput{
		Protocol: ContentModerationProtocolTypeSafeSystemOne,
		Endpoint: "/v1/systemone",
		Model:    "jev-latest",
		Body:     largeNumBody,
	})
	require.NoError(t, err)
	require.True(t, dec.Blocked)
	require.Equal(t, 1, calls)

	// Malformed or whitespace-only JSON must never be silently skipped as empty text; it returns an explicit error and blocks in pre_block.
	for idx, invalidBody := range []string{`{"state":`, "", "   \t\n  "} {
		_, err = ExtractContentModerationInputE(ContentModerationProtocolTypeSafeSystemOne, []byte(invalidBody))
		require.Error(t, err, invalidBody)

		errDec, err := svc.Check(context.Background(), ContentModerationCheckInput{
			Protocol: ContentModerationProtocolTypeSafeSystemOne,
			Endpoint: "/v1/systemone",
			Model:    "jev-latest",
			Body:     []byte(invalidBody),
		})
		require.Error(t, err, invalidBody)
		require.NotNil(t, errDec, invalidBody)
		require.True(t, errDec.Blocked, invalidBody)
		require.Equal(t, ContentModerationActionError, errDec.Action, invalidBody)
		logs := repo.snapshotLogs()
		require.Len(t, logs, idx+2)
		require.Equal(t, ContentModerationActionError, logs[idx+1].Action)
		require.NotEmpty(t, logs[idx+1].Error)
	}
}

func TestContentModerationCheck_TypeSafeSystemOneFullWindowAggregationAndPartialFailure(t *testing.T) {
	newModerationSvc := func(t *testing.T, mode string, transport roundTripFunc) (*ContentModerationService, *contentModerationTestRepo, *contentModerationTestHashCache) {
		t.Helper()
		cfg := defaultContentModerationConfig()
		cfg.Enabled = true
		cfg.Mode = mode
		cfg.RecordNonHits = true
		cfg.RetryCount = 0
		cfg.BaseURL = contentModerationTestBaseURL
		cfg.APIKeys = []string{"sk-test"}
		cfg.BlockStatus = http.StatusForbidden
		cfg.BlockMessage = "blocked"
		rawCfg, err := json.Marshal(cfg)
		require.NoError(t, err)
		repo := &contentModerationTestRepo{}
		hashCache := &contentModerationTestHashCache{}
		svc := NewContentModerationServiceWithHTTPClient(
			&contentModerationTestSettingRepo{values: map[string]string{
				SettingKeyRiskControlEnabled:      "true",
				SettingKeyContentModerationConfig: string(rawCfg),
			}},
			repo, hashCache, nil, nil, nil, nil, nil,
			&http.Client{Transport: transport},
		)
		return svc, repo, hashCache
	}

	makeJSONResp := func(t *testing.T, flagged bool, scores map[string]float64) *http.Response {
		t.Helper()
		raw, err := json.Marshal(map[string]any{
			"results": []map[string]any{{"flagged": flagged, "category_scores": scores}},
		})
		require.NoError(t, err)
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(string(raw))),
		}
	}

	t.Run("audits every window without early break and aggregates highest risk category across windows", func(t *testing.T) {
		const headMarker = "HEAD_HATE_MARKER"
		const tailMarker = "TAIL_VIOLENCE_MARKER"
		padding := strings.Repeat("okword ", 1900) // >13,000 runes
		body := []byte(`{"model":"jev-latest","questions":{"q":{"type":"noul","instructions":"` + headMarker + ` ` + padding + `"}},"state":"` + tailMarker + `"}`)

		var seen []string
		svc, repo, _ := newModerationSvc(t, ContentModerationModePreBlock, func(req *http.Request) (*http.Response, error) {
			raw, err := io.ReadAll(req.Body)
			require.NoError(t, err)
			var payload struct {
				Input string `json:"input"`
			}
			require.NoError(t, json.Unmarshal(raw, &payload))
			seen = append(seen, payload.Input)
			scores := map[string]float64{"hate": 0.01, "violence": 0.01}
			flagged := false
			if strings.Contains(payload.Input, headMarker) {
				scores["hate"] = 0.82 // >= default hate threshold 0.65 (confirmed hit on window 1)
				flagged = true
			}
			if strings.Contains(payload.Input, tailMarker) {
				scores["violence"] = 0.97 // >= default violence threshold 0.95 (higher hit on window 2)
				flagged = true
			}
			return makeJSONResp(t, flagged, scores), nil
		})

		dec, err := svc.Check(context.Background(), ContentModerationCheckInput{
			Protocol: ContentModerationProtocolTypeSafeSystemOne,
			Endpoint: "/v1/systemone",
			Model:    "jev-latest",
			Body:     body,
		})
		require.NoError(t, err)
		require.GreaterOrEqual(t, len(seen), 2, "must audit all windows even after first window hits")
		require.True(t, dec.Blocked)
		require.Equal(t, "violence", dec.HighestCategory)
		require.InDelta(t, 0.97, dec.HighestScore, 1e-9)
		require.InDelta(t, 0.82, dec.CategoryScores["hate"], 1e-9)
		require.InDelta(t, 0.97, dec.CategoryScores["violence"], 1e-9)
		logs := repo.snapshotLogs()
		require.Len(t, logs, 1)
		require.Equal(t, "violence", logs[0].HighestCategory)
		require.Empty(t, logs[0].Error)
	})

	t.Run("catches sensitive phrase straddling 12000-rune boundary via overlap window", func(t *testing.T) {
		const boundaryPhrase = "BOUNDARY_STRADDLE_SENSITIVE_PHRASE_XYZ"
		// "q " is 2 runes; place boundaryPhrase so it starts around rune 11990 and crosses 12000.
		prefix := strings.Repeat("a", 11988)
		suffix := strings.Repeat("b", 400)
		body := []byte(`{"model":"jev-latest","questions":{"q":{"type":"noul","instructions":"` + prefix + boundaryPhrase + `"}},"state":"` + suffix + `"}`)

		var seen []string
		svc, _, _ := newModerationSvc(t, ContentModerationModePreBlock, func(req *http.Request) (*http.Response, error) {
			raw, err := io.ReadAll(req.Body)
			require.NoError(t, err)
			var payload struct {
				Input string `json:"input"`
			}
			require.NoError(t, json.Unmarshal(raw, &payload))
			seen = append(seen, payload.Input)
			flagged := strings.Contains(payload.Input, boundaryPhrase)
			score := 0.01
			if flagged {
				score = 0.96
			}
			return makeJSONResp(t, flagged, map[string]float64{"violence": score}), nil
		})

		dec, err := svc.Check(context.Background(), ContentModerationCheckInput{
			Protocol: ContentModerationProtocolTypeSafeSystemOne,
			Endpoint: "/v1/systemone",
			Model:    "jev-latest",
			Body:     body,
		})
		require.NoError(t, err)
		require.GreaterOrEqual(t, len(seen), 2)
		require.NotContains(t, seen[0], boundaryPhrase, "phrase must be split at end of window 1")
		require.Contains(t, seen[1], boundaryPhrase, "overlap window 2 must contain intact boundary phrase")
		require.True(t, dec.Blocked)
		require.Equal(t, "violence", dec.HighestCategory)
	})

	t.Run("observe mode audits all windows and records aggregated highest score", func(t *testing.T) {
		const headMarker = "OBS_HEAD_MARKER"
		const tailMarker = "OBS_TAIL_MARKER"
		padding := strings.Repeat("safe ", 2600) // >13,000 runes
		body := []byte(`{"model":"jev-latest","questions":{"q":{"type":"noul","instructions":"` + headMarker + ` ` + padding + `"}},"state":"` + tailMarker + `"}`)

		var seen int
		svc, repo, hashCache := newModerationSvc(t, ContentModerationModeObserve, func(req *http.Request) (*http.Response, error) {
			seen++
			raw, err := io.ReadAll(req.Body)
			require.NoError(t, err)
			var payload struct {
				Input string `json:"input"`
			}
			require.NoError(t, json.Unmarshal(raw, &payload))
			scores := map[string]float64{"sexual": 0.02, "hate": 0.01}
			if strings.Contains(payload.Input, headMarker) {
				scores["sexual"] = 0.81 // >= default sexual threshold 0.65 (hit on window 1)
			}
			if strings.Contains(payload.Input, tailMarker) {
				scores["hate"] = 0.94 // >= default hate threshold 0.65 (higher hit on window 2)
			}
			return makeJSONResp(t, scores["sexual"] > 0.65 || scores["hate"] > 0.65, scores), nil
		})

		content, err := ExtractContentModerationInputE(ContentModerationProtocolTypeSafeSystemOne, body)
		require.NoError(t, err)
		content.Normalize()
		cfg, err := svc.loadConfig(context.Background())
		require.NoError(t, err)
		queueDelay := 5
		dec := svc.checkSync(context.Background(), ContentModerationCheckInput{
			Protocol: ContentModerationProtocolTypeSafeSystemOne,
			Endpoint: "/v1/systemone",
			Model:    "jev-latest",
			Body:     body,
		}, cfg, content, content.Hash(), &queueDelay, false)

		require.GreaterOrEqual(t, seen, 2)
		require.True(t, dec.Allowed)
		require.False(t, dec.Blocked)
		require.True(t, dec.Flagged)
		require.Equal(t, ContentModerationActionAllow, dec.Action)
		require.Equal(t, "hate", dec.HighestCategory)
		require.InDelta(t, 0.94, dec.HighestScore, 1e-9)
		require.Equal(t, []string{content.Hash()}, hashCache.recorded)
		logs := repo.snapshotLogs()
		require.Len(t, logs, 1)
		require.Equal(t, "hate", logs[0].HighestCategory)
		require.InDelta(t, 0.81, logs[0].CategoryScores["sexual"], 1e-9)
		require.InDelta(t, 0.94, logs[0].CategoryScores["hate"], 1e-9)
	})

	t.Run("partial chunk failures are explicitly recorded rather than silently masked", func(t *testing.T) {
		padding := strings.Repeat("safe ", 2600)
		body := []byte(`{"model":"jev-latest","questions":{"q":{"type":"noul","instructions":"HEAD_HIT ` + padding + `"}},"state":"tail"}`)

		// Sub-case A: chunk 1 clean, chunk 2 fails -> logged as error with partial failure detail.
		callIdx := 0
		svcCleanFail, repoCleanFail, _ := newModerationSvc(t, ContentModerationModePreBlock, func(req *http.Request) (*http.Response, error) {
			callIdx++
			if callIdx == 2 {
				return nil, errors.New("upstream timeout on chunk 2")
			}
			return makeJSONResp(t, false, map[string]float64{"violence": 0.02}), nil
		})
		decA, err := svcCleanFail.Check(context.Background(), ContentModerationCheckInput{
			Protocol: ContentModerationProtocolTypeSafeSystemOne,
			Endpoint: "/v1/systemone",
			Model:    "jev-latest",
			Body:     body,
		})
		require.NoError(t, err)
		require.True(t, decA.Allowed)
		logsA := repoCleanFail.snapshotLogs()
		require.Len(t, logsA, 1)
		require.Equal(t, ContentModerationActionError, logsA[0].Action)
		require.Contains(t, logsA[0].Error, "partial moderation failure")
		require.Contains(t, logsA[0].Error, "chunk 2/")

		// Sub-case B: chunk 1 flags, chunk 2 fails -> still blocks on confirmed hit AND records partial failure error.
		callIdx = 0
		svcHitFail, repoHitFail, _ := newModerationSvc(t, ContentModerationModePreBlock, func(req *http.Request) (*http.Response, error) {
			callIdx++
			if callIdx == 2 {
				return nil, errors.New("upstream 503 on chunk 2")
			}
			return makeJSONResp(t, true, map[string]float64{"hate": 0.91}), nil
		})
		decB, err := svcHitFail.Check(context.Background(), ContentModerationCheckInput{
			Protocol: ContentModerationProtocolTypeSafeSystemOne,
			Endpoint: "/v1/systemone",
			Model:    "jev-latest",
			Body:     body,
		})
		require.NoError(t, err)
		require.True(t, decB.Blocked)
		require.Equal(t, "hate", decB.HighestCategory)
		logsB := repoHitFail.snapshotLogs()
		require.Len(t, logsB, 1)
		require.Equal(t, ContentModerationActionBlock, logsB[0].Action)
		require.Contains(t, logsB[0].Error, "partial moderation failure")
		require.Contains(t, logsB[0].Error, "chunk 2/")
	})

	t.Run("all windows failing with zero thresholds enters error path without false-flagging or banning", func(t *testing.T) {
		padding := strings.Repeat("safe ", 2600)
		body := []byte(`{"model":"jev-latest","questions":{"q":{"type":"noul","instructions":"` + padding + `"}},"state":"tail"}`)

		cfg := defaultContentModerationConfig()
		cfg.Enabled = true
		cfg.Mode = ContentModerationModePreBlock
		cfg.RecordNonHits = true
		cfg.RetryCount = 0
		cfg.BaseURL = contentModerationTestBaseURL
		cfg.APIKeys = []string{"sk-test"}
		cfg.BlockStatus = http.StatusForbidden
		cfg.BlockMessage = "blocked"
		cfg.Thresholds = map[string]float64{
			"violence":   0,
			"hate":       0,
			"harassment": 0,
		}
		rawCfg, err := json.Marshal(cfg)
		require.NoError(t, err)

		repo := &contentModerationTestRepo{}
		hashCache := &contentModerationTestHashCache{}
		svc := NewContentModerationServiceWithHTTPClient(
			&contentModerationTestSettingRepo{values: map[string]string{
				SettingKeyRiskControlEnabled:      "true",
				SettingKeyContentModerationConfig: string(rawCfg),
			}},
			repo, hashCache, nil, nil, nil, nil, nil,
			&http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				return nil, errors.New("all upstream moderation calls failed")
			})},
		)

		dec, err := svc.Check(context.Background(), ContentModerationCheckInput{
			UserID:   42,
			Protocol: ContentModerationProtocolTypeSafeSystemOne,
			Endpoint: "/v1/systemone",
			Model:    "jev-latest",
			Body:     body,
		})
		require.NoError(t, err)
		require.True(t, dec.Allowed)
		require.False(t, dec.Blocked)
		require.False(t, dec.Flagged)
		require.Equal(t, ContentModerationActionAllow, dec.Action)
		require.Empty(t, hashCache.recorded)
		logs := repo.snapshotLogs()
		require.Len(t, logs, 1)
		require.Equal(t, ContentModerationActionError, logs[0].Action)
		require.False(t, logs[0].Flagged)
		require.Zero(t, logs[0].ViolationCount)
		require.NotEmpty(t, logs[0].Error)
	})
}
