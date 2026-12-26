package service

import (
	"math/rand/v2"
	"time"
)

// monitorJitterSource 抽象抖动随机源，便于测试固定取值。
// 返回 [-1, 1] 的均匀分布。
type monitorJitterSource func() float64

// uniformJitter 生产默认实现：math/rand/v2 的 Float64 落在 [0,1)，
// 线性映射到 [-1,1)。与 channel_monitor_challenge 一致，不追求加密随机。
func uniformJitter() float64 {
	return rand.Float64()*2 - 1
}

// jitteredMonitorInterval 计算单个监控的实际调度间隔。
//
// 语义：base 为配置的 interval_seconds，jitterSeconds 为允许的偏移上限，
// 实际间隔 = base + uniform(-jitter, +jitter)。
// 下界同时夹到 monitorMinIntervalSeconds，保证抖动不会让检测频率高于
// 配置允许的最小间隔（15 秒）；jitterSeconds <= 0 时退化为固定间隔。
//
// V09-AC51：interval=60、jitter=10 时必须始终落在 [50,70]。
func jitteredMonitorInterval(base, jitterSeconds int, source monitorJitterSource) time.Duration {
	if base <= 0 {
		return 0
	}
	// 抖动本身也不能把间隔推到 <= 0；先夹一次输入，保证下界计算正确。
	if jitterSeconds > base {
		jitterSeconds = base
	}
	offset := 0
	if jitterSeconds > 0 {
		if source == nil {
			source = uniformJitter
		}
		offset = int(source() * float64(jitterSeconds))
		if offset > jitterSeconds {
			offset = jitterSeconds
		}
		if offset < -jitterSeconds {
			offset = -jitterSeconds
		}
	}
	seconds := base + offset
	if seconds < monitorMinIntervalSeconds {
		seconds = monitorMinIntervalSeconds
	}
	return time.Duration(seconds) * time.Second
}

// validateJitter 校验 jitter_seconds：非负，且不得超过 interval - 15 的可行区间。
// 下界是 monitorMinIntervalSeconds（15 秒），所以 jitter 最多只能取 interval-15；
// 例如 interval=15 时不允许任何抖动，interval=60 时上限 45。
func validateJitter(jitterSeconds, intervalSeconds int) error {
	if jitterSeconds < 0 {
		return ErrChannelMonitorInvalidJitter
	}
	limit := intervalSeconds - monitorMinIntervalSeconds
	if limit < 0 {
		limit = 0
	}
	if jitterSeconds > limit {
		return ErrChannelMonitorJitterExceedsInterval
	}
	return nil
}
