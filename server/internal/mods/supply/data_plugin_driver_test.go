package supply

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	adminv1 "github.com/NovaWorks/zcard-next/server/api/admin/v1"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/supplyconnection"
	"github.com/NovaWorks/zcard-next/server/internal/mods/supply/adapter"
	supplyport "github.com/NovaWorks/zcard-next/server/internal/mods/supply/port"
	pc "github.com/NovaWorks/zcard-next/server/internal/platform/plugincontract"
)

// pluginHostStub 按操作名返回预设结果的插件宿主桩。
type pluginHostStub struct {
	mu      sync.Mutex
	replies map[string]pc.Reply
	errs    map[string]error
}

func (h *pluginHostStub) Invoke(_ context.Context, _ string, call pc.Call) (pc.Reply, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.replies[call.Operation], h.errs[call.Operation]
}

func (h *pluginHostStub) DriverSpec(context.Context, string) (pc.DriverSpec, error) {
	return pc.DriverSpec{DisplayName: "Dujiao", Credentials: []pc.CredentialField{
		{Key: "api_key", Label: "Key", Required: true},
		{Key: "api_secret", Label: "Secret", Secret: true, Required: true},
	}, Optional: []string{pc.OptionalCallback}}, nil
}

func (h *pluginHostStub) set(op string, reply pc.Reply, err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.replies[op], h.errs[op] = reply, err
}

func TestGatewayWithPluginDriver(t *testing.T) {
	ctx := context.Background()
	host := &pluginHostStub{replies: map[string]pc.Reply{}, errs: map[string]error{}}
	adapter.RegisterPluginHost(host)
	t.Cleanup(func() { adapter.RegisterPluginHost(nil) })

	repo, d := newTestRepo(t)
	const driver, base = "plugin:dujiao-driver", "https://8.8.8.8"
	enc, err := repo.SealCredentials(driver, base, `{"api_key":"k","api_secret":"s"}`)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := repo.CreateConnection(ctx, &ent.SupplyConnection{
		Name: "plugin", Driver: driver, BaseURL: base, Credentials: enc,
		Status: supplyconnection.StatusActive, RetryIntervals: "[30,60,300]", ExchangeRate: 1,
		PriceRoundingMode: supplyconnection.PriceRoundingModeNone, StockMode: supplyconnection.StockModeReal,
	})
	if err != nil {
		t.Fatal(err)
	}
	g := NewGateway(repo, nil, nil)
	req := supplyport.PurchaseRequest{ConnectionID: conn.ID, ProductCode: "7", Quantity: 1, DownstreamOrderNo: "PO-1"}

	// 提交：明确未受理 → 可重试；宿主出错且已发请求 → 结果不确定。
	host.set(pc.OpCreateOrder, pc.Reply{Error: &pc.CallError{Code: pc.CodePurchaseNotAccepted}, RequestsSent: 1}, nil)
	if _, err := g.Submit(ctx, req); !errors.Is(err, supplyport.ErrUpstreamRetryable) || errors.Is(err, supplyport.ErrUpstreamUncertain) {
		t.Fatalf("未受理: %v", err)
	}
	host.set(pc.OpCreateOrder, pc.Reply{RequestsSent: 1}, &pc.Error{Code: pc.Unavailable, Detail: "operation timeout"})
	if _, err := g.Submit(ctx, req); !errors.Is(err, supplyport.ErrUpstreamUncertain) || errors.Is(err, supplyport.ErrUpstreamRetryable) {
		t.Fatalf("超时: %v", err)
	}
	host.set(pc.OpCreateOrder, pc.Reply{Output: json.RawMessage(`{"upstreamOrderId":"A1","status":"delivered","amountCents":100,"cards":["K1"]}`), RequestsSent: 1}, nil)
	if res, err := g.Submit(ctx, req); err != nil || res.UpstreamOrderID != "A1" || res.Amount != 100 || len(res.Cards) != 1 {
		t.Fatalf("提交成功: %+v %v", res, err)
	}

	// 查单：驱动被安全撤销 → 需人工处理；暂不可用 → 普通错误（继续轮询）。
	host.set(pc.OpGetOrder, pc.Reply{}, &pc.Error{Code: pc.Forbidden, Detail: "security_revoked"})
	if _, err := g.Query(ctx, conn.ID, "A1"); !errors.Is(err, supplyport.ErrUpstreamDriverBlocked) {
		t.Fatalf("查单封禁: %v", err)
	}
	host.set(pc.OpGetOrder, pc.Reply{}, &pc.Error{Code: pc.Unavailable, Detail: "plugin_disabled"})
	if _, err := g.Query(ctx, conn.ID, "A1"); err == nil || errors.Is(err, supplyport.ErrUpstreamDriverBlocked) {
		t.Fatalf("查单停用: %v", err)
	}

	// 退款：驱动未声明 → 不支持。
	host.set(pc.OpRefundOrder, pc.Reply{Error: &pc.CallError{Code: pc.CodeNotSupported}}, nil)
	if err := g.Refund(ctx, conn.ID, "A1"); !errors.Is(err, supplyport.ErrRefundNotSupported) {
		t.Fatalf("退款: %v", err)
	}

	// 回调：同一 ReplayKey 第二次到来视为重放。
	// 去重表是进程级的，replayKey 带上时间戳，重复运行本用例互不干扰。
	replayKey := fmt.Sprintf("ts-%d|sig", time.Now().UnixNano())
	host.set(pc.OpVerifyCallback, pc.Reply{Output: json.RawMessage(`{"orderNo":"PO-1","status":"delivered","cards":["K1"],"replayKey":"` + replayKey + `"}`)}, nil)
	auth := &supplyport.UpstreamCallbackAuth{Method: "POST", Path: "/cb", Headers: map[string]string{"X-Sig": "x"}, Body: []byte(`{}`)}
	got, err := g.VerifyUpstreamCallback(ctx, conn.ID, auth)
	if err != nil || got.DownstreamOrderNo != "PO-1" || got.Status != "delivered" || len(got.Cards) != 1 {
		t.Fatalf("首次回调: %+v %v", got, err)
	}
	if _, err := g.VerifyUpstreamCallback(ctx, conn.ID, auth); !errors.Is(err, supplyport.ErrCallbackVerifyFailed) {
		t.Fatalf("重放回调: %v", err)
	}
	host.set(pc.OpVerifyCallback, pc.Reply{Error: &pc.CallError{Code: pc.CodeNotSupported}}, nil)
	if _, err := g.VerifyUpstreamCallback(ctx, conn.ID, auth); !errors.Is(err, supplyport.ErrCallbackNotSupported) {
		t.Fatalf("回调不支持: %v", err)
	}
	host.set(pc.OpVerifyCallback, pc.Reply{}, &pc.Error{Code: pc.Unavailable, Detail: "script execution failed"})
	if _, err := g.VerifyUpstreamCallback(ctx, conn.ID, auth); !errors.Is(err, supplyport.ErrCallbackVerifyFailed) {
		t.Fatalf("回调脚本失败: %v", err)
	}

	// 建渠道：凭据有未声明的键 → 拒绝且不落库；驱动字符串超长 → DRIVER_INVALID。
	svc := NewAdminSupplyService(repo, nil)
	before := d.Client.SupplyConnection.Query().CountX(ctx)
	_, err = svc.CreateConnection(ctx, &adminv1.CreateConnectionRequest{Name: "bad", Driver: driver, BaseUrl: base, Credentials: `{"api_key":"k","api_secret":"s","merchant_no":"m"}`})
	if err == nil {
		t.Fatal("未声明的凭据键应被拒绝")
	}
	if n := d.Client.SupplyConnection.Query().CountX(ctx); n != before {
		t.Fatalf("被拒绝的渠道落库了: %d -> %d", before, n)
	}
	long := "plugin:" + strings.Repeat("a", 24) // 31 个字符
	_, err = svc.CreateConnection(ctx, &adminv1.CreateConnectionRequest{Name: "long", Driver: long, BaseUrl: base, Credentials: `{"api_key":"k","api_secret":"s"}`})
	if err == nil || !strings.HasPrefix(err.Error(), "supply.DRIVER_INVALID") {
		t.Fatalf("超长驱动: %v", err)
	}
	created, err := svc.CreateConnection(ctx, &adminv1.CreateConnectionRequest{Name: "ok", Driver: driver, BaseUrl: base, Credentials: `{"api_key":"k","api_secret":"s"}`})
	if err != nil {
		t.Fatal(err)
	}
	// 改渠道：带新凭据时同样校验；不带凭据时不校验。
	if _, err := svc.UpdateConnection(ctx, &adminv1.UpdateConnectionRequest{Id: created.GetId(), Credentials: `{"api_key":"k"}`}); err == nil {
		t.Fatal("修改时缺必填凭据应被拒绝")
	}
	if _, err := svc.UpdateConnection(ctx, &adminv1.UpdateConnectionRequest{Id: created.GetId(), Name: "renamed"}); err != nil {
		t.Fatal(err)
	}
}

// blockingCallbackHost 的回调验签停在 release 上，用来占住插件回调验签的名额；entered 记录进入驱动调用的次数。
type blockingCallbackHost struct {
	pluginHostStub
	entered chan struct{}
	release chan struct{}
}

func (h *blockingCallbackHost) Invoke(ctx context.Context, id string, call pc.Call) (pc.Reply, error) {
	if call.Operation == pc.OpVerifyCallback {
		h.entered <- struct{}{}
		<-h.release
	}
	return h.pluginHostStub.Invoke(ctx, id, call)
}

// I4：插件回调验签最多同时 2 个；第 3 个立即按验签失败返回，不进入驱动调用；名额释放后恢复。
func TestPluginCallbackVerifyConcurrencyLimit(t *testing.T) {
	ctx := context.Background()
	host := &blockingCallbackHost{pluginHostStub: pluginHostStub{replies: map[string]pc.Reply{}, errs: map[string]error{}},
		entered: make(chan struct{}, 8), release: make(chan struct{})}
	host.set(pc.OpVerifyCallback, pc.Reply{Output: json.RawMessage(`{"orderNo":"PO-1","status":"delivered","cards":["K1"]}`)}, nil)
	adapter.RegisterPluginHost(host)
	t.Cleanup(func() { adapter.RegisterPluginHost(nil) })
	repo, _ := newTestRepo(t)
	const driver, base = "plugin:dujiao-driver", "https://8.8.8.8"
	enc, err := repo.SealCredentials(driver, base, `{"api_key":"k","api_secret":"s"}`)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := repo.CreateConnection(ctx, &ent.SupplyConnection{
		Name: "plugin", Driver: driver, BaseURL: base, Credentials: enc,
		Status: supplyconnection.StatusActive, RetryIntervals: "[30,60,300]", ExchangeRate: 1,
		PriceRoundingMode: supplyconnection.PriceRoundingModeNone, StockMode: supplyconnection.StockModeReal,
	})
	if err != nil {
		t.Fatal(err)
	}
	g := NewGateway(repo, nil, nil)
	auth := &supplyport.UpstreamCallbackAuth{Method: "POST", Path: "/cb", Headers: map[string]string{}, Body: []byte(`{}`)}

	errs := make(chan error, 2)
	for range 2 {
		go func() {
			_, err := g.VerifyUpstreamCallback(ctx, conn.ID, auth)
			errs <- err
		}()
	}
	for range 2 {
		select {
		case <-host.entered:
		case <-time.After(5 * time.Second):
			t.Fatal("前两个回调没有进入驱动调用")
		}
	}
	third := make(chan error, 1)
	go func() {
		_, err := g.VerifyUpstreamCallback(ctx, conn.ID, auth)
		third <- err
	}()
	select {
	case err := <-third:
		if !errors.Is(err, supplyport.ErrCallbackVerifyFailed) {
			close(host.release)
			t.Fatalf("第 3 个应按验签失败返回: %v", err)
		}
	case <-time.After(time.Second):
		close(host.release)
		t.Fatal("第 3 个没有立即返回（进入了驱动调用排队）")
	}
	select {
	case <-host.entered:
		close(host.release)
		t.Fatal("第 3 个进入了驱动调用")
	default:
	}
	close(host.release)
	for range 2 {
		if err := <-errs; err != nil {
			t.Fatalf("占名额的回调应正常验签: %v", err)
		}
	}
	// 名额释放后恢复。
	if _, err := g.VerifyUpstreamCallback(ctx, conn.ID, auth); err != nil {
		t.Fatalf("名额释放后应恢复: %v", err)
	}
	if n := len(host.entered); n != 1 {
		t.Fatalf("进入驱动调用的次数: %d", n)
	}
}

// 插件驱动的未确认原因在网关处截到 256 个字符（按字符计，不切坏多字节字符）：Warn 日志与带出的错误文本都以它为上限。
func TestUncertainSubmitReasonIsCapped(t *testing.T) {
	long := fmt.Errorf("%w: %s", adapter.ErrPurchaseUncertain, strings.Repeat("原", 300))
	reason, err := uncertainSubmitError("plugin:dujiao-driver", long)
	want := strings.Repeat("原", 256)
	if reason != want {
		t.Fatalf("原因应截到 256 个字符，实际 %d 个", len([]rune(reason)))
	}
	if !errors.Is(err, supplyport.ErrUpstreamUncertain) || err.Error() != supplyport.ErrUpstreamUncertain.Error()+": "+want {
		t.Fatalf("带出的错误应仍是未确认且只含截断后的原因，实际 %d 个字符", len([]rune(err.Error())))
	}
}

// I2：插件驱动的未确认原因随哨兵带出网关并打一条 Warn（连接 ID、下游单号、原因）；内置适配器的未确认只给裸哨兵。
// 判定不变：仍然 errors.Is 未确认、不是可重试。
func TestUncertainSubmitCarriesPluginReason(t *testing.T) {
	builtin := fmt.Errorf("%w: ACG 采购响应未确认", adapter.ErrPurchaseUncertain)
	if reason, err := uncertainSubmitError("acg_faka", builtin); err != supplyport.ErrUpstreamUncertain || reason != "" {
		t.Fatalf("内置适配器不应带原因: %v %q", err, reason)
	}
	if reason, err := uncertainSubmitError("plugin:dujiao-driver", adapter.ErrPurchaseUncertain); err != supplyport.ErrUpstreamUncertain || reason != "" {
		t.Fatalf("驱动没给消息时应是裸哨兵: %v %q", err, reason)
	}

	ctx := context.Background()
	host := &pluginHostStub{replies: map[string]pc.Reply{}, errs: map[string]error{}}
	adapter.RegisterPluginHost(host)
	t.Cleanup(func() { adapter.RegisterPluginHost(nil) })
	repo, _ := newTestRepo(t)
	const driver, base = "plugin:dujiao-driver", "https://8.8.8.8"
	enc, err := repo.SealCredentials(driver, base, `{"api_key":"key-value-1","api_secret":"secret-value-2"}`)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := repo.CreateConnection(ctx, &ent.SupplyConnection{
		Name: "plugin", Driver: driver, BaseURL: base, Credentials: enc,
		Status: supplyconnection.StatusActive, RetryIntervals: "[30,60,300]", ExchangeRate: 1,
		PriceRoundingMode: supplyconnection.PriceRoundingModeNone, StockMode: supplyconnection.StockModeReal,
	})
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })

	g := NewGateway(repo, nil, nil)
	req := supplyport.PurchaseRequest{ConnectionID: conn.ID, ProductCode: "7", Quantity: 1, DownstreamOrderNo: "PO-77"}
	for name, tc := range map[string]struct {
		reply pc.Reply
		err   error
		want  string
	}{
		"宿主超时":  {pc.Reply{RequestsSent: 1}, &pc.Error{Code: pc.Unavailable, Detail: "operation timeout"}, "operation timeout"},
		"看门狗中断": {pc.Reply{RequestsSent: 2}, &pc.Error{Code: pc.Unavailable, Detail: "heap watchdog"}, "heap watchdog"},
		"驱动声明":  {pc.Reply{Error: &pc.CallError{Code: pc.CodePurchaseUncertain, Message: "上游拒绝但已扣款"}, RequestsSent: 1}, nil, "上游拒绝但已扣款"},
	} {
		buf.Reset()
		host.set(pc.OpCreateOrder, tc.reply, tc.err)
		_, err := g.Submit(ctx, req)
		if !errors.Is(err, supplyport.ErrUpstreamUncertain) || errors.Is(err, supplyport.ErrUpstreamRetryable) {
			t.Fatalf("%s: 判定变了: %v", name, err)
		}
		if !strings.HasPrefix(err.Error(), supplyport.ErrUpstreamUncertain.Error()+": ") || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s: 原因没有带出网关: %v", name, err)
		}
		out := buf.String()
		for _, want := range []string{"level=WARN", fmt.Sprintf("connection_id=%d", conn.ID), "downstream_order_no=PO-77", tc.want} {
			if !strings.Contains(out, want) {
				t.Fatalf("%s: 日志缺少 %q:\n%s", name, want, out)
			}
		}
		if strings.Contains(out, "key-value-1") || strings.Contains(out, "secret-value-2") || strings.Contains(err.Error(), "secret-value-2") {
			t.Fatalf("%s: 泄露了凭据:\n%s", name, out)
		}
	}
}
