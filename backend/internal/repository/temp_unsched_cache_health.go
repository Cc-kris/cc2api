package repository

import (
	"context"
	"fmt"

	"github.com/redis/go-redis/v9"
)

const openAIAPIKeyHealthFailurePrefix = "openai_apikey_health:"

// openAIAPIKeyHealthFailureScript keeps one sorted set per account. Each call trims
// entries older than the window, records the new failure, and deletes the window
// once the threshold is reached so a trip does not re-fire from stale entries.
var openAIAPIKeyHealthFailureScript = redis.NewScript(`
	local key = KEYS[1]
	local sequence_key = KEYS[2]
	local now = redis.call('TIME')
	local now_ms = (tonumber(now[1]) * 1000) + math.floor(tonumber(now[2]) / 1000)
	local window_ms = tonumber(ARGV[1]) * 60 * 1000
	local threshold = tonumber(ARGV[2])
	local sequence = redis.call('INCR', sequence_key)

	redis.call('ZREMRANGEBYSCORE', key, '-inf', now_ms - window_ms)
	redis.call('ZADD', key, now_ms, tostring(now_ms) .. ':' .. tostring(sequence))
	local count = redis.call('ZCARD', key)
	local ttl = math.max(60, (tonumber(ARGV[1]) + 1) * 60)
	redis.call('EXPIRE', key, ttl)
	redis.call('EXPIRE', sequence_key, ttl)
	if count >= threshold then
		redis.call('DEL', key, sequence_key)
		return {count, 1}
	end
	return {count, 0}
`)

func (c *tempUnschedCache) openAIAPIKeyHealthKeys(accountID int64) []string {
	// Both keys share the {accountID} hash tag so they stay in one Redis Cluster slot.
	window := fmt.Sprintf("%s{%d}:failures", openAIAPIKeyHealthFailurePrefix, accountID)
	return []string{window, window + ":sequence"}
}

// RecordOpenAIAPIKeyHealthFailure records one failure in the rolling window.
func (c *tempUnschedCache) RecordOpenAIAPIKeyHealthFailure(ctx context.Context, accountID int64, windowMinutes, threshold int) (int64, bool, error) {
	if windowMinutes < 1 {
		windowMinutes = 1
	}
	if threshold < 1 {
		threshold = 1
	}
	result, err := openAIAPIKeyHealthFailureScript.Run(ctx, c.rdb, c.openAIAPIKeyHealthKeys(accountID), windowMinutes, threshold).Slice()
	if err != nil {
		return 0, false, fmt.Errorf("record OpenAI API key health failure: %w", err)
	}
	if len(result) != 2 {
		return 0, false, fmt.Errorf("record OpenAI API key health failure: unexpected result length %d", len(result))
	}
	count, countOK := result[0].(int64)
	tripped, trippedOK := result[1].(int64)
	if !countOK || !trippedOK {
		return 0, false, fmt.Errorf("record OpenAI API key health failure: unexpected result types %T/%T", result[0], result[1])
	}
	return count, tripped == 1, nil
}

// ResetOpenAIAPIKeyHealthFailures clears the rolling failure window for an account.
// Both keys are deleted so a subsequent failure sequence starts counting from zero.
func (c *tempUnschedCache) ResetOpenAIAPIKeyHealthFailures(ctx context.Context, accountID int64) error {
	return c.rdb.Del(ctx, c.openAIAPIKeyHealthKeys(accountID)...).Err()
}
