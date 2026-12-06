package pluginruntime

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"time"

	pc "github.com/NovaWorks/zcard-next/server/internal/platform/plugincontract"
	"github.com/dop251/goja"
)

// DriverLimits 是驱动调用路径的资源约束，与下单钩子的名额和预算完全分开。
type DriverLimits struct {
	Workers        int           // 同时运行的驱动调用数
	Executors      int           // 同一时刻真正在执行脚本代码的驱动 VM 数；0 表示自动（与插件接口合计不超过 max(2, GOMAXPROCS-1)，见 splitExecutors）
	Queue          int           // 等待空位的排队名额
	Total          time.Duration // 单次操作总时长，含排队和等待上游
	Script         time.Duration // 脚本执行时间，不含宿主函数里的等待
	RequestTimeout time.Duration // 单次出站请求的总超时（含读完响应体）；响应头另受传输层 10 秒时限约束（httpx），上游 10 秒内不回响应头就先失败
	ResponseBytes  int64         // 单次响应体上限
	RequestBytes   int           // 单次请求体上限
	Requests       int           // 每次操作的出站请求数上限
	HeapGrowth     uint64        // 堆增长看门狗阈值
	LogEntries     int           // 每次调用的日志条数上限
	LogBytes       int           // 每次调用的日志总字节上限
	TestOrigin     string        // 只给测试用：放行这一个本机回环地址
}

func DefaultDriverLimits() DriverLimits {
	return DriverLimits{
		Workers:        4,
		Queue:          32,
		Total:          120 * time.Second,
		Script:         500 * time.Millisecond,
		RequestTimeout: 30 * time.Second, // 实际先到的往往是传输层 10 秒的响应头时限（httpx.NewSafeClientWith），30 秒约束的是读完响应体
		ResponseBytes:  2 << 20,
		RequestBytes:   1 << 20,
		Requests:       64,
		HeapGrowth:     256 << 20,
		LogEntries:     20,
		LogBytes:       4 << 10,
	}
}

// RouteLimits 是插件接口（及 onConfigure）调用路径的资源约束，字段含义同 DriverLimits。
// 接口有自己的工作名额、队列和执行名额，前台流量打满时不挤占渠道驱动与下单钩子。
type RouteLimits struct {
	Workers        int
	Executors      int // 0 表示自动：与驱动合计不超过 max(2, GOMAXPROCS-1)，接口取其中约一半（至少 1）
	Queue          int
	Total          time.Duration // 必须短于 HTTP 请求时限（30 秒）
	Script         time.Duration
	RequestTimeout time.Duration
	ResponseBytes  int64
	RequestBytes   int
	Requests       int
	LogEntries     int
	LogBytes       int
}

// DefaultRouteLimits 取保守值：前台轮询（每访客 3 秒一次）只能用到 4 个工作名额、约一半的执行名额，排满 64 个即拒绝。
func DefaultRouteLimits() RouteLimits {
	return RouteLimits{
		Workers:        4,
		Executors:      0, // 自动，见 splitExecutors
		Queue:          64,
		Total:          20 * time.Second,
		Script:         500 * time.Millisecond,
		RequestTimeout: 10 * time.Second,
		ResponseBytes:  1 << 20,
		RequestBytes:   256 << 10,
		Requests:       8,
		LogEntries:     20,
		LogBytes:       4 << 10,
	}
}

func (l RouteLimits) driverLimits() DriverLimits {
	return DriverLimits{Workers: l.Workers, Executors: l.Executors, Queue: l.Queue, Total: l.Total, Script: l.Script,
		RequestTimeout: l.RequestTimeout, ResponseBytes: l.ResponseBytes, RequestBytes: l.RequestBytes, Requests: l.Requests,
		LogEntries: l.LogEntries, LogBytes: l.LogBytes}
}

const maxFailMessageRunes = 256

// 驱动调用失败时 *pc.Error 的 Detail。
const (
	reasonInit    = "script initialization failed"
	reasonFailed  = "script execution failed"
	reasonBudget  = "script budget exceeded"
	reasonHeap    = "heap watchdog"
	reasonTimeout = "operation timeout"
	reasonFail    = "host.fail"   // 脚本用 host.fail 主动结束，不作为 Detail 对外
	reasonReject  = "host.reject" // 脚本用 host.reject 主动结束（插件接口与 onConfigure），不作为 Detail 对外
)

// 与下单钩子的 bootstrap 同理：在插件脚本运行前捕获内置函数。check 在准备阶段确认入口存在；
// call 把冻结后的参数交给 driver[operation]（或 routes[id]），返回值由事先捕获的 JSON.stringify 转成字符串；
// configure 调用可选的全局函数 onConfigure(config, site)：不存在视为成功，存在但不是函数视为失败。
const driverBootstrap = `(function(){
 const g=globalThis, keys=Object.keys, freeze=Object.freeze, parse=JSON.parse, stringify=JSON.stringify;
 function deep(v){if(v && typeof v==='object'){const ks=keys(v);for(let i=0;i<ks.length;i++){deep(v[ks[i]]);}freeze(v);}return v;}
 function target(name){const t=g[name];if(!t || typeof t!=='object')throw new Error('missing driver');return t;}
 g.Promise=undefined;
 return [
  function(name,ops){const t=target(name);for(let i=0;i<ops.length;i++){if(typeof t[ops[i]]!=='function')throw new Error('missing operation');}},
  function(name,op,c,i){const t=target(name);if(typeof t[op]!=='function')throw new Error('missing operation');
   const s=stringify(t[op](deep(parse(c)),deep(parse(i))));return s===undefined?'null':s;},
  function(c,i){const f=g.onConfigure;if(f===undefined)return;if(typeof f!=='function')throw new Error('invalid onConfigure');f(deep(parse(c)),deep(parse(i)));}
 ];
})()`

// hostState 是一次驱动 VM 运行期间宿主侧的状态。
type hostState struct {
	probe     bool // 准备阶段的探测：调用任何宿主函数都会让探测失败
	configure bool // 调用 onConfigure 而不是 name[op]
	rt        *Runtime
	pool      *pool         // 本次调用所属的资源池（驱动或插件接口）
	call      pc.Call       // 插件接口与 onConfigure 用它带能力名、接口 ID 与要遮蔽的值，BaseURL 恒为空
	svc       *HostServices // 仅插件接口与 onConfigure：宿主按调用绑定的存储与设置；驱动为 nil
	vm        *goja.Runtime
	budget    *scriptBudget
	ctx       context.Context    // 本次操作的上下文，出站请求经它取消
	cancel    context.CancelFunc // halt 时调用，让在途的宿主等待立即结束
	mu        sync.Mutex
	reason    string // 第一个中断原因
	fail      *pc.CallError
	reject    *RejectError
	config    map[string]json.RawMessage // 仅插件接口与 onConfigure：解析后的设置
	requests  int
	storeOps  int
	// 以下只在 VM 所在的 goroutine 上读写。
	errorCtor goja.Value    // 插件脚本运行前捕获的 Error 构造器
	jsonParse goja.Callable // 插件脚本运行前捕获的 JSON.parse
	logs      int
	logBytes  int
	executing bool // 是否持有执行名额
}

// halt 记下第一个中断原因，中断 VM 并取消本次操作的上下文；中断在 JS 里捕获不到。
func (s *hostState) halt(reason string) {
	s.mu.Lock()
	if s.reason == "" {
		s.reason = reason
	}
	s.mu.Unlock()
	s.vm.Interrupt(reason)
	if s.cancel != nil {
		s.cancel()
	}
}

func (s *hostState) haltReason() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reason
}

// installHost 装配脚本可见的 host 对象。必须在插件脚本运行前调用，此时内置对象尚未被改动。
func installHost(vm *goja.Runtime, s *hostState) error {
	s.errorCtor = vm.Get("Error")
	jsonObj := vm.Get("JSON").ToObject(vm)
	parse, ok1 := goja.AssertFunction(jsonObj.Get("parse"))
	stringify := jsonObj.Get("stringify")
	if _, ok2 := goja.AssertFunction(stringify); !ok1 || !ok2 {
		return errors.New("JSON builtins missing")
	}
	s.jsonParse = parse
	host := vm.NewObject()
	if s.svc != nil {
		if err := s.installRouteHost(vm, host, stringify); err != nil {
			return err
		}
	}
	s.define(host, "fail", func(call goja.FunctionCall) goja.Value {
		code, ok := call.Argument(0).Export().(string)
		msg, isText := call.Argument(1).Export().(string)
		if goja.IsUndefined(call.Argument(1)) {
			isText = true
		}
		// 插件接口与 onConfigure 用 host.reject；在那里调用 host.fail 按脚本失败处理。
		if !ok || !isText || !pc.ValidDriverCode(code) || s.svc != nil {
			s.halt(reasonFailed)
			return goja.Undefined()
		}
		s.mu.Lock()
		if s.fail == nil {
			// 消息会进入采购单错误与日志：先遮蔽凭据再截断，与 host.log 一致。
			s.fail = &pc.CallError{Code: code, Message: truncateRunes(redact(msg, s.call.Secrets), maxFailMessageRunes)}
		}
		s.mu.Unlock()
		s.halt(reasonFail)
		return goja.Undefined()
	})
	for name, install := range map[string]func(*goja.Object) error{
		"http":     func(o *goja.Object) error { return s.installHTTP(o, stringify) },
		"crypto":   s.installCrypto,
		"encoding": s.installEncoding,
		"json":     s.installJSON,
		"cache":    s.installCache,
		"log":      s.installLog,
	} {
		o := vm.NewObject()
		if err := install(o); err != nil {
			return err
		}
		if err := host.Set(name, o); err != nil {
			return err
		}
	}
	return vm.Set("host", host)
}

// truncateRunes 按字符截断，不切坏多字节字符。
func truncateRunes(s string, n int) string {
	i := 0
	for pos := range s {
		if i == n {
			return s[:pos]
		}
		i++
	}
	return s
}

// Invoke 执行一次“按能力和操作调用”。reply.RequestsSent 在 err != nil 时同样有效。
// 驱动路径不读写下单钩子的熔断状态，Faulted() 只反映下单钩子。
func (r *Runtime) Invoke(ctx context.Context, call pc.Call) (reply pc.Reply, err error) {
	if r.closed.Load() {
		return reply, unavailable("runtime closed")
	}
	name, global := pc.CapabilityGlobal(call.Capability)
	ops, prepared := r.caps[call.Capability]
	if !global || !prepared {
		return reply, unavailable("capability not prepared")
	}
	if !slices.Contains(ops, call.Operation) {
		return reply, unavailable("unknown operation")
	}
	st := &hostState{rt: r, pool: r.engine.driver, call: call}
	out, err := r.runDriver(ctx, st, name, call.Operation, nil, call.Context, call.Input)
	reply.RequestsSent = st.requests
	if err != nil {
		// 原因是宿主固定串（超时、预算、看门狗、脚本异常等），不含凭据；与下单钩子路径一样留痕，供排查转人工的原因。
		slog.Warn("plugin driver call failed", "plugin_id", r.id, "digest", r.digest, "capability", call.Capability,
			"operation", call.Operation, "reason", safeReason(err), "requests_sent", st.requests)
		return reply, err
	}
	if st.fail != nil {
		reply.Error = st.fail
		return reply, nil
	}
	if len(out) > pc.MaxDriverOutputBytes {
		return reply, unavailable("driver output limit")
	}
	reply.Output = out
	return reply, nil
}

// probeDriver 在有 host 的 VM 里确认全局 name 是对象且 ops 都是函数。
// 探测不占 p 的调用名额（供货侧或前台再忙也不能拖住插件准备），只受 p 的执行名额、脚本预算和堆看门狗约束。
// 插件接口的探测带空的 HostServices，使 host.store 等与调用时一样存在（探测期间调用仍即失败）。
func (r *Runtime) probeDriver(ctx context.Context, p *pool, name string, ops []string) error {
	st := &hostState{probe: true, rt: r, pool: p}
	if p == r.engine.route {
		st.svc, st.config = &HostServices{}, map[string]json.RawMessage{}
	}
	_, err := r.runDriver(ctx, st, name, "", ops, nil, nil)
	return err
}

// acquireExecutor 取得执行名额；等待期间不计脚本预算，本次操作的 ctx 结束（总时限、调用方取消、halt）时放弃并返回 false。
func (s *hostState) acquireExecutor() bool {
	select {
	case s.pool.executors <- struct{}{}:
		s.executing = true
		return true
	case <-s.ctx.Done():
		return false
	}
}

// releaseExecutor 归还执行名额；没持有时什么也不做，因此重复调用安全。
func (s *hostState) releaseExecutor() {
	if s.executing {
		s.executing = false
		<-s.pool.executors
	}
}

// runDriver 在新 VM 里运行插件脚本，再做探测（probe）、调用 name[op] 或 onConfigure（configure）；
// 名额、执行名额与预算取自 st.pool（驱动或插件接口）。调用会先占用 pool 的名额，探测不占。
// 执行脚本代码时（含探测）必须持有执行名额，与脚本预算同起同停：等待网络时让出，回来先取回再走表。
// host.fail、host.reject 结束的调用返回 nil 错误，失败信息留在 st.fail、st.reject。
func (r *Runtime) runDriver(parent context.Context, st *hostState, name, op string, ops []string, c, in []byte) (result []byte, err error) {
	e, p := r.engine, st.pool
	ctx, cancel := context.WithTimeout(parent, p.limits.Total)
	defer cancel()
	st.ctx, st.cancel = ctx, cancel
	if !st.probe {
		if !admitted(parent, p) { // 宿主已用 AdmitRoute 占好排队名额时不重复占
			select {
			case p.queue <- struct{}{}:
				defer func() { <-p.queue }()
			default:
				return nil, unavailable(p.name + " queue full")
			}
		}
		select {
		case p.workers <- struct{}{}:
			defer func() { <-p.workers }()
		case <-ctx.Done():
			return nil, unavailable(p.name + " admission timeout")
		}
	}
	if !st.acquireExecutor() {
		return nil, unavailable(reasonTimeout)
	}
	defer st.releaseExecutor()
	vm := goja.New()
	vm.SetMaxCallStackSize(128)
	st.vm = vm
	done := make(chan struct{})
	exited := make(chan struct{})
	go func() {
		defer close(exited)
		select {
		case <-ctx.Done():
			st.halt(reasonTimeout)
		case <-done:
		}
	}()
	leave, _ := e.watchdog.enter(func() { st.halt(reasonHeap) }, p == e.route)
	st.budget = newScriptBudget(p.limits.Script, func() { st.halt(reasonBudget) })
	defer func() {
		st.budget.stop()
		leave()
		close(done)
		<-exited
		if recover() != nil {
			result, err = nil, unavailable(reasonFailed)
		}
		switch reason := st.haltReason(); reason {
		case "":
		case reasonFail, reasonReject:
			result, err = nil, nil
		default:
			result, err = nil, unavailable(reason)
		}
	}()
	entries, e2 := vm.RunString(driverBootstrap)
	if e2 != nil {
		return nil, unavailable("runtime initialization failed")
	}
	pair := entries.ToObject(vm)
	check, ok1 := goja.AssertFunction(pair.Get("0"))
	invoke, ok2 := goja.AssertFunction(pair.Get("1"))
	configure, ok3 := goja.AssertFunction(pair.Get("2"))
	if !ok1 || !ok2 || !ok3 {
		return nil, unavailable("runtime validator missing")
	}
	if e2 = installHost(vm, st); e2 != nil {
		return nil, unavailable("runtime initialization failed")
	}
	if _, e2 = vm.RunProgram(r.program); e2 != nil {
		return nil, unavailable(reasonInit)
	}
	if st.probe {
		if _, e2 = check(goja.Undefined(), vm.ToValue(name), vm.ToValue(ops)); e2 != nil {
			return nil, unavailable("driver operations missing")
		}
		return nil, nil
	}
	if st.configure {
		if _, e2 = configure(goja.Undefined(), vm.ToValue(jsonText(c)), vm.ToValue(jsonText(in))); e2 != nil {
			return nil, unavailable(reasonFailed)
		}
		return nil, nil
	}
	v, e2 := invoke(goja.Undefined(), vm.ToValue(name), vm.ToValue(op), vm.ToValue(jsonText(c)), vm.ToValue(jsonText(in)))
	if e2 != nil {
		return nil, unavailable(reasonFailed)
	}
	return []byte(v.String()), nil
}

// jsonText 把缺省的参数当作 JSON null。
func jsonText(raw []byte) string {
	if len(raw) == 0 {
		return "null"
	}
	return string(raw)
}
