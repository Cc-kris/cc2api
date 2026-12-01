package service

import (
	"context"
	"math"
	"testing"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/stretchr/testify/require"
)

func TestVideoModelPricePriority(t *testing.T) {
	legacy := 0.11
	group := &Group{VideoPrice1080P: &legacy, VideoModelPrices: map[string]map[string]float64{
		"grok-imagine-video-1.5": {"720p": 0.12},
		"grok-imagine-video-2":   {"720p": 0},
	}}
	svc := &OpenAIGatewayService{billingService: &BillingService{}}
	for _, tt := range []struct {
		model, resolution string
		price             float64
	}{
		{"xai/grok-imagine-video-1.5-preview", "hd", 0.12},
		{"grok-imagine-video-1.5", "1080p", 0.11},
		{"grok-imagine-video-1.5", "480p", 0.08},
		{"grok-imagine-video", "480p", 0.05},
		{"grok-imagine-video-2", "720p", 0},
		{"grok-imagine-video-1.5", "unsupported", 0.08},
	} {
		t.Run(tt.model+"/"+tt.resolution, func(t *testing.T) {
			cost, err := svc.calculateOpenAIVideoCost(context.Background(), tt.model, &APIKey{Group: group}, &OpenAIForwardResult{
				VideoCount: 1, VideoResolution: tt.resolution, VideoDurationSeconds: 5,
			}, 2)
			require.NoError(t, err)
			require.Equal(t, string(BillingModeVideo), cost.BillingMode)
			require.InDelta(t, 5*tt.price, cost.TotalCost, 1e-10)
			require.InDelta(t, 10*tt.price, cost.ActualCost, 1e-10)
		})
	}
	group.VideoModelPrices["grok-imagine-video-1.5"]["480p"] = 0.01
	info := ParseGrokMediaRequest("application/json", []byte(`{"model":"grok-imagine-video-1.5","resolution":"unsupported"}`))
	require.Nil(t, LookupVideoModelPrice(group.VideoModelPrices, info.Model, info.Resolution))
	require.Equal(t, 0.01, *LookupVideoModelPrice(group.VideoModelPrices, info.Model, ""))
}

func TestNormalizeVideoModelPrices(t *testing.T) {
	in := map[string]map[string]float64{
		" xai/GROK-IMAGINE-VIDEO-1.5-PREVIEW ": {" HD ": 0},
		"grok-imagine-video-1.50":              {"1080p": 0.21},
	}
	got, err := NormalizeVideoModelPrices(in)
	require.NoError(t, err)
	require.Equal(t, map[string]map[string]float64{
		"grok-imagine-video-1.5":  {"720p": 0},
		"grok-imagine-video-1.50": {"1080p": 0.21},
	}, got)
	copy := cloneGroupVideoModelPrices(got)
	got["grok-imagine-video-1.5"]["720p"] = 0.2
	copy["grok-imagine-video-1.50"]["1080p"] = 0.42
	require.Equal(t, 0.0, copy["grok-imagine-video-1.5"]["720p"])
	require.Equal(t, 0.21, got["grok-imagine-video-1.50"]["1080p"])

	for _, prices := range []map[string]map[string]float64{
		{"grok-imagine-video": {"720p": -1}},
		{"grok-imagine-video": {"240p": 1}},
		{"grok-imagine-video": {"720p": math.Inf(1)}},
		{"grok-imagine-video": {"720p": math.NaN()}},
		{"grok-imagine-video": {"HD": 1, "720p": 2}},
	} {
		_, err := NormalizeVideoModelPrices(prices)
		require.Equal(t, 400, infraerrors.Code(err))
	}
}

type videoPricingAdminRepo struct {
	GroupRepository
	getByID *Group
	updated *Group
}

func (*videoPricingAdminRepo) ExistsByName(context.Context, string) (bool, error) { return false, nil }
func (*videoPricingAdminRepo) Create(context.Context, *Group) error               { return nil }
func (r *videoPricingAdminRepo) GetByID(context.Context, int64) (*Group, error) {
	return r.getByID, nil
}
func (r *videoPricingAdminRepo) Update(_ context.Context, group *Group) error {
	r.updated = group
	return nil
}

func TestAdminGroupVideoModelPricePatch(t *testing.T) {
	ctx := context.Background()
	repo := &videoPricingAdminRepo{}
	svc := &adminServiceImpl{groupRepo: repo}
	prices := map[string]map[string]float64{"grok-imagine-video-2": {"720p": 0}}
	group, err := svc.CreateGroup(ctx, &CreateGroupInput{Name: "local group", RateMultiplier: 1, Platform: PlatformGrok, VideoModelPrices: prices})
	require.NoError(t, err)
	require.Equal(t, prices, group.VideoModelPrices)
	prices["grok-imagine-video-2"]["720p"] = 0.2
	require.Equal(t, 0.0, group.VideoModelPrices["grok-imagine-video-2"]["720p"])
	repo.getByID = group
	_, err = svc.UpdateGroup(ctx, 1, &UpdateGroupInput{VideoModelPrices: map[string]map[string]float64{"grok-imagine-video": {"240p": 1}}})
	require.Equal(t, 400, infraerrors.Code(err))
	require.Nil(t, repo.updated)
	updated, err := svc.UpdateGroup(ctx, 1, &UpdateGroupInput{Name: "new name"})
	require.NoError(t, err)
	require.NotEmpty(t, updated.VideoModelPrices)
	updated, err = svc.UpdateGroup(ctx, 1, &UpdateGroupInput{VideoModelPrices: map[string]map[string]float64{}})
	require.NoError(t, err)
	require.Nil(t, updated.VideoModelPrices)
}

type videoPriceCreateSpyRepo struct {
	GroupRepository
	creates int
}

func (*videoPriceCreateSpyRepo) ExistsByName(context.Context, string) (bool, error) {
	return false, nil
}
func (r *videoPriceCreateSpyRepo) Create(context.Context, *Group) error {
	r.creates++
	return nil
}

func TestAdminCreateGroupRejectsIllegalVideoPricesBeforePersist(t *testing.T) {
	ctx := context.Background()
	for _, prices := range []map[string]map[string]float64{
		{"grok-imagine-video-2": {"720p": -1}},
		{"grok-imagine-video-2": {"240p": 1}},
	} {
		repo := &videoPriceCreateSpyRepo{}
		svc := &adminServiceImpl{groupRepo: repo}
		_, err := svc.CreateGroup(ctx, &CreateGroupInput{Name: "bad video prices", RateMultiplier: 1, Platform: PlatformGrok, VideoModelPrices: prices})
		require.Equal(t, 400, infraerrors.Code(err))
		require.Zero(t, repo.creates)
	}
}

func TestAPIKeyAuthSnapshotVideoModelPrices(t *testing.T) {
	groupID := int64(42)
	svc := &APIKeyService{}
	prices := map[string]map[string]float64{"grok-imagine-video-2": {"720p": 0}}
	apiKey := &APIKey{GroupID: &groupID, Group: &Group{ID: groupID, VideoModelPrices: prices}, User: &User{ID: 11}}
	snapshot := svc.snapshotFromAPIKey(context.Background(), apiKey)
	require.Equal(t, apiKeyAuthSnapshotVersion, snapshot.Version)
	prices["grok-imagine-video-2"]["720p"] = 1
	restored := svc.snapshotToAPIKey("test", snapshot)
	require.Equal(t, 0.0, restored.Group.VideoModelPrices["grok-imagine-video-2"]["720p"])
	restored.Group.VideoModelPrices["grok-imagine-video-2"]["720p"] = 2
	require.Equal(t, 0.0, snapshot.Group.VideoModelPrices["grok-imagine-video-2"]["720p"])
}

func TestAPIKeyAuthSnapshotModelsListConfigRoundTrip(t *testing.T) {
	groupID := int64(43)
	svc := &APIKeyService{}
	cfg := GroupModelsListConfig{Enabled: true, Models: []string{"gemini-2.5-pro", "gpt-5.1"}}
	apiKey := &APIKey{GroupID: &groupID, Group: &Group{ID: groupID, ModelsListConfig: cfg}, User: &User{ID: 12}}
	snapshot := svc.snapshotFromAPIKey(context.Background(), apiKey)
	require.Equal(t, apiKeyAuthSnapshotVersion, snapshot.Version)
	restored := svc.snapshotToAPIKey("test", snapshot)
	require.Equal(t, cfg, restored.Group.ModelsListConfig)
	require.True(t, restored.Group.CustomModelsListEnabled())
}
