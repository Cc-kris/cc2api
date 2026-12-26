//go:build unit

package service

import (
	"context"
	"errors"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

// channelMonitorQuotaMemRepo is an in-memory SettingRepository used to verify that
// channel_monitor_show_quota is persisted by UpdateSettings and read back by the getters.
type channelMonitorQuotaMemRepo struct {
	values map[string]string
	err    error
}

func (r *channelMonitorQuotaMemRepo) Get(_ context.Context, key string) (*Setting, error) {
	v, ok := r.values[key]
	if !ok {
		return nil, ErrSettingNotFound
	}
	return &Setting{Key: key, Value: v}, nil
}

func (r *channelMonitorQuotaMemRepo) GetValue(_ context.Context, key string) (string, error) {
	v, ok := r.values[key]
	if !ok {
		return "", ErrSettingNotFound
	}
	return v, nil
}

func (r *channelMonitorQuotaMemRepo) Set(_ context.Context, key, value string) error {
	r.values[key] = value
	return nil
}

func (r *channelMonitorQuotaMemRepo) GetMultiple(_ context.Context, keys []string) (map[string]string, error) {
	if r.err != nil {
		return nil, r.err
	}
	out := make(map[string]string, len(keys))
	for _, key := range keys {
		if v, ok := r.values[key]; ok {
			out[key] = v
		}
	}
	return out, nil
}

func (r *channelMonitorQuotaMemRepo) SetMultiple(_ context.Context, settings map[string]string) error {
	for k, v := range settings {
		r.values[k] = v
	}
	return nil
}

func (r *channelMonitorQuotaMemRepo) GetAll(_ context.Context) (map[string]string, error) {
	out := make(map[string]string, len(r.values))
	for k, v := range r.values {
		out[k] = v
	}
	return out, nil
}

func (r *channelMonitorQuotaMemRepo) Delete(_ context.Context, key string) error {
	delete(r.values, key)
	return nil
}

func TestChannelMonitorShowQuota_DefaultsFalseWithoutStoredValue(t *testing.T) {
	// The config default must not be read as the persisted value.
	cfg := &config.Config{}
	cfg.Gateway.ChannelMonitorShowQuota = true
	svc := NewSettingService(&channelMonitorQuotaMemRepo{values: map[string]string{}}, cfg)
	ctx := context.Background()

	require.False(t, svc.GetChannelMonitorShowQuota(ctx))

	all, err := svc.GetAllSettings(ctx)
	require.NoError(t, err)
	require.False(t, all.ChannelMonitorShowQuota)

	pub, err := svc.GetPublicSettings(ctx)
	require.NoError(t, err)
	require.False(t, pub.ChannelMonitorShowQuota)
}

func TestChannelMonitorShowQuota_ReadsStoredValue(t *testing.T) {
	repo := &channelMonitorQuotaMemRepo{values: map[string]string{
		SettingKeyChannelMonitorShowQuota: "true",
	}}
	svc := NewSettingService(repo, &config.Config{})
	ctx := context.Background()

	require.True(t, svc.GetChannelMonitorShowQuota(ctx))
	pub, err := svc.GetPublicSettings(ctx)
	require.NoError(t, err)
	require.True(t, pub.ChannelMonitorShowQuota)

	repo.values[SettingKeyChannelMonitorShowQuota] = "false"
	require.False(t, svc.GetChannelMonitorShowQuota(ctx))
}

func TestChannelMonitorShowQuota_FailClosedOnReadError(t *testing.T) {
	repo := &channelMonitorQuotaMemRepo{
		values: map[string]string{SettingKeyChannelMonitorShowQuota: "true"},
		err:    errors.New("db down"),
	}
	svc := NewSettingService(repo, &config.Config{})

	require.False(t, svc.GetChannelMonitorShowQuota(context.Background()))
}

func TestChannelMonitorShowQuota_UpdateSettingsRoundTrip(t *testing.T) {
	repo := &channelMonitorQuotaMemRepo{values: map[string]string{}}
	svc := NewSettingService(repo, &config.Config{})
	ctx := context.Background()

	// Quota visibility on, public visibility off: the two switches stay independent.
	require.NoError(t, svc.UpdateSettings(ctx, &SystemSettings{
		ChannelMonitorEnabled:       true,
		ChannelMonitorPublicEnabled: false,
		ChannelMonitorShowQuota:     true,
	}))
	require.Equal(t, "true", repo.values[SettingKeyChannelMonitorShowQuota])
	require.True(t, svc.GetChannelMonitorShowQuota(ctx))
	require.False(t, svc.GetChannelMonitorPublicRuntime(ctx).Enabled)

	all, err := svc.GetAllSettings(ctx)
	require.NoError(t, err)
	require.True(t, all.ChannelMonitorShowQuota)
	require.False(t, all.ChannelMonitorPublicEnabled)

	// Saving false persists false, and the next read reflects it.
	require.NoError(t, svc.UpdateSettings(ctx, &SystemSettings{
		ChannelMonitorEnabled:       true,
		ChannelMonitorPublicEnabled: true,
		ChannelMonitorShowQuota:     false,
	}))
	require.Equal(t, "false", repo.values[SettingKeyChannelMonitorShowQuota])
	require.False(t, svc.GetChannelMonitorShowQuota(ctx))
	require.True(t, svc.GetChannelMonitorPublicRuntime(ctx).Enabled)
}
