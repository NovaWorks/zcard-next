package drivertest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"

	pc "github.com/NovaWorks/zcard-next/server/internal/platform/plugincontract"
	"github.com/NovaWorks/zcard-next/server/internal/platform/pluginruntime"
)

const examples = "../../../../../examples/plugins/"

func readExampleManifest(t *testing.T, path string) pc.Manifest {
	t.Helper()
	raw, err := os.ReadFile(examples + path)
	if err != nil {
		t.Fatal(err)
	}
	var m pc.Manifest
	if err = json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestExampleManifestsAreValid(t *testing.T) {
	for _, p := range []string{
		"member-purchase-gate/manifest.json", "member-purchase-gate/0.1.1/manifest.json",
		"dujiao-driver/manifest.json", "zcard-driver/manifest.json", "sdk/driver-skeleton/manifest.json",
		"sdk/ui-skeleton/manifest.json", "inject-demo/manifest.json", "telegram-support/manifest.json",
	} {
		raw, err := os.ReadFile(examples + p)
		if err != nil {
			t.Fatal(err)
		}
		if err = pc.Validate(pc.ManifestKind, raw); err != nil {
			t.Errorf("%s: %v", p, err)
		}
	}
}

// 验收 1 的前半：0.1.1 在两条发行线上都兼容，0.1.0 的脚本原样可用。
func TestGate011OnBothReleaseLines(t *testing.T) {
	m := readExampleManifest(t, "member-purchase-gate/0.1.1/manifest.json")
	for _, core := range []string{"1.2.89", "1.2.144", "2.0.19", "2.9.0"} {
		if _, err := pc.CheckCompatibility(m, pc.CurrentHost(core, true)); err != nil {
			t.Fatalf("%s: %v", core, err)
		}
		// 只支持接口版本 1 的旧宿主同样接受（0.1.1 仍是 v1 清单）：
		old := pc.Host{CoreVersion: core, APIVersion: "1", Capabilities: map[string]bool{pc.HookOrderPreCreate: true}, UIExtensions: map[string]bool{pc.ProductEditor: true}}
		if _, err := pc.CheckCompatibility(m, old); err != nil {
			t.Fatalf("旧宿主 %s: %v", core, err)
		}
	}
	// 数据与断言都和 runtime_test.go 的 TestP2SampleContractMatrix 相同，只是改用 0.1.1 清单经 PrepareManifest 准备。
	source, err := os.ReadFile(examples + "member-purchase-gate/main.js")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile("../../plugincontract/testdata/business-cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		ID           string    `json:"id"`
		Input        pc.Input  `json:"input"`
		Availability string    `json:"availability"`
		Expected     pc.Reason `json:"expected"`
	}
	if err = json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(source)
	r, err := pluginruntime.NewEngine().PrepareManifest(context.Background(), hex.EncodeToString(sum[:]), string(source), m)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range cases {
		if tc.Availability != "ready" {
			continue
		}
		t.Run(tc.ID, func(t *testing.T) {
			out, err := r.Evaluate(context.Background(), tc.Input)
			if err != nil || out.Reason != tc.Expected || out.Allow != (tc.Expected == pc.OK) {
				t.Fatalf("sample contract mismatch: %+v %v", out, err)
			}
		})
	}
}

func TestSkeletonAndExampleDriversPrepare(t *testing.T) {
	for _, dir := range []string{"sdk/driver-skeleton", "dujiao-driver", "zcard-driver"} {
		t.Run(dir, func(t *testing.T) {
			h := New(t, examples+dir+"/manifest.json", examples+dir+"/main.js", http.NotFoundHandler())
			if h.Manifest().Driver == nil || h.BaseURL() == "" {
				t.Fatal("夹具没有带回清单或上游地址")
			}
		})
	}
}

// 台账裁定 R25 (a)：带购买表单的商品驱动传不了资料，独角数卡驱动比照 ZCard 驱动直接跳过；同页其余商品不受影响，
// total 与 hasMore 仍按上游分页口径给出。
func TestDujiaoDriverSkipsFormProducts(t *testing.T) {
	upstream := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"ok":true,"total":75,"includes_inactive":true,"items":[
		 {"id":18,"title":"带表单","price_amount":"1.00","is_active":true,"manual_form_schema":{"fields":[{"key":"x_handle","type":"text","label":"账号","required":true}]},"skus":[{"id":19,"is_active":true,"stock_quantity":3}]},
		 {"id":20,"title":"空表单","price_amount":"2.00","is_active":true,"manual_form_schema":{"fields":[]},"stock_quantity":5},
		 {"id":21,"title":"无表单","price_amount":"3.00","is_active":true,"stock_quantity":7}]}`)
	})
	h := New(t, examples+"dujiao-driver/manifest.json", examples+"dujiao-driver/main.js", upstream)
	reply, err := h.Call(pc.OpListProducts, map[string]string{"api_key": "k", "api_secret": "s"}, pc.SupplyListInput{Page: 1, PageSize: 50, IncludeInactive: true})
	if err != nil || reply.Error != nil {
		t.Fatalf("%+v %v", reply, err)
	}
	out := new(pc.SupplyProducts)
	if err = pc.DecodeSupplyOutput(pc.OpListProducts, reply.Output, out); err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, p := range out.Items {
		ids = append(ids, p.ID)
	}
	if strings.Join(ids, ",") != "20,21" || out.Total != 75 || !out.HasMore || !out.IncludesInactive || out.Items[1].Stock != 7 {
		t.Fatalf("商品 %v total=%d hasMore=%v", ids, out.Total, out.HasMore)
	}
}

// 台账裁定 R25 (b)：上游以资料或规格无效拒绝、或没有错误码的一般 4xx，驱动抛 PURCHASE_NOT_ACCEPTED，
// 消息写明原因与上游错误码，不带响应体。
func TestDriversNamePurchaseRejections(t *testing.T) {
	const secretBody = "RESPONSE-BODY-MARKER"
	for _, tc := range []struct {
		driver, name string
		status       int
		payload      string
		want         string
	}{
		{"dujiao-driver", "bad_request", 400, `{"ok":false,"error_code":"bad_request","error_message":"` + secretBody + `"}`, "上游拒绝：购买资料无效（bad_request）"},
		{"dujiao-driver", "ok=false bad_request", 200, `{"ok":false,"error_code":"bad_request","error_message":"` + secretBody + `"}`, "上游拒绝：购买资料无效（bad_request）"},
		{"dujiao-driver", "一般 4xx", 403, `{"message":"` + secretBody + `"}`, "上游拒绝：HTTP 403"},
		{"zcard-driver", "supply.FORM_INVALID", 400, `{"code":400,"reason":"supply.FORM_INVALID","message":"` + secretBody + `"}`, "上游拒绝：购买资料无效（supply.form_invalid）"},
		{"zcard-driver", "supply.SKU_REQUIRED", 400, `{"code":400,"reason":"supply.SKU_REQUIRED","message":"` + secretBody + `"}`, "上游拒绝：购买资料无效（supply.sku_required）"},
		{"zcard-driver", "一般 4xx", 404, `{"message":"` + secretBody + `"}`, "上游拒绝：HTTP 404"},
	} {
		t.Run(tc.driver+" "+tc.name, func(t *testing.T) {
			upstream := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.payload)
			})
			h := New(t, examples+tc.driver+"/manifest.json", examples+tc.driver+"/main.js", upstream)
			reply, err := h.Call(pc.OpCreateOrder, map[string]string{"api_key": "k", "api_secret": "s"}, pc.SupplyOrderInput{ProductID: "7", SKUID: "72", Quantity: 1, OrderNo: "R25"})
			if err != nil || reply.Error == nil || reply.Error.Code != pc.CodePurchaseNotAccepted || reply.Error.Message != tc.want {
				t.Fatalf("%+v %+v %v", reply, reply.Error, err)
			}
		})
	}
}

// 验收 8 的全链路。
func TestDujiaoDriverKeepsBigOrderIDs(t *testing.T) {
	const big = "9007199254740993"
	var mu sync.Mutex
	var queried string
	upstream := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/upstream/orders":
			fmt.Fprint(w, `{"ok":true,"order_id":`+big+`,"order_no":"DJ1","status":"paid","amount":"1.00"}`)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v1/upstream/orders/"):
			mu.Lock()
			queried = r.URL.RequestURI()
			mu.Unlock()
			fmt.Fprint(w, `{"ok":true,"order_id":`+big+`,"status":"paid","amount":"1.00"}`)
		default:
			http.NotFound(w, r)
		}
	})
	h := New(t, examples+"dujiao-driver/manifest.json", examples+"dujiao-driver/main.js", upstream)
	creds := map[string]string{"api_key": "k", "api_secret": "s"}
	reply, err := h.Call(pc.OpCreateOrder, creds, pc.SupplyOrderInput{ProductID: "7", SKUID: "72", Quantity: 1, OrderNo: "big-1"})
	if err != nil || reply.Error != nil {
		t.Fatalf("%+v %v", reply, err)
	}
	created := new(pc.SupplyOrder)
	if err = pc.DecodeSupplyOutput(pc.OpCreateOrder, reply.Output, created); err != nil || created.UpstreamOrderID != big {
		t.Fatalf("下单输出的订单号 %q %v", created.UpstreamOrderID, err)
	}
	reply, err = h.Call(pc.OpGetOrder, creds, pc.SupplyOrderQuery{UpstreamOrderID: created.UpstreamOrderID})
	if err != nil || reply.Error != nil {
		t.Fatalf("%+v %v", reply, err)
	}
	got := new(pc.SupplyOrder)
	if err = pc.DecodeSupplyOutput(pc.OpGetOrder, reply.Output, got); err != nil || got.UpstreamOrderID != big {
		t.Fatalf("查单输出的订单号 %q %v", got.UpstreamOrderID, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if queried != "/api/v1/upstream/orders/"+big {
		t.Fatalf("上游收到的查询 %q", queried)
	}
}

// M3：骨架的下单与两个正式驱动同口径——响应缺订单号抛 PURCHASE_UNCERTAIN（不把 "undefined" 记成已提交），
// 4xx 的消息写成“上游拒绝：HTTP …”。
func TestSkeletonCreateOrderMatchesDrivers(t *testing.T) {
	for _, tc := range []struct {
		name    string
		status  int
		payload string
		code    string
		want    string
	}{
		{"缺订单号", 200, `{"delivered":false,"amount_cents":100}`, pc.CodePurchaseUncertain, "下单响应缺少订单号"},
		{"订单号为 null", 200, `{"order_id":null,"delivered":false,"amount_cents":100}`, pc.CodePurchaseUncertain, "下单响应缺少订单号"},
		{"一般 4xx", 403, `{"message":"RESPONSE-BODY-MARKER"}`, pc.CodePurchaseNotAccepted, "上游拒绝：HTTP 403"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.payload)
			})
			h := New(t, examples+"sdk/driver-skeleton/manifest.json", examples+"sdk/driver-skeleton/main.js", upstream)
			reply, err := h.Call(pc.OpCreateOrder, map[string]string{"api_key": "k"}, pc.SupplyOrderInput{ProductID: "7", Quantity: 1, OrderNo: "M3"})
			if err != nil || reply.Error == nil || reply.Error.Code != tc.code || reply.Error.Message != tc.want {
				t.Fatalf("%+v %+v %v", reply, reply.Error, err)
			}
		})
	}
}
