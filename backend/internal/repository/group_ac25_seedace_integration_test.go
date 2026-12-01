//go:build integration

package repository

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/domain"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/migrations"
	"github.com/stretchr/testify/require"
)

// ac25Settings answers only the sales pricing resolver flag, which must be off
// so Create prices through the legacy group video price columns.
type ac25Settings struct{ service.SettingRepository }

func (ac25Settings) GetValue(_ context.Context, key string) (string, error) {
	if key == service.SettingKeySalesPricingResolverEnabled {
		return "false", nil
	}
	return "", errors.New("setting not set")
}

type ac25Accounts struct {
	service.AccountRepository
	list []service.Account
}

func (r *ac25Accounts) ListSchedulableByGroupIDAndPlatform(context.Context, int64, string) ([]service.Account, error) {
	return r.list, nil
}

func (r *ac25Accounts) GetByID(_ context.Context, id int64) (*service.Account, error) {
	for i := range r.list {
		if r.list[i].ID == id {
			account := r.list[i]
			return &account, nil
		}
	}
	return nil, errors.New("account not found")
}

type ac25Logs struct {
	service.UsageLogRepository
	created []*service.UsageLog
}

func (r *ac25Logs) CreateBestEffort(_ context.Context, log *service.UsageLog) error {
	r.created = append(r.created, log)
	return nil
}

func (r *ac25Logs) GetSeedaceVideoByTaskID(_ context.Context, keyID int64, taskID string) (*service.UsageLog, error) {
	for _, log := range r.created {
		if log.APIKeyID == keyID && log.VideoTaskID != nil && *log.VideoTaskID == taskID {
			return log, nil
		}
	}
	return nil, service.ErrUsageLogNotFound
}

// ac25Billing captures the charge command without debiting a balance.
type ac25Billing struct {
	commands []service.UsageBillingCommand
}

func (r *ac25Billing) Apply(_ context.Context, cmd *service.UsageBillingCommand) (*service.UsageBillingApplyResult, error) {
	r.commands = append(r.commands, *cmd)
	return &service.UsageBillingApplyResult{Applied: true}, nil
}

type ac25Call struct {
	method    string
	url       string
	accountID int64
}

// ac25Upstream is an in-process transport. It never opens a socket.
type ac25Upstream struct {
	service.HTTPUpstream
	calls []ac25Call
}

func (u *ac25Upstream) Do(req *http.Request, _ string, accountID int64, _ int) (*http.Response, error) {
	u.calls = append(u.calls, ac25Call{method: req.Method, url: req.URL.String(), accountID: accountID})
	body := `{"data":{"task_id":"task-create"}}`
	if req.Method == http.MethodGet {
		body = `{"data":{"status":"succeeded"}}`
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}, nil
}

func (u *ac25Upstream) DoWithTLS(req *http.Request, proxyURL string, accountID int64, concurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxyURL, accountID, concurrency)
}

func ac25SeedaceAccount(id int64, baseURL, apiKey string) service.Account {
	return service.Account{
		ID:          id,
		Platform:    service.PlatformSeedace,
		Type:        domain.AccountTypeAPIKey,
		Credentials: map[string]any{"base_url": baseURL, "api_key": apiKey},
		Extra:       map[string]any{"url_relay_enabled": true},
	}
}

func TestAC25SeedacePricingSurvivesMigration264AndPollDoesNotDebit(t *testing.T) {
	ctx := context.Background()
	client, db := isolatedSuiteDB(t)
	groupRepo := NewGroupRepository(client, db)

	seedaceGroup := &service.Group{Name: "ac25-seedace", Platform: service.PlatformSeedace, Status: service.StatusActive, RateMultiplier: 2}
	require.NoError(t, groupRepo.Create(ctx, seedaceGroup))
	openaiGroup := &service.Group{Name: "ac25-openai", Platform: service.PlatformOpenAI, Status: service.StatusActive, RateMultiplier: 1}
	require.NoError(t, groupRepo.Create(ctx, openaiGroup))

	// Seed the pre-264 video price state, then replay the real migration 264.
	_, err := db.ExecContext(ctx, `UPDATE groups SET video_price_480p = 0, video_price_720p = 0.03, video_price_1080p = 0.07,
		video_model_prices = '{"grok-imagine-video-1.5":{"720p":0.15}}'::jsonb WHERE id IN ($1, $2)`,
		seedaceGroup.ID, openaiGroup.ID)
	require.NoError(t, err)
	migration264, err := migrations.FS.ReadFile("264_clear_non_grok_video_generation_config.sql")
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, string(migration264))
	require.NoError(t, err)

	seedace, err := groupRepo.GetByID(ctx, seedaceGroup.ID)
	require.NoError(t, err)
	require.NotNil(t, seedace.VideoPrice720P)
	require.InDelta(t, 0.03, *seedace.VideoPrice720P, 1e-12)
	openai, err := groupRepo.GetByID(ctx, openaiGroup.ID)
	require.NoError(t, err)
	require.Nil(t, openai.VideoPrice720P)

	accounts := &ac25Accounts{list: []service.Account{
		ac25SeedaceAccount(101, "https://upstream-a.example/v1", "key-a"),
		ac25SeedaceAccount(202, "https://upstream-b.example/v1", "key-b"),
	}}
	logs := &ac25Logs{}
	billing := &ac25Billing{}
	upstream := &ac25Upstream{}
	cfg := &config.Config{RunMode: config.RunModeStandard}
	settings := service.NewSettingService(ac25Settings{}, cfg)
	require.False(t, settings.IsSalesPricingResolverEnabled(ctx))
	svc := service.NewSeedaceVideoService(accounts, logs, billing, nil, nil, nil,
		service.NewBillingService(cfg, nil), nil, nil, nil, &service.DeferredService{}, nil, nil,
		upstream, cfg, settings)

	apiKey := &service.APIKey{ID: 22, User: &service.User{ID: 33}, GroupID: &seedace.ID, Group: seedace}
	body := []byte(`{"model":"seedance-2.0-720","duration":4}`)
	created, err := svc.Create(ctx, service.SeedaceVideoCreateInput{APIKey: apiKey, Body: body})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, created.StatusCode)
	require.Len(t, logs.created, 1)
	usage := logs.created[0]
	require.InDelta(t, 0.12, usage.TotalCost, 1e-12)
	require.InDelta(t, 0.24, usage.ActualCost, 1e-12)
	require.Equal(t, "task-create", *usage.VideoTaskID)
	require.Equal(t, 4, *usage.VideoDurationSeconds)
	require.Len(t, billing.commands, 1)
	cmd := billing.commands[0]
	require.InDelta(t, 0.24, cmd.BalanceCost, 1e-12)
	require.Zero(t, cmd.SubscriptionCost)
	require.Equal(t, apiKey.ID, cmd.APIKeyID)
	require.Equal(t, usage.AccountID, cmd.AccountID)
	require.Equal(t, service.HashUsageRequestPayload(body), cmd.RequestPayloadHash)
	require.Equal(t, []ac25Call{{http.MethodPost, "https://upstream-a.example/v1/video/generations", 101}}, upstream.calls)

	// Make the default selection differ from the account that created the task.
	accounts.list[0], accounts.list[1] = accounts.list[1], accounts.list[0]
	polled, err := svc.Poll(ctx, service.SeedaceVideoPollInput{APIKey: apiKey, TaskID: "task-create"})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, polled.StatusCode)
	require.JSONEq(t, `{"data":{"status":"succeeded"}}`, string(polled.Body))
	require.Len(t, billing.commands, 1, "poll must not submit a new charge")
	require.Len(t, logs.created, 1, "poll must not write a usage log")
	require.Len(t, upstream.calls, 2)
	require.Equal(t, ac25Call{http.MethodGet, "https://upstream-a.example/v1/video/generations/task-create", 101}, upstream.calls[1])
}
