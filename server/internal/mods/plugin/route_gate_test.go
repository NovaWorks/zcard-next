package plugin

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/NovaWorks/zcard-next/server/internal/data"
)

// 终审 F2.2：插件接口占用数据库连接的名额是连接池上限的一半（向下取整、至少 1）；不限时按缺省上限算。
func TestRouteDBGateSize(t *testing.T) {
	for maxOpen, want := range map[int]int{0: data.DefaultMaxOpenConns / 2, 20: 10, 7: 3, 3: 1, 1: 1} {
		if got := cap(newRouteDBGate(maxOpen)); got != want {
			t.Errorf("max_open_conns=%d: 名额 %d，应为 %d", maxOpen, got, want)
		}
	}
	m, _, _ := sqliteManager(t)
	if cap(m.routeDB) != data.DefaultMaxOpenConns/2 {
		t.Fatalf("未配置连接池上限时名额 = %d", cap(m.routeDB))
	}
}

// 终审 F2.2：host.store 的每次操作先占名额；名额用完时按调用的上下文（插件接口的总时限）等待，等不到就失败，
// 名额归还后照常执行。
func TestRecordStoreAdapterWaitsForGate(t *testing.T) {
	m, ctx, _ := sqliteManager(t)
	gate := make(routeDBGate, 1)
	a := recordStoreAdapter{s: m.records, gate: gate}
	gate <- struct{}{} // 名额被占满
	short, cancel := context.WithTimeout(ctx, 30*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := a.Incr(short, "gate-demo", 0, "n"); err == nil || time.Since(start) < 25*time.Millisecond {
		t.Fatalf("名额用完时应等到时限后失败: %v %v", err, time.Since(start))
	}
	go func() { time.Sleep(20 * time.Millisecond); <-gate }()
	if n, err := a.Incr(ctx, "gate-demo", 0, "n"); err != nil || n != 1 {
		t.Fatalf("名额归还后应执行: %d %v", n, err)
	}
	if len(gate) != 0 {
		t.Fatal("操作结束后没有归还名额")
	}
}

// 终审 F2.1：预热之后关掉数据库，被拒绝的插件接口请求（限流、排队已满、未声明接口、缺少访客标识、调用方不符、
// 停用）仍按原状态码返回——它们在碰数据库之前就返回；正常插件不用 host.store 的接口照常成功（设置走进程内缓存），
// 停用插件的 webhook 照常放行（受限运行时在内存里）。
func TestRouteRejectionsDoNotTouchDatabase(t *testing.T) {
	m, ctx, key := sqliteManager(t)
	ui := []zipEntry{{"ui/panel.html", []byte("<!doctype html>")}, {"ui/chat.html", []byte("<!doctype html>")}}
	active, off := uniqueDriverID("nd"), uniqueDriverID("nf")
	installDriver(t, ctx, m, signedV3Package(t, key, httpRouteManifest(t, active), okDriverScript+httpEchoRoutes, ui...))
	fOff := signedV3Package(t, key, httpRouteManifest(t, off), okDriverScript+httpEchoRoutes, ui...)
	installDriver(t, ctx, m, fOff)
	if err := lifecycle(t, ctx, m, fOff, "disable", 2); err != nil {
		t.Fatal(err)
	}
	h := newHTTPHarness(t, m, testAuthorizer{"plugin:use": true})
	token, _ := h.visitor("10.0.0.1")
	visitor := map[string]string{"X-Zcard-Visitor": token}
	call := func(id, route string, hd map[string]string) *http.Response {
		return h.do(httpCall{method: http.MethodPost, path: routePath(id, route), body: `{}`, headers: hd, ip: "10.0.0.1"}).Result()
	}
	// 预热：正常接口（读一次设置）、停用插件的前台接口（查一次状态）与 webhook（准备受限运行时）。
	if r := call(active, "sf", visitor); r.StatusCode != 200 {
		t.Fatal("预热", r.StatusCode)
	}
	if r := call(off, "sf", visitor); r.StatusCode != http.StatusServiceUnavailable {
		t.Fatal("停用插件预热", r.StatusCode)
	}
	if r := call(off, "wh", nil); r.StatusCode != 200 {
		t.Fatal("停用插件 webhook 预热", r.StatusCode)
	}

	if err := m.repo.data.DB.Close(); err != nil { // 之后任何查库都会失败
		t.Fatal(err)
	}
	// 查库失败会以未归类错误记日志（plugin.route_request_failed）并统一回 503：用日志区分“没查库”与“查库失败”。
	var logs strings.Builder
	var logMu sync.Mutex
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(writerFunc(func(p []byte) (int, error) {
		logMu.Lock()
		defer logMu.Unlock()
		return logs.Write(p)
	}), nil)))
	defer slog.SetDefault(prev)
	defer func() {
		logMu.Lock()
		defer logMu.Unlock()
		if out := logs.String(); strings.Contains(out, "route_request_failed") || strings.Contains(out, "closed") {
			t.Errorf("关库后仍有请求查了库:\n%s", out)
		}
	}()
	if r := call(active, "sf", visitor); r.StatusCode != 200 {
		t.Fatal("正常接口不该查库", r.StatusCode)
	}
	if r := call(off, "wh", nil); r.StatusCode != 200 {
		t.Fatal("停用插件的 webhook 不该查库", r.StatusCode)
	}
	cases := []struct {
		name, id, route string
		hd              map[string]string
		code            int
		reason          string
	}{
		{"未声明接口", active, "nope", visitor, 404, "plugin.ROUTE_NOT_FOUND"},
		{"缺少访客标识", active, "sf", nil, 401, "plugin.VISITOR_REQUIRED"},
		{"访客标识无效", active, "sf", map[string]string{"X-Zcard-Visitor": token + "x"}, 401, "plugin.VISITOR_INVALID"},
		{"前台调后台接口", active, "ad", visitor, 403, "plugin.ROUTE_FORBIDDEN"},
		{"停用", off, "sf", visitor, 503, "plugin.ROUTE_UNAVAILABLE"},
	}
	for _, c := range cases {
		wantStatus(t, h.do(httpCall{method: http.MethodPost, path: routePath(c.id, c.route), body: `{}`, headers: c.hd, ip: "10.0.0.1"}), c.code, c.reason)
	}
	// 排队已满：先把插件接口的排队名额占满。
	var releases []func()
	for {
		_, release, err := m.admitRoute(ctx)
		if err != nil {
			break
		}
		releases = append(releases, release)
	}
	wantStatus(t, h.do(httpCall{method: http.MethodPost, path: routePath(active, "sf"), body: `{}`, headers: visitor, ip: "10.0.0.1"}), 503, "plugin.ROUTE_BUSY")
	for _, release := range releases {
		release()
	}
	// 限流。
	h.svc.routeLimit = newRateLimiter(0.001, 1, 100)
	if r := call(active, "sf", visitor); r.StatusCode != 200 {
		t.Fatal("限流前", r.StatusCode)
	}
	wantStatus(t, h.do(httpCall{method: http.MethodPost, path: routePath(active, "sf"), body: `{}`, headers: visitor, ip: "10.0.0.1"}), 429, "plugin.RATE_LIMITED")
	// 按 IP 的总量闸门（R27）：同一 IP 换新访客标识被拦下，同样不查库。
	h.svc.routeLimit = newRateLimiter(1000, 1000, 100)
	h.svc.ipLimit = newRateLimiter(0.001, 1, 100)
	fresh, _ := h.visitor("10.0.0.3")
	if r := h.do(httpCall{method: http.MethodPost, path: routePath(active, "sf"), body: `{}`, headers: map[string]string{"X-Zcard-Visitor": fresh}, ip: "10.0.0.3"}).Result(); r.StatusCode != 200 {
		t.Fatal("IP 闸门之前", r.StatusCode)
	}
	other, _ := h.visitor("10.0.0.3")
	wantStatus(t, h.do(httpCall{method: http.MethodPost, path: routePath(active, "sf"), body: `{}`, headers: map[string]string{"X-Zcard-Visitor": other}, ip: "10.0.0.3"}), 429, "plugin.RATE_LIMITED")
	// 访客签发本来就不查库。
	h.visitor("10.0.0.2")
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }
