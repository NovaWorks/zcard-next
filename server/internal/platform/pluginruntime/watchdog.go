package pluginruntime

import (
	"runtime/metrics"
	"sync"
	"sync/atomic"
	"time"
)

const heapWatchInterval = 50 * time.Millisecond

// heapWatchMetric 是上次 GC 结束时标记到的存活堆字节数。它不含尚未清扫的死对象，
// 所以不随 GC 周期在 L 与约 2L 之间摆动；代价是只在 GC 结束时更新，失控分配要等下一次 GC 才被看到。
// 失控分配会把堆推到 GC 目标、自己触发 GC，所以这个延迟以一个 GC 周期为限；第一道防线仍是脚本执行时间预算。
const heapWatchMetric = "/gc/heap/live:bytes"

// readHeapMetric 读取一项 uint64 运行时指标（不触发 STW）。
func readHeapMetric(name string) uint64 {
	s := []metrics.Sample{{Name: name}}
	metrics.Read(s)
	if s[0].Value.Kind() != metrics.KindUint64 {
		return 0
	}
	return s[0].Value.Uint64()
}

// heapSampler 返回看门狗用的采样函数；read 可在用例里替换成模拟的指标读数。
func heapSampler(read func(name string) uint64) func() uint64 {
	return func() uint64 { return read(heapWatchMetric) }
}

// heapWatchdog 只在有驱动脚本运行时轮询存活堆。每个在跑的驱动有自己的基线：进入时刻的读数与此后观测到的最小值。
// 任一驱动的增长超过 limit 时中断所有在跑的驱动 VM。基线跟着每次调用走，所以与驱动无关的缓慢增长
// 最多只累计一次操作的时长（单次操作总时长有上限），不会因为调用持续重叠而累计到一个陈旧的基线上。
// 只登记驱动与插件接口的 VM，下单钩子不受影响。
// 超限时先只中断插件接口的 VM（前台流量不能连坐渠道驱动）：记下当时的读数，在读数变化（即又完成了一次 GC，
// 接口留下的垃圾已有机会回收）之前不中断驱动；之后驱动仍按各自基线判断，自己超限照样被中断。
type heapWatchdog struct {
	limit    uint64
	sample   func() uint64
	interval time.Duration
	mu       sync.Mutex
	active   map[*watchEntry]struct{}
	stop     chan struct{}
	holding  bool   // 刚中断过插件接口，驱动暂缓判断
	held     uint64 // 中断插件接口时的读数
}

type watchEntry struct {
	interrupt func()
	route     bool // 插件接口（含 onConfigure）的 VM，超限时先于驱动被中断
	tripped   atomic.Bool
	baseline  uint64 // 受 heapWatchdog.mu 保护
}

func newHeapWatchdog(limit uint64, sample func() uint64) *heapWatchdog {
	return &heapWatchdog{limit: limit, sample: sample, interval: heapWatchInterval, active: map[*watchEntry]struct{}{}}
}

// enter 登记一个在跑的 VM（route 表示插件接口）；leave 撤销登记，tripped 报告它是否因堆增长被中断。
func (w *heapWatchdog) enter(interrupt func(), route bool) (leave func(), tripped func() bool) {
	e := &watchEntry{interrupt: interrupt, route: route, baseline: w.sample()}
	w.mu.Lock()
	if len(w.active) == 0 {
		w.stop = make(chan struct{})
		go w.poll(w.stop)
	}
	w.active[e] = struct{}{}
	w.mu.Unlock()
	var once sync.Once
	leave = func() {
		once.Do(func() {
			w.mu.Lock()
			delete(w.active, e)
			if len(w.active) == 0 {
				close(w.stop)
				w.stop = nil
			}
			w.mu.Unlock()
		})
	}
	return leave, e.tripped.Load
}

func (w *heapWatchdog) poll(stop chan struct{}) {
	t := time.NewTicker(w.interval)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
		}
		w.check()
	}
}

// check 采样一次：先让各驱动的基线跟随观测到的最小值，再看有没有驱动的增长超限。
// 已被中断的驱动不再参与判断（它留下的垃圾要等 GC 才回收），所以随后进入的驱动不被连坐。
func (w *heapWatchdog) check() {
	cur := w.sample()
	w.mu.Lock()
	defer w.mu.Unlock()
	over := false
	for e := range w.active {
		if e.tripped.Load() {
			continue
		}
		e.baseline = min(e.baseline, cur)
		if cur-e.baseline > w.limit {
			over = true
		}
	}
	if w.holding && cur != w.held {
		w.holding = false
	}
	if !over {
		return
	}
	// 先中断插件接口；没有在跑的接口时，若刚中断过接口且读数未变，暂不中断驱动。
	routes := false
	for e := range w.active {
		if e.route && !e.tripped.Swap(true) {
			routes = true
			e.interrupt()
		}
	}
	if routes {
		w.holding, w.held = true, cur
		return
	}
	if w.holding {
		return
	}
	for e := range w.active {
		if !e.tripped.Swap(true) {
			e.interrupt()
		}
	}
}
