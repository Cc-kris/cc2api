package service

import (
	"math"
	"sort"
	"time"
)

// Scheduling reads only the last successful token snapshot. It never schedules
// a probe or falls back to the account's financial multipliers.
const UpstreamBillingProbeExtraKey = "upstream_billing_probe"

type openAISchedulingProbe struct {
	status          string
	received, until time.Time
	rate            float64
}

func readOpenAISchedulingProbe(account *Account) (openAISchedulingProbe, bool) {
	var p openAISchedulingProbe
	if account == nil || !account.IsOpenAIApiKey() {
		return p, false
	}
	raw, _ := account.Extra[UpstreamBillingProbeExtraKey].(map[string]any)
	p.status, _ = raw["status"].(string)
	// A failed probe is not a successful billing signal; treat it as neutral.
	if p.status != "ok" {
		return p, false
	}
	parse := func(key string) time.Time {
		s, _ := raw[key].(string)
		t, err := time.Parse(time.RFC3339Nano, s)
		if err != nil {
			return time.Time{}
		}
		return t
	}
	p.received = parse("received_at")
	if p.received.IsZero() {
		return p, false
	}
	if _, present := raw["fresh_until"]; present {
		p.until = parse("fresh_until")
	} else if p.status == "ok" {
		// Legacy successful probes used two intervals of freshness. A failed
		// retry's next attempt is not evidence that the old data is fresh.
		interval := parse("next_probe_at").Sub(p.received)
		if interval > 0 && interval <= 24*time.Hour {
			p.until = p.received.Add(2 * interval)
		}
	}
	if !p.until.After(p.received) {
		return p, false
	}
	data, _ := raw["data"].(map[string]any)
	// The scheduler projection omits billing_scope after filtering.
	if scope, exists := data["billing_scope"]; exists && scope != "token" {
		return p, false
	}
	var ok bool
	p.rate, ok = resolveAccountExtraNumber(data, "effective_rate_multiplier")
	return p, ok
}

// OpenAISchedulingProbeProjection rebuilds the whitelist from validated scalars,
// never copying untrusted status, timestamp strings, diagnostics or billing data.
func OpenAISchedulingProbeProjection(account *Account) map[string]any {
	p, ok := readOpenAISchedulingProbe(account)
	if !ok {
		return nil
	}
	return map[string]any{
		"status":      p.status,
		"received_at": p.received.UTC().Format(time.RFC3339Nano),
		"fresh_until": p.until.UTC().Format(time.RFC3339Nano),
		"data":        map[string]any{"effective_rate_multiplier": p.rate},
	}
}

func openAIFreshUpstreamBillingRate(account *Account, now time.Time) (float64, bool) {
	p, ok := readOpenAISchedulingProbe(account)
	if !ok || now.Before(p.received) || now.After(p.until) {
		return 0, false
	}
	return p.rate, true
}

func openAISchedulingRate(account *Account, now time.Time, oauthRate *float64) (float64, bool) {
	if account == nil || (!account.IsOpenAIApiKey() && !account.IsOpenAIOAuthLike()) {
		return 0, false
	}
	if account.IsOpenAIOAuthLike() {
		if rate := oauthRate; rate != nil && validOAuthSchedulingRateMultiplier(*rate) {
			return *rate, true
		}
	} else if rate, ok := openAIFreshUpstreamBillingRate(account, now); ok {
		return rate, true
	}
	rate := account.BillingRateMultiplier()
	return rate, !math.IsNaN(rate) && !math.IsInf(rate, 0)
}

// Reorder only the positions occupied by comparable accounts. Missing signals
// keep their exact priority/load/LRU positions, including between known rates.
func preferLowOpenAIRates(accounts []*Account, controls OpenAISchedulerSettings, compact bool) {
	if !controls.LowUpstreamRatePriorityEnabled || len(accounts) < 2 {
		return
	}
	type sample struct {
		account *Account
		rate    float64
	}
	var pools [3][]sample
	now := time.Now()
	var positions [3][]int
	for i, a := range accounts {
		rate, ok := openAISchedulingRate(a, now, controls.OAuthSchedulingRateMultiplier)
		if !ok {
			continue
		}
		tier := 0
		if compact {
			tier = openAICompactSupportTier(a)
		}
		positions[tier] = append(positions[tier], i)
		pools[tier] = append(pools[tier], sample{a, rate})
	}
	for tier, pool := range pools {
		if len(pool) < 2 {
			continue
		}
		sort.SliceStable(pool, func(i, j int) bool { return pool[i].rate < pool[j].rate })
		for i, s := range pool {
			accounts[positions[tier][i]] = s.account
		}
	}
}

// Signed adjustments are centered at zero: no signal is an exact no-op, not
// an invented rate. Coverage attenuates sparse signals; log-median centering
// and the bounded transform prevent one extreme value dominating the pool.
func openAIUpstreamCostAdjustments(candidates []openAIAccountCandidateScore, now time.Time, oauthRate *float64) map[int64]float64 {
	rates := make(map[int64]float64, len(candidates))
	logs := make([]float64, 0, len(candidates))
	var first float64
	distinct := false
	for _, c := range candidates {
		rate, ok := openAISchedulingRate(c.account, now, oauthRate)
		if !ok {
			continue
		}
		if len(rates) == 0 {
			first = rate
		}
		distinct = distinct || first != rate
		rates[c.account.ID] = rate
		if rate > 0 {
			logs = append(logs, math.Log(rate))
		}
	}
	if !distinct || len(rates) < 2 {
		return nil
	}
	sort.Float64s(logs)
	median := (logs[(len(logs)-1)/2] + logs[len(logs)/2]) / 2
	coverage := float64(len(rates)) / float64(len(candidates))
	for id, rate := range rates {
		if rate == 0 {
			// Zero is the cheapest explicit signal; avoid math.Log(0) == -Inf.
			rates[id] = 0.5 * coverage
			continue
		}
		// tanh form of 1/(1+rate/center)-0.5 for positive rates.
		rates[id] = 0.5 * coverage * math.Tanh((median-math.Log(rate))/2)
	}
	return rates
}
