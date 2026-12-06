package pluginruntime

import (
	"log/slog"
	"strings"
	"testing"
	"time"
)

// 同一键在窗口内只放行第一条；窗口过后放行并带上被抑制的条数；不同键互不影响。
func TestLogThrottleWindow(t *testing.T) {
	now := time.Unix(0, 0)
	lt := NewLogThrottle(10 * time.Second)
	lt.now = func() time.Time { return now }
	if ok, n := lt.Allow("a"); !ok || n != 0 {
		t.Fatal(ok, n)
	}
	for i := 0; i < 999; i++ {
		if ok, _ := lt.Allow("a"); ok {
			t.Fatal("窗口内放行了第二条")
		}
	}
	if ok, _ := lt.Allow("b"); !ok {
		t.Fatal("不同键被连坐")
	}
	now = now.Add(10 * time.Second)
	if ok, n := lt.Allow("a"); !ok || n != 999 {
		t.Fatal(ok, n)
	}
}

// 键数有上限：表满时清理过期键，仍满就重置，不会无限增长。
func TestLogThrottleBounded(t *testing.T) {
	lt := NewLogThrottle(time.Hour)
	for i := 0; i < maxThrottleKeys*2; i++ {
		lt.Allow(strings.Repeat("k", 1+i%7) + string(rune('a'+i%26)) + time.Duration(i).String())
	}
	if len(lt.seen) > maxThrottleKeys {
		t.Fatal(len(lt.seen))
	}
}

// 验收（终审 I1）：同一原因连续失败 1000 次，失败日志只有有限几条，且带被抑制的次数。
func TestRouteFailureLogsAreThrottled(t *testing.T) {
	var buf syncBuffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	defer slog.SetDefault(prev)
	e := routeEngine()
	r := prepareRoutes(t, e, `var routes={s:function(){throw new Error("boom")}};`, "s")
	for i := 0; i < 1000; i++ {
		if _, err := r.InvokeRoute(ctx, "s", RouteRequest{Method: "GET"}); err == nil {
			t.Fatal("脚本抛错却成功")
		}
	}
	if n := strings.Count(buf.String(), "plugin route call failed"); n != 1 {
		t.Fatalf("1000 次失败写了 %d 条日志:\n%s", n, buf.String())
	}
	// 窗口过后再失败一次：记一条，带上被抑制的 999 次。
	e.routeLog.now = func() time.Time { return time.Now().Add(RouteLogWindow) }
	if _, err := r.InvokeRoute(ctx, "s", RouteRequest{Method: "GET"}); err == nil {
		t.Fatal("脚本抛错却成功")
	}
	out := buf.String()
	if strings.Count(out, "plugin route call failed") != 2 || !strings.Contains(out, "suppressed=999") {
		t.Fatalf("没有汇总被抑制的次数:\n%s", out)
	}
}
