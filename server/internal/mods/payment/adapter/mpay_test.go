package adapter

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/NovaWorks/zcard-next/server/internal/mods/payment/port"
)

const mpCfg = `{"api_url":"https://pay.example.com/submit.php","pid":"1001","key":"test-key-only"}`
const mpRef = "ZPaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
const mpTrade = "P2026121700000000001"

func TestMPayPHPVectors(t *testing.T) {
	a := NewMPay()
	for _, path := range []string{"mpay/extra?channel_id=1", "mpay?channel_id=1&channel_id=2", "mpay?channel_id=0", "mpay%2D1?channel_id=1", "mpay?channel_id=1&debug=1"} {
		if ValidateMPayNotifyURL("https://shop.example.com/payments/callback/"+path) == nil {
			t.Fatal("invalid callback accepted", path)
		}
	}
	cfg := json.RawMessage(mpCfg)
	req := port.CreatePaymentRequest{Config: cfg, Amount: 1250, OrderNo: mpRef, GatewayOrderRef: mpRef, Subject: "订单 OD1001", MethodCode: "wxpay", MethodParams: map[string]string{"type": "wxpay"}, NotifyBaseURL: "https://shop.example.com/payments/callback/mpay?channel_id=42", ReturnURL: "https://shop.example.com/payment/OD1001"}
	info, e := a.CreatePayment(context.Background(), req)
	if e != nil {
		t.Fatal(e)
	}
	var form struct {
		URL, Method string
		Params      map[string]string
	}
	if json.Unmarshal(info.Payload, &form) != nil || info.Type != "params" || form.Method != "POST" || form.URL != "https://pay.example.com/submit.php" || form.Params["sign"] != "8d44bbfc8726f8fa6199cab67e5d5ffb" || strings.Contains(string(info.Payload), "test-key-only") {
		t.Fatal("PHP submit vector mismatch")
	}
	cb := map[string]string{"channel_id": "42", "pid": "1001", "trade_no": mpTrade, "out_trade_no": mpRef, "type": "wxpay", "name": "订单 OD1001", "money": "12.50", "trade_status": "TRADE_SUCCESS", "sign_type": "MD5", "sign": "a4362203c41ae14ee3f03706ecd842fe"}
	fact, e := a.VerifyCallback(cb, cfg)
	if e != nil || fact.Amount != 1250 || fact.Method != "wxpay" || fact.GatewayOrderRef != mpRef || strings.Contains(string(fact.Raw), "sign") {
		t.Fatal(fact, e)
	}
	for k, v := range map[string]string{"channel_id": "", "sign_type": "md5", "type": "bank", "sign": "e8a20d48a0996bf1b27d2780f02d853c", "trade_status": "WAIT", "pid": "1002", "param": "0"} {
		old := cb[k]
		cb[k] = v
		if _, e = a.VerifyCallback(cb, cfg); e == nil {
			t.Fatal(k)
		}
		cb[k] = old
	}
	if _, e = a.VerifyCallback(cb, json.RawMessage(strings.Replace(mpCfg, "1001", "1002", 1))); e == nil {
		t.Fatal("wrong application")
	}
	for _, method := range []string{"wxpay", "alipay", "bank", "unionpay"} {
		req.MethodCode = method
		req.MethodParams["type"] = method
		req.Amount = MPayMaxCents
		if _, e = a.CreatePayment(context.Background(), req); e != nil {
			t.Fatal(e)
		}
	}
	req.Amount++
	if _, e = a.CreatePayment(context.Background(), req); e == nil {
		t.Fatal("accepted overflow")
	}
	for _, amount := range []string{"0.00", "01.02", "1e3", "2.5", "2.510", "1.50x", "-1.00", "10000000.00"} {
		if _, e = mpayPaid("notify", mpRef, mpTrade, "wxpay", amount); e == nil {
			t.Fatal(amount)
		}
	}
	for _, u := range []string{"http://pay.example.com", "https://127.0.0.1", "https://[::1]", "https://shop.local", "https://a@pay.example.com", "https://pay.example.com/api.php", "https://pay.example.com/?a", "https://pay.example.com/#x"} {
		if e = a.ValidateConfig(json.RawMessage(strings.Replace(mpCfg, form.URL, u, 1))); e == nil {
			t.Fatal(u)
		}
	}
	if _, ok := any(a).(port.Refunder); ok {
		t.Fatal("refund enabled")
	}
}

type mpayTransport func(*http.Request) (*http.Response, error)

func (fn mpayTransport) RoundTrip(req *http.Request) (*http.Response, error) { return fn(req) }

func TestMPayQuery(t *testing.T) {
	a := NewMPay()
	cfg := json.RawMessage(mpCfg)
	const paid = `{"code":1,"status":1,"pid":"1001","out_trade_no":"` + mpRef + `","trade_no":"` + mpTrade + `","type":"bank","money":"12.50"}`
	body, status, field, id := paid, 200, "out_trade_no", mpRef
	calls := 0
	a.client.Transport = mpayTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.URL.String() != "https://pay.example.com/api.php" || r.Method != "POST" || r.ParseForm() != nil || len(r.PostForm) != 4 || r.PostForm.Get("key") != "test-key-only" || r.PostForm.Get("pid") != "1001" || r.PostForm.Get("act") != "order" || r.PostForm.Get(field) != id {
			t.Fatal("invalid merchant query")
		}
		return &http.Response{StatusCode: status, Header: http.Header{"Location": {"https://other.example.com/"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	ctx := context.Background()
	f, e := a.QueryPaymentByOrderNo(ctx, id, cfg)
	if e != nil || !f.Success || f.Amount != 1250 || f.Method != "bank" {
		t.Fatal(f, e)
	}
	field, id = "trade_no", mpTrade
	if _, e = a.QueryPayment(ctx, id, cfg); e != nil {
		t.Fatal(e)
	}
	body = strings.Replace(paid, `"status":1`, `"status":0`, 1)
	if f, e = a.QueryPayment(ctx, id, cfg); e != nil || f.Success {
		t.Fatal(f, e)
	}
	for _, bad := range []string{`{"code":-1,"msg":"test-key-only"}`, `{}`, strings.Replace(paid, "1001", "1002", 1), strings.Replace(paid, mpTrade, "P2026121700000000002", 1), strings.Replace(paid, "12.50", "12.505", 1), strings.Replace(paid, `"status":1`, `"status":2`, 1)} {
		body = bad
		if _, e = a.QueryPayment(ctx, id, cfg); e == nil || strings.Contains(e.Error(), "test-key-only") {
			t.Fatal(e)
		}
	}
	body = paid
	for _, status = range []int{307, 308, 429, 500} {
		n := calls
		if _, e = a.QueryPayment(ctx, id, cfg); e == nil || calls != n+1 {
			t.Fatal(status, e)
		}
	}
}
