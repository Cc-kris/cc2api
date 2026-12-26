package repository

import (
	"context"
	"errors"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/redis/go-redis/v9"
)

const channelCacheUpdatedChannel = "channel_cache_updated"

type channelCacheBus struct {
	rdb *redis.Client
}

// NewChannelCacheBus provides the Redis pub/sub transport for channel cache
// invalidation. The service owns subscriber lifecycle; this type only owns the
// Redis operations and never calls back into the publisher.
func NewChannelCacheBus(rdb *redis.Client) service.ChannelCacheBus {
	return &channelCacheBus{rdb: rdb}
}

func (b *channelCacheBus) PublishChannelCacheUpdated(ctx context.Context) error {
	if b == nil || b.rdb == nil {
		return errors.New("redis channel cache bus is unavailable")
	}
	return b.rdb.Publish(ctx, channelCacheUpdatedChannel, "invalidate").Err()
}

func (b *channelCacheBus) SubscribeChannelCacheUpdated(ctx context.Context, handler func()) error {
	if b == nil || b.rdb == nil {
		return errors.New("redis channel cache bus is unavailable")
	}
	pubsub := b.rdb.Subscribe(ctx)
	defer func() { _ = pubsub.Close() }()
	if err := pubsub.Subscribe(ctx, channelCacheUpdatedChannel); err != nil {
		return err
	}
	if _, err := pubsub.ReceiveTimeout(ctx, 2*time.Second); err != nil {
		return err
	}
	messages := pubsub.Channel()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case _, ok := <-messages:
			if !ok {
				return errors.New("channel cache subscription closed")
			}
			handler()
		}
	}
}
