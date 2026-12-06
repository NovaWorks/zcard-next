package pluginruntime

import (
	"sync"
	"time"
)

// RouteLogWindow 是插件接口失败日志的限频窗口：同一“插件 + 接口 + 原因”每个窗口最多记一条。
const RouteLogWindow = 10 * time.Second

// maxThrottleKeys 是限频表的键数上限；超过时先清掉窗口已过的键，仍超过就整表重置（只会多记几条日志）。
const maxThrottleKeys = 4096

// LogThrottle 按键给日志限频：同一键在一个窗口内只放行第一条，放行时报告上次放行以来被抑制的条数。
// 用于前台高频调用下的失败日志（队列满、等名额超时、限流、脚本失败等），避免匿名流量把日志写爆。
type LogThrottle struct {
	window time.Duration
	now    func() time.Time
	mu     sync.Mutex
	seen   map[string]*throttleEntry
}

type throttleEntry struct {
	last       time.Time
	suppressed int
}

func NewLogThrottle(window time.Duration) *LogThrottle {
	return &LogThrottle{window: window, now: time.Now, seen: map[string]*throttleEntry{}}
}

// Allow 报告这一条是否应当记下；ok 为真时 suppressed 是上次放行以来被抑制的条数。
func (t *LogThrottle) Allow(key string) (ok bool, suppressed int) {
	now := t.now()
	t.mu.Lock()
	defer t.mu.Unlock()
	if e := t.seen[key]; e != nil {
		if now.Sub(e.last) < t.window {
			e.suppressed++
			return false, 0
		}
		n := e.suppressed
		e.last, e.suppressed = now, 0
		return true, n
	}
	if len(t.seen) >= maxThrottleKeys {
		for k, e := range t.seen {
			if now.Sub(e.last) >= t.window {
				delete(t.seen, k)
			}
		}
		if len(t.seen) >= maxThrottleKeys {
			t.seen = map[string]*throttleEntry{}
		}
	}
	t.seen[key] = &throttleEntry{last: now}
	return true, 0
}
