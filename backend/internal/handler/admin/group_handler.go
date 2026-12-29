package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler/dto"
	"github.com/Wei-Shaw/sub2api/internal/pkg/adminaccess"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/pkg/timezone"
	"github.com/Wei-Shaw/sub2api/internal/pkg/usagestats"
	"github.com/Wei-Shaw/sub2api/internal/platform/liveattestation"
	"github.com/Wei-Shaw/sub2api/internal/service"

	"github.com/gin-gonic/gin"
	"github.com/gin-gonic/gin/binding"
	"github.com/shopspring/decimal"
)

// GroupHandler handles admin group management
type GroupHandler struct {
	adminService         service.AdminService
	dashboardService     *service.DashboardService
	groupCapacityService *service.GroupCapacityService
	compositeRoutes      *service.CompositeRouteService
	cfg                  *config.Config
}

// GetLiveCapability 返回当前服务端是否具备生成 Live attestation 的运行环境。
func (h *GroupHandler) GetLiveCapability(c *gin.Context) {
	err := liveattestation.NewProvider().Check(c.Request.Context())
	result := gin.H{"supported": err == nil}
	if err != nil {
		result["reason"] = err.Error()
	}
	response.Success(c, result)
}

// Validate the wire shape before decoding numeric prices: encoding/json
// otherwise treats a null float as zero, which would silently make a tier free.
type videoModelPriceField map[string]map[string]float64

func (f *videoModelPriceField) UnmarshalJSON(raw []byte) error {
	var matrix map[string]map[string]*float64
	if err := json.Unmarshal(raw, &matrix); err != nil {
		return err
	}
	if matrix == nil {
		*f = nil
		return nil
	}
	out := make(videoModelPriceField, len(matrix))
	for family, tiers := range matrix {
		if tiers == nil {
			return fmt.Errorf("video_model_prices requires an object for each model family")
		}
		out[family] = make(map[string]float64, len(tiers))
		for tier, price := range tiers {
			if price == nil {
				return fmt.Errorf("video_model_prices requires a number for each resolution")
			}
			out[family][tier] = *price
		}
	}
	*f = out
	return nil
}

type optionalLimitField struct {
	set   bool
	value *float64
}

func (f *optionalLimitField) UnmarshalJSON(data []byte) error {
	f.set = true

	trimmed := bytes.TrimSpace(data)
	if bytes.Equal(trimmed, []byte("null")) {
		f.value = nil
		return nil
	}

	var number float64
	if err := json.Unmarshal(trimmed, &number); err == nil {
		f.value = &number
		return nil
	}

	var text string
	if err := json.Unmarshal(trimmed, &text); err == nil {
		text = strings.TrimSpace(text)
		if text == "" {
			f.value = nil
			return nil
		}
		number, err = strconv.ParseFloat(text, 64)
		if err != nil {
			return fmt.Errorf("invalid numeric limit value %q: %w", text, err)
		}
		if math.IsNaN(number) || math.IsInf(number, 0) {
			return fmt.Errorf("limit must be a finite number")
		}
		f.value = &number
		return nil
	}

	return fmt.Errorf("invalid limit value: %s", string(trimmed))
}

func (f optionalLimitField) ToServiceInput() *float64 {
	return f.value
}

func (f optionalLimitField) IsSet() bool {
	return f.set
}

// NewGroupHandler creates a new admin group handler
func NewGroupHandler(adminService service.AdminService, dashboardService *service.DashboardService, groupCapacityService *service.GroupCapacityService) *GroupHandler {
	return &GroupHandler{
		adminService:         adminService,
		dashboardService:     dashboardService,
		groupCapacityService: groupCapacityService,
	}
}

// ProvideGroupHandler attaches composite management for focused callers.
func ProvideGroupHandler(adminService service.AdminService, dashboardService *service.DashboardService, groupCapacityService *service.GroupCapacityService, compositeRoutes *service.CompositeRouteService) *GroupHandler {
	h := NewGroupHandler(adminService, dashboardService, groupCapacityService)
	h.compositeRoutes = compositeRoutes
	return h
}

// ProvideGroupHandlerWithConfig adds the process run mode in production.
func ProvideGroupHandlerWithConfig(adminService service.AdminService, dashboardService *service.DashboardService, groupCapacityService *service.GroupCapacityService, compositeRoutes *service.CompositeRouteService, cfg *config.Config) *GroupHandler {
	h := ProvideGroupHandler(adminService, dashboardService, groupCapacityService, compositeRoutes)
	h.cfg = cfg
	return h
}

// compositeRouteIDs rejects restricted keys before looking up the group or
// decoding a mutation. New composite routes are full-admin-only.
func (h *GroupHandler) compositeRouteIDs(c *gin.Context, withRoute bool) (int64, int64, bool) {
	if h.rejectSimpleModeAdvancedOperation(c) {
		return 0, 0, false
	}
	if adminaccess.RestrictedFromContext(c.Request.Context()) != nil {
		response.Error(c, http.StatusForbidden, "composite routes require full administrator access")
		return 0, 0, false
	}
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		response.BadRequest(c, "invalid group ID")
		return 0, 0, false
	}
	var routeID int64
	if withRoute {
		routeID, err = strconv.ParseInt(c.Param("route_id"), 10, 64)
		if err != nil || routeID <= 0 {
			response.BadRequest(c, "invalid route ID")
			return 0, 0, false
		}
	}
	if h.compositeRoutes == nil {
		response.Error(c, http.StatusServiceUnavailable, "composite route service is unavailable")
		return 0, 0, false
	}
	return id, routeID, true
}

func (h *GroupHandler) ListCompositeRoutes(c *gin.Context) {
	id, _, ok := h.compositeRouteIDs(c, false)
	if !ok {
		return
	}
	routes, err := h.compositeRoutes.List(c.Request.Context(), id)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	items := make([]compositeRouteResponse, 0, len(routes))
	for _, route := range routes {
		items = append(items, compositeRouteView(route))
	}
	response.Success(c, items)
}

// PUT preserves omitted fields while retaining explicit false and priority=0.
func (h *GroupHandler) saveCompositeRoute(c *gin.Context, update bool) {
	id, routeID, ok := h.compositeRouteIDs(c, update)
	if !ok {
		return
	}
	fields := compositeRouteFields{Priority: 100, Enabled: true}
	if update {
		existing, err := h.compositeRoutes.Get(c.Request.Context(), id, routeID)
		if err != nil {
			response.ErrorFrom(c, err)
			return
		}
		fields = compositeRouteView(*existing).compositeRouteFields
	}
	if err := decodeCompositeObject(c, &fields, compositeRouteFieldNames); err != nil {
		response.BadRequest(c, "invalid composite route: "+err.Error())
		return
	}
	saved, err := h.compositeRoutes.Save(c.Request.Context(), id, routeID, fields.route())
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, compositeRouteView(*saved))
}

func (h *GroupHandler) CreateCompositeRoute(c *gin.Context) { h.saveCompositeRoute(c, false) }
func (h *GroupHandler) UpdateCompositeRoute(c *gin.Context) { h.saveCompositeRoute(c, true) }

func (h *GroupHandler) DeleteCompositeRoute(c *gin.Context) {
	id, routeID, ok := h.compositeRouteIDs(c, true)
	if !ok {
		return
	}
	if err := h.compositeRoutes.Delete(c.Request.Context(), id, routeID); err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, gin.H{"id": routeID, "deleted": true})
}

func (h *GroupHandler) PreviewCompositeRoute(c *gin.Context) {
	id, _, ok := h.compositeRouteIDs(c, false)
	if !ok {
		return
	}
	var input struct {
		Model    string `json:"model"`
		Endpoint string `json:"endpoint"`
	}
	if err := decodeCompositeObject(c, &input, []string{"model", "endpoint"}); err != nil {
		response.BadRequest(c, "invalid preview request")
		return
	}
	decision, err := h.compositeRoutes.Preview(c.Request.Context(), id, input.Model, input.Endpoint)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, compositePreviewView(decision))
}

// CreateGroupRequest represents create group request
type optionalSearchPrice struct {
	set   bool
	value *decimal.Decimal
}

func (f *optionalSearchPrice) UnmarshalJSON(raw []byte) error {
	f.set = true
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		f.value = nil
		return nil
	}
	var value decimal.Decimal
	if len(raw) > 128 || value.UnmarshalJSON(raw) != nil {
		return fmt.Errorf("search_price_per_1k must be a decimal or null")
	}
	if err := service.ValidateGroupSearchPrice(&value); err != nil {
		return err
	}
	f.value = &value
	return nil
}

type optionalWebSearchPrice struct {
	set   bool
	value *decimal.Decimal
}

func (f *optionalWebSearchPrice) UnmarshalJSON(raw []byte) error {
	f.set = true
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		f.value = nil
		return nil
	}
	var value decimal.Decimal
	if len(raw) > 128 || value.UnmarshalJSON(raw) != nil {
		return fmt.Errorf("web_search_price_per_call must be a decimal or null")
	}
	if err := service.ValidateWebSearchPricePerCall(&value); err != nil {
		return err
	}
	f.value = &value
	return nil
}

type optionalAudioPrice struct {
	set   bool
	value *float64
}

func (f *optionalAudioPrice) unmarshalJSON(field string, raw []byte) error {
	f.set = true
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		f.value = nil
		return nil
	}
	var dec decimal.Decimal
	if len(raw) > 128 || dec.UnmarshalJSON(raw) != nil {
		return fmt.Errorf("%s must be a nonnegative number or null", field)
	}
	if err := service.ValidateGroupAudioPriceDecimal(field, &dec); err != nil {
		return err
	}
	val := dec.InexactFloat64()
	if val == 0 {
		val = 0
	}
	if err := service.ValidateGroupAudioPrice(field, &val); err != nil {
		return err
	}
	f.value = &val
	return nil
}

type optionalAudioRealtimePrice struct{ optionalAudioPrice }

func (f *optionalAudioRealtimePrice) UnmarshalJSON(raw []byte) error {
	return f.unmarshalJSON("audio_realtime_price_per_min", raw)
}

type optionalAudioTTSPrice struct{ optionalAudioPrice }

func (f *optionalAudioTTSPrice) UnmarshalJSON(raw []byte) error {
	return f.unmarshalJSON("audio_tts_price_per_million_chars", raw)
}

type optionalAudioSTTPrice struct{ optionalAudioPrice }

func (f *optionalAudioSTTPrice) UnmarshalJSON(raw []byte) error {
	return f.unmarshalJSON("audio_stt_price_per_hour", raw)
}

type CreateGroupRequest struct {
	I18n                  service.GroupI18n      `json:"i18n"`
	WebSearchPricePerCall optionalWebSearchPrice `json:"web_search_price_per_call"`
	SearchPricePer1K      optionalSearchPrice    `json:"search_price_per_1k"`
	Name                  string                 `json:"name" binding:"required"`
	Description           string                 `json:"description"`
	Platform              string                 `json:"platform" binding:"omitempty,group_platform"`
	RateMultiplier        float64                `json:"rate_multiplier"`
	IsExclusive           bool                   `json:"is_exclusive"`
	SubscriptionType      string                 `json:"subscription_type" binding:"omitempty,oneof=standard subscription"`
	DailyLimitUSD         optionalLimitField     `json:"daily_limit_usd"`
	WeeklyLimitUSD        optionalLimitField     `json:"weekly_limit_usd"`
	MonthlyLimitUSD       optionalLimitField     `json:"monthly_limit_usd"`
	// 图片生成计费配置（antigravity 和 gemini 平台使用，负数表示清除配置）
	AllowImageGeneration            bool                       `json:"allow_image_generation"`
	ImageCountBilling               bool                       `json:"image_count_billing"`
	PeakRateEnabled                 bool                       `json:"peak_rate_enabled"`
	PeakStart                       string                     `json:"peak_start"`
	PeakEnd                         string                     `json:"peak_end"`
	PeakRateMultiplier              *float64                   `json:"peak_rate_multiplier"`
	ProfitControlEnabled            bool                       `json:"profit_control_enabled"`
	ProfitMinMargin                 *float64                   `json:"profit_min_margin"`
	ProfitSafetyBuffer              *float64                   `json:"profit_safety_buffer"`
	ImageRateIndependent            bool                       `json:"image_rate_independent"`
	ImageRateMultiplier             *float64                   `json:"image_rate_multiplier"`
	ImagePrice1K                    *float64                   `json:"image_price_1k"`
	ImagePrice2K                    *float64                   `json:"image_price_2k"`
	ImagePrice4K                    *float64                   `json:"image_price_4k"`
	VideoRateIndependent            bool                       `json:"video_rate_independent"`
	VideoRateMultiplier             *float64                   `json:"video_rate_multiplier"`
	VideoPrice480P                  *float64                   `json:"video_price_480p"`
	VideoPrice720P                  *float64                   `json:"video_price_720p"`
	VideoPrice1080P                 *float64                   `json:"video_price_1080p"`
	VideoModelPrices                videoModelPriceField       `json:"video_model_prices"`
	AudioRealtimePricePerMin        optionalAudioRealtimePrice `json:"audio_realtime_price_per_min"`
	AudioTtsPricePerMillionChars    optionalAudioTTSPrice      `json:"audio_tts_price_per_million_chars"`
	AudioSttPricePerHour            optionalAudioSTTPrice      `json:"audio_stt_price_per_hour"`
	ClaudeCodeOnly                  bool                       `json:"claude_code_only"`
	FallbackGroupID                 *int64                     `json:"fallback_group_id"`
	FallbackGroupIDOnInvalidRequest *int64                     `json:"fallback_group_id_on_invalid_request"`
	// 模型路由配置（仅 anthropic 平台使用）
	ModelRouting        map[string][]int64 `json:"model_routing"`
	ModelRoutingEnabled bool               `json:"model_routing_enabled"`
	MCPXMLInject        *bool              `json:"mcp_xml_inject"`
	// 支持的模型系列（仅 antigravity 平台使用）
	SupportedModelScopes []string `json:"supported_model_scopes"`
	// OpenAI Messages 调度配置（仅 openai 平台使用）
	AllowMessagesDispatch       bool                                      `json:"allow_messages_dispatch"`
	AllowLive                   bool                                      `json:"allow_live"`
	RequireOAuthOnly            bool                                      `json:"require_oauth_only"`
	RequirePrivacySet           bool                                      `json:"require_privacy_set"`
	DefaultMappedModel          string                                    `json:"default_mapped_model"`
	MessagesDispatchModelConfig service.OpenAIMessagesDispatchModelConfig `json:"messages_dispatch_model_config"`
	ModelsListConfig            service.GroupModelsListConfig             `json:"models_list_config"`
	// 分组模型白名单（V09-R14）；空表示不限制。
	ModelAllowlist map[string][]string `json:"model_allowlist"`
	// 固定账号 manifest 配置；创建路径禁止开启，仅编辑可配置。
	CodexModelsManifestConfig service.GroupCodexModelsManifestConfig `json:"codex_models_manifest_config"`
	// 分组 RPM 上限（0 = 不限制）
	RPMLimit                  int                                  `json:"rpm_limit"`
	LongContextPricingEnabled *bool                                `json:"long_context_pricing_enabled"`
	ModelPricing              map[string]service.GroupModelPricing `json:"model_pricing"`
	// 任意错误换号开关；不传默认开启
	FailoverOnAnyError *bool `json:"failover_on_any_error"`
	// OpenAI Fast flags (V07-T34): force_openai_fast and free_openai_fast
	ForceOpenAIFast *bool `json:"force_openai_fast"`
	FreeOpenAIFast  *bool `json:"free_openai_fast"`
	// OpenAI reasoning effort policy (V07-T22)
	MaxReasoningEffort          string                           `json:"max_reasoning_effort"`
	ReasoningEffortMappings     []service.ReasoningEffortMapping `json:"reasoning_effort_mappings"`
	MaxReasoningEffortOverLimit string                           `json:"max_reasoning_effort_over_limit"`
	// 从指定分组复制账号（创建后自动绑定）
	CopyAccountsFromGroupIDs []int64 `json:"copy_accounts_from_group_ids"`
}

// UpdateGroupRequest represents update group request
type UpdateGroupRequest struct {
	// I18n omitted or null leaves stored translations unchanged.
	I18n                  service.GroupI18n      `json:"i18n"`
	WebSearchPricePerCall optionalWebSearchPrice `json:"web_search_price_per_call"`
	SearchPricePer1K      optionalSearchPrice    `json:"search_price_per_1k"`
	Name                  string                 `json:"name"`
	// Description omitted (null) leaves the stored text unchanged; an explicit
	// empty string clears it (V09-R52 / AC142).
	Description      *string            `json:"description"`
	Platform         string             `json:"platform" binding:"omitempty,group_platform"`
	RateMultiplier   *float64           `json:"rate_multiplier"`
	IsExclusive      *bool              `json:"is_exclusive"`
	Status           string             `json:"status" binding:"omitempty,oneof=active inactive"`
	SubscriptionType string             `json:"subscription_type" binding:"omitempty,oneof=standard subscription"`
	DailyLimitUSD    optionalLimitField `json:"daily_limit_usd"`
	WeeklyLimitUSD   optionalLimitField `json:"weekly_limit_usd"`
	MonthlyLimitUSD  optionalLimitField `json:"monthly_limit_usd"`
	// 图片生成计费配置（antigravity 和 gemini 平台使用，负数表示清除配置）
	AllowImageGeneration            *bool                      `json:"allow_image_generation"`
	ImageCountBilling               *bool                      `json:"image_count_billing"`
	PeakRateEnabled                 *bool                      `json:"peak_rate_enabled"`
	PeakStart                       *string                    `json:"peak_start"`
	PeakEnd                         *string                    `json:"peak_end"`
	PeakRateMultiplier              *float64                   `json:"peak_rate_multiplier"`
	ProfitControlEnabled            *bool                      `json:"profit_control_enabled"`
	ProfitMinMargin                 *float64                   `json:"profit_min_margin"`
	ProfitSafetyBuffer              *float64                   `json:"profit_safety_buffer"`
	ImageRateIndependent            *bool                      `json:"image_rate_independent"`
	ImageRateMultiplier             *float64                   `json:"image_rate_multiplier"`
	ImagePrice1K                    *float64                   `json:"image_price_1k"`
	ImagePrice2K                    *float64                   `json:"image_price_2k"`
	ImagePrice4K                    *float64                   `json:"image_price_4k"`
	VideoRateIndependent            *bool                      `json:"video_rate_independent"`
	VideoRateMultiplier             *float64                   `json:"video_rate_multiplier"`
	VideoPrice480P                  *float64                   `json:"video_price_480p"`
	VideoPrice720P                  *float64                   `json:"video_price_720p"`
	VideoPrice1080P                 *float64                   `json:"video_price_1080p"`
	VideoModelPrices                videoModelPriceField       `json:"video_model_prices"`
	AudioRealtimePricePerMin        optionalAudioRealtimePrice `json:"audio_realtime_price_per_min"`
	AudioTtsPricePerMillionChars    optionalAudioTTSPrice      `json:"audio_tts_price_per_million_chars"`
	AudioSttPricePerHour            optionalAudioSTTPrice      `json:"audio_stt_price_per_hour"`
	ClaudeCodeOnly                  *bool                      `json:"claude_code_only"`
	FallbackGroupID                 *int64                     `json:"fallback_group_id"`
	FallbackGroupIDOnInvalidRequest *int64                     `json:"fallback_group_id_on_invalid_request"`
	// 模型路由配置（仅 anthropic 平台使用）
	ModelRouting        map[string][]int64 `json:"model_routing"`
	ModelRoutingEnabled *bool              `json:"model_routing_enabled"`
	MCPXMLInject        *bool              `json:"mcp_xml_inject"`
	// 支持的模型系列（仅 antigravity 平台使用）
	SupportedModelScopes *[]string `json:"supported_model_scopes"`
	// OpenAI Messages 调度配置（仅 openai 平台使用）
	AllowMessagesDispatch       *bool                                      `json:"allow_messages_dispatch"`
	AllowLive                   *bool                                      `json:"allow_live"`
	RequireOAuthOnly            *bool                                      `json:"require_oauth_only"`
	RequirePrivacySet           *bool                                      `json:"require_privacy_set"`
	DefaultMappedModel          *string                                    `json:"default_mapped_model"`
	MessagesDispatchModelConfig *service.OpenAIMessagesDispatchModelConfig `json:"messages_dispatch_model_config"`
	ModelsListConfig            *service.GroupModelsListConfig             `json:"models_list_config"`
	// 分组模型白名单；nil 表示不修改，空对象表示清除限制。
	ModelAllowlist *map[string][]string `json:"model_allowlist"`
	// 固定账号 manifest 配置；nil 表示不修改。
	CodexModelsManifestConfig *service.GroupCodexModelsManifestConfig `json:"codex_models_manifest_config"`
	// 分组 RPM 上限（0 = 不限制）；nil 表示未提供不改动
	RPMLimit                  *int                                 `json:"rpm_limit"`
	LongContextPricingEnabled *bool                                `json:"long_context_pricing_enabled"`
	ModelPricing              map[string]service.GroupModelPricing `json:"model_pricing"`
	// 任意错误换号开关；nil 表示不改动
	FailoverOnAnyError *bool `json:"failover_on_any_error"`
	// OpenAI Fast flags (V07-T34): nil 表示不改动
	ForceOpenAIFast *bool `json:"force_openai_fast"`
	FreeOpenAIFast  *bool `json:"free_openai_fast"`
	// OpenAI reasoning effort policy (V07-T22): nil 表示不改动
	MaxReasoningEffort          *string                           `json:"max_reasoning_effort"`
	ReasoningEffortMappings     *[]service.ReasoningEffortMapping `json:"reasoning_effort_mappings"`
	MaxReasoningEffortOverLimit *string                           `json:"max_reasoning_effort_over_limit"`
	// 从指定分组复制账号（同步操作：先清空当前分组的账号绑定，再绑定源分组的账号）
	CopyAccountsFromGroupIDs []int64 `json:"copy_accounts_from_group_ids"`
}

// List handles listing all groups with pagination
// GET /api/v1/admin/groups
func (h *GroupHandler) List(c *gin.Context) {
	page, pageSize := response.ParsePagination(c)
	platform := c.Query("platform")
	status := c.Query("status")
	search := c.Query("search")
	// 标准化和验证 search 参数
	search = strings.TrimSpace(search)
	if len(search) > 100 {
		search = search[:100]
	}
	isExclusiveStr := c.Query("is_exclusive")
	sortBy := c.DefaultQuery("sort_by", "sort_order")
	sortOrder := c.DefaultQuery("sort_order", "asc")

	var isExclusive *bool
	if isExclusiveStr != "" {
		val := isExclusiveStr == "true"
		isExclusive = &val
	}

	var groups []service.Group
	var total int64
	var err error
	if h.isSimpleMode() {
		groups, total, err = h.adminService.ListBasicGroups(c.Request.Context(), page, pageSize, platform, status, search)
	} else {
		groups, total, err = h.adminService.ListGroups(c.Request.Context(), page, pageSize, platform, status, search, isExclusive, sortBy, sortOrder)
	}
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}

	response.Paginated(c, h.groupListResponse(groups), total, page, pageSize)
}

// GetAll handles getting all active groups without pagination.
// Pass ?include_inactive=true to also include disabled groups (used by the
// API Key group filter, which needs to surface groups that still have API keys
// bound to them even after the group is disabled).
// GET /api/v1/admin/groups/all
func (h *GroupHandler) GetAll(c *gin.Context) {
	platform := c.Query("platform")
	includeInactive := c.Query("include_inactive") == "true"

	var groups []service.Group
	var err error

	if h.isSimpleMode() {
		groups, err = h.adminService.ListGroupCandidates(c.Request.Context(), platform, c.Query("subscription_type") == service.SubscriptionTypeSubscription)
	} else if c.Query("subscription_type") == service.SubscriptionTypeSubscription {
		groups, err = h.adminService.ListGroupCandidates(c.Request.Context(), platform, true)
	} else if includeInactive {
		groups, err = h.adminService.GetAllGroupsIncludingInactive(c.Request.Context(), platform)
	} else if platform != "" {
		groups, err = h.adminService.GetAllGroupsByPlatform(c.Request.Context(), platform)
	} else {
		groups, err = h.adminService.GetAllGroups(c.Request.Context())
	}

	if err != nil {
		response.ErrorFrom(c, err)
		return
	}

	if !h.isSimpleMode() && c.Query("subscription_type") == service.SubscriptionTypeSubscription {
		candidates := make([]service.Group, 0, len(groups))
		for i := range groups {
			if isSubscriptionGroupCandidate(&groups[i]) {
				candidates = append(candidates, groups[i])
			}
		}
		groups = candidates
	}
	response.Success(c, h.groupListResponse(groups))
}

// GetByID handles getting a group by ID
// GET /api/v1/admin/groups/:id
func (h *GroupHandler) GetByID(c *gin.Context) {
	groupID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		response.BadRequest(c, "Invalid group ID")
		return
	}

	group, err := h.adminService.GetGroup(c.Request.Context(), groupID)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}

	if h.isSimpleMode() && group.Platform == service.PlatformComposite {
		response.ErrorFrom(c, service.ErrGroupNotFound)
		return
	}
	response.Success(c, h.groupResponse(group))
}

// Create handles creating a new group
// POST /api/v1/admin/groups
func (h *GroupHandler) Create(c *gin.Context) {
	var req CreateGroupRequest
	if h.isSimpleMode() {
		var basic simpleModeCreateGroupRequest
		if err := c.ShouldBindJSON(&basic); err != nil {
			response.BadRequest(c, "Invalid request: "+err.Error())
			return
		}
		if basic.Platform == service.PlatformComposite {
			response.BadRequest(c, "Composite groups cannot be created in simple mode")
			return
		}
		req = sanitizeCreateGroupRequestForSimpleMode(basic)
	} else if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid request: "+err.Error())
		return
	}

	group, err := h.adminService.CreateGroup(c.Request.Context(), &service.CreateGroupInput{
		I18n:                            req.I18n,
		Name:                            req.Name,
		Description:                     req.Description,
		Platform:                        req.Platform,
		RateMultiplier:                  req.RateMultiplier,
		IsExclusive:                     req.IsExclusive,
		SubscriptionType:                req.SubscriptionType,
		DailyLimitUSD:                   req.DailyLimitUSD.ToServiceInput(),
		WeeklyLimitUSD:                  req.WeeklyLimitUSD.ToServiceInput(),
		MonthlyLimitUSD:                 req.MonthlyLimitUSD.ToServiceInput(),
		AllowImageGeneration:            req.AllowImageGeneration,
		ImageCountBilling:               req.ImageCountBilling,
		PeakRateEnabled:                 req.PeakRateEnabled,
		PeakStart:                       req.PeakStart,
		PeakEnd:                         req.PeakEnd,
		PeakRateMultiplier:              req.PeakRateMultiplier,
		ProfitControlEnabled:            req.ProfitControlEnabled,
		ProfitMinMargin:                 req.ProfitMinMargin,
		ProfitSafetyBuffer:              req.ProfitSafetyBuffer,
		ImageRateIndependent:            req.ImageRateIndependent,
		ImageRateMultiplier:             req.ImageRateMultiplier,
		ImagePrice1K:                    req.ImagePrice1K,
		ImagePrice2K:                    req.ImagePrice2K,
		ImagePrice4K:                    req.ImagePrice4K,
		VideoRateIndependent:            req.VideoRateIndependent,
		VideoRateMultiplier:             req.VideoRateMultiplier,
		SearchPricePer1K:                req.SearchPricePer1K.value,
		WebSearchPricePerCall:           req.WebSearchPricePerCall.value,
		VideoPrice480P:                  req.VideoPrice480P,
		VideoPrice720P:                  req.VideoPrice720P,
		VideoPrice1080P:                 req.VideoPrice1080P,
		VideoModelPrices:                req.VideoModelPrices,
		AudioRealtimePricePerMin:        req.AudioRealtimePricePerMin.value,
		AudioTTSPricePerMillionChars:    req.AudioTtsPricePerMillionChars.value,
		AudioSTTPricePerHour:            req.AudioSttPricePerHour.value,
		ClaudeCodeOnly:                  req.ClaudeCodeOnly,
		FallbackGroupID:                 req.FallbackGroupID,
		FallbackGroupIDOnInvalidRequest: req.FallbackGroupIDOnInvalidRequest,
		ModelRouting:                    req.ModelRouting,
		ModelRoutingEnabled:             req.ModelRoutingEnabled,
		MCPXMLInject:                    req.MCPXMLInject,
		SupportedModelScopes:            req.SupportedModelScopes,
		AllowMessagesDispatch:           req.AllowMessagesDispatch,
		AllowLive:                       req.AllowLive,
		RequireOAuthOnly:                req.RequireOAuthOnly,
		RequirePrivacySet:               req.RequirePrivacySet,
		DefaultMappedModel:              req.DefaultMappedModel,
		MessagesDispatchModelConfig:     req.MessagesDispatchModelConfig,
		ModelsListConfig:                req.ModelsListConfig,
		ModelAllowlist:                  req.ModelAllowlist,
		CodexModelsManifestConfig:       req.CodexModelsManifestConfig,
		RPMLimit:                        req.RPMLimit,
		LongContextPricingEnabled:       req.LongContextPricingEnabled != nil && *req.LongContextPricingEnabled,
		LongContextPricingProvided:      req.LongContextPricingEnabled != nil,
		ModelPricing:                    req.ModelPricing,
		FailoverOnAnyError:              req.FailoverOnAnyError,
		ForceOpenAIFast:                 req.ForceOpenAIFast != nil && *req.ForceOpenAIFast,
		FreeOpenAIFast:                  req.FreeOpenAIFast != nil && *req.FreeOpenAIFast,
		MaxReasoningEffort:              req.MaxReasoningEffort,
		ReasoningEffortMappings:         req.ReasoningEffortMappings,
		MaxReasoningEffortOverLimit:     req.MaxReasoningEffortOverLimit,
		CopyAccountsFromGroupIDs:        req.CopyAccountsFromGroupIDs,
	})
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}

	response.Success(c, h.groupResponse(group))
}

// Update handles updating a group
// PUT /api/v1/admin/groups/:id
func (h *GroupHandler) Update(c *gin.Context) {
	groupID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		response.BadRequest(c, "Invalid group ID")
		return
	}

	var req UpdateGroupRequest
	if h.isSimpleMode() {
		var fields map[string]json.RawMessage
		if err := c.ShouldBindBodyWith(&fields, binding.JSON); err != nil {
			response.BadRequest(c, "Invalid request: "+err.Error())
			return
		}
		for field := range fields {
			if field != "name" && field != "description" && field != "status" {
				h.rejectSimpleModeAdvancedOperation(c)
				return
			}
		}

		var basic simpleModeUpdateGroupRequest
		if err := c.ShouldBindBodyWith(&basic, binding.JSON); err != nil {
			response.BadRequest(c, "Invalid request: "+err.Error())
			return
		}
		group, err := h.adminService.GetGroup(c.Request.Context(), groupID)
		if err != nil {
			response.ErrorFrom(c, err)
			return
		}
		if group.Platform == service.PlatformComposite {
			response.ErrorFrom(c, service.ErrGroupNotFound)
			return
		}
		req = UpdateGroupRequest{Name: basic.Name, Description: basic.Description, Status: basic.Status}
	} else if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid request: "+err.Error())
		return
	}

	group, err := h.adminService.UpdateGroup(c.Request.Context(), groupID, &service.UpdateGroupInput{
		I18n:                                 req.I18n,
		Name:                                 req.Name,
		Description:                          req.Description,
		Platform:                             req.Platform,
		RateMultiplier:                       req.RateMultiplier,
		IsExclusive:                          req.IsExclusive,
		Status:                               req.Status,
		SubscriptionType:                     req.SubscriptionType,
		DailyLimitUSD:                        req.DailyLimitUSD.ToServiceInput(),
		DailyLimitUSDProvided:                req.DailyLimitUSD.IsSet(),
		WeeklyLimitUSD:                       req.WeeklyLimitUSD.ToServiceInput(),
		WeeklyLimitUSDProvided:               req.WeeklyLimitUSD.IsSet(),
		MonthlyLimitUSD:                      req.MonthlyLimitUSD.ToServiceInput(),
		MonthlyLimitUSDProvided:              req.MonthlyLimitUSD.IsSet(),
		AllowImageGeneration:                 req.AllowImageGeneration,
		ImageCountBilling:                    req.ImageCountBilling,
		PeakRateEnabled:                      req.PeakRateEnabled,
		PeakStart:                            req.PeakStart,
		PeakEnd:                              req.PeakEnd,
		PeakRateMultiplier:                   req.PeakRateMultiplier,
		ProfitControlEnabled:                 req.ProfitControlEnabled,
		ProfitMinMargin:                      req.ProfitMinMargin,
		ProfitSafetyBuffer:                   req.ProfitSafetyBuffer,
		ImageRateIndependent:                 req.ImageRateIndependent,
		ImageRateMultiplier:                  req.ImageRateMultiplier,
		ImagePrice1K:                         req.ImagePrice1K,
		ImagePrice2K:                         req.ImagePrice2K,
		ImagePrice4K:                         req.ImagePrice4K,
		VideoRateIndependent:                 req.VideoRateIndependent,
		VideoRateMultiplier:                  req.VideoRateMultiplier,
		SearchPricePer1K:                     req.SearchPricePer1K.value,
		SearchPriceProvided:                  req.SearchPricePer1K.set,
		WebSearchPricePerCall:                req.WebSearchPricePerCall.value,
		WebSearchPriceProvided:               req.WebSearchPricePerCall.set,
		VideoPrice480P:                       req.VideoPrice480P,
		VideoPrice720P:                       req.VideoPrice720P,
		VideoPrice1080P:                      req.VideoPrice1080P,
		VideoModelPrices:                     req.VideoModelPrices,
		AudioRealtimePricePerMin:             req.AudioRealtimePricePerMin.value,
		AudioRealtimePricePerMinProvided:     req.AudioRealtimePricePerMin.set,
		AudioTTSPricePerMillionChars:         req.AudioTtsPricePerMillionChars.value,
		AudioTTSPricePerMillionCharsProvided: req.AudioTtsPricePerMillionChars.set,
		AudioSTTPricePerHour:                 req.AudioSttPricePerHour.value,
		AudioSTTPricePerHourProvided:         req.AudioSttPricePerHour.set,
		ClaudeCodeOnly:                       req.ClaudeCodeOnly,
		FallbackGroupID:                      req.FallbackGroupID,
		FallbackGroupIDOnInvalidRequest:      req.FallbackGroupIDOnInvalidRequest,
		ModelRouting:                         req.ModelRouting,
		ModelRoutingEnabled:                  req.ModelRoutingEnabled,
		MCPXMLInject:                         req.MCPXMLInject,
		SupportedModelScopes:                 req.SupportedModelScopes,
		AllowMessagesDispatch:                req.AllowMessagesDispatch,
		AllowLive:                            req.AllowLive,
		RequireOAuthOnly:                     req.RequireOAuthOnly,
		RequirePrivacySet:                    req.RequirePrivacySet,
		DefaultMappedModel:                   req.DefaultMappedModel,
		MessagesDispatchModelConfig:          req.MessagesDispatchModelConfig,
		ModelsListConfig:                     req.ModelsListConfig,
		ModelAllowlist:                       req.ModelAllowlist,
		CodexModelsManifestConfig:            req.CodexModelsManifestConfig,
		RPMLimit:                             req.RPMLimit,
		LongContextPricingEnabled:            req.LongContextPricingEnabled,
		ModelPricing:                         req.ModelPricing,
		FailoverOnAnyError:                   req.FailoverOnAnyError,
		ForceOpenAIFast:                      req.ForceOpenAIFast,
		FreeOpenAIFast:                       req.FreeOpenAIFast,
		MaxReasoningEffort:                   req.MaxReasoningEffort,
		ReasoningEffortMappings:              req.ReasoningEffortMappings,
		MaxReasoningEffortOverLimit:          req.MaxReasoningEffortOverLimit,
		CopyAccountsFromGroupIDs:             req.CopyAccountsFromGroupIDs,
	})
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}

	response.Success(c, h.groupResponse(group))
}

// Delete handles deleting a group
// DELETE /api/v1/admin/groups/:id
func (h *GroupHandler) Delete(c *gin.Context) {
	groupID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		response.BadRequest(c, "Invalid group ID")
		return
	}

	if h.isSimpleMode() {
		err = h.adminService.DeleteGroupIfEmpty(c.Request.Context(), groupID)
	} else {
		err = h.adminService.DeleteGroup(c.Request.Context(), groupID)
	}
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}

	response.Success(c, gin.H{"message": "Group deleted successfully"})
}

// Duplicate creates an inactive copy of a group with its configuration and
// account bindings.
// POST /api/v1/admin/groups/:id/duplicate
// Requires the Idempotency-Key header. Retrying with the same key returns the
// copy that was already committed.
func (h *GroupHandler) Duplicate(c *gin.Context) {
	if h.rejectSimpleModeAdvancedOperation(c) {
		return
	}
	groupID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || groupID <= 0 {
		response.BadRequest(c, "Invalid group ID")
		return
	}
	operationKey := strings.TrimSpace(c.GetHeader("Idempotency-Key"))
	if operationKey == "" {
		response.BadRequest(c, "Idempotency-Key header is required")
		return
	}
	actorScope := adminActorScope(c)

	result, err := executeAdminIdempotent(
		c,
		"admin.groups.duplicate",
		struct {
			GroupID int64 `json:"group_id"`
		}{GroupID: groupID},
		service.DefaultWriteIdempotencyTTL(),
		func(ctx context.Context) (any, error) {
			group, execErr := h.adminService.DuplicateGroup(ctx, groupID, actorScope, operationKey)
			if execErr != nil {
				return nil, execErr
			}
			return dto.GroupFromServiceAdmin(group), nil
		},
	)
	if err != nil {
		reason := infraerrors.Reason(err)
		if reason == infraerrors.Reason(service.ErrIdempotencyInProgress) || reason == infraerrors.Reason(service.ErrIdempotencyStoreUnavail) {
			recovered, recoverErr := h.adminService.RecoverDuplicateGroup(c.Request.Context(), groupID, actorScope, operationKey)
			if recoverErr != nil {
				logger.LegacyPrintf("handler.group", "[GroupDuplicate] recovery failed: group_id=%d actor_scope=%s reason=%s error=%v", groupID, actorScope, reason, recoverErr)
			} else if recovered != nil {
				c.Header("X-Idempotency-Recovered", "true")
				response.Success(c, dto.GroupFromServiceAdmin(recovered))
				return
			}
		}
		response.ErrorFrom(c, err)
		return
	}

	if result != nil && result.Replayed {
		c.Header("X-Idempotency-Replayed", "true")
	}
	response.Success(c, result.Data)
}

// GetStats handles getting group statistics
// GET /api/v1/admin/groups/:id/stats
func (h *GroupHandler) GetStats(c *gin.Context) {
	if h.rejectSimpleModeAdvancedOperation(c) {
		return
	}
	groupID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		response.BadRequest(c, "Invalid group ID")
		return
	}

	// Return mock data for now
	response.Success(c, gin.H{
		"total_api_keys":  0,
		"active_api_keys": 0,
		"total_requests":  0,
		"total_cost":      0.0,
	})
	_ = groupID // TODO: implement actual stats
}

func groupUsageSummaryWindow(now time.Time, loc *time.Location) usagestats.GroupUsageSummaryWindow {
	if loc == nil {
		loc = time.Local
	}
	localNow := now.In(loc)
	todayStart := time.Date(localNow.Year(), localNow.Month(), localNow.Day(), 0, 0, 0, 0, loc)
	weekday := int(localNow.Weekday())
	if weekday == 0 {
		weekday = 7
	}
	weekStart := time.Date(localNow.Year(), localNow.Month(), localNow.Day()-weekday+1, 0, 0, 0, 0, loc)
	monthStart := time.Date(localNow.Year(), localNow.Month(), 1, 0, 0, 0, 0, loc)
	return usagestats.GroupUsageSummaryWindow{
		SnapshotNow:    localNow,
		YesterdayStart: todayStart.AddDate(0, 0, -1),
		TodayStart:     todayStart,
		WeekStart:      weekStart,
		MonthStart:     monthStart,
	}
}

// GetUsageSummary returns period and cumulative actual cost for all groups.
// GET /api/v1/admin/groups/usage-summary?timezone=Asia/Shanghai
func (h *GroupHandler) GetUsageSummary(c *gin.Context) {
	if h.rejectSimpleModeAdvancedOperation(c) {
		return
	}
	userTZ := c.Query("timezone")
	if userTZ != "" {
		if _, err := time.LoadLocation(userTZ); err != nil {
			response.Error(c, http.StatusUnprocessableEntity, "invalid timezone")
			return
		}
	}
	// Validate the legacy query parameter for compatibility, but report using
	// the server-configured timezone so callers cannot change billing windows.
	window := groupUsageSummaryWindow(time.Now(), timezone.Location())

	results, err := h.dashboardService.GetGroupUsageSummary(c.Request.Context(), window)
	if err != nil {
		response.Error(c, 500, "Failed to get group usage summary")
		return
	}

	response.Success(c, results)
}

// GetCapacitySummary returns aggregated capacity (concurrency/sessions/RPM) for all active groups.
// GET /api/v1/admin/groups/capacity-summary
func (h *GroupHandler) GetCapacitySummary(c *gin.Context) {
	if h.rejectSimpleModeAdvancedOperation(c) {
		return
	}
	results, err := h.groupCapacityService.GetAllGroupCapacity(c.Request.Context())
	if err != nil {
		response.Error(c, 500, "Failed to get group capacity summary")
		return
	}
	response.Success(c, results)
}

// GetGroupAPIKeys handles getting API keys in a group
// GET /api/v1/admin/groups/:id/api-keys
func (h *GroupHandler) GetGroupAPIKeys(c *gin.Context) {
	if h.rejectSimpleModeAdvancedOperation(c) {
		return
	}
	groupID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		response.BadRequest(c, "Invalid group ID")
		return
	}

	page, pageSize := response.ParsePagination(c)

	keys, total, err := h.adminService.GetGroupAPIKeys(c.Request.Context(), groupID, page, pageSize)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}

	outKeys := make([]dto.APIKey, 0, len(keys))
	for i := range keys {
		outKeys = append(outKeys, *dto.APIKeyFromService(&keys[i]))
	}
	response.Paginated(c, outKeys, total, page, pageSize)
}

// GetGroupRateMultipliers handles getting rate multipliers for users in a group
// GET /api/v1/admin/groups/:id/rate-multipliers
func (h *GroupHandler) GetGroupRateMultipliers(c *gin.Context) {
	if h.rejectSimpleModeAdvancedOperation(c) {
		return
	}
	groupID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		response.BadRequest(c, "Invalid group ID")
		return
	}

	entries, err := h.adminService.GetGroupRateMultipliers(c.Request.Context(), groupID)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}

	if entries == nil {
		entries = []service.UserGroupRateEntry{}
	}
	response.Success(c, entries)
}

// ClearGroupRateMultipliers handles clearing all rate multipliers for a group
// DELETE /api/v1/admin/groups/:id/rate-multipliers
func (h *GroupHandler) ClearGroupRateMultipliers(c *gin.Context) {
	if h.rejectSimpleModeAdvancedOperation(c) {
		return
	}
	groupID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		response.BadRequest(c, "Invalid group ID")
		return
	}

	if err := h.adminService.ClearGroupRateMultipliers(c.Request.Context(), groupID); err != nil {
		response.ErrorFrom(c, err)
		return
	}

	response.Success(c, gin.H{"message": "Rate multipliers cleared successfully"})
}

// BatchSetGroupRateMultipliersRequest represents batch set rate multipliers request
type BatchSetGroupRateMultipliersRequest struct {
	Entries []service.GroupRateMultiplierInput `json:"entries" binding:"required"`
}

// BatchSetGroupRateMultipliers handles batch setting rate multipliers for a group
// PUT /api/v1/admin/groups/:id/rate-multipliers
func (h *GroupHandler) BatchSetGroupRateMultipliers(c *gin.Context) {
	if h.rejectSimpleModeAdvancedOperation(c) {
		return
	}
	groupID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		response.BadRequest(c, "Invalid group ID")
		return
	}

	var req BatchSetGroupRateMultipliersRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid request: "+err.Error())
		return
	}

	if err := h.adminService.BatchSetGroupRateMultipliers(c.Request.Context(), groupID, req.Entries); err != nil {
		response.ErrorFrom(c, err)
		return
	}

	response.Success(c, gin.H{"message": "Rate multipliers updated successfully"})
}

// BatchSetGroupRPMOverridesRequest represents batch set rpm_override request
type BatchSetGroupRPMOverridesRequest struct {
	Entries []service.GroupRPMOverrideInput `json:"entries" binding:"required"`
}

// BatchSetGroupRPMOverrides handles batch setting rpm_override for users in a group
// PUT /api/v1/admin/groups/:id/rpm-overrides
func (h *GroupHandler) BatchSetGroupRPMOverrides(c *gin.Context) {
	if h.rejectSimpleModeAdvancedOperation(c) {
		return
	}
	groupID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		response.BadRequest(c, "Invalid group ID")
		return
	}

	var req BatchSetGroupRPMOverridesRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid request: "+err.Error())
		return
	}

	if err := h.adminService.BatchSetGroupRPMOverrides(c.Request.Context(), groupID, req.Entries); err != nil {
		response.ErrorFrom(c, err)
		return
	}

	response.Success(c, gin.H{"message": "RPM overrides updated successfully"})
}

// ClearGroupRPMOverrides handles clearing all rpm_override for a group
// DELETE /api/v1/admin/groups/:id/rpm-overrides
func (h *GroupHandler) ClearGroupRPMOverrides(c *gin.Context) {
	if h.rejectSimpleModeAdvancedOperation(c) {
		return
	}
	groupID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		response.BadRequest(c, "Invalid group ID")
		return
	}

	if err := h.adminService.ClearGroupRPMOverrides(c.Request.Context(), groupID); err != nil {
		response.ErrorFrom(c, err)
		return
	}

	response.Success(c, gin.H{"message": "RPM overrides cleared successfully"})
}

// UpdateSortOrderRequest represents the request to update group sort orders
type UpdateSortOrderRequest struct {
	Updates []struct {
		ID        int64 `json:"id" binding:"required"`
		SortOrder int   `json:"sort_order"`
	} `json:"updates" binding:"required,min=1"`
}

// UpdateSortOrder handles updating group sort orders
// PUT /api/v1/admin/groups/sort-order
func (h *GroupHandler) UpdateSortOrder(c *gin.Context) {
	if h.rejectSimpleModeAdvancedOperation(c) {
		return
	}
	var req UpdateSortOrderRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid request: "+err.Error())
		return
	}

	updates := make([]service.GroupSortOrderUpdate, 0, len(req.Updates))
	for _, u := range req.Updates {
		updates = append(updates, service.GroupSortOrderUpdate{
			ID:        u.ID,
			SortOrder: u.SortOrder,
		})
	}

	if err := h.adminService.UpdateGroupSortOrders(c.Request.Context(), updates); err != nil {
		response.ErrorFrom(c, err)
		return
	}

	response.Success(c, gin.H{"message": "Sort order updated successfully"})
}

// GetModelsListCandidates handles getting candidate model IDs for a custom /v1/models list.
// GET /api/v1/admin/groups/:id/models-list-candidates?platform=...
// id=0 returns platform defaults only, which is used before a group exists.
func (h *GroupHandler) GetModelsListCandidates(c *gin.Context) {
	if h.rejectSimpleModeAdvancedOperation(c) {
		return
	}
	groupID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || groupID < 0 {
		response.BadRequest(c, "Invalid group ID")
		return
	}

	models, err := h.adminService.GetGroupModelsListCandidates(
		c.Request.Context(),
		groupID,
		c.Query("platform"),
	)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}

	response.Success(c, gin.H{"models": models})
}
