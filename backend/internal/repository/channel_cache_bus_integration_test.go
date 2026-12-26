//go:build integration

package repository

import (
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func TestChannelCacheAC184TwoInstances(t *testing.T) {
	ctx := t.Context()
	client, db := isolatedSuiteDB(t)
	group := mustCreateGroup(t, client, &service.Group{Name: "ac184", Platform: service.PlatformAnthropic, RateMultiplier: 1})
	groups := NewGroupRepository(client, db)
	repo := NewChannelRepository(db)
	ch := &service.Channel{Name: "ac184", Status: service.StatusActive, GroupIDs: []int64{group.ID}, RestrictModels: true,
		ModelMapping: map[string]map[string]string{
			service.PlatformAnthropic: {"alias": "old"}, service.PlatformOpenAI: {"alias": "new"},
		},
		ModelPricing: []service.ChannelModelPricing{
			{Platform: service.PlatformAnthropic, Models: []string{"old"}},
			{Platform: service.PlatformOpenAI, Models: []string{"new"}},
		},
	}
	require.NoError(t, repo.Create(ctx, ch))
	// The observer counts actual Redis messages, not mock publisher calls.
	const topic = "channel_cache_updated"
	observer := integrationRedis.Subscribe(ctx, topic)
	defer func() { _ = observer.Close() }()
	_, err := observer.ReceiveTimeout(ctx, 2*time.Second)
	require.NoError(t, err)
	messages := observer.Channel()
	newInstance := func() (*service.ChannelService, *redis.Client) {
		rdb := redis.NewClient(&redis.Options{Addr: integrationRedis.Options().Addr})
		t.Cleanup(func() { _ = rdb.Close() })
		svc := service.ProvideChannelService(repo, groups, nil, nil, nil, NewChannelCacheBus(rdb))
		t.Cleanup(svc.StopChannelCacheInvalidationSubscriber)
		return svc, rdb
	}
	writer, writerRedis := newInstance()
	peer, _ := newInstance()
	waitSubscribers := func(n int64) {
		t.Helper()
		require.Eventually(t, func() bool {
			counts, err := integrationRedis.PubSubNumSub(ctx, topic).Result()
			return err == nil && counts[topic] == n
		}, 3*time.Second, 10*time.Millisecond)
	}
	waitSubscribers(3)
	for _, svc := range []*service.ChannelService{writer, peer} {
		require.Equal(t, "old", svc.ResolveChannelMapping(ctx, group.ID, "alias").MappedModel)
		require.True(t, svc.IsModelRestricted(ctx, group.ID, "new"))
	}
	admin := service.NewAdminService(nil, groups, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, client, nil, nil, nil, nil, nil, writer)
	quiet := func() {
		t.Helper()
		select {
		case <-messages:
			t.Fatal("unexpected channel cache broadcast")
		case <-time.After(150 * time.Millisecond):
		}
	}
	_, err = admin.UpdateGroup(ctx, group.ID, &service.UpdateGroupInput{Platform: service.PlatformAnthropic})
	require.NoError(t, err)
	_, err = admin.UpdateGroup(ctx, group.ID, &service.UpdateGroupInput{Name: "ac184-renamed"})
	require.NoError(t, err)
	// A database constraint rejects the write after service validation.
	_, err = db.ExecContext(ctx, `ALTER TABLE groups ADD CONSTRAINT ac184_reject CHECK (platform <> 'gemini')`)
	require.NoError(t, err)
	_, err = admin.UpdateGroup(ctx, group.ID, &service.UpdateGroupInput{Platform: service.PlatformGemini})
	require.ErrorContains(t, err, "ac184_reject")
	quiet()
	_, err = admin.UpdateGroup(ctx, group.ID, &service.UpdateGroupInput{Platform: service.PlatformOpenAI})
	require.NoError(t, err)
	select {
	case msg := <-messages:
		require.Equal(t, "invalidate", msg.Payload)
	case <-time.After(3 * time.Second):
		t.Fatal("no channel cache broadcast")
	}
	require.Eventually(t, func() bool { return peer.GetGroupPlatform(ctx, group.ID) == service.PlatformOpenAI }, 3*time.Second, 10*time.Millisecond)
	for _, svc := range []*service.ChannelService{writer, peer} {
		require.Equal(t, "new", svc.ResolveChannelMapping(ctx, group.ID, "alias").MappedModel)
		require.NotNil(t, svc.GetChannelModelPricing(ctx, group.ID, "new"))
		require.Nil(t, svc.GetChannelModelPricing(ctx, group.ID, "old"))
		require.False(t, svc.IsModelRestricted(ctx, group.ID, "new"))
	}
	quiet() // Neither self-delivery nor peer delivery may publish again.
	writer.StopChannelCacheInvalidationSubscriber()
	waitSubscribers(2)
	require.NoError(t, writerRedis.Close())
	_, err = admin.UpdateGroup(ctx, group.ID, &service.UpdateGroupInput{Platform: service.PlatformAnthropic})
	require.NoError(t, err)
	require.Equal(t, service.PlatformAnthropic, writer.GetGroupPlatform(ctx, group.ID))
	require.Equal(t, service.PlatformOpenAI, peer.GetGroupPlatform(ctx, group.ID))
	quiet()
	peer.StopChannelCacheInvalidationSubscriber()
	waitSubscribers(1)
}
