package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

// channelMonitorUserQuotaSettingRepo is an in-memory SettingRepository for the user handler tests.
type channelMonitorUserQuotaSettingRepo struct {
	values map[string]string
}

func (r *channelMonitorUserQuotaSettingRepo) Get(_ context.Context, key string) (*service.Setting, error) {
	v, ok := r.values[key]
	if !ok {
		return nil, service.ErrSettingNotFound
	}
	return &service.Setting{Key: key, Value: v}, nil
}

func (r *channelMonitorUserQuotaSettingRepo) GetValue(_ context.Context, key string) (string, error) {
	v, ok := r.values[key]
	if !ok {
		return "", service.ErrSettingNotFound
	}
	return v, nil
}

func (r *channelMonitorUserQuotaSettingRepo) Set(_ context.Context, key, value string) error {
	r.values[key] = value
	return nil
}

func (r *channelMonitorUserQuotaSettingRepo) GetMultiple(_ context.Context, keys []string) (map[string]string, error) {
	out := make(map[string]string, len(keys))
	for _, key := range keys {
		if v, ok := r.values[key]; ok {
			out[key] = v
		}
	}
	return out, nil
}

func (r *channelMonitorUserQuotaSettingRepo) SetMultiple(_ context.Context, settings map[string]string) error {
	for k, v := range settings {
		r.values[k] = v
	}
	return nil
}

func (r *channelMonitorUserQuotaSettingRepo) GetAll(_ context.Context) (map[string]string, error) {
	out := make(map[string]string, len(r.values))
	for k, v := range r.values {
		out[k] = v
	}
	return out, nil
}

func (r *channelMonitorUserQuotaSettingRepo) Delete(_ context.Context, key string) error {
	delete(r.values, key)
	return nil
}

func newChannelMonitorUserQuotaTestContext(t *testing.T) *gin.Context {
	t.Helper()
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/channel-monitors", nil)
	return c
}

func TestChannelMonitorUserHandler_ShowQuotaReadsStoredSwitch(t *testing.T) {
	c := newChannelMonitorUserQuotaTestContext(t)
	repo := &channelMonitorUserQuotaSettingRepo{values: map[string]string{}}
	settingSvc := service.NewSettingService(repo, nil)
	h := NewChannelMonitorUserHandler(service.NewChannelMonitorService(nil, nil, nil), settingSvc)

	// Unset defaults to off.
	if h.showQuota(c) {
		t.Fatal("quota must be hidden when channel_monitor_show_quota is unset")
	}

	// Stored true turns quota on for the next request, without rebuilding the handler.
	repo.values[service.SettingKeyChannelMonitorShowQuota] = "true"
	if !h.showQuota(c) {
		t.Fatal("quota must be shown when channel_monitor_show_quota is true")
	}

	// Public visibility stays independent: public off, quota on.
	if h.featureEnabled(c) {
		t.Fatal("public monitor must stay hidden when channel_monitor_public_enabled is unset")
	}
}

func TestChannelMonitorUserHandler_NilSettingServiceHidesQuota(t *testing.T) {
	c := newChannelMonitorUserQuotaTestContext(t)
	h := NewChannelMonitorUserHandler(service.NewChannelMonitorService(nil, nil, nil), nil)
	if h.showQuota(c) {
		t.Fatal("nil setting service must hide quota")
	}
}
