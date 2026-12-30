package repository

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

type cyberFailOnNthPipelineHook struct {
	mu           sync.Mutex
	failOnBatch  int
	pipelineSeen int
	err          error
}

func (h *cyberFailOnNthPipelineHook) DialHook(next redis.DialHook) redis.DialHook { return next }

func (h *cyberFailOnNthPipelineHook) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return next
}

func (h *cyberFailOnNthPipelineHook) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(ctx context.Context, cmds []redis.Cmder) error {
		hasSet := false
		for _, cmd := range cmds {
			if cmd.Name() == "set" {
				hasSet = true
				break
			}
		}
		if hasSet {
			h.mu.Lock()
			h.pipelineSeen++
			shouldFail := h.pipelineSeen == h.failOnBatch
			h.mu.Unlock()
			if shouldFail {
				return h.err
			}
		}
		return next(ctx, cmds)
	}
}

func TestV13R33_GatewayCacheCyber_Bounded128BatchesAndCallerOrderMGet(t *testing.T) {
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	hook := &cyberRedisCommandHook{}
	client.AddHook(hook)
	store, ok := NewGatewayCache(client, nil).(service.CyberSessionBlockStore)
	require.True(t, ok)

	ctx := context.Background()
	total := cyberSessionRedisCommandMaxKeys*2 + 19
	keys := make([]string, total)
	for i := range keys {
		keys[i] = "v13-block-" + strconv.Itoa(i)
	}
	require.NoError(t, store.SetCyberSessionBlocked(ctx, service.CyberSessionBlock{
		APIKeyID:          99,
		ScopeKey:          "scope-v13-order",
		Keys:              keys,
		TranscriptLengths: []int{3, 7},
	}, time.Minute))
	// Exact blocks are batched at 128 max; coarse scope + lengths run in a final batch.
	require.Equal(t, []int{cyberSessionRedisCommandMaxKeys, cyberSessionRedisCommandMaxKeys, 19, 1}, hook.setBatchSizes)

	// Place two blocked keys inside batch 2 and one inside batch 3; MGet must
	// return the earliest key in caller order and stop without querying batch 3.
	lookup := make([]string, total)
	for i := range lookup {
		lookup[i] = "missing-" + strconv.Itoa(i)
	}
	firstHitIdx := cyberSessionRedisCommandMaxKeys + 5
	laterSameBatchIdx := cyberSessionRedisCommandMaxKeys + 20
	thirdBatchIdx := cyberSessionRedisCommandMaxKeys*2 + 2
	lookup[firstHitIdx] = keys[firstHitIdx]
	lookup[laterSameBatchIdx] = keys[laterSameBatchIdx]
	lookup[thirdBatchIdx] = keys[thirdBatchIdx]

	matched, err := store.FindCyberSessionBlocked(ctx, lookup)
	require.NoError(t, err)
	require.Equal(t, keys[firstHitIdx], matched, "earliest blocked key in caller order must win")
	require.Equal(t, []int{cyberSessionRedisCommandMaxKeys, cyberSessionRedisCommandMaxKeys}, hook.mgetKeyCounts,
		"lookup must short-circuit after matching in batch 2")
}

func TestV13R33_GatewayCacheCyber_ExactBatchFailureDoesNotActivateCoarseScope(t *testing.T) {
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { _ = client.Close() })

	injectedErr := errors.New("injected batch 2 write failure")
	hook := &cyberFailOnNthPipelineHook{failOnBatch: 2, err: injectedErr}
	client.AddHook(hook)
	store, ok := NewGatewayCache(client, nil).(service.CyberSessionBlockStore)
	require.True(t, ok)

	ctx := context.Background()
	keys := make([]string, cyberSessionRedisCommandMaxKeys+10)
	for i := range keys {
		keys[i] = "partial-block-" + strconv.Itoa(i)
	}
	err := store.SetCyberSessionBlocked(ctx, service.CyberSessionBlock{
		APIKeyID:          77,
		ScopeKey:          "scope-must-not-activate",
		Keys:              keys,
		TranscriptLengths: []int{2, 5},
	}, time.Minute)
	require.ErrorIs(t, err, injectedErr)
	require.False(t, server.Exists(cyberSessionScopePrefix+"scope-must-not-activate"),
		"coarse scope must not be activated when an exact-key batch fails")
	require.False(t, server.Exists(cyberSessionTranscriptLengthsKey(77)),
		"transcript lengths index must not be activated when an exact-key batch fails")

	lengths, err := store.CyberSessionTranscriptLengths(ctx, 77, "scope-must-not-activate")
	require.NoError(t, err)
	require.Empty(t, lengths)
}
