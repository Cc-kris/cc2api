package routes

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	lua "github.com/yuin/gopher-lua"
)

// paymentRateLimitRedis runs the middleware's actual fixed-window script against
// a socketless keyspace. It supports only the script's command and reply shapes.
type paymentRateLimitRedis struct {
	mu          sync.Mutex // Serialize an entire script against the shared keyspace.
	data        *miniredis.Miniredis
	unavailable bool
	calls       int
	evals       int
}

func newPaymentRateLimitRedis(t *testing.T, unavailable bool) (*redis.Client, *paymentRateLimitRedis) {
	t.Helper()
	fixture := &paymentRateLimitRedis{data: miniredis.NewMiniRedis(), unavailable: unavailable}
	client := redis.NewClient(&redis.Options{Addr: "payment-rate-limit.invalid:6379", MaxRetries: -1})
	client.AddHook(fixture)
	t.Cleanup(func() { _ = client.Close() })
	return client, fixture
}

func (*paymentRateLimitRedis) DialHook(redis.DialHook) redis.DialHook {
	return func(context.Context, string, string) (net.Conn, error) {
		return nil, errors.New("payment rate-limit fixture refuses to dial")
	}
}

func (*paymentRateLimitRedis) ProcessPipelineHook(redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(context.Context, []redis.Cmder) error {
		return errors.New("payment rate-limit fixture refuses pipelines")
	}
}

type missingPaymentRateLimitScript struct{}

func (missingPaymentRateLimitScript) Error() string { return "NOSCRIPT No matching script" }
func (missingPaymentRateLimitScript) RedisError()   {}

func (f *paymentRateLimitRedis) ProcessHook(redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.calls++
		if err := ctx.Err(); err != nil {
			return err
		}
		if f.unavailable {
			return errors.New("payment rate-limit fixture unavailable")
		}
		reply, ok := cmd.(*redis.Cmd)
		args := cmd.Args()
		if !ok || len(args) != 5 || args[2] != 1 {
			return fmt.Errorf("payment rate-limit fixture expects a one-key script with one argument, got %q", cmd.Name())
		}
		switch cmd.Name() {
		case "evalsha":
			return missingPaymentRateLimitScript{}
		case "eval":
			result, err := f.eval(ctx, fmt.Sprint(args[1]), fmt.Sprint(args[3]), fmt.Sprint(args[4]))
			if err == nil {
				f.evals++
				reply.SetVal(result)
			}
			return err
		default:
			return fmt.Errorf("payment rate-limit fixture does not support %q", cmd.Name())
		}
	}
}

func (f *paymentRateLimitRedis) eval(ctx context.Context, script, key, window string) ([]any, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	state := lua.NewState(lua.Options{SkipOpenLibs: true})
	defer state.Close()
	state.SetContext(ctx)
	for name, arg := range map[string]string{"KEYS": key, "ARGV": window} {
		argTable := state.NewTable()
		argTable.Append(lua.LString(arg))
		state.SetGlobal(name, argTable)
	}
	redisAPI := state.NewTable()
	state.SetField(redisAPI, "call", state.NewFunction(func(l *lua.LState) int {
		name, k := l.CheckString(1), l.CheckString(2)
		if k != key {
			l.RaiseError("unexpected key")
			return 0
		}
		var n int64
		switch name {
		case "INCR":
			value, err := f.data.Incr(k, 1)
			if err != nil {
				l.RaiseError("INCR: %v", err)
				return 0
			}
			n = int64(value)
		case "PTTL":
			n = -2
			if f.data.Exists(k) {
				n = -1
				if ttl := f.data.TTL(k); ttl > 0 {
					n = ttl.Milliseconds()
				}
			}
		case "PEXPIRE":
			millis, err := strconv.ParseInt(l.CheckString(3), 10, 64)
			if err != nil || millis <= 0 || millis > int64((1<<63-1)/time.Millisecond) {
				l.RaiseError("invalid expiry")
				return 0
			}
			if f.data.Exists(k) {
				f.data.SetTTL(k, time.Duration(millis)*time.Millisecond)
				n = 1
			}
		default:
			l.RaiseError("unsupported redis.call %q", name)
			return 0
		}
		l.Push(lua.LNumber(n))
		return 1
	}))
	state.SetGlobal("redis", redisAPI)
	if err := state.DoString(script); err != nil {
		return nil, err
	}
	result, ok := state.Get(1).(*lua.LTable)
	if !ok || state.GetTop() != 1 || result.Len() != 2 {
		return nil, errors.New("payment rate-limit script must return a pair")
	}
	count, countOK := result.RawGetInt(1).(lua.LNumber)
	repaired, repairedOK := result.RawGetInt(2).(lua.LNumber)
	if !countOK || !repairedOK {
		return nil, errors.New("payment rate-limit script must return numbers")
	}
	return []any{int64(count), int64(repaired)}, nil
}
