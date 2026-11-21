package repository

import (
	"context"
	"errors"
	"fmt"
	"net"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

type cyberBoundsRedisHook struct {
	exactWrites [][]string
	scopeWrites []string
	reads       [][]string
	hits        map[string]bool
	failWrite   int
}

var errCyberBoundsWrite = errors.New("fixture exact-write failure")

func (*cyberBoundsRedisHook) DialHook(redis.DialHook) redis.DialHook {
	return func(context.Context, string, string) (net.Conn, error) {
		return nil, errors.New("fixture must not open a connection")
	}
}

func (h *cyberBoundsRedisHook) ProcessHook(redis.ProcessHook) redis.ProcessHook {
	return func(_ context.Context, cmd redis.Cmder) error {
		switch cmd := cmd.(type) {
		case *redis.StatusCmd:
			if cmd.Name() == "set" {
				h.scopeWrites = append(h.scopeWrites, cmd.Args()[1].(string))
				return nil
			}
		case *redis.SliceCmd:
			if cmd.Name() == "mget" {
				batch := make([]string, 0, len(cmd.Args())-1)
				values := make([]any, len(cmd.Args())-1)
				for i, arg := range cmd.Args()[1:] {
					key := arg.(string)
					batch = append(batch, key)
					if h.hits[key] {
						values[i] = "1"
					}
				}
				h.reads = append(h.reads, batch)
				cmd.SetVal(values)
				return nil
			}
		}
		return fmt.Errorf("unexpected fixture command: %s", cmd.Name())
	}
}

func (h *cyberBoundsRedisHook) ProcessPipelineHook(redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(_ context.Context, cmds []redis.Cmder) error {
		var batch []string
		for _, cmd := range cmds {
			switch cmd.Name() {
			case "multi", "exec":
			case "set":
				batch = append(batch, cmd.Args()[1].(string))
			default:
				return fmt.Errorf("unexpected fixture pipeline command: %s", cmd.Name())
			}
		}
		h.exactWrites = append(h.exactWrites, batch)
		if len(h.exactWrites) == h.failWrite {
			return errCyberBoundsWrite
		}
		return nil
	}
}

func TestGatewayCacheCyberBounds(t *testing.T) {
	ctx := context.Background()
	keys := make([]string, 257)
	redisKeys := make([]string, len(keys))
	for i := range keys {
		keys[i] = fmt.Sprintf("fixture-%03d", i)
		redisKeys[i] = cyberSessionBlockPrefix + keys[i]
	}
	for _, tc := range []struct {
		name      string
		failWrite int
	}{
		{"ordered_and_bounded", 0},
		{"exact_failure_prevents_scope_activation", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := redis.NewClient(&redis.Options{Addr: "fixture.invalid:6379"})
			t.Cleanup(func() { _ = client.Close() })
			hook := &cyberBoundsRedisHook{failWrite: tc.failWrite, hits: map[string]bool{redisKeys[130]: true, redisKeys[133]: true, redisKeys[256]: true}}
			client.AddHook(hook)
			store := &gatewayCache{rdb: client}
			err := store.SetCyberSessionBlocked(ctx, "fixture-scope", keys, time.Minute)
			if tc.failWrite != 0 {
				require.ErrorIs(t, err, errCyberBoundsWrite)
				require.Equal(t, [][]string{redisKeys[:128], redisKeys[128:256]}, hook.exactWrites)
				require.Empty(t, hook.scopeWrites)
				return
			}
			require.NoError(t, err)
			require.Equal(t, [][]string{redisKeys[:128], redisKeys[128:256], redisKeys[256:]}, hook.exactWrites)
			require.Equal(t, []string{cyberSessionScopePrefix + "fixture-scope"}, hook.scopeWrites)
			found, err := store.FindCyberSessionBlocked(ctx, keys)
			require.NoError(t, err)
			require.Equal(t, keys[130], found)
			require.Equal(t, [][]string{redisKeys[:128], redisKeys[128:256]}, hook.reads)
		})
	}
}
