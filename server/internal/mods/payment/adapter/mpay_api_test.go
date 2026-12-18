package adapter

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/NovaWorks/zcard-next/server/internal/mods/payment/port"
)

func TestMPayCreateAPI(t *testing.T) {
	ctx := t.Context()
	a := NewMPay()
	cfg := json.RawMessage(strings.Replace(mpCfg, `{`, `{"mode":"mapi","fx":"convert",`, 1))
	req := port.CreatePaymentRequest{Config: cfg, Amount: 1250, ChargedCurrency: "CNY", ChargedUnits: 9000, OrderNo: mpRef, GatewayOrderRef: mpRef, Subject: "订单 OD1001", MethodCode: "qqpay", MethodParams: map[string]string{"type": "qqpay"}, NotifyBaseURL: "https://shop.example.com/payments/callback/mpay?channel_id=42", ReturnURL: "https://shop.example.com/payment/OD1001"}
	const cashier = "https://pay.example.com/cashier/pay/B2026121700000000001/token-1"
	const ok = `{"code":1,"trade_no":"` + mpTrade + `","payurl":"` + cashier + `"}`
	body := ok
	calls := 0
	a.client.Transport = mpayTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.Method != "POST" || r.URL.String() != "https://pay.example.com/mapi.php" || r.ParseForm() != nil {
			t.Fatal("wrong API request")
		}
		f := r.PostForm
		if f.Get("type") != "qqpay" || f.Get("device") != "pc" || f.Get("clientip") != "2001:db8::1" || f.Get("money") != "90.00" || f.Has("key") {
			t.Fatal("incorrect form")
		}
		fields := map[string]string{}
		for k := range f {
			fields[k] = f.Get(k)
		}
		if f.Get("sign") != md5Hex(sortParams(fields, "sign", "sign_type")+"test-key-only") {
			t.Fatal("signature")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	if _, err := a.CreatePayment(ctx, req); err == nil || calls != 0 {
		t.Fatal("missing IP")
	}
	req.ClientIP = "2001:db8::1"
	v, err := a.CreatePayment(ctx, req)
	if err != nil || v.Type != "redirect" || v.ChannelOrderNo != mpTrade || string(v.Payload) != `{"url":"`+cashier+`"}` {
		t.Fatal(v, err)
	}
	for _, bad := range []string{"https://other.example.com/cashier/pay/b/t", "https://pay.example.com/admin", cashier + "?redirect=1", cashier + "#x", cashier + "/..", "http://pay.example.com/cashier/pay/b/t"} {
		body = strings.Replace(ok, cashier, bad, 1)
		if _, err := a.CreatePayment(ctx, req); err == nil {
			t.Fatal(bad)
		}
	}
	body = `{"code":0,"msg":"test-key-only"}`
	if _, err := a.CreatePayment(ctx, req); err == nil || strings.Contains(err.Error(), "test-key-only") {
		t.Fatal("unsafe response")
	}
}

func TestMPayInspection(t *testing.T) {
	ctx := t.Context()
	a := NewMPay()
	c, err := ParseMPayConfig(json.RawMessage(mpCfg))
	if err != nil || c.Mode != "submit" || c.FX != "cny" {
		t.Fatal("legacy defaults")
	}
	for _, entry := range []string{`"fx":"usd"`, `"mode":"unknown"`, `"currency":"USD"`} {
		if _, err := ParseMPayConfig(json.RawMessage(strings.Replace(mpCfg, "{", "{"+entry+",", 1))); err == nil {
			t.Fatal(entry)
		}
	}
	body, act := `{"code":1,"pid":"1001","active":1}`, "query"
	a.client.Transport = mpayTransport(func(r *http.Request) (*http.Response, error) {
		if r.Method != "POST" || r.URL.String() != "https://pay.example.com/api.php" || r.ParseForm() != nil || r.PostForm.Get("key") != c.Key || r.PostForm.Get("pid") != c.PID || r.PostForm.Get("act") != act {
			t.Fatal("merchant request")
		}
		if act == "orders" && (r.PostForm.Get("page") != "3" || r.PostForm.Get("limit") != "20") {
			t.Fatal("pagination")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	if err := a.TestApplication(ctx, c); err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []string{`{"code":1,"pid":"1001","active":0}`, `{"code":1,"pid":"1002","active":1}`} {
		body = invalid
		if a.TestApplication(ctx, c) == nil {
			t.Fatal("invalid merchant")
		}
	}
	act = "orders"
	const rows = `{"code":1,"data":[{"pid":"1001","status":0,"out_trade_no":"another-app","money":"1.00"},{"pid":"1001","status":1,"out_trade_no":"` + mpRef + `","trade_no":"` + mpTrade + `","type":"qqpay","money":"9.90"}]}`
	body = rows
	if entries, err := a.Orders(ctx, c, 3); err != nil || len(entries) != 2 || entries[1].Ref != mpRef {
		t.Fatal(entries, err)
	}
	for _, invalid := range []string{strings.Replace(rows, "1001", "1002", 1), strings.Replace(rows, "9.90", "9.999", 1), strings.Replace(rows, mpTrade, "", 1), `{"code":1,"data":null}`} {
		body = invalid
		if _, err := a.Orders(ctx, c, 3); err == nil {
			t.Fatal(invalid)
		}
	}
}
