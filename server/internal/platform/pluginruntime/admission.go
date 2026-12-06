package pluginruntime

import (
	"context"
	"sync"
)

// admissionKey 标记上下文里已经占好的插件接口排队名额（值为所属的 *pool）。
type admissionKey struct{}

// AdmitRoute 先占插件接口的排队名额（在跑加排队的总名额），占满时立即返回 route queue full。
// 宿主在读设置、查插件状态等任何查库之前调用，被拒绝的请求不碰数据库；返回的上下文交给 InvokeRoute，
// 调用时不再重复占排队名额（工作名额与执行名额照旧在调用里取）。release 可重复调用。
func (e *Engine) AdmitRoute(ctx context.Context) (context.Context, func(), error) {
	p := e.route
	select {
	case p.queue <- struct{}{}:
	default:
		return ctx, func() {}, unavailable(p.name + " queue full")
	}
	var once sync.Once
	return context.WithValue(ctx, admissionKey{}, p), func() { once.Do(func() { <-p.queue }) }, nil
}

// admitted 报告上下文是否已经占好 p 的排队名额。
func admitted(ctx context.Context, p *pool) bool {
	v, _ := ctx.Value(admissionKey{}).(*pool)
	return v == p
}
