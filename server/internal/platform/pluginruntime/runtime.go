// Package pluginruntime executes first-party scripts with fresh, bounded VMs.
// It is not a memory/process sandbox for hostile third-party code.
package pluginruntime

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	pc "github.com/NovaWorks/zcard-next/server/internal/platform/plugincontract"
	"github.com/dop251/goja"
)

const HookBudget = 50 * time.Millisecond
const RequestBudget = 250 * time.Millisecond
const MaxItems = 100

// Engine bounds all plugins together, including queued callers. Cached programs
// are immutable; no Runtime or JS object is reused across invocations.
type Engine struct {
	hookBudget         time.Duration
	mu                 sync.Mutex
	programs           map[string]*goja.Program
	order              []string
	workers, admission chan struct{}
	// 渠道驱动与插件接口（含 onConfigure）各用一组名额与出站客户端，互不挤占，也与下单钩子的 workers、admission 无关。
	driver, route *pool
	watchdog      *heapWatchdog
	cache         *hostCache   // host.cache 的内存缓存，全引擎共用、按命名空间隔离
	routeLog      *LogThrottle // 插件接口失败日志按“插件 + 接口 + 原因”限频（前台高频调用下不逐条记）
}

// pool 是一条调用路径的资源：在跑加排队的总名额 queue、在跑名额 workers、执行名额 executors
// （VM 执行脚本代码时持有，等待网络或存储时让出）与出站客户端（TestOrigin 不合规时为 nil，出站一律失败）。
type pool struct {
	name                      string // 用在失败原因里："driver" 或 "route"
	limits                    DriverLimits
	workers, queue, executors chan struct{}
	client                    *http.Client
}

func newPool(name string, l DriverLimits) *pool {
	return &pool{name: name, limits: l, workers: make(chan struct{}, l.Workers), queue: make(chan struct{}, l.Workers+l.Queue),
		executors: make(chan struct{}, l.Executors), client: newDriverClient(l)}
}

// splitExecutors 给取 0（自动）的一方定执行名额：两池合计不超过 cpu = max(1, procs-1)，留一个核给下单钩子与 HTTP；
// 接口取 cpu/2，驱动取剩下的，每池至少 1 个、不超过各自的 Workers。单核、双核机器上 cpu 为 1，
// 两池各 1 个，合计 2，会与下单钩子争用 CPU（每池至少 1 个名额才能工作，这是小机器上的取舍）。
// 不变式（双方都自动时）：d ≥ 1、r ≥ 1、d + r ≤ max(2, procs-1)。显式给定的值原样保留。
func splitExecutors(d, dWorkers, r, rWorkers, procs int) (int, int) {
	cpu := max(1, procs-1)
	if r <= 0 {
		r = max(1, min(rWorkers, cpu/2))
	}
	if d <= 0 {
		d = max(1, min(dWorkers, cpu-r))
	}
	return d, r
}

func NewEngine() *Engine { return NewEngineWithLimits(DefaultDriverLimits()) }

// NewEngineWithLimits 用给定的驱动资源约束创建引擎；插件接口用默认约束，下单钩子的预算与名额不变。
func NewEngineWithLimits(l DriverLimits) *Engine { return NewEngineWith(l, DefaultRouteLimits()) }

// NewEngineWith 分别给定驱动与插件接口的资源约束。queue 的容量是在跑加排队的总数，所以排队名额为 Queue。
// 堆增长看门狗全引擎共用，阈值取驱动的 HeapGrowth。
func NewEngineWith(d DriverLimits, r RouteLimits) *Engine {
	rl := r.driverLimits()
	d.Executors, rl.Executors = splitExecutors(d.Executors, d.Workers, rl.Executors, rl.Workers, runtime.GOMAXPROCS(0))
	return &Engine{hookBudget: HookBudget, programs: map[string]*goja.Program{}, workers: make(chan struct{}, 16), admission: make(chan struct{}, 48),
		driver: newPool("driver", d), route: newPool("route", rl),
		watchdog: newHeapWatchdog(d.HeapGrowth, heapSampler(readHeapMetric)), cache: newHostCache(),
		routeLog: NewLogThrottle(RouteLogWindow)}
}

type Runtime struct {
	id       string // 清单里的插件 ID，用于缓存命名空间
	digest   string
	engine   *Engine
	program  *goja.Program
	closed   atomic.Bool
	mu       sync.Mutex
	failures int
	until    time.Time
	probe    bool
	// caps 是已准备的能力到操作列表（下单钩子没有操作列表）；准备完成后只读。
	caps         map[string][]string
	allowedHosts []string
	routes       []string // 已准备的插件接口 ID（不放进 caps，驱动入口 Invoke 调不到）
	secretKeys   []string // 清单里 secret 类型设置项的键，其值在接口调用与 onConfigure 中一律遮蔽
}

func unavailable(detail string) error { return &pc.Error{Code: pc.Unavailable, Detail: detail} }
func (e *Engine) Prepare(ctx context.Context, digest, source string) (*Runtime, error) {
	return e.PrepareManifest(ctx, digest, source, pc.Manifest{RequiredCapabilities: []string{pc.HookOrderPreCreate}})
}

// PrepareManifest 按清单声明的能力检查入口：下单钩子要求全局 evaluate 是函数（在没有 host 的 VM 里探测）；
// 货源驱动要求全局 driver 是对象且声明的每个操作都是函数（在有 host 的 VM 里探测，探测期间调用宿主函数即失败）。
func (e *Engine) PrepareManifest(ctx context.Context, digest, source string, m pc.Manifest) (*Runtime, error) {
	if ctx.Err() != nil {
		return nil, unavailable("preparation canceled")
	}
	if len(source) > pc.MaxScriptBytes {
		return nil, unavailable("script size limit")
	}
	e.mu.Lock()
	p := e.programs[digest]
	e.mu.Unlock()
	if p == nil {
		var err error
		p, err = goja.Compile("plugin.js", source, true)
		if err != nil {
			slog.Warn("plugin preparation failed", "digest", digest, "reason", "script compilation failed")
			return nil, unavailable("script compilation failed")
		}
		e.mu.Lock()
		if len(e.order) >= 128 {
			delete(e.programs, e.order[0])
			e.order = e.order[1:]
		}
		if e.programs[digest] == nil {
			e.programs[digest] = p
			e.order = append(e.order, digest)
		}
		e.mu.Unlock()
	}
	r := &Runtime{id: m.ID, engine: e, program: p, digest: digest, caps: map[string][]string{}, allowedHosts: m.AllowedHosts()}
	if m.HasCapability(pc.HookOrderPreCreate) {
		if _, err := r.invoke(ctx, nil); err != nil {
			slog.Warn("plugin preparation failed", "digest", digest, "reason", safeReason(err))
			return nil, err
		}
		r.caps[pc.HookOrderPreCreate] = nil
	}
	if m.HasCapability(pc.CapabilitySupplyAdapter) {
		name, _ := pc.CapabilityGlobal(pc.CapabilitySupplyAdapter)
		if m.Driver == nil {
			return nil, unavailable("driver declaration missing")
		}
		ops := pc.DriverOperations(*m.Driver)
		if err := r.probeDriver(ctx, e.driver, name, ops); err != nil {
			slog.Warn("plugin preparation failed", "digest", digest, "reason", safeReason(err))
			return nil, err
		}
		r.caps[pc.CapabilitySupplyAdapter] = ops
	}
	if m.HasCapability(pc.CapabilityHTTPRoute) {
		name, _ := pc.CapabilityGlobal(pc.CapabilityHTTPRoute)
		ids := make([]string, 0, len(m.Routes))
		for _, rt := range m.Routes {
			ids = append(ids, rt.ID)
		}
		if err := r.probeDriver(ctx, e.route, name, ids); err != nil {
			slog.Warn("plugin preparation failed", "digest", digest, "reason", safeReason(err))
			return nil, err
		}
		r.routes = ids
	}
	for _, f := range m.Settings {
		if f.Type == pc.SettingSecret {
			r.secretKeys = append(r.secretKeys, f.Key)
		}
	}
	return r, nil
}
func (r *Runtime) Close() error  { r.closed.Store(true); return nil }
func (r *Runtime) Faulted() bool { r.mu.Lock(); defer r.mu.Unlock(); return r.failures >= 3 }
func (r *Runtime) Evaluate(ctx context.Context, in pc.Input) (pc.Decision, error) {
	var out pc.Decision
	// 纯驱动插件也会拿到运行时租约，不能被当成可以放行的下单钩子。
	if _, ok := r.caps[pc.HookOrderPreCreate]; !ok {
		return out, unavailable("capability not prepared")
	}
	raw, err := json.Marshal(in)
	if err != nil {
		return out, err
	}
	if err = pc.Validate(pc.InputKind, raw); err != nil {
		return out, unavailable("invalid host input")
	}
	r.mu.Lock()
	if r.failures >= 3 {
		if time.Now().Before(r.until) || r.probe {
			r.mu.Unlock()
			return out, unavailable("runtime circuit open")
		}
		r.probe = true
	}
	r.mu.Unlock()
	result, err := r.invoke(ctx, raw)
	if err == nil {
		if pc.Validate(pc.DecisionKind, result) != nil {
			err = unavailable("invalid decision")
		}
		if err == nil {
			if json.Unmarshal(result, &out) != nil {
				err = unavailable("invalid decision")
			}
		}
	}
	r.mu.Lock()
	r.probe = false
	if err != nil {
		r.failures++
		if r.failures == 1 || r.failures == 3 {
			slog.Warn("plugin hook unavailable", "digest", r.digest, "reason", safeReason(err), "consecutive_failures", r.failures)
		}
		if r.failures >= 3 {
			r.until = time.Now().Add(5 * time.Second)
		}
	} else {
		r.failures = 0
		r.until = time.Time{}
	}
	r.mu.Unlock()
	if err != nil {
		return pc.Decision{}, unavailable("runtime decision unavailable")
	}
	return out, nil
}

// Capture validators before untrusted code can replace builtins. Only own data
// properties with primitive values may cross the boundary; getters, promises,
// toJSON hooks and arbitrary object graphs never escape to Go.
const bootstrap = `(function(){
 const keys=Object.keys, names=Object.getOwnPropertyNames, desc=Object.getOwnPropertyDescriptor, freeze=Object.freeze, parse=JSON.parse, stringify=JSON.stringify;
 function deep(v){if(v && typeof v==='object'){const ks=keys(v);for(let i=0;i<ks.length;i++){deep(v[ks[i]]);}freeze(v);}return v;}
 globalThis.Promise=undefined;
 return function(fn,raw){
  if(typeof fn!=='function')throw new Error('missing evaluate');
  if(raw===null)return '';
  const out=fn(deep(parse(raw)));
  if(!out || typeof out!=='object' || names(out).length!==2)throw new Error('invalid decision');
  const a=desc(out,'allow'),r=desc(out,'reason');
  if(!a||!r||!('value' in a)||!('value' in r)||typeof a.value!=='boolean'||typeof r.value!=='string'||r.value.length>64)throw new Error('invalid decision');
  return stringify({allow:a.value,reason:r.value});
 };
})()`

// Compile the fixed validator once. Each call still creates a fresh VM and
// captures that VM's own builtins before running any plugin code.
var hookBootstrap = goja.MustCompile("", bootstrap, false)

func (r *Runtime) invoke(parent context.Context, raw []byte) (result []byte, err error) {
	if r.closed.Load() {
		return nil, unavailable("runtime closed")
	}
	ctx, cancel := context.WithTimeout(parent, r.engine.hookBudget)
	defer cancel()
	select {
	case r.engine.admission <- struct{}{}:
		defer func() { <-r.engine.admission }()
	default:
		return nil, unavailable("runtime queue full")
	}
	select {
	case r.engine.workers <- struct{}{}:
		defer func() { <-r.engine.workers }()
	case <-ctx.Done():
		return nil, unavailable("runtime admission timeout")
	}
	vm := goja.New()
	vm.SetMaxCallStackSize(128)
	done := make(chan struct{})
	exited := make(chan struct{})
	go func() {
		defer close(exited)
		select {
		case <-ctx.Done():
			vm.Interrupt(errors.New("execution interrupted"))
		case <-done:
		}
	}()
	defer func() {
		close(done)
		<-exited
		if recover() != nil {
			result = nil
			err = unavailable("runtime panic")
		}
		if ctx.Err() != nil {
			result = nil
			err = unavailable("runtime timeout")
		}
	}()
	validation, e := vm.RunProgram(hookBootstrap)
	if e != nil {
		return nil, unavailable("runtime initialization failed")
	}
	validate, ok := goja.AssertFunction(validation)
	if !ok {
		return nil, unavailable("runtime validator missing")
	}
	if _, e = vm.RunProgram(r.program); e != nil {
		return nil, unavailable("script initialization failed")
	}
	value := goja.Null()
	if raw != nil {
		value = vm.ToValue(string(raw))
	}
	v, e := validate(goja.Undefined(), vm.Get("evaluate"), value)
	if e != nil {
		return nil, unavailable("script execution failed")
	}
	result = []byte(v.String())
	if len(result) > pc.MaxJSONBytes {
		return nil, unavailable("runtime output limit")
	}
	return result, nil
}

// Only errors produced by this adapter are eligible for diagnostics. Script
// exception text, input JSON and member details never enter logs.
func safeReason(err error) string {
	var e *pc.Error
	if errors.As(err, &e) {
		return e.Detail
	}
	return "runtime failure"
}
