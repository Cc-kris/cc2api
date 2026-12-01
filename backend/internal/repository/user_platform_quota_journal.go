package repository

import (
	"context"
	"fmt"
	"log"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/domain"
	"github.com/Wei-Shaw/sub2api/internal/pkg/timezone"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

var seedQuotaProjection = redis.NewScript(`
local schema = redis.call('HGET', KEYS[1], 'schema_version')
local id = redis.call('HGET', KEYS[1], 'quota_row_id')
if schema == ARGV[2] and id and id ~= '0' then return 0 end
if ARGV[3] ~= '0' and redis.call('HEXISTS', KEYS[2], ARGV[3]) == 1 then return 0 end
redis.call('HSET', KEYS[1], unpack(ARGV, 4))
redis.call('EXPIRE', KEYS[1], ARGV[1])
return 1
`)

const (
	quotaJournalKey        = "billing:upq:journal:v1"
	quotaJournalPendingKey = quotaJournalKey + ":pending"
)

// Validate all Redis fields before the first write. Redis scripts are atomic
// with respect to other clients, but Redis does not roll back Lua command errors.
// Keep pending accounting separate from the expiring enforcement hash.
var captureQuotaScript = redis.NewScript(`
if redis.call('EXISTS', KEYS[3]) == 1 then return 1 end
local pendingType = redis.call('TYPE', KEYS[4]).ok
local journalType = redis.call('TYPE', KEYS[2]).ok
if (pendingType ~= 'none' and pendingType ~= 'hash') or (journalType ~= 'none' and journalType ~= 'stream') then
    return -1
end
local function append(row)
    local id = redis.call('XADD', KEYS[2], '*', 'row', row, 'cost', ARGV[2], 'at', ARGV[7])
    redis.call('SET', KEYS[3], '1', 'EX', 900)
    redis.call('HSET', KEYS[4], row, id)
    return 1
end
local function no_projection()
    if ARGV[8] == '0' then return 0 end
    return append(ARGV[8])
end
if redis.call('TYPE', KEYS[1]).ok ~= 'hash' then return no_projection() end
local values = redis.call('HMGET', KEYS[1], 'schema_version', 'quota_row_id',
    'daily_limit', 'weekly_limit', 'monthly_limit', 'daily_usage', 'weekly_usage',
    'monthly_usage', 'daily_window_start', 'weekly_window_start', 'monthly_window_start')
if values[1] ~= ARGV[1] then return no_projection() end
if ARGV[8] ~= '0' and values[2] ~= ARGV[8] then return no_projection() end
if values[3] == '' and values[4] == '' and values[5] == '' then return 2 end
if not values[2] or not string.match(values[2], '^[1-9]%d*$') then return no_projection() end
local function finite(v) return v and v == v and v > -math.huge and v < math.huge end
local has_limit = false
for i = 3, 5 do
    if not values[i] then return no_projection() end
    if values[i] ~= '' then
        if not finite(tonumber(values[i])) then return no_projection() end
        has_limit = true
    end
end
if not has_limit then return no_projection() end
local at = tonumber(ARGV[3])
local cost = tonumber(ARGV[2])
local day, week = tonumber(ARGV[4]), tonumber(ARGV[5])
local starts = {day, week, at}
local usage = {}
for i = 1, 3 do
    local current = tonumber(values[i+5])
    if not finite(current) or current < 0 or not finite(current + cost) then return no_projection() end
    local raw = values[i+8]
    local prior = tonumber(raw)
    if not raw or (raw ~= '' and not finite(prior)) then return no_projection() end
    local valid = prior and (i < 3 and prior >= starts[i] or i == 3 and at - prior < 2592000)
    if valid then
        usage[i] = current + cost
        starts[i] = prior
    else
        usage[i] = cost
    end
end
-- The marker makes an internal redis.Client retry of this invocation idempotent.
-- XADD is first: rejection (for example a wrong key type) cannot update projection.
append(values[2])
redis.call('HSET', KEYS[1], 'daily_usage', string.format('%.17g', usage[1]),
    'weekly_usage', string.format('%.17g', usage[2]), 'monthly_usage', string.format('%.17g', usage[3]),
    'daily_window_start', starts[1], 'weekly_window_start', starts[2], 'monthly_window_start', starts[3])
redis.call('EXPIRE', KEYS[1], ARGV[6])
return 1
`)

func (c *billingCache) CaptureQuotaUsage(ctx context.Context, userID int64, platform string, cost float64, at time.Time, ttl time.Duration) (bool, error) {
	return c.CaptureQuotaUsageForRow(ctx, userID, platform, cost, at, ttl, 0)
}

// CaptureQuotaUsageForRow uses a freshly read DB identity if the projection
// disappeared or became invalid. Pending usage never depends on cache TTL.
func (c *billingCache) CaptureQuotaUsageForRow(ctx context.Context, userID int64, platform string, cost float64, at time.Time, ttl time.Duration, rowID int64) (bool, error) {
	if !domain.IsQuotaPlatform(platform) || cost <= 0 || math.IsInf(cost, 0) || math.IsNaN(cost) {
		return false, nil
	}
	if ttl < time.Second {
		ttl = 24 * time.Hour
	}
	keys := []string{userPlatformQuotaCacheKey(userID, platform), quotaJournalKey, quotaJournalKey + ":capture:" + uuid.NewString(), quotaJournalPendingKey}
	captured, err := captureQuotaScript.Run(ctx, c.rdb, keys, service.UserPlatformQuotaCacheSchemaV1,
		strconv.FormatFloat(cost, 'g', -1, 64), at.Unix(), timezone.StartOfDay(at).Unix(), timezone.StartOfWeek(at).Unix(),
		int64(ttl/time.Second), at.UnixMicro(), rowID).Int()
	if captured == -1 && err == nil {
		log.Printf("ALERT: invalid Redis quota journal key type; using direct persistence")
	}
	return captured == 1 || captured == 2, err
}

func (c *billingCache) ReadQuotaUsage(ctx context.Context, size int) ([]service.QuotaUsageEvent, error) {
	messages, err := c.rdb.XRangeN(ctx, quotaJournalKey, "-", "+", int64(size)).Result()
	if err != nil && err != redis.Nil {
		return nil, err
	}
	events := make([]service.QuotaUsageEvent, 0, len(messages))
	for _, msg := range messages {
		ms, seq, err := splitQuotaJournalID(msg.ID)
		if err != nil {
			return nil, err
		}
		event := service.QuotaUsageEvent{ID: msg.ID, MS: ms, Seq: seq}
		rowID, rowErr := strconv.ParseInt(fmt.Sprint(msg.Values["row"]), 10, 64)
		cost, costErr := strconv.ParseFloat(fmt.Sprint(msg.Values["cost"]), 64)
		at, atErr := strconv.ParseInt(fmt.Sprint(msg.Values["at"]), 10, 64)
		if rowErr == nil && rowID > 0 {
			event.RowID = rowID // still needed to remove this pending marker after commit
		}
		if rowErr != nil || rowID <= 0 || costErr != nil || cost <= 0 || math.IsInf(cost, 0) || math.IsNaN(cost) || atErr != nil || at <= 0 || at > 253402300799000000 {
			// Advance past this entry, never turn corruption into zero usage or
			// block persistence for every valid entry behind it.
			event.Invalid = true
			log.Printf("ALERT: invalid quota journal entry id=%s; not applying usage", msg.ID)
		} else {
			event.RowID, event.Cost, event.At = rowID, cost, time.UnixMicro(at).UTC()
		}
		events = append(events, event)
	}
	return events, nil
}

func splitQuotaJournalID(id string) (int64, int64, error) {
	left, right, ok := strings.Cut(id, "-")
	ms, errMS := strconv.ParseInt(left, 10, 64)
	seq, errSeq := strconv.ParseInt(right, 10, 64)
	if !ok || errMS != nil || errSeq != nil || ms < 0 || seq < 0 || ms == 0 && seq == 0 {
		return 0, 0, fmt.Errorf("malformed quota journal id %q", id)
	}
	return ms, seq, nil
}

var ackQuotaJournal = redis.NewScript(`
-- XDEL is idempotent, and HDEL only clears the exact version read and committed.
for i = 1, #ARGV, 2 do
    if ARGV[i+1] ~= '0' and redis.call('HGET', KEYS[2], ARGV[i+1]) == ARGV[i] then
        redis.call('HDEL', KEYS[2], ARGV[i+1])
    end
    redis.call('XDEL', KEYS[1], ARGV[i])
end
return 1
`)

func (c *billingCache) AckQuotaUsage(ctx context.Context, events []service.QuotaUsageEvent) error {
	if len(events) == 0 {
		return nil
	}
	args := make([]any, 0, 2*len(events))
	for _, event := range events {
		args = append(args, event.ID, event.RowID)
	}
	return ackQuotaJournal.Run(ctx, c.rdb, []string{quotaJournalKey, quotaJournalPendingKey}, args...).Err()
}
