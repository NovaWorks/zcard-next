package pluginruntime

import (
	"testing"
	"time"
)

// 终审 F2：宿主可以在查库之前先占插件接口的排队名额；占满时立即返回 route queue full。
// 带着名额调用 InvokeRoute 不再重复占排队名额；释放后名额归还。
func TestAdmitRouteBeforeHostWork(t *testing.T) {
	rl := routeLimitsForTest()
	rl.Workers, rl.Queue = 1, 1
	e := NewEngineWith(fastLimits(), rl)
	r := prepareRoutes(t, e, `var routes={s:function(){return {body:1}}};`, "s")

	actx, release, err := e.AdmitRoute(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(e.route.queue) != 1 {
		t.Fatal("没有占排队名额")
	}
	// 带着名额调用：不重复占（Workers+Queue=2，若重复占则这里与下面的第二个名额冲突）。
	if _, err := r.InvokeRoute(actx, "s", RouteRequest{Method: "GET"}); err != nil {
		t.Fatal(err)
	}
	_, release2, err := e.AdmitRoute(ctx)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if _, _, err := e.AdmitRoute(ctx); detail(err) != "route queue full" || time.Since(start) > 50*time.Millisecond {
		t.Fatal("排队名额占满时应立即拒绝", err)
	}
	release()
	release() // 重复释放无害
	release2()
	if len(e.route.queue) != 0 {
		t.Fatal("名额没有归还", len(e.route.queue))
	}
}
