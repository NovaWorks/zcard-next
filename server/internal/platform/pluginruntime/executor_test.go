package pluginruntime

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const spinDriver = `while(true){}`

// 执行名额为 1 时，空转的调用串行执行；等名额的时间不计入脚本预算。
func TestExecutorsSerializeScriptTime(t *testing.T) {
	l := budgetLimits()
	l.Workers, l.Executors = 4, 1
	r := mustPrepareWith(t, NewEngineWithLimits(l), pingScript(spinDriver))
	var wg sync.WaitGroup
	errs := make([]error, 4)
	start := time.Now()
	for i := range errs {
		wg.Add(1)
		go func() { defer wg.Done(); _, errs[i] = r.Invoke(ctx, pingCall) }()
	}
	wg.Wait()
	for i, err := range errs {
		if detail(err) != "script budget exceeded" {
			t.Errorf("第 %d 个调用: %v", i, err)
		}
	}
	if d := time.Since(start); d < 350*time.Millisecond {
		t.Fatalf("四个调用没有串行执行: %v", d)
	}
}

// 等待网络时让出执行名额：A 在等上游，期间发起的纯计算调用 B 先返回。
func TestExecutorReleasedWhileWaitingOnNetwork(t *testing.T) {
	arrived := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		arrived <- struct{}{}
		time.Sleep(300 * time.Millisecond)
		w.Write([]byte("ok"))
	}))
	defer srv.Close()
	l := fastLimits()
	l.Executors = 1
	l.TestOrigin = srv.URL
	r := mustPrepareWith(t, NewEngineWithLimits(l), pingScript(`if(i.case==="net"){host.http.request({method:"GET",url:c.baseUrl+"/slow"})}return {balanceCents:-1}`))
	var aDone atomic.Int64
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		if _, err := r.Invoke(ctx, callAt(srv.URL, "net")); err != nil {
			t.Error(err)
		}
		aDone.Store(time.Now().UnixNano())
	}()
	<-arrived
	if _, err := r.Invoke(ctx, callAt(srv.URL, "cpu")); err != nil {
		t.Fatal(err)
	}
	bDone := time.Now().UnixNano()
	wg.Wait()
	if aDone.Load() <= bDone {
		t.Fatal("等待网络的调用没有让出执行名额")
	}
}

// 等名额期间本次操作结束 → "operation timeout"；之后的调用仍能执行（名额没有泄漏）。
func TestExecutorWaitEndsWithOperationAndDoesNotLeak(t *testing.T) {
	l := fastLimits()
	l.Executors = 1
	l.Script = 600 * time.Millisecond
	e := NewEngineWithLimits(l)
	r := mustPrepareWith(t, e, pingScript(`if(i.case==="spin"){while(true){}}return {balanceCents:-1}`))
	spun := make(chan error, 1)
	go func() { _, err := r.Invoke(ctx, callAt("https://up.example.com", "spin")); spun <- err }()
	deadline := time.Now().Add(2 * time.Second)
	for len(e.driver.executors) != 1 {
		if time.Now().After(deadline) {
			t.Fatal("空转的调用没有占到名额")
		}
		time.Sleep(time.Millisecond)
	}
	// 本次操作的 ctx 由调用方 ctx 与 Total 合成，两者到期走同一条路径；这里用调用方 ctx 让到期点落在空转期间。
	cctx, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	reply, err := r.Invoke(cctx, callAt("https://up.example.com", "quick"))
	if detail(err) != "operation timeout" || reply.RequestsSent != 0 || time.Since(start) > 500*time.Millisecond {
		t.Fatalf("%+v %v %v", reply, err, time.Since(start))
	}
	if err = <-spun; detail(err) != "script budget exceeded" {
		t.Fatal(err)
	}
	if _, err = r.Invoke(ctx, callAt("https://up.example.com", "quick")); err != nil {
		t.Fatal(err)
	}
	if len(e.driver.executors) != 0 {
		t.Fatalf("名额泄漏: %d", len(e.driver.executors))
	}
}

// 等名额期间总时限到期同样返回 "operation timeout"。
func TestExecutorWaitHitsTotal(t *testing.T) {
	l := fastLimits()
	l.Executors = 1
	l.Total = 300 * time.Millisecond
	e := NewEngineWithLimits(l)
	r := mustPrepareWith(t, e, pingScript(`return {balanceCents:-1}`))
	e.driver.executors <- struct{}{} // 模拟名额被占满
	start := time.Now()
	if _, err := r.Invoke(ctx, pingCall); detail(err) != "operation timeout" || time.Since(start) > time.Second {
		t.Fatal(err, time.Since(start))
	}
	<-e.driver.executors
	if _, err := r.Invoke(ctx, pingCall); err != nil || len(e.driver.executors) != 0 {
		t.Fatal(err, len(e.driver.executors))
	}
}
