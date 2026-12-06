package adapter

// 契约比对：同一个模拟上游同时喂给内置适配器与插件驱动（examples/plugins 下移植的脚本），逐项比较返回值。
// 比较规则：成功时 reflect.DeepEqual；失败时比较 errors.Is 命中的哨兵集合。
// 线格式表达不了、只能放宽的字段集中在 normalize* 函数里，逐项写明原因。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	supplyv1 "github.com/NovaWorks/zcard-next/server/api/supply/v1"
	"github.com/NovaWorks/zcard-next/server/internal/data"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent"
	"github.com/NovaWorks/zcard-next/server/internal/mods/catalog"
	invport "github.com/NovaWorks/zcard-next/server/internal/mods/inventory/port"
	"github.com/NovaWorks/zcard-next/server/internal/mods/supplier"
	"github.com/NovaWorks/zcard-next/server/internal/platform/crypto"
	"github.com/NovaWorks/zcard-next/server/internal/platform/db"
	"github.com/NovaWorks/zcard-next/server/internal/platform/pluginruntime/drivertest"
	khttp "github.com/go-kratos/kratos/v3/transport/http"
	_ "modernc.org/sqlite"
)

const parityExamples = "../../../../../examples/plugins/"

const (
	parityKey    = "parity-key"
	paritySecret = "parity-secret"
)

// seenRequest 是模拟上游收到的一次请求。
type seenRequest struct {
	Method, Path, Query, Body, ContentType string
	Headers                                http.Header
}

// recordingUpstream 记录收到的请求，再交给当前的应答函数（或下游处理器）。
type recordingUpstream struct {
	mu    sync.Mutex
	seen  []seenRequest
	reply func(r *http.Request, body []byte) (int, string)
	next  http.Handler
}

func (u *recordingUpstream) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	u.mu.Lock()
	u.seen = append(u.seen, seenRequest{Method: r.Method, Path: r.URL.EscapedPath(), Query: r.URL.RawQuery, Body: string(body), ContentType: r.Header.Get("Content-Type"), Headers: r.Header.Clone()})
	reply, next := u.reply, u.next
	u.mu.Unlock()
	if next != nil {
		r.Body = io.NopCloser(strings.NewReader(string(body)))
		next.ServeHTTP(w, r)
		return
	}
	status, payload := reply(r, body)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, payload)
}

// take 取出并清空已记录的请求。
func (u *recordingUpstream) take() []seenRequest {
	u.mu.Lock()
	defer u.mu.Unlock()
	out := u.seen
	u.seen = nil
	return out
}

func (u *recordingUpstream) respond(status int, payload string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.reply = func(*http.Request, []byte) (int, string) { return status, payload }
}

// usePluginHost 登记夹具宿主并放行回环地址，测试结束时清除。
func usePluginHost(t *testing.T, h *drivertest.Harness) {
	t.Helper()
	oldValidate := validateURL
	validateURL = func(string) error { return nil }
	RegisterPluginHost(h.Host())
	t.Cleanup(func() {
		RegisterPluginHost(nil)
		validateURL = oldValidate
	})
}

func parityCredsJSON() string {
	return fmt.Sprintf(`{"api_key":%q,"api_secret":%q}`, parityKey, paritySecret)
}

// paritySentinels 是比较失败结果时检查的哨兵错误。
var paritySentinels = []error{
	ErrProductDeleted, ErrProductUnavailable, ErrInsufficientBalance, ErrNoStock, ErrDuplicateSubmit, ErrRateLimited,
	ErrNotSupported, ErrCredentialsInvalid, ErrPurchaseRetryable, ErrPurchaseUncertain, ErrPurchaseFormInvalid,
}

func sentinelHits(err error) []string {
	var hits []string
	for _, s := range paritySentinels {
		if errors.Is(err, s) {
			hits = append(hits, s.Error())
		}
	}
	return hits
}

// sameOutcome 两边都成功时要求返回值完全相同；都失败时要求命中的哨兵相同。
func sameOutcome(t *testing.T, name string, builtin any, berr error, plugin any, perr error) {
	t.Helper()
	switch {
	case berr == nil && perr == nil:
		if !reflect.DeepEqual(builtin, plugin) {
			t.Errorf("%s: 返回值不同\n内置: %#v\n插件: %#v", name, builtin, plugin)
		}
	case berr != nil && perr != nil:
		if b, p := sentinelHits(berr), sentinelHits(perr); !slices.Equal(b, p) {
			t.Errorf("%s: 哨兵不同\n内置: %v (%v)\n插件: %v (%v)", name, b, berr, p, perr)
		}
	default:
		t.Errorf("%s: 一边成功一边失败\n内置: %v\n插件: %v", name, berr, perr)
	}
}

// normalizeStatus 把内置实现原样透传的上游状态收敛到线格式的状态集合。
// 放宽原因：线格式的订单状态是枚举（createOrder 只能是 delivered/pending），驱动必须把 paid 等受理状态写成 pending；
// 采购模块对 pending/paid/submitted/accepted/processing 的处理完全相同（data_submit.go、data_result.go）。
func normalizeStatus(s string, create bool) string {
	switch s {
	case "paid", "submitted", "accepted", "processing":
		return "pending"
	case "cancelled":
		return "canceled"
	}
	if create && s != "delivered" {
		return "pending"
	}
	return s
}

// normalizeList 放宽原因：插件包装器把 PageSize 记为请求的页大小，内置 dujiao 不填（0）、内置 zcard 取上游回显；
// 该字段没有使用方，且线格式不携带页大小。
func normalizeList(l *ProductList) {
	if l != nil {
		l.PageSize = 0
	}
}

// ---- 独角数卡 ----

const dujiaoProductsPage = `{"ok":true,"total":120,"includes_inactive":%s,"items":[
 {"id":7,"title":{"zh-CN":" 王者点券 ","en":"Coupon"},"description":{"zh-CN":"短描述"},"content":{"en-US":"Long <b>detail</b>"},
  "price_amount":"12.50","category_id":3,"images":["","https://img.example.com/7.png"],"is_active":true,
  "skus":[{"id":71,"sku_code":"S-71","price_amount":"12.5","stock_quantity":0,"is_active":true,"spec_values":{"面额":"10"}},
          {"id":72,"price_amount":"19.99","stock_quantity":9,"is_active":true},
          {"id":73,"sku_code":"OFF","price_amount":"1.00","stock_quantity":5,"is_active":false}]},
 {"id":8,"title":"旧版商品","price_amount":"0.99","category_id":"4","is_active":true,"stock_quantity":-1},
 {"id":9,"title":{"en":"Unlimited"},"description":"plain","price_amount":"5","is_active":false,
  "skus":[{"id":91,"price_amount":"5.00","stock_quantity":-1,"is_active":true},{"id":92,"price_amount":"6.00","stock_quantity":3,"is_active":true}]},
 {"id":10,"title":"规格全下架","price_amount":"3.30","is_active":true,"skus":[{"id":101,"price_amount":"3.30","stock_quantity":2,"is_active":false}]},
 {"id":11,"title":"库存未知","price_amount":"2.345","is_active":true,"skus":[{"id":111,"price_amount":"2.00","is_active":true}]}
]}`

func dujiaoUpstream(t *testing.T) (*recordingUpstream, *drivertest.Harness) {
	t.Helper()
	up := &recordingUpstream{}
	h := drivertest.New(t, parityExamples+"dujiao-driver/manifest.json", parityExamples+"dujiao-driver/main.js", up)
	usePluginHost(t, h)
	return up, h
}

func dujiaoPair(t *testing.T) (*recordingUpstream, *drivertest.Harness, Adapter, Adapter) {
	t.Helper()
	up, h := dujiaoUpstream(t)
	builtin := &dujiaoAdapter{protocol: "dujiao_next", creds: Credentials{APIKey: parityKey, APISecret: paritySecret}, t: newTransportWithClient(h.BaseURL(), nil, nil, http.DefaultClient)}
	plugin, err := New("plugin:dujiao-driver", h.BaseURL(), mustCreds(t, parityCredsJSON()), nil)
	if err != nil {
		t.Fatal(err)
	}
	return up, h, builtin, plugin
}

// sameDujiaoRequests 两边发给上游的请求在方法、路径、查询串、请求体、Content-Type 与 Api-Key 上一致；
// 签名头各自按自己的时间戳用内置的 DujiaoSign 重算后必须相同。
func sameDujiaoRequests(t *testing.T, name string, builtin, plugin []seenRequest) {
	t.Helper()
	if len(builtin) != len(plugin) {
		t.Errorf("%s: 请求数不同 内置 %d 插件 %d", name, len(builtin), len(plugin))
		return
	}
	for i := range builtin {
		b, p := builtin[i], plugin[i]
		if b.Method != p.Method || b.Path != p.Path || b.Query != p.Query || b.Body != p.Body || b.ContentType != p.ContentType ||
			b.Headers.Get("Dujiao-Next-Api-Key") != p.Headers.Get("Dujiao-Next-Api-Key") {
			t.Errorf("%s: 第 %d 个请求不同\n内置: %s %s?%s %s\n插件: %s %s?%s %s", name, i, b.Method, b.Path, b.Query, b.Body, p.Method, p.Path, p.Query, p.Body)
		}
		for side, r := range map[string]seenRequest{"内置": b, "插件": p} {
			ts := r.Headers.Get("Dujiao-Next-Timestamp")
			if _, err := strconv.ParseInt(ts, 10, 64); err != nil {
				t.Errorf("%s: %s时间戳 %q", name, side, ts)
			}
			path := strings.SplitN(r.Path, "?", 2)[0]
			if want := DujiaoSign(paritySecret, r.Method, path, ts, []byte(r.Body)); r.Headers.Get("Dujiao-Next-Signature") != want {
				t.Errorf("%s: %s签名与重算结果不同", name, side)
			}
		}
	}
}

func TestDujiaoDriverParity(t *testing.T) {
	up, _, builtin, plugin := dujiaoPair(t)
	bctx := withoutRetries(context.Background()) // 内置传输只发一次，与驱动不自动重试一致
	ctx := context.Background()

	// each 先跑内置再跑插件，返回两边各自发出的请求。
	each := func(name string, run func(a Adapter, ctx context.Context) (any, error)) {
		t.Helper()
		bv, berr := run(builtin, bctx)
		breqs := up.take()
		pv, perr := run(plugin, ctx)
		preqs := up.take()
		sameOutcome(t, name, bv, berr, pv, perr)
		sameDujiaoRequests(t, name, breqs, preqs)
	}

	up.respond(200, `{"ok":true,"site_name":"Dujiao Next","protocol_version":"1.2","balance":"123.45","currency":"CNY"}`)
	each("Ping", func(a Adapter, ctx context.Context) (any, error) { return a.Ping(ctx) })

	up.respond(200, `{"ok":true,"categories":[{"id":1,"name":{"zh-CN":"游戏","en":"Games"},"parent_id":0},{"id":2,"name":" 点卡 ","parent_id":1},{"id":"3","name":{"en":"Gift"}}]}`)
	each("ListCategories", func(a Adapter, ctx context.Context) (any, error) { return a.ListCategories(ctx) })
	up.respond(404, `{"ok":false,"error_code":"not_found"}`)
	each("ListCategories 旧版 404", func(a Adapter, ctx context.Context) (any, error) { return a.ListCategories(ctx) })

	up.mu.Lock()
	up.reply = func(r *http.Request, _ []byte) (int, string) {
		echo := strconv.FormatBool(r.URL.Query().Get("include_inactive") == "true")
		return 200, fmt.Sprintf(dujiaoProductsPage, echo)
	}
	up.mu.Unlock()
	for _, args := range []struct {
		page     int
		inactive bool
	}{{1, true}, {2, false}} {
		each(fmt.Sprintf("ListProducts(%d, 50, %v)", args.page, args.inactive), func(a Adapter, ctx context.Context) (any, error) {
			l, err := a.ListProducts(ctx, args.page, 50, args.inactive)
			normalizeList(l)
			return l, err
		})
	}

	const detail = `{"ok":true,"product":{"id":7,"is_active":%s,"skus":[{"id":71,"is_active":true,"stock_quantity":0},{"id":72,"is_active":true,"stock_quantity":9}]}}`
	for _, tc := range []struct {
		name, sku string
		status    int
		payload   string
	}{
		{"GetStock 有库存", "72", 200, fmt.Sprintf(detail, "true")},
		{"GetStock 商品汇总", "", 200, fmt.Sprintf(detail, "true")},
		{"GetStock SKU 无库存", "71", 200, fmt.Sprintf(detail, "true")},
		{"GetStock 商品下架", "72", 200, fmt.Sprintf(detail, "false")},
		{"GetStock 商品不存在", "72", 404, `{"ok":false,"error_code":"product_not_found","error_message":"product not found"}`},
		{"GetStock 限流", "72", 429, `{"error_code":"rate_limited"}`},
	} {
		up.respond(tc.status, tc.payload)
		each(tc.name, func(a Adapter, ctx context.Context) (any, error) { return a.GetStock(ctx, "7", tc.sku) })
	}

	req := CreateOrderReq{ProductCode: "7", UpstreamSKU: "72", Quantity: 2, DownstreamOrderNo: "DN-1", TraceID: "trace-1", CallbackURL: "https://shop.example.com/cb?a=1&b=<2>"}
	for _, tc := range []struct {
		name    string
		status  int
		payload string
		// pluginHits 非空时表示驱动按任务约定的错误规则与内置实现有意不同，断言插件命中这些哨兵、内置命中 builtinHits。
		builtinHits, pluginHits []error
		// pluginMsg 非空时还要求插件路径的错误消息包含这些文字。
		pluginMsg []string
	}{
		{name: "CreateOrder 即时交付", status: 200, payload: `{"ok":true,"order_id":88,"order_no":"DJ88","status":"delivered","amount":"39.98"}`},
		{name: "CreateOrder 排队中", status: 200, payload: `{"ok":true,"order_id":89,"order_no":"DJ89","status":"paid","amount":"39.98"}`},
		{name: "CreateOrder 余额不足", status: 402, payload: `{"ok":false,"error_code":"insufficient_balance","error_message":"余额不足"}`},
		{name: "CreateOrder 扣款失败", status: 200, payload: `{"ok":false,"error_code":"payment_failed","status":"canceled"}`},
		{name: "CreateOrder 无库存", status: 409, payload: `{"ok":false,"error_code":"insufficient_stock","error_message":"库存不足"}`},
		{name: "CreateOrder 商品下架", status: 400, payload: `{"ok":false,"error_code":"product_unavailable"}`},
		{name: "CreateOrder 限流", status: 429, payload: `{"error_code":"rate_limited"}`,
			builtinHits: []error{ErrRateLimited}, pluginHits: []error{ErrRateLimited, ErrPurchaseRetryable}},
		{name: "CreateOrder 上游 500", status: 500, payload: `{"error_code":"internal"}`,
			builtinHits: []error{}, pluginHits: []error{ErrPurchaseUncertain}},
		{name: "CreateOrder 响应不是 JSON", status: 200, payload: `<html>gateway</html>`,
			builtinHits: []error{ErrRateLimited}, pluginHits: []error{ErrPurchaseUncertain}},
		// 有意的差异（台账裁定 R25）：线格式没有“购买资料无效”错误码，驱动抛未受理可重试，并在消息里写明原因与上游错误码。
		{name: "CreateOrder 购买资料无效", status: 400, payload: `{"ok":false,"error_code":"bad_request","error_message":"form"}`,
			builtinHits: []error{ErrPurchaseFormInvalid}, pluginHits: []error{ErrPurchaseRetryable}, pluginMsg: []string{"上游拒绝：购买资料无效", "bad_request"}},
		// 有意的差异（台账裁定 R25）：没有错误码的一般 4xx，内置是普通错误，驱动抛未受理可重试并写明 HTTP 状态。
		{name: "CreateOrder 一般 4xx", status: 403, payload: `{"message":"forbidden"}`,
			builtinHits: []error{}, pluginHits: []error{ErrPurchaseRetryable}, pluginMsg: []string{"上游拒绝：HTTP 403"}},
	} {
		up.respond(tc.status, tc.payload)
		run := func(a Adapter, ctx context.Context) (any, error) {
			r, err := a.CreateOrder(ctx, req)
			if r != nil {
				r.Status = normalizeStatus(r.Status, true)
			}
			return r, err
		}
		if tc.pluginHits == nil {
			each(tc.name, run)
			continue
		}
		_, berr := run(builtin, bctx)
		breqs := up.take()
		_, perr := run(plugin, ctx)
		preqs := up.take()
		sameDujiaoRequests(t, tc.name, breqs, preqs)
		if !slices.Equal(sentinelHits(berr), errorNames(tc.builtinHits)) || !slices.Equal(sentinelHits(perr), errorNames(tc.pluginHits)) {
			t.Errorf("%s: 内置 %v (%v) 插件 %v (%v)", tc.name, sentinelHits(berr), berr, sentinelHits(perr), perr)
		}
		for _, m := range tc.pluginMsg {
			if perr == nil || !strings.Contains(perr.Error(), m) {
				t.Errorf("%s: 插件错误消息缺少 %q: %v", tc.name, m, perr)
			}
		}
	}

	// 重复订单号：上游按 downstream_order_no 幂等，返回同一订单；两边各连下两次，上游收到的幂等字段完全相同。
	up.respond(200, `{"ok":true,"order_id":88,"order_no":"DJ88","status":"paid","amount":"39.98"}`)
	var orderNos []string
	for _, a := range []struct {
		ad  Adapter
		ctx context.Context
	}{{builtin, bctx}, {plugin, ctx}} {
		var results []*CreateOrderResult
		for range 2 {
			r, err := a.ad.CreateOrder(a.ctx, req)
			if err != nil {
				t.Fatalf("重复下单: %v", err)
			}
			r.Status = normalizeStatus(r.Status, true)
			results = append(results, r)
		}
		if !reflect.DeepEqual(results[0], results[1]) {
			t.Errorf("重复下单结果不同: %+v %+v", results[0], results[1])
		}
		for _, r := range up.take() {
			var body struct {
				DownstreamOrderNo string `json:"downstream_order_no"`
			}
			if err := json.Unmarshal([]byte(r.Body), &body); err != nil {
				t.Fatal(err)
			}
			orderNos = append(orderNos, body.DownstreamOrderNo)
		}
	}
	if !slices.Equal(orderNos, []string{"DN-1", "DN-1", "DN-1", "DN-1"}) {
		t.Errorf("上游收到的幂等字段 %v", orderNos)
	}

	for _, tc := range []struct{ name, payload string }{
		{"GetOrder 已交付带卡密", `{"ok":true,"order_id":88,"order_no":"DJ88","status":"paid","amount":"39.98","fulfillment":{"type":"auto","status":"delivered","payload":"CARD-A\nCARD-B\r\n  CARD-C  \r\n\n"}}`},
		{"GetOrder 处理中", `{"ok":true,"order_id":88,"status":"paid","amount":"39.98"}`},
		{"GetOrder 已退款", `{"ok":true,"order_id":88,"status":"refunded","amount":"39.98","fulfillment":{"status":"delivered","payload":"OLD-CARD"}}`},
	} {
		up.respond(200, tc.payload)
		each(tc.name, func(a Adapter, ctx context.Context) (any, error) {
			d, err := a.GetOrder(ctx, "88")
			if d != nil {
				d.Status = normalizeStatus(d.Status, false)
			}
			return d, err
		})
	}

	berr := builtin.RefundOrder(bctx, "88")
	perr := plugin.RefundOrder(ctx, "88")
	if !errors.Is(berr, ErrNotSupported) || !errors.Is(perr, ErrNotSupported) || len(up.take()) != 0 {
		t.Errorf("RefundOrder: 内置 %v 插件 %v", berr, perr)
	}
}

func errorNames(errs []error) []string {
	var out []string
	for _, s := range paritySentinels {
		if slices.Contains(errs, s) {
			out = append(out, s.Error())
		}
	}
	return out
}

// ---- 回调验签（期望值按 data_callback_verify.go 的 verifyDujiaoCallback / verifyZcardCallback 写成表；
// mods/supply 包的 TestPluginCallbackMatchesBuiltin 用同一张表同时调用两边）----

type callbackCase struct {
	Name, Driver, Path, RawQuery, Body, Signature string
	Skew                                          int64
	Tamper                                        bool
	Want                                          *struct {
		OrderNo, Status string
		Amount          int64
		Cards           []string
	}
}

func loadCallbackCases(t *testing.T, driver string) []callbackCase {
	t.Helper()
	raw, err := os.ReadFile("testdata/plugin_callback_cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var all []callbackCase
	if err = json.Unmarshal(raw, &all); err != nil {
		t.Fatal(err)
	}
	var out []callbackCase
	for _, c := range all {
		if c.Driver == driver {
			out = append(out, c)
		}
	}
	return out
}

// signCallback 按用例构造带签名的回调，返回小写键的请求头与请求体。
func signCallback(c callbackCase) (map[string]string, []byte) {
	secret := paritySecret
	if c.Signature == "wrong-secret" {
		secret = "not-the-secret"
	}
	body := []byte(c.Body)
	ts := strconv.FormatInt(time.Now().Unix()-c.Skew, 10)
	var headers map[string]string
	if c.Driver == "dujiao" {
		headers = map[string]string{
			"dujiao-next-api-key": parityKey, "dujiao-next-timestamp": ts,
			"dujiao-next-signature": DujiaoSign(secret, "POST", "/api/v1/upstream/callback", ts, body),
		}
	} else {
		nonce := "nonce-" + strconv.Itoa(len(c.Name)) + "-" + ts
		sig := ZCardSign(secret, "POST", c.Path, c.RawQuery, ts, nonce, body)
		if c.Signature == "legacy" {
			sig = HmacSHA256Hex(secret, strings.Join([]string{"POST", c.Path, ts, nonce, md5Hex(body)}, "\n"))
		}
		headers = map[string]string{"x-supply-key": parityKey, "x-supply-timestamp": ts, "x-supply-nonce": nonce, "x-supply-signature": sig}
	}
	if c.Tamper {
		body = slices.Clone(body)
		body[len(body)-2]++
	}
	return headers, body
}

func checkCallbackCases(t *testing.T, driver, baseURL string) {
	t.Helper()
	for _, c := range loadCallbackCases(t, driver) {
		headers, body := signCallback(c)
		got, err := VerifyPluginCallback(context.Background(), "plugin:"+driver+"-driver", baseURL, parityCredsJSON(),
			CallbackInput{Method: "POST", Path: c.Path, RawQuery: c.RawQuery, Headers: headers, Body: body})
		if c.Want == nil {
			if err == nil {
				t.Errorf("%s: 应验签失败，得到 %+v", c.Name, got)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", c.Name, err)
			continue
		}
		if got.DownstreamOrderNo != c.Want.OrderNo || got.Status != c.Want.Status || got.Amount != c.Want.Amount || !slices.Equal(got.Cards, c.Want.Cards) {
			t.Errorf("%s: 得到 %+v", c.Name, got)
		}
		if got.ReplayKey != headers[driverTimestampHeader(driver)]+"|"+headers[driverSignatureHeader(driver)] {
			t.Errorf("%s: replayKey %q", c.Name, got.ReplayKey)
		}
	}
}

func driverTimestampHeader(driver string) string {
	if driver == "dujiao" {
		return "dujiao-next-timestamp"
	}
	return "x-supply-timestamp"
}

func driverSignatureHeader(driver string) string {
	if driver == "dujiao" {
		return "dujiao-next-signature"
	}
	return "x-supply-signature"
}

func TestDujiaoCallbackParity(t *testing.T) {
	_, h := dujiaoUpstream(t)
	checkCallbackCases(t, "dujiao", h.BaseURL())
}

// ---- ZCard 供货 ----

// parityInventory 每次预留都给出新的卡号；parityCards 按卡号生成卡密。
type parityInventory struct {
	invport.Inventory
	mu   sync.Mutex
	next uint64
}

func (i *parityInventory) Reserve(_ context.Context, _ uint64, items []invport.ReserveItem) (*invport.Reservation, error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	res := &invport.Reservation{}
	for _, it := range items {
		for range it.Quantity {
			i.next++
			res.Cards = append(res.Cards, invport.ReservedCard{CardID: i.next, Locked: true})
		}
	}
	return res, nil
}

func (*parityInventory) MarkUsed(context.Context, []uint64, uint64) error { return nil }

func (*parityInventory) Stock(context.Context, uint64, uint64) (int64, error) { return 8, nil }

type parityCards struct{}

func (parityCards) Contents(_ context.Context, ids []uint64, _, _ uint64) ([]string, error) {
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		out = append(out, fmt.Sprintf("CARD-%d", id))
	}
	return out, nil
}

// normalizeZCardProducts 放宽原因（线格式没有对应字段，均为内置 zcard 的取值规范化）：
// ProductKind "standard"、DeliveryKind "card" 是空值的默认口径，插件路径给空串（与内置 dujiao 相同）；
// SMSProduct 内置给空映射，插件路径为 nil。
func normalizeZCardProducts(l *ProductList) {
	normalizeList(l)
	if l == nil {
		return
	}
	for i := range l.Items {
		p := &l.Items[i]
		if p.ProductKind == "standard" {
			p.ProductKind = ""
		}
		if p.DeliveryKind == "card" {
			p.DeliveryKind = ""
		}
		if len(p.SMSProduct) == 0 {
			p.SMSProduct = nil
		}
	}
}

func TestZCardDriverParity(t *testing.T) {
	ctx := context.Background()
	handle, err := db.SQLite.Open("file:plugin-parity?mode=memory&cache=shared&_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	defer handle.Close()
	client := ent.NewClient(ent.Driver(entsql.OpenDB(dialect.SQLite, handle)))
	if err := client.Schema.Create(ctx); err != nil {
		t.Fatal(err)
	}
	d := &data.Data{Client: client, DB: handle, Dialect: db.SQLite}
	box, _ := crypto.NewBox(make([]byte, 32))
	repo := supplier.NewSupplierRepoImpl(d, box)
	acc, err := repo.CreateAccount(ctx, "parity", parityKey, paritySecret, "", "zcard", "parity")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = repo.ReviewAccount(ctx, acc.ID, true, ""); err != nil {
		t.Fatal(err)
	}
	if err = repo.Recharge(ctx, acc.ID, 100000, "parity-recharge", ""); err != nil {
		t.Fatal(err)
	}
	client.Category.Create().SetID(7).SetName("Parity category").SaveX(ctx)
	client.Product.Create().SetID(1).SetCategoryID(7).SetName("Parity product").SetSlug("parity").SetPrice(1234).SetStatus(1).SaveX(ctx)
	svc := supplier.NewSupplyAPIService(repo, catalog.NewProductRepoImpl(d, nil), &parityInventory{}, parityCards{}, nil, nil, nil)
	server := khttp.NewServer(khttp.Filter(supplier.SupplyAuthFilter(repo, 0)))
	supplyv1.RegisterSupplyServiceHTTPServer(server, svc)

	up := &recordingUpstream{next: server}
	h := drivertest.New(t, parityExamples+"zcard-driver/manifest.json", parityExamples+"zcard-driver/main.js", up)
	usePluginHost(t, h)
	generic, err := newZCard(h.BaseURL()+"/api/supply", Credentials{APIKey: parityKey, APISecret: paritySecret}, []int{0})
	if err != nil {
		t.Fatal(err)
	}
	builtin := generic.(*zCardAdapter)
	builtin.t.client = http.DefaultClient
	plugin, err := New("plugin:zcard-driver", h.BaseURL()+"/api/supply", mustCreds(t, parityCredsJSON()), nil)
	if err != nil {
		t.Fatal(err)
	}
	bctx := withoutRetries(ctx)

	bp, berr := builtin.Ping(bctx)
	pp, perr := plugin.Ping(ctx)
	if bp != nil {
		// 放宽原因：线格式的 ping 输出没有 capabilities 字段（内置 zcard 透传上游能力列表）。
		bp.Capabilities = nil
	}
	sameOutcome(t, "Ping", bp, berr, pp, perr)
	if pp == nil || pp.Balance != 100000 || pp.Currency != "CNY" {
		t.Errorf("Ping = %+v", pp)
	}

	bc, berr := builtin.ListCategories(bctx)
	pcs, perr := plugin.ListCategories(ctx)
	sameOutcome(t, "ListCategories", bc, berr, pcs, perr)

	bl, berr := builtin.ListProducts(bctx, 1, 50, true)
	pl, perr := plugin.ListProducts(ctx, 1, 50, true)
	normalizeZCardProducts(bl)
	normalizeZCardProducts(pl)
	sameOutcome(t, "ListProducts", bl, berr, pl, perr)
	if pl == nil || len(pl.Items) != 1 || pl.Items[0].FactoryPrice != 1234 {
		t.Errorf("ListProducts = %+v", pl)
	}

	bs, berr := builtin.GetStock(bctx, "1", "")
	ps, perr := plugin.GetStock(ctx, "1", "")
	sameOutcome(t, "GetStock", bs, berr, ps, perr)

	// 同一个订单号：内置先下单，插件再下一次得到上游的幂等回放，两边结果必须完全相同。
	req := CreateOrderReq{ProductCode: "1", Quantity: 2, DownstreamOrderNo: "ZC-PARITY-1", TraceID: "trace-zc"}
	bo, berr := builtin.CreateOrder(bctx, req)
	po, perr := plugin.CreateOrder(ctx, req)
	sameOutcome(t, "CreateOrder", bo, berr, po, perr)
	if po == nil || po.Status != "delivered" || po.Amount != 2468 || len(po.Cards) != 2 {
		t.Fatalf("CreateOrder = %+v %v", po, perr)
	}
	reqs := up.take()
	var bodies []string
	for _, r := range reqs {
		if r.Method == http.MethodPost && r.Path == "/api/supply/orders" {
			bodies = append(bodies, r.Body)
		}
	}
	if len(bodies) != 2 || bodies[0] != bodies[1] {
		t.Errorf("两边的下单请求体不同: %q", bodies)
	}

	bd, berr := builtin.GetOrder(bctx, bo.UpstreamOrderID)
	pd, perr := plugin.GetOrder(ctx, po.UpstreamOrderID)
	sameOutcome(t, "GetOrder", bd, berr, pd, perr)

	// 退款：两边各退一笔已扣款未交付的订单，都成功，余额变化相同。
	refundable := func(no string) string {
		o, err := repo.CreateSupplyOrder(ctx, acc.ID, no, []map[string]any{{"product_id": uint64(1), "quantity": 1}}, 1234)
		if err != nil {
			t.Fatal(err)
		}
		if err = repo.LedgerEntry(ctx, acc.ID, o.ID, "supply_pay", -1234, fmt.Sprintf("supply_order_id:%d:pay", o.ID), "parity"); err != nil {
			t.Fatal(err)
		}
		if err = repo.MarkSupplyOrderPaid(ctx, o.ID); err != nil {
			t.Fatal(err)
		}
		return strconv.FormatUint(o.ID, 10)
	}
	balance := func() int64 {
		b, err := repo.BalanceOf(ctx, acc.ID)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	builtinOrder, pluginOrder := refundable("ZC-REFUND-B"), refundable("ZC-REFUND-P")
	before := balance()
	if err := builtin.RefundOrder(bctx, builtinOrder); err != nil {
		t.Fatalf("内置退款: %v", err)
	}
	mid := balance()
	if err := plugin.RefundOrder(ctx, pluginOrder); err != nil {
		t.Fatalf("插件退款: %v", err)
	}
	after := balance()
	if mid-before != 1234 || after-mid != mid-before {
		t.Errorf("余额变化: 内置 %d 插件 %d", mid-before, after-mid)
	}
	// 已交付的订单不能退款：两边都失败。
	sameOutcome(t, "RefundOrder 已交付", nil, builtin.RefundOrder(bctx, bo.UpstreamOrderID), nil, plugin.RefundOrder(ctx, po.UpstreamOrderID))

	checkCallbackCases(t, "zcard", h.BaseURL())
}
