package service

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// V09-AC51：interval=60、jitter=10，采样 100 次必须全部落在 [50,70]。
func TestMonitorJitter(t *testing.T) {
	var samples []time.Duration
	for i := 0; i < 100; i++ {
		samples = append(samples, jitteredMonitorInterval(60, 10, nil))
	}
	for i, got := range samples {
		require.GreaterOrEqual(t, got, 50*time.Second, "sample %d below lower bound", i)
		require.LessOrEqual(t, got, 70*time.Second, "sample %d above upper bound", i)
	}
	// 100 次采样若全相同，说明随机源没生效（抖动被实现成常量）。
	distinct := make(map[time.Duration]struct{}, len(samples))
	for _, got := range samples {
		distinct[got] = struct{}{}
	}
	require.Greater(t, len(distinct), 1, "jitter produced a constant interval; random source is not applied")
}

// jitter=0 必须与历史行为完全一致（固定间隔，不引入随机）。
func TestMonitorJitterZeroIsFixed(t *testing.T) {
	for i := 0; i < 20; i++ {
		require.Equal(t, 60*time.Second, jitteredMonitorInterval(60, 0, nil))
	}
}

// 抖动不会把频率推到低于 15 秒的最小间隔。
func TestMonitorJitterFloorRespectsMinInterval(t *testing.T) {
	lower := func() float64 { return -1 }
	upper := func() float64 { return 1 }
	// 15/15：下界仍是 15 秒，上界 30 秒。
	require.Equal(t, 15*time.Second, jitteredMonitorInterval(15, 15, lower))
	require.Equal(t, 30*time.Second, jitteredMonitorInterval(15, 15, upper))
	// 60/45：下界 15 秒，上界 105 秒。
	require.Equal(t, 15*time.Second, jitteredMonitorInterval(60, 45, lower))
	require.Equal(t, 105*time.Second, jitteredMonitorInterval(60, 45, upper))
	// 抖动大于基础间隔时先夹到基础间隔，仍然落在 15 秒下限。
	require.Equal(t, 15*time.Second, jitteredMonitorInterval(60, 600, lower))
}

// 负抖动与非正间隔必须被拒绝或安全退化。
func TestMonitorJitterInvalidInputs(t *testing.T) {
	require.ErrorIs(t, validateJitter(-1, 60), ErrChannelMonitorInvalidJitter)
	require.ErrorIs(t, validateJitter(61, 60), ErrChannelMonitorJitterExceedsInterval)
	require.NoError(t, validateJitter(0, 60))
	// 上限是 interval - 15：60 秒间隔最多 45 秒抖动。
	require.NoError(t, validateJitter(45, 60))
	require.ErrorIs(t, validateJitter(46, 60), ErrChannelMonitorJitterExceedsInterval)
	// 15 秒间隔不允许任何抖动（下界即配置值）。
	require.NoError(t, validateJitter(0, 15))
	require.ErrorIs(t, validateJitter(1, 15), ErrChannelMonitorJitterExceedsInterval)
	require.Equal(t, time.Duration(0), jitteredMonitorInterval(0, 10, nil))
}
