//go:build unit

package admin

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/DATA-DOG/go-sqlmock"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	_ "github.com/Wei-Shaw/sub2api/ent/runtime"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestAdminSubscriptionPlansForResponseIncludesCompositeGroupInfo(t *testing.T) {
	weekly := 25.0
	now := time.Now()
	plans := []*dbent.SubscriptionPlan{
		{
			ID:           11,
			GroupID:      7,
			Name:         "All models",
			Description:  "Composite access",
			Price:        19.99,
			Currency:     "CNY",
			ValidityDays: 30,
			ValidityUnit: "days",
			Features:     "OpenAI\nClaude\nGemini\nGrok",
			ProductName:  "Sub2API",
			ForSale:      true,
			SortOrder:    1,
			CreatedAt:    now,
			UpdatedAt:    now,
		},
	}
	groupInfo := map[int64]service.PlanGroupInfo{
		7: {
			Platform:       service.PlatformComposite,
			Name:           "Bucket 2 composite",
			RateMultiplier: 1.5,
			WeeklyLimitUSD: &weekly,
			ModelScopes:    []string{"openai", "claude", "gemini", "grok"},
		},
	}

	got := adminSubscriptionPlansForResponse(plans, groupInfo)

	if len(got) != 1 {
		t.Fatalf("expected one plan, got %d", len(got))
	}
	if got[0].GroupPlatform != service.PlatformComposite {
		t.Fatalf("expected composite group platform, got %q", got[0].GroupPlatform)
	}
	if got[0].GroupName != "Bucket 2 composite" {
		t.Fatalf("expected group name to be included, got %q", got[0].GroupName)
	}
	if got[0].RateMultiplier != 1.5 {
		t.Fatalf("expected rate_multiplier 1.5, got %v", got[0].RateMultiplier)
	}
	if got[0].WeeklyLimitUSD == nil || *got[0].WeeklyLimitUSD != weekly {
		t.Fatalf("expected weekly limit to be included, got %#v", got[0].WeeklyLimitUSD)
	}
	if strings.Join(got[0].ModelScopes, ",") != "openai,claude,gemini,grok" {
		t.Fatalf("expected model scopes to be preserved, got %#v", got[0].ModelScopes)
	}
	// 投影必须保留 ent 原始响应的全部套餐字段：currency 丢失曾导致编辑保存时
	// 静默清空套餐货币（PlanEditDialog 回传空串 → SetCurrency("")）。
	if got[0].Currency != "CNY" {
		t.Fatalf("expected currency to be preserved, got %q", got[0].Currency)
	}
	if !got[0].CreatedAt.Equal(now) || !got[0].UpdatedAt.Equal(now) {
		t.Fatalf("expected created_at/updated_at to be preserved, got %v / %v", got[0].CreatedAt, got[0].UpdatedAt)
	}
}

func TestAdminSubscriptionPlansForResponse_JSONContract(t *testing.T) {
	now := time.Date(2026, 8, 1, 12, 0, 0, 0, time.UTC)
	plans := []*dbent.SubscriptionPlan{
		{
			ID:           21,
			GroupID:      9,
			Name:         "Legacy Plan",
			Description:  "No currency set",
			Price:        9.99,
			Currency:     "",
			ValidityDays: 30,
			ValidityUnit: "days",
			Features:     "",
			ProductName:  "Sub2API",
			ForSale:      true,
			SortOrder:    0,
			CreatedAt:    now,
			UpdatedAt:    now,
		},
	}
	groupInfo := map[int64]service.PlanGroupInfo{
		9: {
			Platform:       service.PlatformAnthropic,
			Name:           "Default group",
			RateMultiplier: 0,
			ModelScopes:    nil,
		},
	}

	got := adminSubscriptionPlansForResponse(plans, groupInfo)
	require.Len(t, got, 1)

	raw, err := json.Marshal(got[0])
	require.NoError(t, err)

	var decoded map[string]any
	require.NoError(t, json.Unmarshal(raw, &decoded))

	currencyVal, hasCurrency := decoded["currency"]
	require.True(t, hasCurrency, "legacy empty currency must be explicitly serialized in JSON")
	require.Equal(t, "", currencyVal)

	rateVal, hasRate := decoded["rate_multiplier"]
	require.True(t, hasRate, "zero rate_multiplier must be explicitly serialized in JSON")
	require.Equal(t, float64(0), rateVal)

	scopesVal, hasScopes := decoded["supported_model_scopes"]
	require.True(t, hasScopes, "empty supported_model_scopes must be explicitly serialized in JSON")
	scopesSlice, ok := scopesVal.([]any)
	require.True(t, ok, "supported_model_scopes must serialize as JSON array [], not null")
	require.Empty(t, scopesSlice)
}

func TestAdminPaymentHandler_ListPlansPropagatesGroupQueryError(t *testing.T) {
	gin.SetMode(gin.TestMode)

	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	now := time.Date(2026, 8, 1, 12, 0, 0, 0, time.UTC)
	planRows := sqlmock.NewRows([]string{
		"id", "created_at", "updated_at", "group_id", "name", "description",
		"price", "original_price", "currency", "validity_days", "validity_unit",
		"features", "product_name", "for_sale", "sort_order",
	}).AddRow(1, now, now, int64(7), "Pro", "desc", 19.9, nil, "CNY", 30, "days", "", "", true, 1)

	mock.ExpectQuery(`SELECT .* FROM "subscription_plans"`).WillReturnRows(planRows)
	mock.ExpectQuery(`SELECT .* FROM "groups"`).WillReturnError(errors.New("groups query failed"))

	entClient := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	cfgSvc := service.NewPaymentConfigService(entClient, nil, nil)
	handler := &PaymentHandler{configService: cfgSvc}

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/admin/payment/plans", nil)

	handler.ListPlans(c)

	require.Equal(t, http.StatusInternalServerError, rec.Code)
	require.NoError(t, mock.ExpectationsWereMet())
}
