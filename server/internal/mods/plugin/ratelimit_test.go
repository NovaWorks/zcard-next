package plugin

import (
	"strconv"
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
	// 4 个键已满；1 秒内都没回满，新键被拒，旧键照常。
	if l.allow("e") || len(l.buckets) != 4 {
		t.Fatalf("满了仍放进新键: %d", len(l.buckets))
	}
	// 时间过去，b、c、d、a 都回满（空闲），新键进来时被清掉。
	now = now.Add(10 * time.Second)
	if !l.allow("e") || len(l.buckets) != 1 {
		t.Fatalf("空闲键没有清掉: %d", len(l.buckets))
	}
	// 大量不同的键不会让表无限增长。
	for i := 0; i < 1000; i++ {
		l.allow("k" + strconv.Itoa(i))
	}
	if len(l.buckets) > 4 {
		t.Fatalf("键数超过上限: %d", len(l.buckets))
	}
}
