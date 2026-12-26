//go:build unit

package admin

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gin-gonic/gin/binding"
	"github.com/stretchr/testify/require"
)

func TestProxyCreateRequestRejectsUnknownFallbackMode(t *testing.T) {
	req := CreateProxyRequest{Name: "n", Protocol: "http", Host: "h", Port: 1, FallbackMode: "failure"}
	require.Error(t, binding.Validator.ValidateStruct(&req))

	req.FallbackMode = "direct"
	require.NoError(t, binding.Validator.ValidateStruct(&req))
}

func TestProxyUpdateRequestRejectsUnknownFallbackMode(t *testing.T) {
	bad := "failure"
	req := UpdateProxyRequest{FallbackMode: &bad}
	require.Error(t, binding.Validator.ValidateStruct(&req))

	ok := "proxy"
	req = UpdateProxyRequest{FallbackMode: &ok}
	require.NoError(t, binding.Validator.ValidateStruct(&req))
}

func TestProxyUpdateRequestRejectsNegativeWarnDays(t *testing.T) {
	neg := -1
	req := UpdateProxyRequest{ExpiryWarnDays: &neg}
	require.Error(t, binding.Validator.ValidateStruct(&req))
}

func TestProxyUpdateRequestExplicitNullIsDistinctFromAbsent(t *testing.T) {
	var absent UpdateProxyRequest
	require.NoError(t, json.Unmarshal([]byte(`{"name":"x"}`), &absent))
	require.False(t, absent.ExpiresAt.Set)
	require.False(t, absent.BackupProxyID.Set)

	var cleared UpdateProxyRequest
	require.NoError(t, json.Unmarshal([]byte(`{"expires_at":null,"backup_proxy_id":null}`), &cleared))
	require.True(t, cleared.ExpiresAt.Set)
	require.Nil(t, cleared.ExpiresAt.Value)
	require.True(t, cleared.BackupProxyID.Set)
	require.Nil(t, cleared.BackupProxyID.Value)

	var set UpdateProxyRequest
	require.NoError(t, json.Unmarshal([]byte(`{"expires_at":"2027-01-02T03:04:05Z","backup_proxy_id":7}`), &set))
	require.NotNil(t, set.ExpiresAt.Value)
	require.Equal(t, 2027, set.ExpiresAt.Value.Year())
	require.NotNil(t, set.BackupProxyID.Value)
	require.Equal(t, int64(7), *set.BackupProxyID.Value)
}

func TestProxyUpdateRequestCredentialPresence(t *testing.T) {
	var omitted, cleared UpdateProxyRequest
	require.NoError(t, json.Unmarshal([]byte(`{}`), &omitted))
	require.Nil(t, omitted.Username)
	require.Nil(t, omitted.Password)
	require.NoError(t, json.Unmarshal([]byte(`{"username":"","password":""}`), &cleared))
	require.NotNil(t, cleared.Username)
	require.NotNil(t, cleared.Password)
	require.Empty(t, *cleared.Username)
	require.Empty(t, *cleared.Password)
}

func TestProxyExpiryHandlerJSONYearBounds(t *testing.T) {
	for _, method := range []string{http.MethodPost, http.MethodPut} {
		for _, tc := range []struct {
			name, field string
			status      int
			year        int
		}{
			{"omitted", ``, 200, -1},
			{"null", `,"expires_at":null`, 200, -1},
			{"minimum", `,"expires_at":"0000-01-01T00:00:00Z"`, 200, 0},
			{"maximum", `,"expires_at":"9999-12-31T23:59:59Z"`, 200, 9999},
			{"below", `,"expires_at":"-0001-12-31T23:59:59Z"`, 400, -1},
			{"above", `,"expires_at":"10000-01-01T00:00:00Z"`, 400, -1},
		} {
			t.Run(method+"/"+tc.name, func(t *testing.T) {
				svc := &stubAdminService{}
				h := NewProxyHandler(svc)
				w := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(w)
				c.Params = gin.Params{{Key: "id", Value: "1"}}
				body := `{"name":"p","protocol":"http","host":"proxy.invalid","port":80` + tc.field + `}`
				c.Request = httptest.NewRequest(method, "/proxies", strings.NewReader(body))
				if method == http.MethodPost {
					h.Create(c)
				} else {
					h.Update(c)
				}
				require.Equal(t, tc.status, w.Code, w.Body.String())
				if tc.status == http.StatusBadRequest {
					require.Empty(t, svc.createdProxies, "reject before persistence and async probe")
					require.Empty(t, svc.updatedProxies)
					require.Empty(t, svc.testedProxyIDs)
					return
				}
				var expires *time.Time
				if method == http.MethodPost {
					require.Len(t, svc.createdProxies, 1)
					expires = svc.createdProxies[0].ExpiresAt
				} else {
					require.Len(t, svc.updatedProxies, 1)
					require.Equal(t, tc.field != "", svc.updatedProxies[0].ExpiresAtSet)
					expires = svc.updatedProxies[0].ExpiresAt
				}
				if tc.year < 0 {
					require.Nil(t, expires)
				} else {
					require.NotNil(t, expires)
					require.Equal(t, tc.year, expires.Year())
				}
			})
		}
	}
}

func TestProxyUpdateRequestRejectsNonRFC3339Expiry(t *testing.T) {
	var req UpdateProxyRequest
	require.Error(t, json.Unmarshal([]byte(`{"expires_at":"2027-01-02"}`), &req))
}
