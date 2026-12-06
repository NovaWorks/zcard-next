package plugincontract

import (
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestDriverOperations(t *testing.T) {
	got := DriverOperations(DriverSpec{Optional: []string{OptionalRefund}})
	want := []string{OpPing, OpListProducts, OpGetStock, OpCreateOrder, OpGetOrder, OpRefundOrder}
	if !slices.Equal(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
	all := DriverOperations(DriverSpec{Optional: []string{OptionalCallback, OptionalCategories, OptionalRefund}})
	if len(all) != 8 || !slices.Contains(all, OpListCategories) || !slices.Contains(all, OpVerifyCallback) {
		t.Fatalf("全部可选项: %v", all)
	}
	if !RestrictedOperation(CapabilitySupplyAdapter, OpGetOrder) || !RestrictedOperation(CapabilitySupplyAdapter, OpVerifyCallback) ||
		RestrictedOperation(CapabilitySupplyAdapter, OpCreateOrder) || RestrictedOperation(HookOrderPreCreate, OpGetOrder) {
		t.Fatal("受限操作表不对")
	}
	if name, ok := CapabilityGlobal(CapabilitySupplyAdapter); !ok || name != "driver" {
		t.Fatal(name)
	}
	if _, ok := CapabilityGlobal(HookOrderPreCreate); ok {
		t.Fatal("钩子能力不应有全局名")
	}
	if !ValidDriverCode(CodeNoStock) || ValidDriverCode("BOOM") {
		t.Fatal("错误码判断不对")
	}
}

func TestDecodeSupplyOutputAccepts(t *testing.T) {
	var p SupplyProducts
	raw := `{"total":1,"items":[{"id":"9007199254740993","name":"月卡","priceCents":1000,"active":true,"stock":-1,
	  "skus":[{"id":"71","priceCents":1000,"stock":3,"active":true}]}]}`
	if err := DecodeSupplyOutput(OpListProducts, []byte(raw), &p); err != nil {
		t.Fatal(err)
	}
	if p.Items[0].ID != "9007199254740993" || p.Items[0].SKUs[0].Stock != 3 {
		t.Fatalf("%+v", p)
	}
	var o SupplyOrder
	if err := DecodeSupplyOutput(OpCreateOrder, []byte(`{"upstreamOrderId":"A1","status":"delivered","amountCents":1000,"cards":["K-1"]}`), &o); err != nil {
		t.Fatal(err)
	}
	if err := DecodeSupplyOutput(OpRefundOrder, []byte(`null`), nil); err != nil {
		t.Fatal(err)
	}
	if err := DecodeSupplyOutput(OpRefundOrder, []byte(`{"ok":true}`), nil); err != nil {
		t.Fatal(err)
	}
	var ping SupplyPing
	if err := DecodeSupplyOutput(OpPing, []byte(`{"balanceCents":-1}`), &ping); err != nil || ping.BalanceCents != -1 {
		t.Fatal(err, ping)
	}
	var cb SupplyCallback
	if err := DecodeSupplyOutput(OpVerifyCallback, []byte(`{"orderNo":"N1","status":"delivered","amountCents":5,"replayKey":"r"}`), &cb); err != nil || cb.AmountCents != 5 {
		t.Fatal(err, cb)
	}
	var cs SupplyCategories
	if err := DecodeSupplyOutput(OpListCategories, []byte(`{"items":[{"id":"1","name":"a","parentId":""}]}`), &cs); err != nil {
		t.Fatal(err)
	}
}

// Review Focus 2：数字型 ID、带小数的金额必须报错并指出字段。
func TestDecodeSupplyOutputRejects(t *testing.T) {
	okProduct := `{"id":"1","name":"x","priceCents":1,"active":true,"stock":1}`
	for name, tc := range map[string]struct{ op, raw, wantInDetail string }{
		"数字型商品 ID":     {OpListProducts, `{"total":1,"items":[{"id":7,"name":"x","priceCents":1,"active":true,"stock":1}]}`, "items[0].id"},
		"带小数的金额":       {OpListProducts, `{"total":1,"items":[{"id":"7","name":"x","priceCents":10.5,"active":true,"stock":1}]}`, "items[0].priceCents"},
		"1.0 形式的金额":    {OpCreateOrder, `{"upstreamOrderId":"A","status":"pending","amountCents":1.0}`, "amountCents"},
		"指数形式的金额":      {OpCreateOrder, `{"upstreamOrderId":"A","status":"pending","amountCents":1e2}`, "amountCents"},
		"字符串金额":        {OpCreateOrder, `{"upstreamOrderId":"A","status":"pending","amountCents":"12"}`, "amountCents"},
		"负金额":          {OpGetOrder, `{"upstreamOrderId":"A","status":"pending","amountCents":-1}`, "amountCents"},
		"金额超上限":        {OpGetOrder, `{"upstreamOrderId":"A","status":"pending","amountCents":1000000000001}`, "amountCents"},
		"余额小于 -1":      {OpPing, `{"balanceCents":-2}`, "balanceCents"},
		"未知状态":         {OpCreateOrder, `{"upstreamOrderId":"A","status":"paid","amountCents":1}`, "status"},
		"建单不允许 failed": {OpCreateOrder, `{"upstreamOrderId":"A","status":"failed","amountCents":1}`, "status"},
		"未知字段":         {OpGetStock, `{"stock":1,"extra":true}`, "extra"},
		"库存低于 -2":      {OpGetStock, `{"stock":-3}`, "stock"},
		"超过 200 条":     {OpListProducts, `{"total":201,"items":[` + strings.Repeat(okProduct+",", 200) + okProduct + `]}`, "items"},
		"SKU 过多":       {OpListProducts, `{"total":1,"items":[{"id":"1","name":"x","priceCents":1,"active":true,"stock":1,"skus":[` + strings.Repeat(`{"id":"1","priceCents":1,"stock":1,"active":true},`, 200) + `{"id":"1","priceCents":1,"stock":1,"active":true}]}]}`, "skus"},
		"卡密过多":         {OpGetOrder, `{"upstreamOrderId":"A","status":"delivered","amountCents":1,"cards":[` + strings.TrimSuffix(strings.Repeat(`"k",`, 1001), ",") + `]}`, "cards"},
		"空卡密":          {OpGetOrder, `{"upstreamOrderId":"A","status":"delivered","amountCents":1,"cards":[""]}`, "cards[0]"},
		"卡密过长":         {OpGetOrder, `{"upstreamOrderId":"A","status":"delivered","amountCents":1,"cards":["` + strings.Repeat("k", MaxDriverCardBytes+1) + `"]}`, "cards[0]"},
		"未知操作":         {"quote", `{}`, "operation"},
		"重复键":          {OpGetStock, `{"stock":1,"stock":2}`, "duplicate"},
		"尾随内容":         {OpGetStock, `{"stock":1} {}`, "trailing"},
		"退款输出是数组":      {OpRefundOrder, `[]`, "object"},
		"退款输出是字符串":     {OpRefundOrder, `"ok"`, "object"},
		"退款输出是数字":      {OpRefundOrder, `1`, "object"},
		// 必填字段缺失
		"商品缺 id":     {OpListProducts, `{"total":1,"items":[{"name":"x","priceCents":1,"active":true,"stock":1}]}`, "items[0].id"},
		"商品缺 active": {OpListProducts, `{"total":1,"items":[{"id":"1","name":"x","priceCents":1,"stock":1}]}`, "items[0].active"},
		"商品缺 stock":  {OpListProducts, `{"total":1,"items":[{"id":"1","name":"x","priceCents":1,"active":true}]}`, "items[0].stock"},
		"ping 缺余额":   {OpPing, `{"siteName":"s"}`, "balanceCents"},
		"订单缺金额":      {OpCreateOrder, `{"upstreamOrderId":"A","status":"pending"}`, "amountCents"},
		// 标识长度上限
		"上游订单号超长":   {OpCreateOrder, `{"upstreamOrderId":"` + strings.Repeat("a", MaxDriverOrderIDLen+1) + `","status":"pending","amountCents":1}`, "upstreamOrderId"},
		"SKU id 超长": {OpListProducts, `{"total":1,"items":[{"id":"1","name":"x","priceCents":1,"active":true,"stock":1,"skus":[{"id":"` + strings.Repeat("a", MaxDriverSKUIDLen+1) + `","priceCents":1,"stock":1,"active":true}]}]}`, "items[0].skus[0].id"},
		"商品 id 超长":  {OpListProducts, `{"total":1,"items":[{"id":"` + strings.Repeat("a", MaxDriverIDLen+1) + `","name":"x","priceCents":1,"active":true,"stock":1}]}`, "items[0].id"},
		"分类 id 超长":  {OpListCategories, `{"items":[{"id":"` + strings.Repeat("a", MaxDriverIDLen+1) + `","name":"x"}]}`, "items[0].id"},
		"父分类超长":     {OpListCategories, `{"items":[{"id":"1","name":"x","parentId":"` + strings.Repeat("a", MaxDriverIDLen+1) + `"}]}`, "items[0].parentId"},
		"空 id":      {OpListProducts, `{"total":1,"items":[{"id":"","name":"x","priceCents":1,"active":true,"stock":1}]}`, "items[0].id"},
	} {
		t.Run(name, func(t *testing.T) {
			err := DecodeSupplyOutput(tc.op, []byte(tc.raw), decodeTarget(tc.op))
			var ce *Error
			if !errors.As(err, &ce) || ce.Code != InvalidContract {
				t.Fatalf("want InvalidContract, got %v", err)
			}
			if !strings.Contains(ce.Detail, tc.wantInDetail) {
				t.Fatalf("detail %q lacks %q", ce.Detail, tc.wantInDetail)
			}
		})
	}
}

// M6：驱动给的未知状态原文会进 last_error 和日志，Detail 里只保留前 64 个字符。
func TestUnknownStatusDetailIsTruncated(t *testing.T) {
	raw := `{"upstreamOrderId":"A","status":"` + strings.Repeat("状", 100) + `","amountCents":1}`
	err := DecodeSupplyOutput(OpGetOrder, []byte(raw), new(SupplyOrder))
	var ce *Error
	if !errors.As(err, &ce) || ce.Code != InvalidContract {
		t.Fatalf("want InvalidContract, got %v", err)
	}
	want := "status: unknown status " + strconv.Quote(strings.Repeat("状", 64))
	if !strings.HasSuffix(ce.Detail, want) {
		t.Fatalf("detail %q 没有截断到 64 个字符", ce.Detail)
	}
	// 短状态原样保留。
	err = DecodeSupplyOutput(OpCreateOrder, []byte(`{"upstreamOrderId":"A","status":"paid","amountCents":1}`), new(SupplyOrder))
	if !errors.As(err, &ce) || !strings.HasSuffix(ce.Detail, `unknown status "paid"`) {
		t.Fatalf("短状态: %v", err)
	}
}

func TestDecodeSupplyOutputBoundaries(t *testing.T) {
	// 恰好等于上限的标识可以通过。
	var o SupplyOrder
	raw := `{"upstreamOrderId":"` + strings.Repeat("a", MaxDriverOrderIDLen) + `","status":"delivered","amountCents":1000000000000}`
	if err := DecodeSupplyOutput(OpGetOrder, []byte(raw), &o); err != nil {
		t.Fatal(err)
	}
	// 输出整体超过上限。
	big := `{"stock":1,"pad":"` + strings.Repeat("a", MaxDriverOutputBytes) + `"}`
	var s SupplyStock
	if err := DecodeSupplyOutput(OpGetStock, []byte(big), &s); err == nil || !strings.Contains(err.Error(), "size") {
		t.Fatalf("超大输出应被拒: %v", err)
	}
	// 输出类型与操作不符。
	if err := DecodeSupplyOutput(OpGetStock, []byte(`{"stock":1}`), &o); err == nil {
		t.Fatal("类型不符应被拒")
	}
}

func decodeTarget(op string) any {
	switch op {
	case OpPing:
		return new(SupplyPing)
	case OpListCategories:
		return new(SupplyCategories)
	case OpListProducts:
		return new(SupplyProducts)
	case OpGetStock:
		return new(SupplyStock)
	case OpCreateOrder, OpGetOrder:
		return new(SupplyOrder)
	case OpVerifyCallback:
		return new(SupplyCallback)
	}
	return nil
}
