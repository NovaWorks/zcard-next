package pluginruntime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	pc "github.com/NovaWorks/zcard-next/server/internal/platform/plugincontract"
)

var ctx = context.Background()

var emptyConn = json.RawMessage(`{"baseUrl":"https://up.example.com","credentials":{}}`)

var pingCall = pc.Call{Capability: pc.CapabilitySupplyAdapter, Operation: pc.OpPing, Context: emptyConn}

const okDriver = `var driver={
  ping:function(c,i){return {balanceCents:-1}},
  listProducts:function(c,i){return {total:0,items:[]}},
  getStock:function(c,i){return {stock:1}},
  createOrder:function(c,i){return {upstreamOrderId:"A",status:"pending",amountCents:1}},
  getOrder:function(c,i){return {upstreamOrderId:i.upstreamOrderId,status:"pending",amountCents:1}}
};`

func readManifest(path string) pc.Manifest {
	raw, err := os.ReadFile(path)
	if err != nil {
		panic(err)
	}
	var m pc.Manifest
	if err = json.Unmarshal(raw, &m); err != nil {
		panic(err)
	}
	return m
}

// driverManifest 用参数整体替换夹具里的 Driver.Optional；不带参数时为空列表。
func driverManifest(optional ...string) pc.Manifest {
	m := readManifest("../plugincontract/testdata/manifest-v2-driver.json")
	m.Driver.Optional = optional
	return m
}

func hybridManifest(t *testing.T) pc.Manifest {
	t.Helper()
	m := readManifest("../plugincontract/testdata/manifest-v2-hybrid.json")
	m.Driver.Optional = nil
	return m
}

// fastLimits 给不测脚本预算的用例用：预算宽松，负载高时也不会误超。
func fastLimits() DriverLimits {
	l := DefaultDriverLimits()
	l.Total = 3 * time.Second
	l.Script = 5 * time.Second
	return l
}

// budgetLimits 只给专门测脚本预算的用例用。
func budgetLimits() DriverLimits {
	l := fastLimits()
	l.Script = 100 * time.Millisecond
	return l
}

func mustPrepareWith(t *testing.T, e *Engine, script string) *Runtime {
	t.Helper()
	sum := sha256.Sum256([]byte(script))
	r, err := e.PrepareManifest(ctx, hex.EncodeToString(sum[:]), script, driverManifest())
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func mustPrepare(t *testing.T, script string) *Runtime {
	t.Helper()
	return mustPrepareWith(t, NewEngineWithLimits(fastLimits()), script)
}

func detail(err error) string {
	var e *pc.Error
	if errors.As(err, &e) {
		return e.Detail
	}
	return ""
}

func TestPrepareManifestChecksDeclaredEntries(t *testing.T) {
	e := NewEngineWithLimits(fastLimits())
	// 纯驱动脚本没有 evaluate，也必须能准备成功。
	if _, err := e.PrepareManifest(ctx, "d1", okDriver, driverManifest()); err != nil {
		t.Fatal(err)
	}
	// 清单声明了退款，脚本没有 refundOrder → 拒绝。
	if _, err := e.PrepareManifest(ctx, "d2", okDriver, driverManifest(pc.OptionalRefund)); err == nil {
		t.Fatal("缺少已声明的操作却通过了")
	}
	// 顶层就调用宿主函数 → 拒绝。
	if _, err := e.PrepareManifest(ctx, "d3", `host.fail("NO_STOCK","x");`+okDriver, driverManifest()); err == nil {
		t.Fatal("初始化期间调用宿主函数却通过了")
	}
	// 现有 Prepare 的行为不变：没有 evaluate 的脚本仍被拒绝。
	if _, err := e.Prepare(ctx, "d4", okDriver); err == nil {
		t.Fatal("Prepare 的行为变了")
	}
}

func TestInvokeReturnsDataAndCodedErrors(t *testing.T) {
	r := mustPrepare(t, strings.Replace(okDriver, `getStock:function(c,i){return {stock:1}}`, `getStock:function(c,i){host.fail("NO_STOCK","sold out")}`, 1))
	reply, err := r.Invoke(ctx, pc.Call{Capability: pc.CapabilitySupplyAdapter, Operation: pc.OpGetOrder, Context: json.RawMessage(`{"baseUrl":"https://up.example.com","credentials":{}}`), Input: json.RawMessage(`{"upstreamOrderId":"9007199254740993"}`)})
	if err != nil || string(reply.Output) != `{"upstreamOrderId":"9007199254740993","status":"pending","amountCents":1}` {
		t.Fatalf("%s %v", reply.Output, err)
	}
	reply, err = r.Invoke(ctx, pc.Call{Capability: pc.CapabilitySupplyAdapter, Operation: pc.OpGetStock, Context: emptyConn, Input: json.RawMessage(`{"productId":"1"}`)})
	if err != nil || reply.Error == nil || reply.Error.Code != pc.CodeNoStock || reply.Error.Message != "sold out" || reply.RequestsSent != 0 {
		t.Fatalf("%+v %v", reply, err)
	}
	if _, err = r.Invoke(ctx, pc.Call{Capability: pc.CapabilitySupplyAdapter, Operation: "quote"}); detail(err) != "unknown operation" {
		t.Fatal(err)
	}
}

func TestScriptBudgetInterruptsBusyLoop(t *testing.T) {
	r := mustPrepareWith(t, NewEngineWithLimits(budgetLimits()), strings.Replace(okDriver, `ping:function(c,i){return {balanceCents:-1}}`, `ping:function(c,i){while(true){}}`, 1))
	start := time.Now()
	_, err := r.Invoke(ctx, pingCall)
	if detail(err) != "script budget exceeded" {
		t.Fatal(err)
	}
	if d := time.Since(start); d < 100*time.Millisecond || d > time.Second {
		t.Fatalf("中断耗时 %v", d)
	}
}

func TestScriptBudgetPausesAndResumes(t *testing.T) {
	fired := make(chan struct{}, 1)
	b := newScriptBudget(80*time.Millisecond, func() { fired <- struct{}{} })
	time.Sleep(30 * time.Millisecond)
	b.pause()
	time.Sleep(200 * time.Millisecond) // 暂停期间不计时
	select {
	case <-fired:
		t.Fatal("暂停期间到期了")
	default:
	}
	b.resume()
	select {
	case <-fired:
	case <-time.After(300 * time.Millisecond):
		t.Fatal("恢复后没有按剩余时间到期")
	}
	if !b.stop() {
		t.Fatal("stop 应报告已到期")
	}
}

// 验收 3：驱动占满、驱动出错，都不影响下单钩子。
func TestDriverPathDoesNotStarveOrTripTheHook(t *testing.T) {
	// 单核时执行名额只有 1 个：驱动依次空转到预算，其余在等名额，下单钩子始终有 CPU 可用。
	e := NewEngineWithLimits(budgetLimits())
	hybrid := `function evaluate(input){return {allow:true,reason:"OK"}}` + strings.Replace(okDriver, `ping:function(c,i){return {balanceCents:-1}}`, `ping:function(c,i){while(true){}}`, 1)
	r, err := e.PrepareManifest(ctx, "h1", hybrid, hybridManifest(t))
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make([]error, 8)
	for i := range errs {
		wg.Add(1)
		go func() { defer wg.Done(); _, errs[i] = r.Invoke(ctx, pingCall) }()
	} // 4 个在跑，4 个排队，全部以超预算告终
	time.Sleep(20 * time.Millisecond)
	for i := 0; i < 50; i++ {
		start := time.Now()
		d, err := r.Evaluate(ctx, input(t))
		if err != nil || !d.Allow || time.Since(start) > HookBudget {
			t.Fatalf("第 %d 次下单判断受影响: %v %v", i, d, err)
		}
	}
	wg.Wait()
	for i, err := range errs {
		if detail(err) != "script budget exceeded" {
			t.Errorf("第 %d 个驱动调用: %v", i, err)
		}
	}
	if r.Faulted() {
		t.Fatal("驱动出错把下单钩子熔断了")
	}
}

func TestDriverQueueFullIsImmediate(t *testing.T) {
	l := fastLimits()
	l.Workers, l.Queue = 1, 1
	l.Script = time.Second
	e := NewEngineWithLimits(l)
	r := mustPrepareWith(t, e, strings.Replace(okDriver, `ping:function(c,i){return {balanceCents:-1}}`, `ping:function(c,i){while(true){}}`, 1))
	var wg sync.WaitGroup
	launch := func() {
		wg.Add(1)
		go func() { defer wg.Done(); _, _ = r.Invoke(ctx, pingCall) }()
	}
	waitFor := func(cond func() bool) {
		deadline := time.Now().Add(2 * time.Second)
		for !cond() {
			if time.Now().After(deadline) {
				t.Fatal("等待调用就位超时")
			}
			time.Sleep(time.Millisecond)
		}
	}
	launch() // 占住唯一的空位
	waitFor(func() bool { return len(e.driver.workers) == 1 })
	launch() // 排队
	waitFor(func() bool { return len(e.driver.queue) == 2 })
	start := time.Now()
	reply, err := r.Invoke(ctx, pingCall)
	if detail(err) != "driver queue full" || reply.RequestsSent != 0 {
		t.Fatalf("%+v %v", reply, err)
	}
	if d := time.Since(start); d > 50*time.Millisecond {
		t.Fatalf("排队满时没有立即返回: %v", d)
	}
	wg.Wait()
}

// 驱动名额占满时准备混合插件仍须立即成功；探测不占名额，但顶层死循环仍被脚本预算中断。
func TestPrepareIgnoresBusyDriverSlots(t *testing.T) {
	l := fastLimits()
	l.Workers, l.Queue = 1, 1
	l.Script = 2 * time.Second
	l.Executors = 2 // 探测要持有执行名额；这里只验证调用名额（driverWorkers/driverQueue）占满不拖住准备
	e := NewEngineWithLimits(l)
	r := mustPrepareWith(t, e, strings.Replace(okDriver, `ping:function(c,i){return {balanceCents:-1}}`, `ping:function(c,i){while(true){}}`, 1))
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); _, _ = r.Invoke(ctx, pingCall) }()
	}
	deadline := time.Now().Add(2 * time.Second)
	for len(e.driver.workers) != 1 || len(e.driver.queue) != 2 {
		if time.Now().After(deadline) {
			t.Fatal("等待驱动名额占满超时")
		}
		time.Sleep(time.Millisecond)
	}
	start := time.Now()
	hybrid := `function evaluate(input){return {allow:true,reason:"OK"}}` + okDriver
	if _, err := e.PrepareManifest(ctx, "busy-hybrid", hybrid, hybridManifest(t)); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("驱动名额占满拖慢了准备: %v", d)
	}
	// 名额仍然占满时，顶层死循环的驱动脚本照样被预算中断、准备失败。
	start = time.Now()
	if _, err := e.PrepareManifest(ctx, "busy-loop", `while(true){}`+okDriver, driverManifest()); detail(err) != "script budget exceeded" {
		t.Fatal(err)
	}
	if d := time.Since(start); d < l.Script || d > l.Script+time.Second {
		t.Fatalf("顶层死循环的中断耗时 %v", d)
	}
	wg.Wait()
}

// Review Focus 4：堆基数高不误杀；增长超限才中断。
func TestHeapWatchdogUsesGrowthNotAbsolute(t *testing.T) {
	var heap atomic.Uint64
	heap.Store(900 << 20) // 基数远高于阈值
	w := newHeapWatchdog(256<<20, heap.Load)
	interrupted := make(chan struct{}, 1)
	leave, tripped := w.enter(func() { interrupted <- struct{}{} }, false)
	time.Sleep(150 * time.Millisecond)
	select {
	case <-interrupted:
		t.Fatal("基数高就被误杀")
	default:
	}
	heap.Store(900<<20 + 257<<20)
	select {
	case <-interrupted:
	case <-time.After(time.Second):
		t.Fatal("增长超限却没有中断")
	}
	if !tripped() {
		t.Fatal("tripped 应为 true")
	}
	leave()
}

// 验收 4：持续分配内存的脚本被预算或看门狗中断，宿主存活。
func TestRunawayAllocationIsStopped(t *testing.T) {
	r := mustPrepareWith(t, NewEngineWithLimits(budgetLimits()), strings.Replace(okDriver, `ping:function(c,i){return {balanceCents:-1}}`, `ping:function(c,i){var a=[];while(true){a.push(new Array(1024).join("x"))}}`, 1))
	_, err := r.Invoke(ctx, pingCall)
	if d := detail(err); d != "script budget exceeded" && d != "heap watchdog" {
		t.Fatal(err)
	}
}

func TestOutputLimitAndClose(t *testing.T) {
	l := fastLimits()
	l.Script = 2 * time.Second
	r := mustPrepareWith(t, NewEngineWithLimits(l), strings.Replace(okDriver, `ping:function(c,i){return {balanceCents:-1}}`, `ping:function(c,i){var s="x";while(s.length<4194304){s+=s}return s}`, 1))
	if _, err := r.Invoke(ctx, pingCall); detail(err) != "driver output limit" {
		t.Fatal(err)
	}
	r.Close()
	if _, err := r.Invoke(ctx, pingCall); detail(err) != "runtime closed" {
		t.Fatal(err)
	}
}

// 纯驱动运行时不能被当成下单钩子：Evaluate 直接报不可用，也不动熔断计数。
func TestEvaluateOnDriverOnlyRuntime(t *testing.T) {
	r := mustPrepare(t, okDriver)
	for i := 0; i < 4; i++ {
		d, err := r.Evaluate(ctx, input(t))
		var pe *pc.Error
		if !errors.As(err, &pe) || pe.Code != pc.Unavailable || pe.Detail != "capability not prepared" || d.Allow {
			t.Fatalf("%+v %v", d, err)
		}
	}
	if r.Faulted() {
		t.Fatal("纯驱动运行时的 Evaluate 动了熔断计数")
	}
	// 反过来，只准备了下单钩子的运行时也不接受驱动调用。
	hook, err := NewEngineWithLimits(fastLimits()).Prepare(ctx, "hook-only", `function evaluate(){return {allow:true,reason:'OK'}}`+okDriver)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = hook.Invoke(ctx, pingCall); detail(err) != "capability not prepared" {
		t.Fatal(err)
	}
}

// host.fail 的消息按字符截断到 256；脚本捕获不了 host.fail；错误码不合约定按脚本执行失败处理。
func TestHostFailMessageAndCode(t *testing.T) {
	r := mustPrepare(t, strings.Replace(strings.Replace(okDriver,
		`getStock:function(c,i){return {stock:1}}`, `getStock:function(c,i){try{host.fail("NO_STOCK",new Array(301).join("库"))}catch(e){}return {stock:1}}`, 1),
		`ping:function(c,i){return {balanceCents:-1}}`, `ping:function(c,i){host.fail("WHATEVER","x")}`, 1))
	reply, err := r.Invoke(ctx, pc.Call{Capability: pc.CapabilitySupplyAdapter, Operation: pc.OpGetStock, Context: emptyConn, Input: json.RawMessage(`{"productId":"1"}`)})
	if err != nil || reply.Error == nil || reply.Output != nil {
		t.Fatalf("%+v %v", reply, err)
	}
	if m := reply.Error.Message; utf8.RuneCountInString(m) != 256 || !utf8.ValidString(m) || m != strings.Repeat("库", 256) {
		t.Fatalf("消息截断错误：%d 个字符", utf8.RuneCountInString(m))
	}
	if _, err = r.Invoke(ctx, pingCall); detail(err) != "script execution failed" {
		t.Fatal(err)
	}
}
