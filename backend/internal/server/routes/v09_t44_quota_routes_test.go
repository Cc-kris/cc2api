//go:build unit

package routes

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler"
	adminhandler "github.com/Wei-Shaw/sub2api/internal/handler/admin"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

//go:embed testdata/v09_t44_quota_snapshots.json
var t44QuotaFixtures []byte

type t44MonitorRepo struct {
	service.ChannelMonitorRepository
	rows []service.ChannelMonitor
}

func (r *t44MonitorRepo) Create(_ context.Context, m *service.ChannelMonitor) error {
	m.ID = int64(len(r.rows) + 1)
	r.rows = append(r.rows, *m)
	return nil
}

func (r *t44MonitorRepo) GetByID(_ context.Context, id int64) (*service.ChannelMonitor, error) {
	if id < 1 || id > int64(len(r.rows)) {
		return nil, service.ErrChannelMonitorNotFound
	}
	m := r.rows[id-1]
	return &m, nil
}

func (r *t44MonitorRepo) List(context.Context, service.ChannelMonitorListParams) ([]*service.ChannelMonitor, int64, error) {
	out := make([]*service.ChannelMonitor, 0, len(r.rows))
	for _, m := range r.rows {
		out = append(out, &m)
	}
	return out, int64(len(out)), nil
}

func (r *t44MonitorRepo) ListEnabled(ctx context.Context) ([]*service.ChannelMonitor, error) {
	rows, _, err := r.List(ctx, service.ChannelMonitorListParams{})
	return rows, err
}

func (*t44MonitorRepo) ListLatestForMonitorIDs(context.Context, []int64) (map[int64][]*service.ChannelMonitorLatest, error) {
	return nil, nil
}

func (*t44MonitorRepo) ComputeAvailabilityForMonitors(context.Context, []int64, int) (map[int64][]*service.ChannelMonitorAvailability, error) {
	return nil, nil
}

func (*t44MonitorRepo) ListRecentHistoryForMonitors(context.Context, []int64, map[int64]string, int) (map[int64][]*service.ChannelMonitorHistoryEntry, error) {
	return nil, nil
}

func (*t44MonitorRepo) ListLatestPerModel(context.Context, int64) ([]*service.ChannelMonitorLatest, error) {
	return nil, nil
}

func (*t44MonitorRepo) ComputeAvailability(context.Context, int64, int) ([]*service.ChannelMonitorAvailability, error) {
	return nil, nil
}

type t44MonitorUsers struct{ grokCatalogRouteUsers }

func (*t44MonitorUsers) UpdateUserLastActiveAt(context.Context, int64, time.Time) error {
	return nil
}

type t44MonitorAccounts struct {
	service.AccountRepository
	accounts map[int64]*service.Account
}

func (r *t44MonitorAccounts) GetByID(_ context.Context, id int64) (*service.Account, error) {
	return r.accounts[id], nil
}

type t44MonitorUsage struct {
	byAccount map[int64]*service.UsageInfo
	calls     int
}

func (r *t44MonitorUsage) GetUsage(_ context.Context, id int64, _ ...bool) (*service.UsageInfo, error) {
	r.calls++
	return r.byAccount[id], nil
}

type t44MonitorSettings struct {
	service.SettingRepository
	values map[string]string
}

func (r *t44MonitorSettings) GetValue(_ context.Context, key string) (string, error) {
	return r.values[key], nil
}

func (r *t44MonitorSettings) GetMultiple(_ context.Context, keys []string) (map[string]string, error) {
	out := make(map[string]string, len(keys))
	for _, key := range keys {
		if value, ok := r.values[key]; ok {
			out[key] = value
		}
	}
	return out, nil
}

type t44MonitorEncryptor struct{}

func (t44MonitorEncryptor) Encrypt(value string) (string, error) { return "stored:" + value, nil }
func (t44MonitorEncryptor) Decrypt(value string) (string, error) {
	return strings.TrimPrefix(value, "stored:"), nil
}

func TestV09T44QuotaRoutes_ManagementWireAndPublicPermissionMatrix(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cfg := &config.Config{RunMode: config.RunModeStandard, JWT: config.JWTConfig{Secret: "fixture-only-jwt-signing-secret", ExpireHour: 1}}
	users := &t44MonitorUsers{grokCatalogRouteUsers{users: map[int64]service.User{
		1: {ID: 1, Role: service.RoleAdmin, Status: service.StatusActive},
		2: {ID: 2, Role: service.RoleUser, Status: service.StatusActive},
	}}}
	auth := service.NewAuthService(nil, users, nil, nil, cfg, nil, nil, nil, nil, nil, nil, nil, nil)
	userService := service.NewUserService(users, nil, nil, nil)
	adminToken := grokCatalogRouteToken(t, auth, users.users[1])
	userToken := grokCatalogRouteToken(t, auth, users.users[2])
	settings := &t44MonitorSettings{values: map[string]string{
		service.SettingKeyChannelMonitorShowQuota: "true", service.SettingKeyChannelMonitorPublicEnabled: "true",
	}}
	settingService := service.NewSettingService(settings, cfg)
	repo := &t44MonitorRepo{}
	accounts := &t44MonitorAccounts{accounts: map[int64]*service.Account{}}
	usage := &t44MonitorUsage{byAccount: map[int64]*service.UsageInfo{}}
	monitors := service.NewChannelMonitorService(repo, t44MonitorEncryptor{}, accounts, usage)
	handlers := &handler.Handlers{
		ChannelMonitor: handler.NewChannelMonitorUserHandler(monitors, settingService),
		Admin:          &handler.AdminHandlers{ChannelMonitor: adminhandler.NewChannelMonitorHandler(monitors, settingService)},
	}
	router := gin.New()
	v1 := router.Group("/api/v1")
	RegisterUserRoutes(v1, handlers, middleware.NewJWTAuthMiddleware(auth, userService, settingService, nil), nil, settingService, nil)
	RegisterAdminRoutes(v1, handlers, middleware.NewAdminAuthMiddleware(auth, userService, settingService, nil), nil, nil, nil)

	request := func(t *testing.T, method, path, token string, body []byte, status int) json.RawMessage {
		t.Helper()
		req := httptest.NewRequest(method, path, bytes.NewReader(body))
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		require.Equal(t, status, rec.Code, "%s %s: %s", method, path, rec.Body.String())
		var envelope struct {
			Code    json.RawMessage `json:"code"`
			Message string          `json:"message"`
			Data    json.RawMessage `json:"data"`
		}
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &envelope))
		if status < http.StatusBadRequest {
			require.Equal(t, "0", string(envelope.Code))
			require.Equal(t, "success", envelope.Message)
		}
		return envelope.Data
	}
	const adminPath, userPath = "/api/v1/admin/channel-monitors", "/api/v1/channel-monitors"
	const secret = "t44-monitor-fixture-secret-never-public"
	var fixtures []struct {
		Provider    string             `json:"provider"`
		AccountType string             `json:"account_type"`
		Credentials map[string]any     `json:"credentials"`
		Usage       *service.UsageInfo `json:"usage"`
		Snapshot    json.RawMessage    `json:"quota_snapshot"`
	}
	require.NoError(t, json.Unmarshal(t44QuotaFixtures, &fixtures))
	require.Len(t, fixtures, 8)
	for i, fixture := range fixtures {
		t.Run("create/"+fixture.Provider, func(t *testing.T) {
			accountID := int64(1001 + i)
			accounts.accounts[accountID] = &service.Account{
				ID: accountID, Platform: fixture.Provider, Type: fixture.AccountType, Credentials: fixture.Credentials,
			}
			usage.byAccount[accountID] = fixture.Usage
			payload, err := json.Marshal(map[string]any{
				"name": fixture.Provider, "provider": fixture.Provider, "account_id": accountID,
				"mode": "quota", "endpoint": "https://203.0.113.10", "api_key": secret,
				"primary_model": "quota", "enabled": true, "interval_seconds": 60,
				"extra_headers": map[string]string{"X-Private": "private-monitor-header"},
			})
			require.NoError(t, err)
			request(t, http.MethodPost, adminPath, adminToken, payload, http.StatusCreated)
		})
	}
	t.Run("authorization", func(t *testing.T) {
		for _, path := range []string{userPath, userPath + "/1/status"} {
			request(t, http.MethodGet, path, "", nil, http.StatusUnauthorized)
		}
		for _, path := range []string{adminPath, adminPath + "/1"} {
			request(t, http.MethodGet, path, userToken, nil, http.StatusForbidden)
		}
	})
	type adminRow struct {
		ID           int64           `json:"id"`
		Mode         string          `json:"mode"`
		AccountID    int64           `json:"account_id"`
		PrimaryModel string          `json:"primary_model"`
		Provider     string          `json:"provider"`
		Snapshot     json.RawMessage `json:"quota_snapshot"`
	}
	var adminList struct{ Items []adminRow }
	require.NoError(t, json.Unmarshal(request(t, http.MethodGet, adminPath, adminToken, nil, http.StatusOK), &adminList))
	require.Len(t, adminList.Items, len(fixtures))
	for i, fixture := range fixtures {
		t.Run("admin List/Get/"+fixture.Provider, func(t *testing.T) {
			row := adminList.Items[i]
			require.Equal(t, fixture.Provider, row.Provider)
			require.Equal(t, "quota", row.Mode)
			require.Equal(t, "quota", row.PrimaryModel)
			require.Equal(t, int64(1001+i), row.AccountID)
			require.JSONEq(t, string(fixture.Snapshot), string(row.Snapshot))
			var detail adminRow
			require.NoError(t, json.Unmarshal(request(t, http.MethodGet, fmt.Sprintf("%s/%d", adminPath, row.ID), adminToken, nil, http.StatusOK), &detail))
			require.Equal(t, row, detail)
			require.Equal(t, "quota", repo.rows[i].PrimaryModel, "the stored selector remains canonical")
		})
	}

	// Compare the complete user envelopes across switch values, not merely selected DTO fields.
	var bodiesOff []json.RawMessage
	for _, show := range []bool{false, true} {
		t.Run(fmt.Sprintf("public show_quota=%t", show), func(t *testing.T) {
			settings.values[service.SettingKeyChannelMonitorShowQuota] = strconv.FormatBool(show)
			calls := usage.calls
			for i, path := range []string{userPath, userPath + "/1/status"} {
				body := request(t, http.MethodGet, path, userToken, nil, http.StatusOK)
				for _, private := range []string{"account_id", "api_key", "credential", "extra_headers", "quota_snapshot", "prepaid_balance", "remaining", "12345", "private-monitor-header", secret} {
					require.NotContains(t, string(body), private)
				}
				if !show {
					require.NotContains(t, string(body), "quota_summary")
					bodiesOff = append(bodiesOff, body)
					continue
				}
				var data map[string]any
				require.NoError(t, json.Unmarshal(body, &data))
				rows := []map[string]any{data}
				if i == 0 {
					rows = nil
					items, ok := data["items"].([]any)
					require.True(t, ok, "List must return an items array")
					for _, item := range items {
						row, ok := item.(map[string]any)
						require.True(t, ok, "each list item must be an object")
						rows = append(rows, row)
					}
					require.Len(t, rows, 8)
				}
				publicWindows := [][]map[string]any{
					{{"window": "5h", "utilization": 0.0, "resets_at": "2030-01-15T00:00:00Z"}, {"window": "7d", "utilization": nil, "resets_at": nil}},
					{{"window": "5h", "utilization": 25.0, "resets_at": "2030-01-15T00:00:00Z"}, {"window": "7d", "utilization": 50.0, "resets_at": nil}},
					nil, nil, nil,
					{{"window": "5h", "utilization": 81.0, "resets_at": "2030-01-15T00:00:00Z"}, {"window": "7d", "utilization": 100.0, "resets_at": nil}},
					{{"window": "5h", "utilization": 20.0, "resets_at": "2030-01-15T00:00:00Z"}, {"window": "7d", "utilization": 45.0, "resets_at": nil}},
					{{"window": "5h", "utilization": 75.0, "resets_at": "2030-01-15T00:00:00Z"}},
				}
				for j, row := range rows {
					if publicWindows[j] == nil {
						require.NotContains(t, row, "quota_summary")
						continue
					}
					want, err := json.Marshal(publicWindows[j])
					require.NoError(t, err)
					got, err := json.Marshal(row["quota_summary"])
					require.NoError(t, err)
					require.JSONEq(t, string(want), string(got))
					delete(row, "quota_summary")
				}
				remaining, err := json.Marshal(data)
				require.NoError(t, err)
				require.JSONEq(t, string(bodiesOff[i]), string(remaining))
			}
			if show {
				require.Equal(t, calls+9, usage.calls)
			} else {
				require.Equal(t, calls, usage.calls, "the public quota switch must suppress underlying reads")
			}
		})
	}
}
