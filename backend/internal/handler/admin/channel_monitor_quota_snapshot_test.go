package admin

import (
	"context"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

// channelMonitorQuotaSettingRepo is an in-memory SettingRepository. The quota switch is
// read from the settings store, so the snapshot tests drive it through stored values.
type channelMonitorQuotaSettingRepo struct {
	values map[string]string
}

func (r *channelMonitorQuotaSettingRepo) Get(_ context.Context, key string) (*service.Setting, error) {
	v, ok := r.values[key]
	if !ok {
		return nil, service.ErrSettingNotFound
	}
	return &service.Setting{Key: key, Value: v}, nil
}

func (r *channelMonitorQuotaSettingRepo) GetValue(_ context.Context, key string) (string, error) {
	v, ok := r.values[key]
	if !ok {
		return "", service.ErrSettingNotFound
	}
	return v, nil
}

func (r *channelMonitorQuotaSettingRepo) Set(_ context.Context, key, value string) error {
	r.values[key] = value
	return nil
}

func (r *channelMonitorQuotaSettingRepo) GetMultiple(_ context.Context, keys []string) (map[string]string, error) {
	out := make(map[string]string, len(keys))
	for _, key := range keys {
		if v, ok := r.values[key]; ok {
			out[key] = v
		}
	}
	return out, nil
}

func (r *channelMonitorQuotaSettingRepo) SetMultiple(_ context.Context, settings map[string]string) error {
	for k, v := range settings {
		r.values[k] = v
	}
	return nil
}

func (r *channelMonitorQuotaSettingRepo) GetAll(_ context.Context) (map[string]string, error) {
	out := make(map[string]string, len(r.values))
	for k, v := range r.values {
		out[k] = v
	}
	return out, nil
}

func (r *channelMonitorQuotaSettingRepo) Delete(_ context.Context, key string) error {
	delete(r.values, key)
	return nil
}

func newChannelMonitorQuotaTestHandler(values map[string]string) *ChannelMonitorHandler {
	settingSvc := service.NewSettingService(&channelMonitorQuotaSettingRepo{values: values}, nil)
	return NewChannelMonitorHandler(service.NewChannelMonitorService(nil, nil, nil), settingSvc)
}

func TestChannelMonitorQuotaSnapshot_OmittedWhenSwitchOff(t *testing.T) {
	// No stored value: the switch defaults to off.
	h := newChannelMonitorQuotaTestHandler(map[string]string{})
	if snap := h.quotaSnapshot(context.Background(), &service.ChannelMonitor{}); snap != nil {
		t.Fatalf("snapshot must be nil when channel_monitor_show_quota is unset, got %+v", snap)
	}
	// Stored "false" is also off.
	h = newChannelMonitorQuotaTestHandler(map[string]string{service.SettingKeyChannelMonitorShowQuota: "false"})
	if snap := h.quotaSnapshot(context.Background(), &service.ChannelMonitor{}); snap != nil {
		t.Fatalf("snapshot must be nil when channel_monitor_show_quota is false, got %+v", snap)
	}
	// A nil setting service must behave as off.
	if snap := NewChannelMonitorHandler(service.NewChannelMonitorService(nil, nil, nil), nil).quotaSnapshot(context.Background(), &service.ChannelMonitor{}); snap != nil {
		t.Fatalf("nil setting service must behave as off, got %+v", snap)
	}
}

func TestChannelMonitorQuotaSnapshot_DropsSummaryWhenSwitchOn(t *testing.T) {
	h := newChannelMonitorQuotaTestHandler(map[string]string{service.SettingKeyChannelMonitorShowQuota: "true"})
	snap := h.quotaSnapshot(context.Background(), &service.ChannelMonitor{})
	if snap == nil {
		t.Fatal("snapshot must be present when the switch is on")
	}
	if snap.Summary != nil {
		t.Fatalf("source and billing summary must never be serialized, got %+v", snap.Summary)
	}
}

func TestChannelMonitorQuotaSnapshot_IgnoresPublicSwitch(t *testing.T) {
	// channel_monitor_public_enabled must not control admin quota visibility.
	h := newChannelMonitorQuotaTestHandler(map[string]string{
		service.SettingKeyChannelMonitorPublicEnabled: "true",
	})
	if snap := h.quotaSnapshot(context.Background(), &service.ChannelMonitor{}); snap != nil {
		t.Fatalf("public switch must not enable quota snapshot, got %+v", snap)
	}
}
