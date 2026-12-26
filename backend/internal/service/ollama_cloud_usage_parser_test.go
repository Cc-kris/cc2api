package service

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// ollamaUsageFixture is the synthetic settings page captured for the parser.
// It is a local file, never fetched.
func ollamaUsageFixture(t *testing.T) []byte {
	t.Helper()
	body, err := os.ReadFile("testdata/ollama_settings_usage.html")
	require.NoError(t, err)
	return body
}

func TestParseOllamaCloudUsageHTMLFixture(t *testing.T) {
	data, err := parseOllamaCloudUsageHTML(ollamaUsageFixture(t))
	require.NoError(t, err)
	require.Equal(t, "max", data.Plan)
	require.NotNil(t, data.FiveHour)
	require.Equal(t, 5.6, data.FiveHour.UsedPercent)
	require.NotNil(t, data.FiveHour.ResetAt)
	require.Equal(t, time.Date(2026, time.July, 23, 3, 0, 0, 0, time.UTC), *data.FiveHour.ResetAt)
	require.NotNil(t, data.SevenDay)
	require.Equal(t, 14.2, data.SevenDay.UsedPercent)
	require.NotNil(t, data.SevenDay.ResetAt)
	require.Equal(t, time.Date(2026, time.July, 29, 0, 0, 0, 0, time.UTC), *data.SevenDay.ResetAt)
	require.Equal(t, "$0", data.Balance)
	require.Equal(t, []OllamaCloudUsageModel{
		{Model: "gpt-oss:120b-cloud", Window: OllamaCloudUsageModelWindowFiveHour, Requests: 2},
		{Model: "qwen3-coder:480b-cloud", Window: OllamaCloudUsageModelWindowFiveHour, Requests: 3},
		{Model: "gpt-oss:120b-cloud", Window: OllamaCloudUsageModelWindowSevenDay, Requests: 12},
		{Model: "qwen3-coder:480b-cloud", Window: OllamaCloudUsageModelWindowSevenDay, Requests: 13},
	}, data.Models)

	_, err = parseOllamaCloudUsageHTML([]byte(`<html><body><main>Sign in to Ollama</main></body></html>`))
	require.ErrorIs(t, err, errOllamaCloudUsageUnauthorizedHTML)
	_, err = parseOllamaCloudUsageHTML([]byte(`<html><body><p>5 hour usage 42% used</p><form>Sign in to Ollama</form></body></html>`))
	require.ErrorIs(t, err, errOllamaCloudUsageUnauthorizedHTML)
	_, err = parseOllamaCloudUsageHTML([]byte(`<html><body><main>unrelated settings</main></body></html>`))
	require.Error(t, err)
}

func TestParseOllamaCloudUsageHTMLMissingOptionalFieldsAndCSSWidthFallback(t *testing.T) {
	data, err := parseOllamaCloudUsageHTML([]byte(`
		<section>
			<p>5 hour usage</p>
			<div data-usage-track>
				<div data-usage-segment style="width: 23.5%"><span data-model="model-a" data-requests="1,234"></span></div>
				<div data-usage-segment data-model="model-a" data-requests="9,999" style="width: 0%"></div>
			</div>
		</section>`))
	require.NoError(t, err)
	require.Equal(t, 23.5, data.FiveHour.UsedPercent)
	require.Nil(t, data.FiveHour.ResetAt)
	require.Empty(t, data.Plan)
	require.Nil(t, data.SevenDay)
	require.Empty(t, data.Balance)
	require.Equal(t, []OllamaCloudUsageModel{{
		Model: "model-a", Window: OllamaCloudUsageModelWindowFiveHour, Requests: 1234,
	}}, data.Models)
}

func TestParseOllamaCloudUsageHTMLResetElementVariants(t *testing.T) {
	const want = "2026-07-23T03:00:00Z"
	for name, element := range map[string]string{
		"time datetime":  `<time datetime="` + want + `">2 hours.</time>`,
		"custom element": `<local-time data-time="` + want + `">2 hours.</local-time>`,
		"class token":    `<span class="text-xs local-time tabular-nums" data-time="` + want + `">2 hours.</span>`,
	} {
		t.Run(name, func(t *testing.T) {
			data, err := parseOllamaCloudUsageHTML([]byte(
				`<div><div><span>Session usage</span><span>1% used</span></div><div>Resets in ` + element + `</div></div>`,
			))
			require.NoError(t, err)
			require.NotNil(t, data.FiveHour)
			require.NotNil(t, data.FiveHour.ResetAt)
			require.Equal(t, want, data.FiveHour.ResetAt.Format(time.RFC3339))
		})
	}
}

func TestParseOllamaCloudUsageHTMLPlanAndBalanceFallbacks(t *testing.T) {
	data, err := parseOllamaCloudUsageHTML([]byte(`
		<section>
			<h2><span>Cloud usage</span><span>max</span></h2>
			<div><span>Plan</span><span>Pro</span></div>
			<p>Credits currently available: USD $9.50</p>
		</section>`))
	require.NoError(t, err)
	require.Equal(t, "max", data.Plan)
	require.Equal(t, "USD$9.50", data.Balance)

	data, err = parseOllamaCloudUsageHTML([]byte(`<div><span>Subscription</span><span>Pro</span></div>`))
	require.NoError(t, err)
	require.Equal(t, "Pro", data.Plan)
}

// TestIsOllamaCloudUsageAccountStrictOfficialHost covers AC215's host and type
// gate: only the exact official host on the five supported platforms qualifies,
// and look-alike hosts, extra path, query, fragment and userinfo do not.
func TestIsOllamaCloudUsageAccountStrictOfficialHost(t *testing.T) {
	tests := []struct {
		baseURL  string
		platform string
		want     bool
	}{
		{"https://ollama.com", PlatformOpenAI, true},
		{"HTTPS://OLLAMA.COM", PlatformAnthropic, true},
		{"https://www.OLLAMA.com:443/v1", PlatformOpenAI, true},
		// 官方 ollama.com key 挂在国产 OpenAI 兼容平台下同样进用量窗口。
		{"https://ollama.com", PlatformKimi, true},
		{"https://www.ollama.com/v1", PlatformZhipu, true},
		{"https://ollama.com:443", PlatformDeepSeek, true},
		// 用量窗口不随 base_url 放开到其余平台。
		{"https://ollama.com", PlatformGemini, false},
		{"https://ollama.com", PlatformGrok, false},
		{"https://ollama.com", PlatformAntigravity, false},
		{"https://ollama.com/", PlatformAnthropic, false},
		{"https://ollama.com/v1/", PlatformOpenAI, false},
		{"http://ollama.com", PlatformOpenAI, false},
		{"https://ollama.com.evil.test", PlatformOpenAI, false},
		{"https://ollama.com:444", PlatformOpenAI, false},
		{"https://user@ollama.com", PlatformOpenAI, false},
		{"https://ollama.com/v2", PlatformOpenAI, false},
		{"https://ollama.com?next=https://evil.test", PlatformOpenAI, false},
		{"https://ollama.com#usage", PlatformOpenAI, false},
	}
	for _, test := range tests {
		t.Run(test.baseURL+test.platform, func(t *testing.T) {
			account := &Account{ID: 1, Type: AccountTypeAPIKey, Platform: test.platform, Credentials: map[string]any{"base_url": test.baseURL}}
			require.Equal(t, test.want, IsOllamaCloudUsageAccount(account))
		})
	}
}

// OAuth accounts never enter the usage window, even on an official host.
func TestIsOllamaCloudUsageAccountRejectsOAuthType(t *testing.T) {
	for _, platform := range []string{PlatformOpenAI, PlatformAnthropic, PlatformKimi, PlatformZhipu, PlatformDeepSeek} {
		account := &Account{ID: 1, Type: AccountTypeOAuth, Platform: platform, Credentials: map[string]any{"base_url": "https://ollama.com"}}
		require.False(t, IsOllamaCloudUsageAccount(account), platform)
	}
}

// failingOllamaFetcher stands in for the official host. It records whether it
// was called so the fallback test can prove no request leaves the process.
type failingOllamaFetcher struct {
	called int
	err    error
	data   *OllamaCloudUsageData
}

func (f *failingOllamaFetcher) FetchUsage(context.Context, *Account) (*OllamaCloudUsageData, error) {
	f.called++
	return f.data, f.err
}

// TestOllamaCloudUsageFallback covers AC60: when the official read fails the
// service returns the local usage_log estimate and labels it as an estimate.
func TestOllamaCloudUsageFallback(t *testing.T) {
	fetcher := &failingOllamaFetcher{err: errors.New("upstream unavailable")}
	account := &Account{ID: 7, Type: AccountTypeAPIKey, Platform: PlatformKimi, Credentials: map[string]any{"base_url": "https://ollama.com"}}

	usage, err := NewOllamaUsageService(ollamaUsageRepoStub{}).GetOfficialUsage(context.Background(), account, fetcher, time.Unix(1, 0))
	require.NoError(t, err)
	require.Equal(t, 1, fetcher.called)
	require.Equal(t, "estimate", usage.Source)
	require.EqualValues(t, 3, usage.FiveHour.WindowStats.Requests)
	require.EqualValues(t, 120, usage.FiveHour.WindowStats.Tokens)
}

// An official read that succeeds is returned as official data and the local
// estimate is not consulted.
func TestOllamaCloudUsageOfficialReadSkipsEstimate(t *testing.T) {
	reset := time.Date(2026, time.July, 23, 3, 0, 0, 0, time.UTC)
	fetcher := &failingOllamaFetcher{data: &OllamaCloudUsageData{
		FiveHour: &OllamaCloudUsageWindow{UsedPercent: 5.6, ResetAt: &reset},
		SevenDay: &OllamaCloudUsageWindow{UsedPercent: 14.2},
	}}
	account := &Account{ID: 7, Type: AccountTypeAPIKey, Platform: PlatformOpenAI, Credentials: map[string]any{"base_url": "https://ollama.com"}}

	usage, err := NewOllamaUsageService(ollamaUsageRepoStub{}).GetOfficialUsage(context.Background(), account, fetcher, time.Unix(1, 0))
	require.NoError(t, err)
	require.Equal(t, "official", usage.Source)
	require.Equal(t, 5.6, usage.FiveHour.Utilization)
	require.Equal(t, 14.2, usage.SevenDay.Utilization)
	require.Equal(t, reset, *usage.FiveHour.ResetsAt)
}

// An account that is not an official Ollama Cloud API key never reaches the
// fetcher and goes straight to the local estimate.
func TestOllamaCloudUsageFallbackSkipsFetcherForNonOfficialAccount(t *testing.T) {
	fetcher := &failingOllamaFetcher{err: errors.New("should not be called")}
	account := &Account{ID: 7, Type: AccountTypeOAuth, Platform: PlatformOpenAI, Credentials: map[string]any{"base_url": "https://ollama.com"}}

	usage, err := NewOllamaUsageService(ollamaUsageRepoStub{}).GetOfficialUsage(context.Background(), account, fetcher, time.Unix(1, 0))
	require.NoError(t, err)
	require.Zero(t, fetcher.called)
	require.Equal(t, "estimate", usage.Source)
}
