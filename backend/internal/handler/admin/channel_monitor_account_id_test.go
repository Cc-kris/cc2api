//go:build unit

package admin

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/handler/dto"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type monitorAccountIDRepo struct {
	service.ChannelMonitorRepository
	monitor *service.ChannelMonitor
	writes  int
}

func (r *monitorAccountIDRepo) GetByID(context.Context, int64) (*service.ChannelMonitor, error) {
	copy := *r.monitor
	return &copy, nil
}

func (r *monitorAccountIDRepo) Create(_ context.Context, monitor *service.ChannelMonitor) error {
	monitor.ID = 1
	return r.Update(context.Background(), monitor)
}

func (r *monitorAccountIDRepo) Update(_ context.Context, monitor *service.ChannelMonitor) error {
	copy := *monitor
	r.monitor = &copy
	r.writes++
	return nil
}

type monitorAccountIDAccounts struct {
	service.AccountRepository
	loads int
}

func (r *monitorAccountIDAccounts) GetByID(_ context.Context, id int64) (*service.Account, error) {
	r.loads++
	switch id {
	case 7, 9:
		return &service.Account{ID: id, Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth}, nil
	case 8:
		return &service.Account{ID: id, Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey}, nil
	case 10:
		return &service.Account{ID: id, Platform: service.PlatformGemini, Type: service.AccountTypeAPIKey}, nil
	default:
		return nil, service.ErrAccountNotFound
	}
}

type monitorAccountIDEncryptor struct{}

func (monitorAccountIDEncryptor) Encrypt(value string) (string, error) { return "enc:" + value, nil }
func (monitorAccountIDEncryptor) Decrypt(value string) (string, error) {
	return strings.TrimPrefix(value, "enc:"), nil
}

// Drive the actual handler and gin JSON binding in-process: no listener, auth
// middleware, provider transport or real credentials are needed.
func monitorAccountIDRequest(t *testing.T, mode, method, fields string) (*httptest.ResponseRecorder, *monitorAccountIDRepo, *monitorAccountIDAccounts) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	oldID := int64(9)
	repo := &monitorAccountIDRepo{monitor: &service.ChannelMonitor{
		ID: 1, Name: "existing", Provider: service.MonitorProviderOpenAI, Mode: mode, AccountID: &oldID,
		Endpoint: "https://192.0.2.10", APIKey: "enc:synthetic-monitor-key", PrimaryModel: "test-model", IntervalSeconds: 60,
	}}
	accounts := &monitorAccountIDAccounts{}
	handler := NewChannelMonitorHandler(service.NewChannelMonitorService(repo, monitorAccountIDEncryptor{}, accounts), nil)
	router := gin.New()
	router.POST("/monitors", handler.Create)
	router.PUT("/monitors/:id", handler.Update)
	path, body := "/monitors/1", "{"+fields+"}"
	if method == http.MethodPost {
		path = "/monitors"
		body = fmt.Sprintf(`{"name":"new","provider":"openai","mode":%q,"endpoint":"https://192.0.2.10","api_key":"synthetic-monitor-key","primary_model":"test-model","interval_seconds":60`, mode)
		if fields != "" {
			body += "," + fields
		}
		body += "}"
	}
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(recorder, request)
	return recorder, repo, accounts
}

func TestChannelMonitorAccountIDHTTPFiveStates(t *testing.T) {
	// AC221: full create/update × quota/active/passive × five JSON states.
	for _, method := range []string{http.MethodPost, http.MethodPut} {
		for _, mode := range []string{service.MonitorModeQuota, service.MonitorModeActive, service.MonitorModePassive} {
			for _, state := range []struct {
				name   string
				fields string
			}{
				{"omitted", ""},
				{"null", `"account_id":null`},
				{"positive", `"account_id":7`},
				{"zero", `"account_id":0`},
				{"negative", `"account_id":-1`},
			} {
				t.Run(method+"/"+mode+"/"+state.name, func(t *testing.T) {
					wantStatus := http.StatusOK
					var wantID *int64
					if method == http.MethodPost {
						wantStatus = http.StatusCreated
					} else {
						id := int64(9)
						wantID = &id
					}
					switch state.name {
					case "omitted":
						if method == http.MethodPost && mode == service.MonitorModeQuota {
							wantStatus = http.StatusBadRequest
						}
					case "null":
						wantID = nil
						if mode == service.MonitorModeQuota {
							wantStatus = http.StatusBadRequest
						}
					case "positive":
						id := int64(7)
						wantID = &id
					case "zero", "negative":
						wantStatus = http.StatusBadRequest
					}
					recorder, repo, accounts := monitorAccountIDRequest(t, mode, method, state.fields)
					require.Equal(t, wantStatus, recorder.Code, recorder.Body.String())
					if wantStatus == http.StatusBadRequest {
						require.Zero(t, repo.writes)
						require.Zero(t, accounts.loads)
						require.Equal(t, int64(9), *repo.monitor.AccountID, "rejection must not persist an unbind")
						return
					}
					require.Equal(t, 1, repo.writes)
					require.Equal(t, wantID, repo.monitor.AccountID)
					if state.name == "positive" {
						require.Equal(t, 1, accounts.loads, "positive binding must be validated")
					} else {
						require.Zero(t, accounts.loads)
					}
				})
			}
		}
	}
}

func TestChannelMonitorAccountIDHTTPValidatesAccount(t *testing.T) {
	for _, method := range []string{http.MethodPost, http.MethodPut} {
		for _, mode := range []string{service.MonitorModeQuota, service.MonitorModeActive, service.MonitorModePassive} {
			for _, id := range []int64{8, 10, 404} {
				t.Run(fmt.Sprintf("%s/%s/%d", method, mode, id), func(t *testing.T) {
					recorder, repo, accounts := monitorAccountIDRequest(t, mode, method, fmt.Sprintf(`"account_id":%d`, id))
					wantStatus := http.StatusOK
					if method == http.MethodPost {
						wantStatus = http.StatusCreated
					}
					switch {
					case id == 404:
						wantStatus = http.StatusNotFound
					case id == 10:
						wantStatus = http.StatusUnprocessableEntity
					case mode == service.MonitorModeQuota:
						wantStatus = http.StatusBadRequest
					}
					require.Equal(t, wantStatus, recorder.Code, recorder.Body.String())
					require.Equal(t, 1, accounts.loads)
					if wantStatus >= http.StatusBadRequest {
						require.Zero(t, repo.writes)
					} else if mode == service.MonitorModeActive {
						require.Nil(t, repo.monitor.AccountID, "unsupported active binding is silently removed")
					} else {
						require.Equal(t, int64(8), *repo.monitor.AccountID, "passive retains telemetry binding")
					}
				})
			}
		}
	}
}

func TestChannelMonitorAccountIDHTTPRejectsMalformedNumbers(t *testing.T) {
	for _, method := range []string{http.MethodPost, http.MethodPut} {
		for _, raw := range []string{`"7"`, `true`, `7.5`, `1e3`, `9223372036854775808`, `{}`, `[]`} {
			t.Run(method+"/"+raw, func(t *testing.T) {
				recorder, repo, accounts := monitorAccountIDRequest(t, service.MonitorModeActive, method, `"account_id":`+raw)
				require.Equal(t, http.StatusBadRequest, recorder.Code, recorder.Body.String())
				require.Zero(t, repo.writes)
				require.Zero(t, accounts.loads)
			})
		}
	}
}

func TestChannelMonitorAccountIDHTTPUsesFinalModeForNull(t *testing.T) {
	recorder, repo, _ := monitorAccountIDRequest(t, service.MonitorModeQuota, http.MethodPut, `"mode":"active","account_id":null`)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	require.Nil(t, repo.monitor.AccountID)
	require.Equal(t, service.MonitorModeActive, repo.monitor.Mode)

	recorder, repo, _ = monitorAccountIDRequest(t, service.MonitorModeActive, http.MethodPut, `"mode":"quota","account_id":null`)
	require.Equal(t, http.StatusBadRequest, recorder.Code, recorder.Body.String())
	require.Zero(t, repo.writes)
}

func TestChannelMonitorRequestsShareOptionalInt64(t *testing.T) {
	for _, raw := range []string{`{}`, `{"account_id":null}`, `{"account_id":7}`} {
		var create channelMonitorCreateRequest
		var update channelMonitorUpdateRequest
		require.NoError(t, json.Unmarshal([]byte(raw), &create))
		require.NoError(t, json.Unmarshal([]byte(raw), &update))
		require.Equal(t, create.AccountID, update.AccountID)
		shared := dto.OptionalInt64(create.AccountID)
		require.Equal(t, raw != `{}`, shared.Present)
		if raw == `{"account_id":7}` {
			require.Equal(t, int64(7), *shared.Value)
		} else {
			require.Nil(t, shared.Value)
		}
	}
}
