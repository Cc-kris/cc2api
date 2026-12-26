package service

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestParseCyberPolicyUserAllowlist(t *testing.T) {
	ids, err := ParseCyberPolicyUserAllowlist("12, 34\n12\t56")
	require.NoError(t, err)
	require.Len(t, ids, 3)
	for _, raw := range []string{"0", "-1", "12,invalid", "9223372036854775808", strings.Repeat("1", 16385)} {
		ids, err := ParseCyberPolicyUserAllowlist(raw)
		require.Error(t, err)
		require.Nil(t, ids)
	}
	ids, err = ParseCyberPolicyUserAllowlist("")
	require.NoError(t, err)
	require.Empty(t, ids)
}

func TestRiskControlAllowlistAuditsWithoutLocalPenalties(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(moderationAPIResponse{Results: []moderationAPIResult{{CategoryScores: map[string]float64{"sexual": 0.99}}}})
	}))
	defer server.Close()

	for _, path := range []string{"keyword", "hash", "pre_block", "observe"} {
		t.Run(path, func(t *testing.T) {
			cfg := defaultContentModerationConfig()
			cfg.Enabled = true
			cfg.AutoBanEnabled = true
			cfg.EmailOnHit = true
			cfg.BanThreshold = 1
			cfg.Mode = ContentModerationModePreBlock
			cfg.BaseURL = server.URL
			cfg.APIKeys = []string{"sk-test"}
			if path == "observe" {
				cfg.Mode = ContentModerationModeObserve
			}
			if path == "keyword" {
				cfg.BlockedKeywords = []string{"blocked prompt"}
			}
			hashes := &contentModerationTestHashCache{hashes: map[string]struct{}{}}
			if path == "hash" {
				cfg.PreHashCheckEnabled = true
				hashes.hashes[(ContentModerationInput{Text: "blocked prompt"}).Hash()] = struct{}{}
			}
			raw, err := json.Marshal(cfg)
			require.NoError(t, err)

			repo := &contentModerationTestRepo{}
			userRepo := &contentModerationTestUserRepo{user: &User{ID: 12, Role: RoleUser, Status: StatusActive}}
			invalidator := &contentModerationTestAuthCacheInvalidator{}
			settingRepo := &contentModerationTestSettingRepo{values: map[string]string{
				SettingKeyRiskControlEnabled:       "true",
				SettingKeyContentModerationConfig:  string(raw),
				SettingKeyCyberPolicyUserAllowlist: "12",
			}}
			svc := NewContentModerationServiceWithHTTPClient(
				settingRepo, repo, hashes, nil, userRepo, nil, invalidator, &EmailService{}, server.Client(),
			)

			decision, err := svc.Check(context.Background(), ContentModerationCheckInput{
				UserID:    12,
				UserEmail: "trusted@example.com",
				Protocol:  ContentModerationProtocolOpenAIChat,
				Body:      []byte(`{"messages":[{"role":"user","content":"blocked prompt"}]}`),
			})
			require.NoError(t, err)
			require.True(t, decision.Allowed)
			require.False(t, decision.Blocked)
			require.Equal(t, ContentModerationActionAllow, decision.Action)

			require.Eventually(t, func() bool {
				return repo.logCount() == 1
			}, time.Second, 10*time.Millisecond)

			logs := repo.snapshotLogs()
			require.Len(t, logs, 1)
			require.True(t, logs[0].Flagged)
			require.Equal(t, ContentModerationModeRiskControlLogOnly, logs[0].Mode)
			require.Equal(t, ContentModerationActionAllow, logs[0].Action)
			require.False(t, logs[0].AutoBanned)
			require.False(t, logs[0].EmailSent)
			require.Zero(t, logs[0].ViolationCount)
			require.Empty(t, userRepo.updatedSnapshot())
			require.Empty(t, invalidator.invalidatedUserIDs())
			if path != "hash" {
				require.Zero(t, hashes.hashCount())
			}
		})
	}
}

type failingModerationAllowlistSettingRepo struct {
	contentModerationTestSettingRepo
	fail bool
}

func (r *failingModerationAllowlistSettingRepo) GetValue(ctx context.Context, key string) (string, error) {
	if r.fail && key == SettingKeyCyberPolicyUserAllowlist {
		return "", errors.New("database unavailable")
	}
	return r.contentModerationTestSettingRepo.GetValue(ctx, key)
}

func TestRiskControlAllowlistRetainsMembershipOnFailure(t *testing.T) {
	repo := &failingModerationAllowlistSettingRepo{
		contentModerationTestSettingRepo: contentModerationTestSettingRepo{values: map[string]string{
			SettingKeyCyberPolicyUserAllowlist: "12",
		}},
	}
	svc := &ContentModerationService{settingRepo: repo}
	ctx := context.Background()
	require.True(t, svc.isRiskControlAllowlisted(ctx, 12))
	repo.fail = true
	require.True(t, svc.isRiskControlAllowlisted(ctx, 12))
	repo.fail = false
	repo.values[SettingKeyCyberPolicyUserAllowlist] = "34"
	require.False(t, svc.isRiskControlAllowlisted(ctx, 12))
	require.True(t, svc.isRiskControlAllowlisted(ctx, 34))
}
