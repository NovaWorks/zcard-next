package plugin

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

// 令牌桶：突发用完后按速率恢复；键数有上限，满了先清掉空闲（已回满）的桶，仍满就拒绝新键。
func TestRateLimiter(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	l := newRateLimiter(2, 3, 4)
	l.now = func() time.Time { return now }
	for i := 0; i < 3; i++ {
		if !l.allow("a") {
			t.Fatalf("突发第 %d 次被拒", i+1)
		}
	}
	if l.allow("a") {
		t.Fatal("突发用完后应拒绝")
	}
	now = now.Add(500 * time.Millisecond) // 2/s × 0.5s = 1 个令牌
	if !l.allow("a") || l.allow("a") {
		t.Fatal("恢复速率不对")
	}
	for _, k := range []string{"b", "c", "d"} {
		if !l.allow(k) {
			t.Fatalf("%s 被拒", k)
		}
	}
	// 4 个键已满且都没回满：新键仍然放进来（随机挤掉一个旧键），表不超上限——新来源不会因为表满被锁在外面。
	if !l.allow("e") || len(l.buckets) != 4 {
		t.Fatalf("表满时新键被拒或超上限: %d", len(l.buckets))
	}
	for i := 0; i < 1000; i++ {
		if !l.allow("k" + strconv.Itoa(i)) {
			t.Fatalf("表满时第 %d 个新键被拒", i)
		}
	}
	if len(l.buckets) > 4 {
		t.Fatalf("键数超过上限: %d", len(l.buckets))
	}
	// 表不满时也定期清掉空闲键：伪造来源的键不会常驻。
	l = newRateLimiter(2, 3, 100)
	l.now = func() time.Time { return now }
	for i := 0; i < 50; i++ {
		l.allow("f" + strconv.Itoa(i))
	}
	now = now.Add(rateLimitSweepEvery)
	if !l.allow("g") || len(l.buckets) != 1 {
		t.Fatalf("定期清理没有清掉空闲键: %d", len(l.buckets))
	}
}

// 限流用的客户端 IP：X-Forwarded-For 最右一段须是合法 IP，否则用连接地址；IPv6 按 /64 归一，键长有界。
func TestRouteClientIP(t *testing.T) {
	cases := []struct {
		xff  []string
		addr string
		want string
	}{
		{nil, "10.0.0.1:5555", "10.0.0.1"},
		{[]string{"1.1.1.1, 203.0.113.7"}, "10.0.0.1:5555", "203.0.113.7"},
		{[]string{"1.1.1.1", "198.51.100.2"}, "10.0.0.1:5555", "198.51.100.2"},
		{[]string{"not-an-ip"}, "10.0.0.1:5555", "10.0.0.1"},
		{[]string{"203.0.113.7, " + strings.Repeat("x", 1<<20)}, "10.0.0.1:5555", "10.0.0.1"},
		{[]string{"2001:db8:1:2:aaaa::1"}, "10.0.0.1:5555", "2001:db8:1:2::"},
		{[]string{"2001:db8:1:2:bbbb::9"}, "10.0.0.1:5555", "2001:db8:1:2::"},
		{nil, "[2001:db8:9:9:1::5]:443", "2001:db8:9:9::"},
		{nil, "garbage", "unknown"},
	}
	for _, c := range cases {
		r := httptest.NewRequest(http.MethodPost, "/", nil)
		r.RemoteAddr = c.addr
		for _, v := range c.xff {
			r.Header.Add("X-Forwarded-For", v)
		}
		if got := routeClientIP(r); got != c.want || len(got) > 64 {
			t.Fatalf("%q %q = %q, want %q", c.xff, c.addr, got[:min(len(got), 80)], c.want)
		}
	}
}
