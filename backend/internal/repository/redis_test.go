package repository

import (
	"context"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func TestBuildRedisOptions(t *testing.T) {
	cfg := &config.Config{
		Redis: config.RedisConfig{
			Host:                "localhost",
			Port:                6379,
			Username:            "app-user",
			Password:            "secret",
			DB:                  2,
			DialTimeoutSeconds:  5,
			ReadTimeoutSeconds:  3,
			WriteTimeoutSeconds: 4,
			PoolSize:            100,
			MinIdleConns:        10,
		},
	}

	opts := buildRedisOptions(cfg)
	require.Equal(t, "localhost:6379", opts.Addr)
	require.Equal(t, "app-user", opts.Username)
	require.Equal(t, "secret", opts.Password)
	require.Equal(t, 2, opts.DB)
	require.Equal(t, 5*time.Second, opts.DialTimeout)
	require.Equal(t, 3*time.Second, opts.ReadTimeout)
	require.Equal(t, 4*time.Second, opts.WriteTimeout)
	require.Equal(t, 100, opts.PoolSize)
	require.Equal(t, 10, opts.MinIdleConns)
	require.Nil(t, opts.TLSConfig)

	// Test case with TLS enabled
	cfgTLS := &config.Config{
		Redis: config.RedisConfig{
			Host:      "localhost",
			EnableTLS: true,
		},
	}
	optsTLS := buildRedisOptions(cfgTLS)
	require.NotNil(t, optsTLS.TLSConfig)
	require.Equal(t, "localhost", optsTLS.TLSConfig.ServerName)
}

// TestRedisClient_PoolTimeoutStorm_NoNilContextPanic verifies go-redis#3630
// (fixed in go-redis >= v9.18.0, upgraded here to v9.22.0): concurrent caller
// timeouts under connection-pool starvation must never clear wantConn.ctx
// while the dial goroutine creates a timeout context, avoiding nil-ctx panics.
func TestRedisClient_PoolTimeoutStorm_NoNilContextPanic(t *testing.T) {
	mr := miniredis.RunT(t)

	var (
		slowDial    atomic.Bool
		dialCount   atomic.Int64
		nilCtxCount atomic.Int64
		panicCount  atomic.Int64
	)
	slowDial.Store(true)

	rdb := redis.NewClient(&redis.Options{
		Addr:            mr.Addr(),
		PoolSize:        2,
		PoolTimeout:     5 * time.Millisecond,
		DialTimeout:     100 * time.Millisecond,
		ConnMaxLifetime: 15 * time.Millisecond,
		MaxRetries:      -1,
		Dialer: func(ctx context.Context, network, addr string) (net.Conn, error) {
			dialCount.Add(1)
			if ctx == nil {
				nilCtxCount.Add(1)
				ctx = context.Background()
			}
			if slowDial.Load() {
				timer := time.NewTimer(10 * time.Millisecond)
				select {
				case <-timer.C:
				case <-ctx.Done():
					timer.Stop()
					return nil, ctx.Err()
				}
			}
			return (&net.Dialer{Timeout: 100 * time.Millisecond}).DialContext(ctx, network, addr)
		},
	})
	t.Cleanup(func() { _ = rdb.Close() })

	const (
		workers    = 24
		iterations = 15
	)
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(workerID int) {
			defer wg.Done()
			defer func() {
				if r := recover(); r != nil {
					panicCount.Add(1)
				}
			}()
			for i := 0; i < iterations; i++ {
				timeout := time.Duration(1+((workerID+i)%8)) * time.Millisecond
				reqCtx, cancel := context.WithTimeout(context.Background(), timeout)
				_ = rdb.Ping(reqCtx).Err()
				cancel()
			}
		}(w)
	}
	wg.Wait()

	require.Zero(t, panicCount.Load(), "pool timeout storm must never panic")
	require.Zero(t, nilCtxCount.Load(), "dialer must never receive a nil context")
	require.Greater(t, dialCount.Load(), int64(0), "test must exercise connection dialing")

	// Pool recovers cleanly once dial latency returns to normal.
	slowDial.Store(false)
	require.NoError(t, rdb.Ping(context.Background()).Err())
}
