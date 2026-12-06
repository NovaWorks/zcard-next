package plugin

import (
	"sync"
	"time"
)

// 插件接口与访客标识的限流取值（设计第 1 节：取值由宿主定）。
//   - 接口：每个“插件 + 接口 + 调用方”每秒 5 次、突发 20 次。调用方是访客标识（前台）、管理员 ID（后台）或客户端 IP（webhook）。
//     聊天窗每 3 秒轮询一次加上偶尔发消息远低于此；Telegram 推送按来源 IP 计，群消息密集时也够用。
//   - 签发访客标识：每个客户端 IP 每 2 秒 1 次、突发 10 次（每个浏览器只签一次，存在 localStorage）。
//   - 每个限流器最多记 50000 个键（约几 MB）；满了先清掉空闲的键，仍满就拒绝新键。
//
// 只在内存里，单进程部署（插件只在 -mode all 运行）。
const (
	routeRatePerSecond   = 5
	routeBurst           = 20
	visitorRatePerSecond = 0.5
	visitorBurst         = 10
	rateLimitMaxKeys     = 50000
)

// rateLimiter 是按键的令牌桶。
type rateLimiter struct {
	mu        sync.Mutex
	rate      float64 // 每秒补充的令牌
	burst     float64
	maxKeys   int
	buckets   map[string]*tokenBucket
	lastSweep time.Time
	now       func() time.Time // 测试可替换
}

type tokenBucket struct {
	tokens float64
	last   time.Time
}

func newRateLimiter(rate, burst float64, maxKeys int) *rateLimiter {
	return &rateLimiter{rate: rate, burst: burst, maxKeys: maxKeys, buckets: map[string]*tokenBucket{}, now: time.Now}
}

// allow 从 key 的桶里取一个令牌；没有令牌，或表已满且清不出空位时返回 false。
func (l *rateLimiter) allow(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	b := l.buckets[key]
	if b == nil {
		if len(l.buckets) >= l.maxKeys {
			l.sweep(now)
			if len(l.buckets) >= l.maxKeys {
				return false
			}
		}
		b = &tokenBucket{tokens: l.burst, last: now}
		l.buckets[key] = b
	}
	b.refill(now, l.rate, l.burst)
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

// sweep 删掉已回满的桶（与新建的桶等价，删掉不改变限流结果）。最多每秒一次，避免表满时每个新键都扫全表。
func (l *rateLimiter) sweep(now time.Time) {
	if now.Sub(l.lastSweep) < time.Second {
		return
	}
	l.lastSweep = now
	for k, b := range l.buckets {
		if b.refill(now, l.rate, l.burst); b.tokens >= l.burst {
			delete(l.buckets, k)
		}
	}
}

func (b *tokenBucket) refill(now time.Time, rate, burst float64) {
	if d := now.Sub(b.last); d > 0 {
		b.tokens = min(burst, b.tokens+d.Seconds()*rate)
		b.last = now
	}
}
