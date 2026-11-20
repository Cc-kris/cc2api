//go:build integration

package repository

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestGroupVideoModelPricesFutureFamilyRoundTrip(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	client := isolatedSuiteClient(t)
	driver, ok := client.Driver().(interface{ DB() *sql.DB })
	require.True(t, ok)
	repo := NewGroupRepository(client, driver.DB())

	group := &service.Group{
		Name:             "video-prices-roundtrip-" + t.Name(),
		Platform:         service.PlatformGrok,
		RateMultiplier:   1,
		Status:           service.StatusActive,
		SubscriptionType: service.SubscriptionTypeStandard,
		VideoModelPrices: map[string]map[string]float64{
			"grok-imagine-video-2": {"720p": 0},
		},
	}
	require.NoError(t, repo.Create(ctx, group))

	got, err := repo.GetByID(ctx, group.ID)
	require.NoError(t, err)
	require.Equal(t, map[string]map[string]float64{
		"grok-imagine-video-2": {"720p": 0},
	}, got.VideoModelPrices)
}
