package adapter

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	pc "github.com/NovaWorks/zcard-next/server/internal/platform/plugincontract"
)

// fakeHost 按操作名返回预设结果，并记录收到的每个调用。
type fakeHost struct {
	mu      sync.Mutex
	spec    pc.DriverSpec
	specErr error
	replies map[string]pc.Reply
	errs    map[string]error
	calls   []pc.Call
	ids     []string
}

func (h *fakeHost) Invoke(_ context.Context, pluginID string, call pc.Call) (pc.Reply, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.calls = append(h.calls, call)
	h.ids = append(h.ids, pluginID)
	return h.replies[call.Operation], h.errs[call.Operation]
}

func (h *fakeHost) DriverSpec(context.Context, string) (pc.DriverSpec, error) {
	return h.spec, h.specErr
}

func (h *fakeHost) invocations() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.calls)
}

func (h *fakeHost) last(t *testing.T, op string) pc.Call {
	t.Helper()
	h.mu.Lock()
	defer h.mu.Unlock()
	for i := len(h.calls) - 1; i >= 0; i-- {
		if h.calls[i].Operation == op {
			return h.calls[i]
		}
	}
	t.Fatalf("没有收到 %s 调用", op)
	return pc.Call{}
}

// installFakeHost 登记桩宿主并放行测试地址，测试结束时清除。
func installFakeHost(t *testing.T) *fakeHost {
	t.Helper()
	h := &fakeHost{
		spec: pc.DriverSpec{DisplayName: "Dujiao", Credentials: []pc.CredentialField{
			{Key: "api_key", Label: "Key", Required: true},
			{Key: "api_secret", Label: "Secret", Secret: true, Required: true},
			{Key: "note", Label: "Note"},
		}},
		replies: map[string]pc.Reply{},
		errs:    map[string]error{},
	}
	oldValidate := validateURL
	validateURL = func(string) error { return nil }
	RegisterPluginHost(h)
	t.Cleanup(func() {
		RegisterPluginHost(nil)
		validateURL = oldValidate
	})
	return h
}

func mustCreds(t *testing.T, raw string) Credentials {
	t.Helper()
	var c Credentials
	if err := json.Unmarshal([]byte(raw), &c); err != nil {
		t.Fatal(err)
	}
	return c
}

func newPluginForTest(t *testing.T, raw string) Adapter {
	t.Helper()
	a, err := New("plugin:dujiao-driver", "https://up.example.com", mustCreds(t, raw), nil)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func assertJSON(t *testing.T, name string, got json.RawMessage, want string) {
	t.Helper()
	var g, w any
	if err := json.Unmarshal(got, &g); err != nil {
		t.Fatalf("%s 不是合法 JSON: %v", name, err)
	}
	if err := json.Unmarshal([]byte(want), &w); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(g, w) {
		t.Fatalf("%s = %s，期望 %s", name, got, want)
	}
}

func TestCredentialsKeepRawJSON(t *testing.T) {
	var c Credentials
	raw := `{"api_key":"k","merchant_no":"m-1"}`
	if err := json.Unmarshal([]byte(raw), &c); err != nil {
		t.Fatal(err)
	}
	if c.APIKey != "k" || c.Raw() != raw {
		t.Fatalf("%+v %q", c, c.Raw())
	}
	out, _ := json.Marshal(c) // 序列化结果里不能出现 raw
	if strings.Contains(string(out), "merchant_no") || strings.Contains(string(out), "raw") {
		t.Fatal(string(out))
	}
}

func TestPluginAdapterMapsCallsAndResults(t *testing.T) {
	h := installFakeHost(t)
	ctx := context.Background()
	a := newPluginForTest(t, `{"api_key":"k","api_secret":"s"}`)
	if a.Protocol() != "plugin:dujiao-driver" {
		t.Fatalf("Protocol() = %q", a.Protocol())
	}

	h.replies[pc.OpCreateOrder] = pc.Reply{Output: json.RawMessage(`{"upstreamOrderId":"A1","status":"delivered","amountCents":2000,"cards":["K1","K2"]}`), RequestsSent: 1}
	res, err := a.CreateOrder(ctx, CreateOrderReq{ProductCode: "7", UpstreamSKU: "72", Quantity: 2, DownstreamOrderNo: "PO-1", CallbackURL: "https://me/cb"})
	if err != nil {
		t.Fatal(err)
	}
	want := &CreateOrderResult{UpstreamOrderID: "A1", Status: "delivered", Amount: 2000, Cards: []string{"K1", "K2"}}
	if !reflect.DeepEqual(res, want) {
		t.Fatalf("CreateOrder = %+v", res)
	}
	call := h.last(t, pc.OpCreateOrder)
	if call.Capability != pc.CapabilitySupplyAdapter || call.BaseURL != "https://up.example.com" || h.ids[0] != "dujiao-driver" {
		t.Fatalf("调用目标错误: %q %q %q", call.Capability, call.BaseURL, h.ids[0])
	}
	assertJSON(t, "Input", call.Input, `{"productId":"7","skuId":"72","quantity":2,"orderNo":"PO-1","callbackUrl":"https://me/cb"}`)
	assertJSON(t, "Context", call.Context, `{"baseUrl":"https://up.example.com","credentials":{"api_key":"k","api_secret":"s"}}`)
	if !slices.Contains(call.Secrets, "k") || !slices.Contains(call.Secrets, "s") {
		t.Fatalf("Secrets = %v", call.Secrets)
	}

	h.replies[pc.OpListProducts] = pc.Reply{Output: json.RawMessage(`{"total":9,"hasMore":true,"includesInactive":true,"items":[
		{"id":"7","name":"P7","priceCents":100,"active":true,"stock":5,"skus":[{"id":"72","priceCents":90,"stock":3,"active":true},{"id":"73","code":"c73","priceCents":80,"stock":-1,"active":false}]}]}`)}
	list, err := a.ListProducts(ctx, 2, 50, true)
	if err != nil {
		t.Fatal(err)
	}
	assertJSON(t, "listProducts Input", h.last(t, pc.OpListProducts).Input, `{"page":2,"pageSize":50,"includeInactive":true}`)
	if list.PageSize != 50 || list.Total != 9 || !list.HasMore || !list.IncludesInactive || len(list.Items) != 1 {
		t.Fatalf("ProductList = %+v", list)
	}
	p := list.Items[0]
	if p.ID != "7" || p.Name != "P7" || p.Price != 100 || p.Stock != 5 || !p.IsActive || len(p.SKUs) != 2 {
		t.Fatalf("Product = %+v", p)
	}
	if s := p.SKUs[0]; s.ID != "72" || s.Code != "72" || s.Name != "72" || s.Price != 90 || s.Stock != 3 || !s.IsActive {
		t.Fatalf("SKU 回落错误: %+v", s)
	}
	if s := p.SKUs[1]; s.Code != "c73" || s.Name != "c73" || s.IsActive {
		t.Fatalf("SKU = %+v", s)
	}

	h.replies[pc.OpGetStock] = pc.Reply{Output: json.RawMessage(`{"stock":-1}`)}
	if stock, err := a.GetStock(ctx, "7", "72"); err != nil || stock != -1 {
		t.Fatalf("GetStock = %d %v", stock, err)
	}
	assertJSON(t, "getStock Input", h.last(t, pc.OpGetStock).Input, `{"productId":"7","skuId":"72"}`)

	h.replies[pc.OpGetOrder] = pc.Reply{Output: json.RawMessage(`{"upstreamOrderId":"A1","status":"refunded","amountCents":2000}`)}
	if d, err := a.GetOrder(ctx, "A1"); err != nil || d.UpstreamOrderID != "A1" || d.Status != "refunded" || d.Amount != 2000 {
		t.Fatalf("GetOrder = %+v %v", d, err)
	}
	assertJSON(t, "getOrder Input", h.last(t, pc.OpGetOrder).Input, `{"upstreamOrderId":"A1"}`)

	h.replies[pc.OpPing] = pc.Reply{Output: json.RawMessage(`{"siteName":"Up","balanceCents":-1}`)}
	if r, err := a.Ping(ctx); err != nil || r.SiteName != "Up" || r.Balance != -1 {
		t.Fatalf("Ping = %+v %v", r, err)
	}
	assertJSON(t, "ping Input", h.last(t, pc.OpPing).Input, `null`)

	h.replies[pc.OpListCategories] = pc.Reply{Error: &pc.CallError{Code: pc.CodeNotSupported}}
	if cats, err := a.ListCategories(ctx); err != nil || cats == nil || len(cats) != 0 {
		t.Fatalf("ListCategories = %#v %v", cats, err)
	}

	h.replies[pc.OpRefundOrder] = pc.Reply{Error: &pc.CallError{Code: pc.CodeNotSupported}}
	if err := a.RefundOrder(ctx, "A1"); !errors.Is(err, ErrNotSupported) {
		t.Fatalf("RefundOrder = %v", err)
	}

	h.replies[pc.OpGetStock] = pc.Reply{Error: &pc.CallError{Code: pc.CodeRateLimited, Message: "slow down"}}
	if _, err := a.GetStock(ctx, "7", ""); !errors.Is(err, ErrRateLimited) || !strings.Contains(err.Error(), "slow down") {
		t.Fatalf("GetStock 限流 = %v", err)
	}
}

// 验收 6 的判定逻辑。
func TestClassifyPurchaseFailure(t *testing.T) {
	coded := func(code string, sent int) pc.Reply {
		return pc.Reply{Error: &pc.CallError{Code: code}, RequestsSent: sent}
	}
	hostErr := &pc.Error{Code: pc.Unavailable, Detail: "operation timeout"}
	for name, tc := range map[string]struct {
		reply           pc.Reply
		err             error
		want, also, not error
	}{
		"明确未受理":     {coded(pc.CodePurchaseNotAccepted, 1), nil, ErrPurchaseRetryable, nil, ErrPurchaseUncertain},
		"被限流":       {coded(pc.CodeRateLimited, 1), nil, ErrPurchaseRetryable, ErrRateLimited, nil},
		"无库存":       {coded(pc.CodeNoStock, 1), nil, ErrNoStock, nil, ErrPurchaseRetryable},
		"重复提交":      {coded(pc.CodeDuplicateSubmit, 1), nil, ErrDuplicateSubmit, nil, ErrPurchaseRetryable},
		"驱动声明结果未确认": {coded(pc.CodePurchaseUncertain, 1), nil, ErrPurchaseUncertain, nil, ErrPurchaseRetryable},
		"发请求前脚本出错":  {pc.Reply{RequestsSent: 0}, hostErr, ErrPurchaseRetryable, nil, ErrPurchaseUncertain},
		"请求发出后超时":   {pc.Reply{RequestsSent: 1}, hostErr, ErrPurchaseUncertain, nil, ErrPurchaseRetryable},
		"不属于采购的错误码且已发请求": {coded(pc.CodeNotSupported, 1), nil, ErrPurchaseUncertain, nil, ErrPurchaseRetryable},
		"插件停用": {pc.Reply{}, &pc.Error{Code: pc.Unavailable, Detail: "plugin_disabled"}, ErrPurchaseRetryable, ErrDriverUnavailable, ErrPurchaseUncertain},
		"安全撤销": {pc.Reply{}, &pc.Error{Code: pc.Forbidden, Detail: "security_revoked"}, ErrPurchaseRetryable, ErrDriverBlocked, ErrPurchaseUncertain},
	} {
		t.Run(name, func(t *testing.T) {
			got := classifyPurchaseFailure(tc.reply, tc.err)
			if !errors.Is(got, tc.want) {
				t.Fatalf("%v 应包住 %v", got, tc.want)
			}
			if tc.also != nil && !errors.Is(got, tc.also) {
				t.Fatalf("%v 应同时包住 %v", got, tc.also)
			}
			if tc.not != nil && errors.Is(got, tc.not) {
				t.Fatalf("%v 不应包住 %v", got, tc.not)
			}
		})
	}
}

func TestPurchaseWithInvalidOutputAfterRequestIsUncertain(t *testing.T) {
	h := installFakeHost(t)
	a := newPluginForTest(t, `{"api_key":"k","api_secret":"s"}`)
	h.replies[pc.OpCreateOrder] = pc.Reply{Output: json.RawMessage(`{"upstreamOrderId":7,"status":"delivered","amountCents":1}`), RequestsSent: 1}
	_, err := a.CreateOrder(context.Background(), CreateOrderReq{ProductCode: "7", Quantity: 1, DownstreamOrderNo: "PO-1"})
	if !errors.Is(err, ErrPurchaseUncertain) || errors.Is(err, ErrPurchaseRetryable) {
		t.Fatalf("输出不合法且已发请求应判结果不确定: %v", err)
	}
}

// Review Focus 3。
func TestMissingRequiredCredentialSkipsScript(t *testing.T) {
	h := installFakeHost(t)
	a := newPluginForTest(t, `{"api_key":"k"}`)
	if _, err := a.Ping(context.Background()); !errors.Is(err, ErrCredentialsInvalid) {
		t.Fatalf("Ping = %v", err)
	}
	if h.invocations() != 0 {
		t.Fatal("凭据缺失时不应执行脚本")
	}
	_, err := a.CreateOrder(context.Background(), CreateOrderReq{ProductCode: "7", Quantity: 1, DownstreamOrderNo: "PO-1"})
	if !errors.Is(err, ErrPurchaseRetryable) || !errors.Is(err, ErrCredentialsInvalid) || errors.Is(err, ErrPurchaseUncertain) {
		t.Fatalf("CreateOrder = %v", err)
	}
	if h.invocations() != 0 {
		t.Fatal("凭据缺失时不应执行脚本")
	}
	// 必填项为空串同样拦下。
	b := newPluginForTest(t, `{"api_key":"k","api_secret":""}`)
	if _, err := b.GetOrder(context.Background(), "A1"); !errors.Is(err, ErrCredentialsInvalid) || h.invocations() != 0 {
		t.Fatalf("GetOrder = %v", err)
	}
}

func TestValidatePluginConnection(t *testing.T) {
	h := installFakeHost(t)
	ctx := context.Background()
	if err := ValidatePluginConnection(ctx, "plugin:dujiao-driver", `{"api_key":"k","api_secret":"s"}`); err != nil {
		t.Fatal(err)
	}
	if err := ValidatePluginConnection(ctx, "plugin:dujiao-driver", `{"api_key":"k","api_secret":"s","note":""}`); err != nil {
		t.Fatal(err)
	}
	for name, creds := range map[string]string{
		"非对象":    `["k","s"]`,
		"null":   `null`,
		"非 JSON": `api_key=k`,
		"值不是字符串": `{"api_key":1,"api_secret":"s"}`,
		"未声明的键":  `{"api_key":"k","api_secret":"s","merchant_no":"m"}`,
		"必填项缺失":  `{"api_key":"k"}`,
		"必填项为空":  `{"api_key":"k","api_secret":""}`,
	} {
		if err := ValidatePluginConnection(ctx, "plugin:dujiao-driver", creds); err == nil {
			t.Fatalf("%s 应被拒绝", name)
		}
	}
	if err := ValidatePluginConnection(ctx, "dujiao_next", `{"api_key":"k","api_secret":"s"}`); err == nil {
		t.Fatal("非插件驱动应被拒绝")
	}
	h.specErr = &pc.Error{Code: pc.Incompatible, Detail: "not_installed"}
	if err := ValidatePluginConnection(ctx, "plugin:dujiao-driver", `{"api_key":"k","api_secret":"s"}`); err == nil {
		t.Fatal("插件未安装应被拒绝")
	}
	if h.invocations() != 0 {
		t.Fatal("校验连接不应执行脚本")
	}
}

// Review Focus 5。
func TestPluginAdapterWithoutHostOrPlugin(t *testing.T) {
	h := installFakeHost(t)
	RegisterPluginHost(nil)
	if _, err := New("plugin:x", "https://up.example.com", Credentials{}, nil); !errors.Is(err, ErrDriverUnavailable) {
		t.Fatalf("未登记宿主: %v", err)
	}
	if err := ValidatePluginConnection(context.Background(), "plugin:x", `{}`); !errors.Is(err, ErrDriverUnavailable) {
		t.Fatalf("未登记宿主: %v", err)
	}
	RegisterPluginHost(h)

	a := newPluginForTest(t, `{"api_key":"k","api_secret":"s"}`)
	blocked := &pc.Error{Code: pc.Incompatible, Detail: "not_installed"}
	h.errs[pc.OpGetOrder] = blocked
	h.errs[pc.OpCreateOrder] = blocked
	if _, err := a.GetOrder(context.Background(), "A1"); !errors.Is(err, ErrDriverBlocked) {
		t.Fatalf("GetOrder = %v", err)
	}
	_, err := a.CreateOrder(context.Background(), CreateOrderReq{ProductCode: "7", Quantity: 1, DownstreamOrderNo: "PO-1"})
	if !errors.Is(err, ErrPurchaseRetryable) || !errors.Is(err, ErrDriverBlocked) {
		t.Fatalf("CreateOrder = %v", err)
	}
	// DriverSpec 本身失败（插件被卸载）时同样不执行脚本，按封禁处理。
	h.specErr = blocked
	calls := h.invocations()
	if _, err := a.GetOrder(context.Background(), "A1"); !errors.Is(err, ErrDriverBlocked) || h.invocations() != calls {
		t.Fatalf("GetOrder = %v", err)
	}
	h.specErr = &pc.Error{Code: pc.Unavailable, Detail: "plugin_disabled"}
	if _, err := a.GetOrder(context.Background(), "A1"); !errors.Is(err, ErrDriverUnavailable) || errors.Is(err, ErrDriverBlocked) {
		t.Fatalf("GetOrder = %v", err)
	}
	if _, err := New("plugin:", "https://up.example.com", Credentials{}, nil); err == nil {
		t.Fatal("空插件 ID 应被拒绝")
	}
}

func TestVerifyPluginCallback(t *testing.T) {
	h := installFakeHost(t)
	ctx := context.Background()
	in := CallbackInput{Method: "POST", Path: "/cb/1", RawQuery: "a=1", Headers: map[string]string{"X-Sig": "abc"}, Body: []byte(`{"order":"PO-1"}`)}
	h.replies[pc.OpVerifyCallback] = pc.Reply{Output: json.RawMessage(`{"orderNo":"PO-1","status":"delivered","cards":["K1"],"replayKey":"ts|sig"}`)}
	got, err := VerifyPluginCallback(ctx, "plugin:dujiao-driver", "https://up.example.com", `{"api_key":"k","api_secret":"s"}`, in)
	if err != nil {
		t.Fatal(err)
	}
	want := &CallbackResult{DownstreamOrderNo: "PO-1", Status: "delivered", Cards: []string{"K1"}, ReplayKey: "ts|sig"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%+v", got)
	}
	call := h.last(t, pc.OpVerifyCallback)
	assertJSON(t, "verifyCallback Input", call.Input, `{"method":"POST","path":"/cb/1","rawQuery":"a=1","headers":{"X-Sig":"abc"},"body":"{\"order\":\"PO-1\"}"}`)
	if call.BaseURL != "https://up.example.com" {
		t.Fatalf("BaseURL = %q", call.BaseURL)
	}

	h.replies[pc.OpVerifyCallback] = pc.Reply{Error: &pc.CallError{Code: pc.CodeNotSupported}}
	if _, err := VerifyPluginCallback(ctx, "plugin:dujiao-driver", "https://up.example.com", `{"api_key":"k","api_secret":"s"}`, in); !errors.Is(err, ErrNotSupported) {
		t.Fatalf("NOT_SUPPORTED = %v", err)
	}
	if _, err := VerifyPluginCallback(ctx, "dujiao_next", "https://up.example.com", `{}`, in); err == nil {
		t.Fatal("非插件驱动应报错")
	}
}
