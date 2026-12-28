package service

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"time"
)

const (
	OllamaCloudUsageStatusOK           = "ok"
	OllamaCloudUsageStatusUnauthorized = "unauthorized"
	OllamaCloudUsageStatusFailed       = "failed"

	// OllamaCloudUsageMinFetchInterval is the hard floor between two successful
	// fetches of the same group. Activity may bring a refresh forward to this
	// bound but never past it. Exported so the due filter can apply the same
	// floor (V09-T33a, AC215).
	OllamaCloudUsageMinFetchInterval = ollamaCloudUsageMinIntervalMinutes * time.Minute

	ollamaCloudUsageSettingsURL            = "https://ollama.com/settings"
	ollamaCloudUsageDefaultIntervalMinutes = 60
	ollamaCloudUsageMinIntervalMinutes     = 15
	ollamaCloudUsageMaxIntervalMinutes     = 24 * 60
	ollamaCloudUsageDefaultDebounceMinutes = 1
	ollamaCloudUsageMinDebounceMinutes     = 1
	ollamaCloudUsageMaxDebounceMinutes     = 60
)

// errOllamaCloudUsageUnauthorizedHTML marks a settings page that is a sign-in
// page rather than a usage page. The parser returns it so callers can record an
// unauthorized snapshot instead of treating the body as usage data.
var errOllamaCloudUsageUnauthorizedHTML = errors.New("settings HTML is a sign-in page")

// OllamaCloudUsageWindow is a narrow, sanitized view of one official usage window.
type OllamaCloudUsageWindow struct {
	UsedPercent float64    `json:"used_percent"`
	ResetAt     *time.Time `json:"reset_at,omitempty"`
	ResetText   string     `json:"reset_text,omitempty"`
}

// OllamaCloudUsageModelWindow identifies the official window for a model count.
type OllamaCloudUsageModelWindow string

const (
	OllamaCloudUsageModelWindowFiveHour OllamaCloudUsageModelWindow = "five_hour"
	OllamaCloudUsageModelWindowSevenDay OllamaCloudUsageModelWindow = "seven_day"
)

// OllamaCloudUsageModel is the window-scoped model/request pair exposed by Ollama's usage DOM.
type OllamaCloudUsageModel struct {
	Model    string                      `json:"model"`
	Window   OllamaCloudUsageModelWindow `json:"window"`
	Requests int64                       `json:"requests"`
}

// OllamaCloudUsageData intentionally excludes raw HTML and browser-session data.
type OllamaCloudUsageData struct {
	Plan     string                  `json:"plan,omitempty"`
	FiveHour *OllamaCloudUsageWindow `json:"five_hour,omitempty"`
	SevenDay *OllamaCloudUsageWindow `json:"seven_day,omitempty"`
	Balance  string                  `json:"balance,omitempty"`
	Models   []OllamaCloudUsageModel `json:"models,omitempty"`
}

// isOllamaCloudUsagePlatform limits the usage window to the platforms the card
// names: Ollama, OpenAI, Anthropic, and compatible CN platforms.
func isOllamaCloudUsagePlatform(platform string) bool {
	switch platform {
	case PlatformOllama, PlatformOpenAI, PlatformAnthropic, PlatformKimi, PlatformZhipu, PlatformDeepSeek, PlatformMiniMax:
		return true
	default:
		return false
	}
}

// IsOllamaCloudUsageAccount reports whether an account is eligible for the
// official Ollama Cloud usage window: an API key account on a supported
// platform whose base URL is exactly the official host. OAuth accounts and
// look-alike hosts are rejected so CN probing never follows them (AC215).
func IsOllamaCloudUsageAccount(account *Account) bool {
	if account == nil || account.Type != AccountTypeAPIKey || !isOllamaCloudUsagePlatform(account.Platform) {
		return false
	}
	baseURL, _ := account.Credentials["base_url"].(string)
	return isOllamaCloudBaseURL(baseURL)
}

// isOllamaCloudBaseURL accepts only https://ollama.com and https://www.ollama.com
// with an empty path or /v1 and port 443. It rejects userinfo, query, fragment,
// non-standard ports and look-alike hosts.
func isOllamaCloudBaseURL(raw string) bool {
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.ContainsAny(raw, "?#") {
		return false
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Opaque != "" || !strings.EqualFold(parsed.Scheme, "https") || parsed.User != nil || parsed.ForceQuery || parsed.RawQuery != "" || parsed.Fragment != "" || parsed.RawFragment != "" {
		return false
	}
	hostname := strings.ToLower(parsed.Hostname())
	if hostname != "ollama.com" && hostname != "www.ollama.com" {
		return false
	}
	authority := strings.ToLower(parsed.Host)
	if authority != hostname && authority != hostname+":443" {
		return false
	}
	if parsed.RawPath != "" {
		return false
	}
	return parsed.Path == "" || parsed.Path == "/v1"
}

// isExactOllamaCloudSettingsURL is the fixed fetch target. It is stricter than
// the base URL check because the usage page lives only at ollama.com/settings.
func isExactOllamaCloudSettingsURL(parsed *url.URL) bool {
	return parsed != nil && parsed.Scheme == "https" && parsed.Host == "ollama.com" && parsed.Path == "/settings" &&
		parsed.User == nil && parsed.RawQuery == "" && parsed.Fragment == "" && parsed.RawPath == ""
}

// OllamaCloudUsageFetcher pulls the official settings page. Tests inject a fake
// implementation so no test reaches the network.
type OllamaCloudUsageFetcher interface {
	FetchUsage(ctx context.Context, account *Account) (*OllamaCloudUsageData, error)
}

// GetOfficialUsage tries the official settings page for an eligible account and
// falls back to the local five-hour estimate when the official read is missing
// or fails. The fallback is tagged Source "estimate" so it is never presented
// as official data (V09-T33a, AC60). Accounts that are not official Ollama
// Cloud API keys go straight to the estimate without calling the fetcher.
func (s *OllamaUsageService) GetOfficialUsage(ctx context.Context, account *Account, fetcher OllamaCloudUsageFetcher, now time.Time) (*UsageInfo, error) {
	if s == nil || account == nil || account.ID <= 0 {
		return nil, errors.New("ollama usage service is unavailable")
	}
	if now.IsZero() {
		now = time.Now()
	}
	if fetcher != nil && IsOllamaCloudUsageAccount(account) {
		if data, err := fetcher.FetchUsage(ctx, account); err == nil && ollamaCloudUsageDataPresent(data) {
			return usageInfoFromOllamaCloudData(data, now), nil
		}
	}
	return s.localEstimate(ctx, account.ID, now)
}

// localEstimate reads the five-hour usage_log window. It is the AC60 fallback
// and never claims to be official data.
func (s *OllamaUsageService) localEstimate(ctx context.Context, accountID int64, now time.Time) (*UsageInfo, error) {
	info, err := s.GetUsage(ctx, accountID, now)
	if err != nil {
		return nil, err
	}
	info.Source = "estimate"
	return info, nil
}

// ollamaCloudUsageDataPresent reports whether the official parse produced any
// window the UI can show. A parse that yields nothing is treated as missing so
// the caller falls back to the local estimate.
func ollamaCloudUsageDataPresent(data *OllamaCloudUsageData) bool {
	return data != nil && (data.FiveHour != nil || data.SevenDay != nil)
}

// usageInfoFromOllamaCloudData converts an official parse into the shared usage
// DTO. Source stays "official" so the UI can distinguish it from the estimate.
func usageInfoFromOllamaCloudData(data *OllamaCloudUsageData, now time.Time) *UsageInfo {
	info := &UsageInfo{Source: "official", UpdatedAt: &now}
	if data.FiveHour != nil {
		info.FiveHour = usageProgressFromOllamaWindow(data.FiveHour, now)
	}
	if data.SevenDay != nil {
		info.SevenDay = usageProgressFromOllamaWindow(data.SevenDay, now)
	}
	return info
}

func usageProgressFromOllamaWindow(window *OllamaCloudUsageWindow, now time.Time) *UsageProgress {
	progress := &UsageProgress{Utilization: window.UsedPercent, ResetsAt: window.ResetAt}
	if window.ResetAt != nil {
		remaining := int(window.ResetAt.Sub(now).Seconds())
		if remaining < 0 {
			remaining = 0
		}
		progress.RemainingSeconds = remaining
	}
	return progress
}
