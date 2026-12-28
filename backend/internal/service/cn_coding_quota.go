package service

import (
	"math"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/tidwall/gjson"
)

// CNQuotaTier preserves vendor window identity independently of reset ordering.
// Coding utilization is a percentage, not a currency balance.
type CNQuotaTier struct {
	Window      string     `json:"window"`
	UsedPercent float64    `json:"used_percent"`
	ResetAt     *time.Time `json:"reset_at,omitempty"`
}

func kimiQuotaURL(baseURL string) string {
	if !isKimiCodingBaseURL(baseURL) {
		return ""
	}
	parsed, _ := url.Parse(baseURL)
	return "https://" + parsed.Host + "/coding/v1/usages"
}

func zhipuQuotaURL(baseURL string) string {
	parsed, ok := officialCodingURL(baseURL, "open.bigmodel.cn", "api.z.ai")
	if !ok {
		return ""
	}
	return "https://" + parsed.Host + "/api/monitor/usage/quota/limit"
}

// minimaxQuotaURL 根据官方推理域名选择 MiniMax Coding Plan 额度端点。
// 国际站走 api.minimax.io，国内站走 api.minimaxi.com（与默认出站 allowlist 严格一致）。
// 非官方域名返回空串，避免把自定义中转 Key 发往官方额度端点。
func minimaxQuotaURL(baseURL string) string {
	parsed, ok := officialCodingURL(baseURL, "api.minimaxi.com", "api.minimax.io")
	if !ok || !isMiniMaxCodingBaseURL(baseURL) {
		return ""
	}
	if strings.EqualFold(parsed.Hostname(), "api.minimax.io") {
		return "https://api.minimax.io/v1/api/openplatform/coding_plan/remains"
	}
	return "https://api.minimaxi.com/v1/api/openplatform/coding_plan/remains"
}

func cnCodingReset(value gjson.Result) *time.Time {
	if !value.Exists() {
		return nil
	}
	if value.Type == gjson.String {
		if parsed, err := time.Parse(time.RFC3339, strings.TrimSpace(value.String())); err == nil {
			reset := parsed.UTC()
			return &reset
		}
	}
	if value.Type != gjson.Number && value.Type != gjson.String {
		return nil
	}
	n, err := strconv.ParseInt(strings.TrimSpace(value.String()), 10, 64)
	if err != nil || n <= 0 {
		return nil
	}
	// Official responses may use either seconds or milliseconds since epoch.
	var reset time.Time
	if n < 1_000_000_000_000 {
		reset = time.Unix(n, 0).UTC()
	} else {
		reset = time.UnixMilli(n).UTC()
	}
	return &reset
}

func cnCodingNumber(value gjson.Result) (float64, bool) {
	if value.Type != gjson.Number && value.Type != gjson.String {
		return 0, false
	}
	n, err := strconv.ParseFloat(strings.TrimSpace(value.String()), 64)
	return n, err == nil && !math.IsNaN(n) && !math.IsInf(n, 0)
}

func parseCNCodingTiers(provider string, body []byte) []CNQuotaTier {
	if provider == PlatformZhipu {
		return parseZhipuTokenTiers(gjson.GetBytes(body, "data"))
	}
	if provider == PlatformMiniMax {
		return parseMiniMaxUsageTiers(body)
	}
	if provider == PlatformOpenCodeGo {
		return parseOpenCodeGoUsageTiers(body)
	}
	if provider != PlatformKimi {
		return nil
	}
	var tiers []CNQuotaTier
	add := func(window string, node gjson.Result) bool {
		limit, validLimit := cnCodingNumber(node.Get("limit"))
		remaining, validRemaining := cnCodingNumber(node.Get("remaining"))
		if !validLimit || !validRemaining || limit <= 0 {
			return false
		}
		used := (limit - remaining) / limit * 100
		if used < 0 {
			used = 0
		}
		tiers = append(tiers, CNQuotaTier{Window: window, UsedPercent: used, ResetAt: cnCodingReset(node.Get("resetTime"))})
		return true
	}
	gjson.GetBytes(body, "limits").ForEach(func(_, item gjson.Result) bool {
		return !add("5h", item.Get("detail"))
	})
	add("weekly", gjson.GetBytes(body, "usage"))
	return tiers
}

// TOKENS_LIMIT takes precedence over CREDIT_LIMIT. Both types classify by unit
// (3=5h, 6=weekly) before any reset-time fallback; weekly may reset first.
func parseZhipuTokenTiers(data gjson.Result) []CNQuotaTier {
	type entry struct {
		unit int64
		tier CNQuotaTier
	}
	var tokens, credits []entry
	data.Get("limits").ForEach(func(_, item gjson.Result) bool {
		kind := strings.ToUpper(strings.TrimSpace(item.Get("type").String()))
		if kind != "TOKENS_LIMIT" && kind != "CREDIT_LIMIT" {
			return true
		}
		percentage, valid := cnCodingNumber(item.Get("percentage"))
		if !valid {
			return true
		}
		e := entry{unit: item.Get("unit").Int(), tier: CNQuotaTier{UsedPercent: percentage, ResetAt: cnCodingReset(item.Get("nextResetTime"))}}
		if kind == "TOKENS_LIMIT" {
			tokens = append(tokens, e)
		} else {
			credits = append(credits, e)
		}
		return true
	})
	entries := tokens
	if len(entries) == 0 {
		entries = credits
	}
	windows := make(map[string]CNQuotaTier, 2)
	var fallback []CNQuotaTier
	for _, e := range entries {
		window := ""
		switch e.unit {
		case 3:
			window = "5h"
		case 6:
			window = "weekly"
		}
		if window == "" {
			fallback = append(fallback, e.tier)
		} else if _, set := windows[window]; !set {
			e.tier.Window = window
			windows[window] = e.tier
		}
		// A duplicate known unit must never be relabeled as the other window.
	}
	sort.SliceStable(fallback, func(i, j int) bool {
		if fallback[i].ResetAt == nil || fallback[j].ResetAt == nil {
			return fallback[i].ResetAt == nil && fallback[j].ResetAt != nil
		}
		return fallback[i].ResetAt.Before(*fallback[j].ResetAt)
	})
	for _, tier := range fallback {
		for _, window := range []string{"5h", "weekly"} {
			if _, set := windows[window]; !set {
				tier.Window = window
				windows[window] = tier
				break
			}
		}
	}
	var tiers []CNQuotaTier
	for _, window := range []string{"5h", "weekly"} {
		if tier, set := windows[window]; set {
			tiers = append(tiers, tier)
		}
	}
	return tiers
}

// parseMiniMaxUsageTiers 解析 MiniMax Token Plan / Coding Plan remains 响应。
//
// 只取 model_name == "general"（编程套餐），跳过 video。字段是剩余百分比，
// 展示已用 = 100 - remaining：
//   - 5h：current_interval_remaining_percent + end_time
//   - 周限额：仅 current_weekly_status == 1 时用 current_weekly_remaining_percent + weekly_end_time
func parseMiniMaxUsageTiers(body []byte) []CNQuotaTier {
	remains := gjson.GetBytes(body, "model_remains")
	if !remains.IsArray() {
		return nil
	}
	var general gjson.Result
	remains.ForEach(func(_, item gjson.Result) bool {
		if strings.EqualFold(strings.TrimSpace(item.Get("model_name").String()), "general") {
			general = item
			return false
		}
		return true
	})
	if !general.Exists() {
		return nil
	}

	var tiers []CNQuotaTier
	if remaining, ok := cnCodingNumber(general.Get("current_interval_remaining_percent")); ok {
		used := 100 - remaining
		if used < 0 {
			used = 0
		}
		tiers = append(tiers, CNQuotaTier{
			Window:      "5h",
			UsedPercent: used,
			ResetAt:     cnCodingReset(general.Get("end_time")),
		})
	}
	if general.Get("current_weekly_status").Int() == 1 {
		if remaining, ok := cnCodingNumber(general.Get("current_weekly_remaining_percent")); ok {
			used := 100 - remaining
			if used < 0 {
				used = 0
			}
			tiers = append(tiers, CNQuotaTier{
				Window:      "weekly",
				UsedPercent: used,
				ResetAt:     cnCodingReset(general.Get("weekly_end_time")),
			})
		}
	}
	return tiers
}

func parseOpenCodeGoUsageTiers(body []byte) []CNQuotaTier {
	usage := gjson.GetBytes(body, "usage")
	if !usage.Exists() {
		return nil
	}
	var tiers []CNQuotaTier
	for _, item := range []struct {
		key    string
		window string
	}{
		{key: "rolling", window: "5h"},
		{key: "weekly", window: "weekly"},
		{key: "monthly", window: "monthly"},
	} {
		node := usage.Get(item.key)
		if !node.Exists() {
			continue
		}
		used, ok := cnCodingNumber(node.Get("percent"))
		if !ok {
			continue
		}
		if used < 0 {
			used = 0
		}
		tiers = append(tiers, CNQuotaTier{
			Window:      item.window,
			UsedPercent: used,
			ResetAt:     cnCodingReset(node.Get("resetsAt")),
		})
	}
	return tiers
}

func applyCNCodingUsage(info *UsageInfo, tiers []CNQuotaTier) {
	for _, tier := range tiers {
		progress := &UsageProgress{Utilization: tier.UsedPercent, ResetsAt: tier.ResetAt}
		switch tier.Window {
		case "5h":
			info.FiveHour = progress
		case "weekly":
			info.SevenDay = progress
		case "monthly":
			info.Monthly = progress
		}
	}
}
