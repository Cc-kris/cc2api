package admin

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type t14PricingRepo struct {
	service.ChannelRepository
	channel *service.Channel
	writes  int
}

func (r *t14PricingRepo) ExistsByName(context.Context, string) (bool, error) { return false, nil }
func (r *t14PricingRepo) Create(_ context.Context, channel *service.Channel) error {
	channel.ID = 1
	r.channel = channel
	r.writes++
	return nil
}
func (r *t14PricingRepo) GetByID(context.Context, int64) (*service.Channel, error) {
	return r.channel, nil
}
func (r *t14PricingRepo) ListAll(context.Context) ([]service.Channel, error) {
	return []service.Channel{*r.channel}, nil
}

func TestT14IntervalMultiplierHTTPValidation(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, field := range []string{"input_multiplier", "output_multiplier", "cache_write_multiplier", "cache_read_multiplier"} {
		for _, tc := range []struct {
			value string
			valid bool
		}{
			{"0", false}, {"-1", false}, {"1.1234567", false},
			{"1000000", false}, {"1e309", false}, {"NaN", false},
			{"null", true}, {"0.000001", true}, {"1.123456", true}, {"999999.999999", true},
		} {
			t.Run(field+"="+tc.value, func(t *testing.T) {
				for _, statsRule := range []bool{false, true} {
					repo := &t14PricingRepo{}
					handler := NewChannelHandler(service.NewChannelService(repo, nil, nil, nil), nil, nil)
					router := gin.New()
					router.POST("/channels", handler.Create)
					pricing := fmt.Sprintf(`{"platform":"anthropic","models":["t14-synthetic"],"billing_mode":"token","intervals":[{"min_tokens":0,"output_price":0.001,%q:%s}]}`, field, tc.value)
					body := `{"name":"T14 synthetic","model_pricing":[` + pricing + `]}`
					if statsRule {
						body = `{"name":"T14 synthetic","account_stats_pricing_rules":[{"name":"synthetic","account_ids":[1],"pricing":[` + pricing + `]}]}`
					}
					recorder := httptest.NewRecorder()
					request := httptest.NewRequest(http.MethodPost, "/channels", strings.NewReader(body))
					request.Header.Set("Content-Type", "application/json")
					router.ServeHTTP(recorder, request)
					if tc.valid {
						require.Equal(t, http.StatusOK, recorder.Code, "stats=%v: %s", statsRule, recorder.Body.String())
						require.Equal(t, 1, repo.writes)
					} else {
						require.Equal(t, http.StatusBadRequest, recorder.Code, "stats=%v: %s", statsRule, recorder.Body.String())
						require.Zero(t, repo.writes)
					}
				}
			})
		}
	}
}

func TestT14TimePricingHTTPValidationKeepsErrors(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct{ name, config, message string }{
		{"timezone", `{"timezone":"Invalid/Zone","periods":[]}`, "invalid time pricing timezone"},
		{"overlap", `{"timezone":"UTC","periods":[{"start_minute":540,"end_minute":1080,"multiplier":2},{"start_minute":600,"end_minute":1200,"multiplier":2}]}`, "overlapping time pricing periods"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := &t14PricingRepo{}
			handler := NewChannelHandler(service.NewChannelService(repo, nil, nil, nil), nil, nil)
			router := gin.New()
			router.POST("/channels", handler.Create)
			body := `{"name":"T14 synthetic","model_pricing":[{"platform":"anthropic","models":["t14-synthetic"],"time_pricing":` + tc.config + `}]}`
			recorder := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodPost, "/channels", strings.NewReader(body))
			request.Header.Set("Content-Type", "application/json")
			router.ServeHTTP(recorder, request)
			require.Equal(t, http.StatusBadRequest, recorder.Code, recorder.Body.String())
			require.Contains(t, recorder.Body.String(), tc.message)
			require.Zero(t, repo.writes)
		})
	}
}
