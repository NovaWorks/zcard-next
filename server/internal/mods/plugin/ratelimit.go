package plugin

import (
	"sync"
	"time"
)

// 插件接口与访客标识的限流取值（设计第 1 节：取值由宿主定）。
//   - 接口：每个“插件 + 接口 + 调用方”每秒 5 次、突发 20 次。调用方是访客标识（前台）、管理员 ID（后台）或客户端 IP（webhook）。
//     聊天窗每 3 秒轮询一次加上偶尔发消息远低于此；第三方推送（webhook）按来源 IP 计，推送密集时也够用。
//   - 前台总量闸门（R27）：带访客标识的前台请求（storefront 与前台 bridge）另按“插件 + 来源 IP”每秒 20 次、突发 60 次，
//     同一 IP 换访客标识也绕不过；webhook 不受这一层影响。取值理由：聊天窗打开时每 3 秒轮询一次（约 0.33 次/秒），
//     同一 NAT 出口（公司、学校、移动网络运营商的共享出口）后 50 个访客同时开着聊天窗约 17 次/秒，加上偶尔发消息仍在
//     每秒 20 次以内；突发 60 容纳页面同时打开时的首轮请求。单个攻击者换标识最多每秒 20 次，与单个插件接口池相比很小。
//   - 签发访客标识：每个客户端 IP 每 2 秒 1 次、突发 10 次（每个浏览器只签一次，存在 localStorage）。
//   - 每个限流器最多记 50000 个键（键是插件 ID、接口 ID 与归一后的 IP、访客 ID 或管理员 ID，长度有界，共约几 MB）。
//     每分钟清一次空闲（已回满）的键；满了先清空闲键，仍满就随机挤掉一个旧键再放进新键——
//     被挤掉的键下次从满桶开始（略宽松），但新访客与新回调来源永远不会因为表满被拒。
//
// 只在内存里，单进程部署（插件只在 -mode all 运行）。
const (
	routeRatePerSecond   = 5
	routeBurst           = 20
	routeIPRatePerSecond = 20
	routeIPBurst         = 60
	visitorRatePerSecond = 0.5
	visitorBurst         = 10
	rateLimitMaxKeys     = 50000
	rateLimitSweepEvery  = time.Minute // 定期清空闲键，表不满时也不让伪造来源的键常驻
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

// allow 从 key 的桶里取一个令牌；没有令牌时返回 false。
func (l *rateLimiter) allow(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if now.Sub(l.lastSweep) >= rateLimitSweepEvery {
		l.sweep(now)
	}
	b := l.buckets[key]
	if b == nil {
		if len(l.buckets) >= l.maxKeys && now.Sub(l.lastSweep) >= time.Second {
			l.sweep(now)
		}
		for k := range l.buckets { // 仍满：随机挤掉一个（map 遍历顺序随机），最多挤到上限以内
			if len(l.buckets) < l.maxKeys {
				break
			}
			delete(l.buckets, k)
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

// sweep 删掉已回满的桶（与新建的桶等价，删掉不改变限流结果）。
func (l *rateLimiter) sweep(now time.Time) {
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
