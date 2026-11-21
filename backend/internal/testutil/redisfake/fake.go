// Package redisfake provides a socketless go-redis fixture for OAuth session tests.
package redisfake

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
)

// Server shares a keyspace and serializes commands across its clients, including
// the existence check and write of SET NX. Miniredis is never started.
type Server struct {
	mu   sync.Mutex
	data *miniredis.Miniredis
	down bool
}

func New(t testing.TB) *Server {
	t.Helper()
	return &Server{data: miniredis.NewMiniRedis()}
}

func (s *Server) NewClient(t testing.TB) *redis.Client {
	t.Helper()
	client := redis.NewClient(&redis.Options{Addr: "oauth-redis-fixture.invalid:6379", MaxRetries: -1})
	client.AddHook(s)
	t.Cleanup(func() { _ = client.Close() })
	return client
}

func (s *Server) SetDown(down bool)       { s.mu.Lock(); defer s.mu.Unlock(); s.down = down }
func (s *Server) Advance(d time.Duration) { s.mu.Lock(); defer s.mu.Unlock(); s.data.FastForward(d) }
func (s *Server) TTL(key string) time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.data.TTL(key)
}

func (*Server) DialHook(redis.DialHook) redis.DialHook {
	return func(context.Context, string, string) (net.Conn, error) {
		return nil, errors.New("oauth Redis fixture refuses to dial")
	}
}

func (*Server) ProcessPipelineHook(redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(context.Context, []redis.Cmder) error {
		return errors.New("OAuth Redis fixture does not support pipelines")
	}
}

func (s *Server) ProcessHook(redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.down {
			return errors.New("OAuth Redis fixture unavailable")
		}
		args := cmd.Args()
		if len(args) < 2 {
			return fmt.Errorf("missing key in OAuth Redis fixture command %q", cmd.Name())
		}
		key := fmt.Sprint(args[1])
		switch cmd.Name() {
		case "get":
			if !s.data.Exists(key) {
				return redis.Nil
			}
			value, err := s.data.Get(key)
			if err == nil {
				cmd.(*redis.StringCmd).SetVal(value)
			}
			return err
		case "exists", "del":
			var count int64
			for _, arg := range args[1:] {
				key := fmt.Sprint(arg)
				if cmd.Name() == "del" && s.data.Del(key) || cmd.Name() == "exists" && s.data.Exists(key) {
					count++
				}
			}
			cmd.(*redis.IntCmd).SetVal(count)
		case "ttl":
			ttl := s.data.TTL(key)
			if !s.data.Exists(key) {
				ttl = -2
			} else if ttl == 0 {
				ttl = -1
			} else {
				ttl = ttl.Round(time.Second)
			}
			cmd.(*redis.DurationCmd).SetVal(ttl)
		case "set":
			return s.set(cmd, key, args)
		default:
			return fmt.Errorf("unsupported OAuth Redis fixture command %q", cmd.Name())
		}
		return nil
	}
}

func (s *Server) set(cmd redis.Cmder, key string, args []any) error {
	nx := len(args) == 6 && args[5] == "nx"
	if len(args) != 5 && !nx {
		return errors.New("OAuth Redis fixture expects SET key value EX|PX duration [NX]")
	}
	unit := time.Second
	switch args[3] {
	case "ex":
	case "px":
		unit = time.Millisecond
	default:
		return errors.New("OAuth Redis fixture expects expiring SET")
	}
	ticks, err := strconv.ParseInt(fmt.Sprint(args[4]), 10, 64)
	if err != nil || ticks <= 0 || ticks > int64((1<<63-1)/unit) {
		return errors.New("invalid OAuth Redis fixture expiry")
	}
	if nx && s.data.Exists(key) {
		cmd.(*redis.BoolCmd).SetVal(false)
		return nil
	}
	value, ok := args[2].([]byte)
	if !ok {
		value = []byte(fmt.Sprint(args[2]))
	}
	if err := s.data.Set(key, string(value)); err != nil {
		return err
	}
	s.data.SetTTL(key, time.Duration(ticks)*unit)
	if nx {
		cmd.(*redis.BoolCmd).SetVal(true)
	} else {
		cmd.(*redis.StatusCmd).SetVal("OK")
	}
	return nil
}
