package pluginruntime

import (
	"sync/atomic"
	"testing"
	"time"
)

const mib = 1 << 20

// gcHeap 模拟进程堆的两个读数：objects 含尚未清扫的死对象，默认 GOGC 下在存活量 L 与约 2L 之间摆动；
// live 是上次 GC 结束时标记到的存活量，只在 GC 结束时更新。
type gcHeap struct{ live, objects atomic.Uint64 }

func (h *gcHeap) read(name string) uint64 {
	switch name {
	case "/gc/heap/live:bytes":
		return h.live.Load()
	case "/memory/classes/heap/objects:bytes":
		return h.objects.Load()
	}
	return 0
}

// quietWatchdog 把轮询间隔拉到一小时，用例自己调 check，结果不依赖计时。
func quietWatchdog(limit uint64, sample func() uint64) *heapWatchdog {
	w := newHeapWatchdog(limit, sample)
	w.interval = time.Hour
	return w
}

// I1(a)：存活堆 300MiB 以上、只随 GC 周期摆动时不得触发。
func TestHeapWatchdogIgnoresGCCycleSwing(t *testing.T) {
	h := &gcHeap{}
	h.live.Store(320 * mib)
	h.objects.Store(320 * mib)
	w := quietWatchdog(256*mib, heapSampler(h.read))
	var hits atomic.Int32
	leave, tripped := w.enter(func() { hits.Add(1) }, false)
	defer leave()
	for cycle := range 20 {
		// 两次 GC 之间分配到约 2L，清扫后回到 L；GC 结束时存活量在 L 附近小幅波动。
		for _, o := range []uint64{320, 450, 600, 650, 330} {
			h.objects.Store(o * mib)
			w.check()
		}
		h.live.Store(uint64(310+cycle%3*10) * mib)
		w.check()
	}
	if hits.Load() != 0 || tripped() {
		t.Fatalf("GC 周期摆动误杀了驱动：中断 %d 次", hits.Load())
	}
}

// I1(c)：持续有重叠调用时，与驱动无关的缓慢增长不累计到最早那次进入时的陈旧基线上；
// I1(b)：在跑的驱动自己增长超限仍被中断。
func TestHeapWatchdogBaselineFollowsOverlappingCalls(t *testing.T) {
	var heap atomic.Uint64
	heap.Store(300 * mib)
	w := quietWatchdog(256*mib, heap.Load)
	var a, b atomic.Int32
	leaveA, _ := w.enter(func() { a.Add(1) }, false)
	heap.Store(500 * mib) // 与驱动无关的缓慢增长，期间 A 一直在跑
	w.check()
	leaveB, trippedB := w.enter(func() { b.Add(1) }, false)
	leaveA() // A 结束前 B 已进入，活跃数从未归零
	heap.Store(600 * mib)
	w.check()
	if a.Load() != 0 || b.Load() != 0 {
		t.Fatalf("陈旧基线把无关增长算到了驱动头上：A=%d B=%d", a.Load(), b.Load())
	}
	heap.Store(500*mib + 257*mib)
	w.check()
	if b.Load() != 1 || !trippedB() {
		t.Fatalf("B 增长超限却没有中断：%d", b.Load())
	}
	leaveB()
}

// I1(b)：基线取进入时刻与此后观测到的最小值——进入时读数偏高（上一个被中断 VM 的垃圾还算在内），
// 回落之后的失控增长照样被中断；中断后新进入的驱动不被连坐。
func TestHeapWatchdogBaselineTracksObservedMinimum(t *testing.T) {
	var heap atomic.Uint64
	heap.Store(800 * mib)
	w := quietWatchdog(256*mib, heap.Load)
	var a, c atomic.Int32
	leaveA, trippedA := w.enter(func() { a.Add(1) }, false)
	heap.Store(300 * mib) // GC 回收了旧垃圾
	w.check()
	heap.Store(300*mib + 257*mib) // A 失控分配
	w.check()
	if a.Load() != 1 || !trippedA() {
		t.Fatalf("回落后的失控增长没有中断：%d", a.Load())
	}
	leaveC, _ := w.enter(func() { c.Add(1) }, false) // A 还没退出时新驱动进入
	w.check()
	leaveA()
	w.check()
	if c.Load() != 0 {
		t.Fatal("中断之后新进入的驱动被连坐")
	}
	leaveC()
}

// 修复轮 1：堆超限时先只中断插件接口的 VM；读数未变（还没有新的 GC）时驱动不被连坐，之后驱动仍按自己的基线判断。
func TestHeapWatchdogInterruptsRoutesFirst(t *testing.T) {
	var heap atomic.Uint64
	heap.Store(300 * mib)
	w := quietWatchdog(256*mib, heap.Load)
	var route, driver atomic.Int32
	leaveR, trippedR := w.enter(func() { route.Add(1) }, true)
	leaveD, trippedD := w.enter(func() { driver.Add(1) }, false)
	heap.Store(300*mib + 257*mib)
	w.check()
	if route.Load() != 1 || !trippedR() || driver.Load() != 0 || trippedD() {
		t.Fatalf("第一次超限：route=%d driver=%d", route.Load(), driver.Load())
	}
	w.check() // 读数未变：仍是接口留下的垃圾
	if driver.Load() != 0 {
		t.Fatal("读数未变时驱动被连坐")
	}
	leaveR()
	heap.Store(320 * mib) // GC 回收了接口的垃圾
	w.check()
	if driver.Load() != 0 {
		t.Fatal("回落后驱动被中断")
	}
	heap.Store(320*mib + 257*mib) // 驱动自己失控
	w.check()
	if driver.Load() != 1 || !trippedD() {
		t.Fatal("驱动自己超限却没有中断")
	}
	leaveD()
}

// 修复轮 2：接口流量持续进入、不断有接口被中断时，超限的驱动仍在读数变化后的第一次采样被中断（界限：一次 GC）；
// 新进入、自身未超限的接口不被中断。
func TestHeapWatchdogDriverNotStarvedByRouteTraffic(t *testing.T) {
	var heap atomic.Uint64
	heap.Store(300 * mib)
	w := quietWatchdog(256*mib, heap.Load)
	var driver, oldRoute atomic.Int32
	leaveD, trippedD := w.enter(func() { driver.Add(1) }, false)
	defer leaveD()
	leaveR, _ := w.enter(func() { oldRoute.Add(1) }, true)
	defer leaveR()
	heap.Store(600 * mib) // 驱动与旧接口都超限
	var fresh []*atomic.Int32
	samples := 0
	for samples < 10 && !trippedD() {
		// 每次采样前都有新的接口进入，其中一个随即自身失控（下一次采样时超限）。
		n := new(atomic.Int32)
		fresh = append(fresh, n)
		leave, _ := w.enter(func() { n.Add(1) }, true)
		defer leave()
		w.check()
		samples++
		heap.Add(300 * mib) // 下一次 GC 后的读数
	}
	if !trippedD() || driver.Load() != 1 || samples != 2 {
		t.Fatalf("驱动没有在读数变化后的第一次采样被中断：samples=%d tripped=%v", samples, trippedD())
	}
	if oldRoute.Load() != 1 || fresh[0].Load() != 1 || fresh[1].Load() != 0 {
		t.Fatalf("接口中断不对：old=%d fresh0=%d fresh1=%d", oldRoute.Load(), fresh[0].Load(), fresh[1].Load())
	}
}
