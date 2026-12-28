//go:build unit

package admin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type audioPriceTrackingRepoStub struct {
	service.GroupRepository
	stored  *service.Group
	created *service.Group
	updated *service.Group
}

func cloneFloat64Ptr(p *float64) *float64 {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func cloneGroupAudioFields(src *service.Group) *service.Group {
	if src == nil {
		return nil
	}
	cp := *src
	cp.AudioRealtimePricePerMin = cloneFloat64Ptr(src.AudioRealtimePricePerMin)
	cp.AudioTTSPricePerMillionChars = cloneFloat64Ptr(src.AudioTTSPricePerMillionChars)
	cp.AudioSTTPricePerHour = cloneFloat64Ptr(src.AudioSTTPricePerHour)
	return &cp
}

func (s *audioPriceTrackingRepoStub) Create(_ context.Context, g *service.Group) error {
	s.created = cloneGroupAudioFields(g)
	s.stored = cloneGroupAudioFields(g)
	return nil
}

func (s *audioPriceTrackingRepoStub) GetByID(_ context.Context, _ int64) (*service.Group, error) {
	return cloneGroupAudioFields(s.stored), nil
}

func (s *audioPriceTrackingRepoStub) Update(_ context.Context, g *service.Group) error {
	s.updated = cloneGroupAudioFields(g)
	s.stored = cloneGroupAudioFields(g)
	return nil
}

func TestAdminGroupAudioPriceTriStateHTTPFlow(t *testing.T) {
	gin.SetMode(gin.TestMode)

	fields := []struct {
		key string
		get func(*service.Group) *float64
		set func(*service.Group, *float64)
	}{
		{
			key: "audio_realtime_price_per_min",
			get: func(g *service.Group) *float64 { return g.AudioRealtimePricePerMin },
			set: func(g *service.Group, v *float64) { g.AudioRealtimePricePerMin = v },
		},
		{
			key: "audio_tts_price_per_million_chars",
			get: func(g *service.Group) *float64 { return g.AudioTTSPricePerMillionChars },
			set: func(g *service.Group, v *float64) { g.AudioTTSPricePerMillionChars = v },
		},
		{
			key: "audio_stt_price_per_hour",
			get: func(g *service.Group) *float64 { return g.AudioSTTPricePerHour },
			set: func(g *service.Group, v *float64) { g.AudioSTTPricePerHour = v },
		},
	}

	newHarness := func(initial *service.Group) (*audioPriceTrackingRepoStub, func(method, path, body string) *httptest.ResponseRecorder) {
		repo := &audioPriceTrackingRepoStub{stored: cloneGroupAudioFields(initial)}
		svc := service.NewAdminService(nil, repo, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
		h := NewGroupHandler(svc, nil, nil)
		r := gin.New()
		r.POST("/groups", h.Create)
		r.PUT("/groups/:id", h.Update)
		call := func(method, path, body string) *httptest.ResponseRecorder {
			req := httptest.NewRequest(method, path, strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			res := httptest.NewRecorder()
			r.ServeHTTP(res, req)
			return res
		}
		return repo, call
	}

	decodeData := func(t *testing.T, res *httptest.ResponseRecorder) map[string]any {
		t.Helper()
		var payload struct {
			Data map[string]any `json:"data"`
		}
		require.NoError(t, json.Unmarshal(res.Body.Bytes(), &payload))
		return payload.Data
	}

	for _, f := range fields {
		t.Run(f.key, func(t *testing.T) {
			zero := 0.0
			pos := 0.125
			otherRT, otherTTS, otherSTT := 0.08, 12.5, 0.35

			t.Run("omitted preserves stored positive value", func(t *testing.T) {
				initial := &service.Group{
					ID: 1, Name: "grok", Platform: service.PlatformGrok, Status: service.StatusActive, RateMultiplier: 1,
					AudioRealtimePricePerMin: &otherRT, AudioTTSPricePerMillionChars: &otherTTS, AudioSTTPricePerHour: &otherSTT,
				}
				f.set(initial, &pos)
				repo, call := newHarness(initial)

				res := call(http.MethodPut, "/groups/1", `{"description":"keep audio prices"}`)
				require.Equal(t, http.StatusOK, res.Code, res.Body.String())
				require.NotNil(t, repo.updated)
				got := f.get(repo.updated)
				require.NotNil(t, got)
				require.Equal(t, pos, *got)
				require.Equal(t, pos, decodeData(t, res)[f.key])
			})

			t.Run("omitted preserves stored zero value", func(t *testing.T) {
				initial := &service.Group{ID: 1, Name: "grok", Platform: service.PlatformGrok, Status: service.StatusActive, RateMultiplier: 1}
				f.set(initial, &zero)
				repo, call := newHarness(initial)

				res := call(http.MethodPut, "/groups/1", `{}`)
				require.Equal(t, http.StatusOK, res.Code, res.Body.String())
				require.NotNil(t, repo.updated)
				got := f.get(repo.updated)
				require.NotNil(t, got)
				require.Equal(t, 0.0, *got)
				require.Equal(t, 0.0, decodeData(t, res)[f.key])
			})

			t.Run("zero to null clears to default", func(t *testing.T) {
				initial := &service.Group{
					ID: 1, Name: "grok", Platform: service.PlatformGrok, Status: service.StatusActive, RateMultiplier: 1,
					AudioRealtimePricePerMin: &otherRT, AudioTTSPricePerMillionChars: &otherTTS, AudioSTTPricePerHour: &otherSTT,
				}
				f.set(initial, &zero)
				repo, call := newHarness(initial)

				res := call(http.MethodPut, "/groups/1", `{"`+f.key+`":null}`)
				require.Equal(t, http.StatusOK, res.Code, res.Body.String())
				require.NotNil(t, repo.updated)
				require.Nil(t, f.get(repo.updated))
				data := decodeData(t, res)
				require.Contains(t, data, f.key)
				require.Nil(t, data[f.key])
				// Sibling audio fields must remain untouched.
				for _, sibling := range fields {
					if sibling.key == f.key {
						continue
					}
					require.NotNil(t, sibling.get(repo.updated), "sibling %s should be preserved", sibling.key)
				}
			})

			t.Run("positive to null clears to default", func(t *testing.T) {
				initial := &service.Group{ID: 1, Name: "grok", Platform: service.PlatformGrok, Status: service.StatusActive, RateMultiplier: 1}
				f.set(initial, &pos)
				repo, call := newHarness(initial)

				res := call(http.MethodPut, "/groups/1", `{"`+f.key+`":null}`)
				require.Equal(t, http.StatusOK, res.Code, res.Body.String())
				require.NotNil(t, repo.updated)
				require.Nil(t, f.get(repo.updated))
				require.Nil(t, decodeData(t, res)[f.key])
			})

			t.Run("null to zero sets explicit free price", func(t *testing.T) {
				initial := &service.Group{ID: 1, Name: "grok", Platform: service.PlatformGrok, Status: service.StatusActive, RateMultiplier: 1}
				repo, call := newHarness(initial)

				res := call(http.MethodPut, "/groups/1", `{"`+f.key+`":0}`)
				require.Equal(t, http.StatusOK, res.Code, res.Body.String())
				require.NotNil(t, repo.updated)
				got := f.get(repo.updated)
				require.NotNil(t, got)
				require.Equal(t, 0.0, *got)
				require.Equal(t, 0.0, decodeData(t, res)[f.key])
			})

			t.Run("valid decimal(20,8) boundaries accepted", func(t *testing.T) {
				for _, tc := range []struct {
					raw  string
					want float64
				}{
					{"0", 0},
					{"0.00000001", 0.00000001},
					{"12.34567891", 12.34567891},
					{`"0.05"`, 0.05},
					{"999999999999", 999999999999},
				} {
					initial := &service.Group{ID: 1, Name: "grok", Platform: service.PlatformGrok, Status: service.StatusActive, RateMultiplier: 1}
					repo, call := newHarness(initial)
					res := call(http.MethodPut, "/groups/1", `{"`+f.key+`":`+tc.raw+`}`)
					require.Equal(t, http.StatusOK, res.Code, tc.raw+": "+res.Body.String())
					require.NotNil(t, repo.updated)
					got := f.get(repo.updated)
					require.NotNil(t, got, tc.raw)
					require.Equal(t, tc.want, *got, tc.raw)
				}
			})

			t.Run("negative and invalid values rejected on update and create", func(t *testing.T) {
				invalidPayloads := []string{
					`-1`,
					`-0.01`,
					`"-0.00000001"`,
					`"abc"`,
					`""`,
					`true`,
					`[]`,
					`{}`,
					`"NaN"`,
					`"+Inf"`,
					`"-Inf"`,
					`0.000000001`,
					`"0.000000001"`,
					`1000000000000`,
					`"1e12"`,
					`999999999999.99999999`,
					`1e999`,
				}
				for _, raw := range invalidPayloads {
					initial := &service.Group{ID: 1, Name: "grok", Platform: service.PlatformGrok, Status: service.StatusActive, RateMultiplier: 1}
					f.set(initial, &pos)
					repo, call := newHarness(initial)

					res := call(http.MethodPut, "/groups/1", `{"`+f.key+`":`+raw+`}`)
					require.Equal(t, http.StatusBadRequest, res.Code, "PUT %s=%s", f.key, raw)
					require.Nil(t, repo.updated, "PUT %s=%s must not reach repo", f.key, raw)

					createRes := call(http.MethodPost, "/groups", `{"name":"grok","platform":"grok","rate_multiplier":1,"`+f.key+`":`+raw+`}`)
					require.Equal(t, http.StatusBadRequest, createRes.Code, "POST %s=%s", f.key, raw)
					require.Nil(t, repo.created, "POST %s=%s must not reach repo", f.key, raw)
				}
			})
		})
	}
}
