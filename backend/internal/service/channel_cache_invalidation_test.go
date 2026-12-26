//go:build unit

package service

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type channelBusStub struct {
	published  atomic.Int32
	publishErr error
	ready      chan func()
}

func (b *channelBusStub) PublishChannelCacheUpdated(context.Context) error {
	b.published.Add(1)
	return b.publishErr
}

func (b *channelBusStub) SubscribeChannelCacheUpdated(ctx context.Context, handler func()) error {
	select {
	case b.ready <- handler:
	case <-ctx.Done():
	}
	<-ctx.Done()
	return ctx.Err()
}

type channelGroupRepo struct {
	groupRepoStubForAdmin
	saveErr               error
	deleteErr             error
	deleteAffectedUserIDs []int64
}

func (r *channelGroupRepo) UpdateWithLimitMask(ctx context.Context, g *Group, _ GroupLimitMask) error {
	if r.saveErr != nil {
		return r.saveErr
	}
	return r.Update(ctx, g)
}

func (r *channelGroupRepo) DeleteCascade(context.Context, int64) ([]int64, error) {
	return r.deleteAffectedUserIDs, r.deleteErr
}

func (r *channelGroupRepo) DeleteCascadeIfEmpty(context.Context, int64) ([]int64, error) {
	return r.deleteAffectedUserIDs, r.deleteErr
}

func TestChannelCacheGroupCommit(t *testing.T) {
	for _, tc := range []struct {
		name    string
		input   UpdateGroupInput
		saveErr error
		changed bool
	}{
		{"changed", UpdateGroupInput{Platform: PlatformOpenAI}, nil, true},
		{"same", UpdateGroupInput{Platform: PlatformAnthropic}, nil, false},
		{"omitted", UpdateGroupInput{Name: "rename"}, nil, false},
		{"failed", UpdateGroupInput{Platform: PlatformOpenAI}, errors.New("rollback"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			groups := &channelGroupRepo{saveErr: tc.saveErr}
			groups.getByID = &Group{ID: 1, Platform: PlatformAnthropic}
			bus := &channelBusStub{}
			channels := &ChannelService{channelCacheBus: bus}
			before := populateChannelCache(nil, map[int64]string{1: PlatformAnthropic})
			channels.cache.Store(before)
			admin := &adminServiceImpl{groupRepo: groups, channelCacheInvalidator: channels}
			_, err := admin.UpdateGroup(t.Context(), 1, &tc.input)
			require.ErrorIs(t, err, tc.saveErr)
			if tc.changed {
				require.EqualValues(t, 1, bus.published.Load())
				require.Nil(t, channels.cache.Load())
			} else {
				require.Zero(t, bus.published.Load())
				require.Same(t, before, channels.cache.Load())
			}
		})
	}
}

func TestChannelCacheDeleteGroupCommit(t *testing.T) {
	deleteFailure := errors.New("delete failed")
	for _, tc := range []struct {
		name              string
		ifEmpty           bool
		deleteErr         error
		wantInvalidations int32
	}{
		{name: "DeleteGroup success", wantInvalidations: 1},
		{name: "DeleteGroup failure", deleteErr: deleteFailure},
		{name: "DeleteGroup not found", deleteErr: ErrGroupNotFound},
		{name: "DeleteGroupIfEmpty success", ifEmpty: true, wantInvalidations: 1},
		{name: "DeleteGroupIfEmpty non-empty", ifEmpty: true, deleteErr: ErrGroupNotEmpty},
	} {
		t.Run(tc.name, func(t *testing.T) {
			groups := &channelGroupRepo{deleteErr: tc.deleteErr}
			bus := &channelBusStub{}
			channels := &ChannelService{channelCacheBus: bus}
			before := populateChannelCache(nil, map[int64]string{1: PlatformAnthropic})
			channels.cache.Store(before)
			admin := &adminServiceImpl{groupRepo: groups, channelCacheInvalidator: channels}

			var err error
			if tc.ifEmpty {
				err = admin.DeleteGroupIfEmpty(t.Context(), 1)
			} else {
				err = admin.DeleteGroup(t.Context(), 1)
			}
			if tc.deleteErr != nil {
				require.ErrorIs(t, err, tc.deleteErr)
			} else {
				require.NoError(t, err)
			}

			require.Equal(t, tc.wantInvalidations, bus.published.Load())
			if tc.wantInvalidations == 1 {
				require.Nil(t, channels.cache.Load())
			} else {
				require.Same(t, before, channels.cache.Load())
			}
		})
	}
}

func TestChannelCacheAssociationCommit(t *testing.T) {
	bus := &channelBusStub{}
	ch := Channel{ID: 1, Name: "test", GroupIDs: []int64{1, 2}}
	var saveErr error
	repo := &mockChannelRepository{
		getByIDFn:     func(context.Context, int64) (*Channel, error) { return ch.Clone(), nil },
		updateFn:      func(context.Context, *Channel) error { return saveErr },
		getGroupIDsFn: func(context.Context, int64) ([]int64, error) { return ch.GroupIDs, nil },
	}
	svc := &ChannelService{repo: repo, channelCacheBus: bus}
	ctx := t.Context()
	_, err := svc.Update(ctx, 1, &UpdateChannelInput{GroupIDs: &[]int64{2, 1}})
	require.NoError(t, err)
	require.Zero(t, bus.published.Load())
	saveErr = errors.New("rollback")
	_, err = svc.Update(ctx, 1, &UpdateChannelInput{GroupIDs: &[]int64{1}})
	require.ErrorIs(t, err, saveErr)
	require.Zero(t, bus.published.Load())
	saveErr = nil
	_, err = svc.Update(ctx, 1, &UpdateChannelInput{GroupIDs: &[]int64{1}})
	require.NoError(t, err)
	require.EqualValues(t, 1, bus.published.Load())
	require.NoError(t, svc.Delete(ctx, 1))
	require.EqualValues(t, 2, bus.published.Load())
}

func TestChannelCacheSubscriberForgetsInFlightRead(t *testing.T) {
	bus := &channelBusStub{ready: make(chan func(), 1)}
	started, release := make(chan struct{}), make(chan struct{})
	var reads atomic.Int32
	repo := &mockChannelRepository{
		listAllFn: func(context.Context) ([]Channel, error) {
			return []Channel{{ID: 1, GroupIDs: []int64{1}, Status: StatusActive}}, nil
		},
		getGroupPlatformsFn: func(ctx context.Context, _ []int64) (map[int64]string, error) {
			if reads.Add(1) == 1 {
				close(started)
				select {
				case <-release:
				case <-ctx.Done():
					return nil, ctx.Err()
				}
				return map[int64]string{1: PlatformAnthropic}, nil
			}
			return map[int64]string{1: PlatformOpenAI}, nil
		},
	}
	svc := &ChannelService{repo: repo, channelCacheBus: bus}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	svc.StartChannelCacheInvalidationSubscriber(ctx)
	defer svc.StopChannelCacheInvalidationSubscriber()
	oldDone := make(chan struct{})
	go func() { svc.GetGroupPlatform(ctx, 1); close(oldDone) }()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	select {
	case invalidate := <-bus.ready:
		invalidate()
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	require.EqualValues(t, 1, reads.Load(), "subscriber must not rebuild")
	fresh := svc.GetGroupPlatform(ctx, 1)
	close(release)
	<-oldDone
	require.Equal(t, PlatformOpenAI, fresh)
	require.Equal(t, PlatformOpenAI, svc.GetGroupPlatform(ctx, 1))
	require.EqualValues(t, 2, reads.Load())
	require.Zero(t, bus.published.Load())
}

func TestChannelCachePublishFailureRedactedTTL(t *testing.T) {
	var output bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&output, nil)))
	defer slog.SetDefault(previous)
	bus := &channelBusStub{publishErr: errors.New("redis://secret-token@host sk-test-secret")}
	groups := &groupRepoStubForAdmin{getByID: &Group{ID: 1, Platform: PlatformAnthropic}}
	writer := &ChannelService{channelCacheBus: bus}
	admin := &adminServiceImpl{groupRepo: groups, channelCacheInvalidator: writer}
	peer := newTestChannelService(makeStandardRepo(Channel{ID: 1, Status: StatusActive, GroupIDs: []int64{1}}, map[int64]string{1: PlatformOpenAI}))
	old := populateChannelCache(nil, map[int64]string{1: PlatformAnthropic})
	peer.cache.Store(old)
	writer.cache.Store(old)
	_, err := admin.UpdateGroup(t.Context(), 1, &UpdateGroupInput{Platform: PlatformOpenAI})
	require.NoError(t, err)
	require.Nil(t, writer.cache.Load())
	require.EqualValues(t, 1, bus.published.Load())
	require.Contains(t, output.String(), "level=WARN")
	require.Contains(t, output.String(), "relying on TTL")
	require.NotContains(t, output.String(), "secret")
	require.Equal(t, PlatformAnthropic, peer.GetGroupPlatform(t.Context(), 1))
	expired := *old
	expired.loadedAt = time.Now().Add(-channelCacheTTL)
	peer.cache.Store(&expired)
	require.Equal(t, PlatformOpenAI, peer.GetGroupPlatform(t.Context(), 1))
}
