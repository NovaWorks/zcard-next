package payment

import (
	"context"
	"crypto/md5"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"net/url"
	"sort"
	"strings"
	"testing"
	"time"

	adminv1 "github.com/NovaWorks/zcard-next/server/api/admin/v1"
	storefrontv1 "github.com/NovaWorks/zcard-next/server/api/storefront/v1"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/rechargeorder"
	"github.com/NovaWorks/zcard-next/server/internal/mods/payment/adapter"
	"github.com/NovaWorks/zcard-next/server/internal/mods/payment/port"
	"github.com/NovaWorks/zcard-next/server/internal/mods/wallet"
	khttp "github.com/go-kratos/kratos/v3/transport/http"
)

const mpayTestTrade = "P2026121700000000001"
const mpayTestCfg = `{"pid":"1001","key":"test-key","api_url":"https://pay.example.com"}`
const mpayTestMethods = `[{"name":"微信","code":"wxpay","enabled":true,"params":{"type":"wxpay"}}]`

func mpayTestChannel(t *testing.T, r *PaymentRepoImpl) *ent.PaymentChannel {
	t.Helper()
	r.settings = callbackURLSettings{url: "https://shop.example.com"}
	ms, e := methodsJSON(mpayTestMethods)
	if e != nil {
		t.Fatal(e)
	}
	ch, e := r.CreateChannel(checkoutUser(), "码支付", "mpay", "mpay", mpayTestCfg, 50, "fixed", true, 0, "", ms)
	if e != nil {
		t.Fatal(e)
	}
	return r.data.Client.PaymentChannel.UpdateOne(ch).SetFeeBearer("user").SaveX(checkoutUser())
}

func mpayNotice(p *ent.Payment, changes map[string]string) string {
	fields := map[string]string{"pid": "1001", "channel_id": fmt.Sprint(p.ChannelID), "type": "wxpay", "money": "10.50", "out_trade_no": p.GatewayOrderRef, "trade_no": mpayTestTrade, "trade_status": "TRADE_SUCCESS", "name": "订单 A+B % 中文", "extra": "0"}
	for k, v := range changes {
		fields[k] = v
	}
	query := url.Values{}
	var parts []string
	for k, v := range fields {
		query.Set(k, v)
		if v != "" {
			parts = append(parts, k+"="+v)
		}
	}
	sort.Strings(parts)
	query.Set("sign_type", "MD5")
	query.Set("sign", fmt.Sprintf("%x", md5.Sum([]byte(strings.Join(parts, "&")+"test-key"))))
	return "/payments/callback/" + p.Channel + "?" + query.Encode()
}
func mpayHTTP(srv *khttp.Server, path string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
	return rec
}

func TestMPayRecharge(t *testing.T) {
	_, repo, w, _, _, _ := newCallbackEnv(t)
	testMPayRecharge(t, repo, w, false)
}

func TestMPayChangedRechargePrincipal(t *testing.T) {
	d, repo, w, _, _, _ := newCallbackEnv(t)
	ctx := checkoutUser()
	ch := mpayTestChannel(t, repo)
	ro := d.Client.RechargeOrder.Create().SetUserID(1).SetAmount(1000).SetTarget(rechargeorder.TargetBalance).SaveX(ctx)
	q, err := NewStorePaymentService(repo, d).QuotePayment(ctx, &storefrontv1.PaymentQuoteRequest{Scene: sceneMemberRecharge, Channel: ch.Code, Method: "wxpay", AmountCents: 1000})
	if err != nil {
		t.Fatal(err)
	}
	info, err := repo.CreateRechargePayment(port.WithQuoteKey(ctx, q.QuoteKey), ro.ID, ch.Code, "wxpay", 1000)
	if err != nil {
		t.Fatal(err)
	}
	p := d.Client.Payment.GetX(ctx, info.PaymentID)
	d.Client.RechargeOrder.UpdateOne(ro).SetAmount(2000).SaveX(ctx)
	srv := khttp.NewServer()
	RegisterPaymentCallback(srv, repo, d)
	for i := 0; i < 2; i++ {
		if rec := mpayHTTP(srv, mpayNotice(p, nil)); rec.Body.String() != "success" {
			t.Fatal(rec.Code, rec.Body.String())
		}
	}
	if balance, _, err := w.GetBalance(ctx, 1); err != nil || balance != 0 || d.Client.Payment.GetX(ctx, p.ID).ReviewReason == "" {
		t.Fatal("changed recharge was not held", balance, err)
	}
}
func testMPayRecharge(t *testing.T, repo *PaymentRepoImpl, w *wallet.WalletRepoImpl, concurrent bool) {
	ctx := checkoutUser()
	d := repo.data
	if concurrent {
		d.Client.User.Create().SetUsername("mpay-test").SetStatus("active").SaveX(ctx)
	}
	ch := mpayTestChannel(t, repo)
	s := NewStorePaymentService(repo, d)
	srv := khttp.NewServer()
	RegisterPaymentCallback(srv, repo, d)
	for _, target := range []rechargeorder.Target{rechargeorder.TargetBalance, rechargeorder.TargetSupply} {
		if concurrent && target == rechargeorder.TargetSupply {
			continue
		}
		scene, tab := sceneMemberRecharge, "recharge"
		if target == rechargeorder.TargetSupply {
			scene, tab = sceneSupplyRecharge, "supplier"
		}
		q, e := s.QuotePayment(ctx, &storefrontv1.PaymentQuoteRequest{Scene: scene, Channel: ch.Code, Method: "wxpay", AmountCents: 1000})
		if e != nil {
			t.Fatal(e)
		}
		ro := d.Client.RechargeOrder.Create().SetUserID(1).SetSupplierAccountID(19).SetTarget(target).SetAmount(1000).SetGiftAmount(100).SetGiftPoints(10).SaveX(ctx)
		create := func() *ent.Payment {
			info, e := repo.CreateRechargePayment(port.WithQuoteKey(ctx, q.QuoteKey), ro.ID, ch.Code, "wxpay", 9999)
			if e != nil {
				t.Fatal(e)
			}
			if info.Type != "params" || !strings.Contains(info.Payload, "https://shop.example.com/member?tab="+tab) || strings.Contains(info.Payload, "test-key") {
				t.Fatal("bad recharge checkout")
			}
			return d.Client.Payment.GetX(ctx, info.PaymentID)
		}
		p := create()
		second := create()
		trade := mpayTestTrade
		if target == rechargeorder.TargetSupply {
			trade = "P2026121700000000002"
		}
		path := mpayNotice(p, map[string]string{"trade_no": trade})
		n := 1
		if concurrent {
			n = 6
		}
		replies := make(chan *httptest.ResponseRecorder, n)
		for i := 0; i < n; i++ {
			go func() { replies <- mpayHTTP(srv, path) }()
		}
		for i := 0; i < n; i++ {
			rec := <-replies
			if rec.Code != 200 || rec.Body.String() != "success" {
				t.Errorf("notice %d %s", rec.Code, rec.Body.String())
			}
		}
		if r := mpayHTTP(srv, path); r.Body.String() != "success" {
			t.Fatal("duplicate")
		}
		if r := mpayHTTP(srv, mpayNotice(second, map[string]string{"trade_no": trade})); r.Code == 200 {
			t.Fatal("gateway ID reused")
		}
		if r := mpayHTTP(srv, mpayNotice(second, map[string]string{"trade_no": fmt.Sprintf("P%019d", second.ID)})); r.Body.String() != "success" || d.Client.Payment.GetX(ctx, second.ID).ReviewReason == "" {
			t.Fatal("second receipt lost", r.Body.String())
		}
		if balance, _, err := w.GetBalance(ctx, 1); err != nil || balance != 1100 {
			t.Fatal("wallet", balance, err)
		}
		if target == rechargeorder.TargetBalance {
			if pts, e := w.GetPoints(ctx, 1); e != nil || pts != 10 {
				t.Fatal("points", pts, e)
			}
		} else if sp := repo.supplier.(*fakeSupplierRecharger); sp.calls != 1 || sp.amount != 1100 || sp.accountID != 19 {
			t.Fatal(sp)
		}
	}
}

type mpayCaptureStub struct {
	*adapter.MPayAdapter
	calls  int
	method string
}

func (s *mpayCaptureStub) QueryPaymentByOrderNo(_ context.Context, ref string, _ json.RawMessage) (*port.CallbackFact, error) {
	s.calls++
	return &port.CallbackFact{Provider: "mpay", OrderNo: ref, GatewayOrderRef: ref, ChannelOrderNo: mpayTestTrade, Method: s.method, Amount: 1050, Currency: "CNY", Success: true}, nil
}
func (s *mpayCaptureStub) QueryPayment(context.Context, string, json.RawMessage) (*port.CallbackFact, error) {
	panic("unexpected public gateway call")
}

func TestMPayOrderAndCapture(t *testing.T) {
	for _, mode := range []string{"callback", "capture", "late", "changed"} {
		t.Run(mode, func(t *testing.T) {
			d, r, _, _, life, _ := newCallbackEnv(t)
			ch := mpayTestChannel(t, r)
			ctx := checkoutUser()
			o, _ := seedPendingOrder(t, d, ch.Code, 1000)
			s := NewStorePaymentService(r, d)
			q, e := s.QuotePayment(ctx, &storefrontv1.PaymentQuoteRequest{Channel: ch.Code, Method: "wxpay", OrderNo: o.OrderNo})
			if e != nil {
				t.Fatal(e)
			}
			req := &storefrontv1.CreatePaymentRequest{OrderNo: o.OrderNo, Channel: ch.Code, Method: "wxpay", QuoteKey: q.QuoteKey}
			info, e := s.CreatePayment(ctx, req)
			if e != nil {
				t.Fatal(e)
			}
			again, e := s.CreatePayment(ctx, req)
			if e != nil || again.PaymentId != info.PaymentId || again.Payload != info.Payload {
				t.Fatal("reopen", e)
			}
			p := d.Client.Payment.GetX(ctx, info.PaymentId)
			srv := khttp.NewServer()
			RegisterPaymentCallback(srv, r, d)
			path := mpayNotice(p, nil)
			if mode == "callback" {
				ms, err := methodsJSON(mpayTestMethods)
				if err != nil {
					t.Fatal(err)
				}
				other, err := r.CreateChannel(ctx, "备用", "mpay2", "mpay", mpayTestCfg, 50, "fixed", true, 0, "", ms)
				if err != nil {
					t.Fatal(err)
				}
				// Even a valid signature for the same PID cannot move an attempt to another instance.
				wrong := mpayNotice(p, map[string]string{"channel_id": fmt.Sprint(other.ID)})
				wrong = strings.Replace(wrong, "/"+ch.Code+"?", "/"+other.Code+"?", 1)
				if rec := mpayHTTP(srv, wrong); rec.Code != 400 {
					t.Fatalf("cross-instance callback status %d", rec.Code)
				}
				for _, method := range []string{"GET", "POST"} {
					rec := httptest.NewRecorder()
					srv.ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader("money=10.50")))
					if rec.Code != 400 {
						t.Fatalf("unexpected %s with body status %d", method, rec.Code)
					}
				}
			}
			for _, bad := range []string{path + "&channel_id=2", path + "&money=10.50", strings.Replace(path, "sign=", "sign=1", 1), mpayNotice(p, map[string]string{"money": "10.51"}), mpayNotice(p, map[string]string{"type": "bank"}), mpayNotice(p, map[string]string{"out_trade_no": o.OrderNo}), mpayNotice(p, map[string]string{"pid": "1002"})} {
				if rec := mpayHTTP(srv, bad); rec.Code == 200 {
					t.Fatal("accepted invalid receipt")
				}
			}
			if len(life.markPaidCalls) != 0 {
				t.Fatal("invalid settlement")
			}
			admin := NewAdminPaymentService(r, d)
			if _, e = admin.UpdateChannel(ctx, &adminv1.UpdateChannelRequest{Id: ch.ID, ConfigJson: `{"key":"new-key"}`}); e == nil {
				t.Fatal("changed frozen key")
			}
			if _, e = admin.UpdateChannel(ctx, &adminv1.UpdateChannelRequest{Id: ch.ID, Enabled: checkoutPtr(false)}); e != nil {
				t.Fatal(e)
			}
			if e = r.DeleteChannel(ctx, ch.ID); e != nil {
				t.Fatal(e)
			}
			if mode == "capture" {
				stub := &mpayCaptureStub{MPayAdapter: adapter.NewMPay(), method: "bank"}
				r.reg.Register(stub)
				if rec := mpayHTTP(srv, "/payments/return/mpay?token=ABCDEFGHIJKLMNOPQ"); rec.Code == 200 {
					t.Fatal("public capture")
				}
				capReq := &adminv1.CapturePaymentRequest{Id: p.ID}
				if _, e = admin.CapturePayment(ctx, capReq); e == nil {
					t.Fatal("wrong method")
				}
				stub.method = "wxpay"
				got, e := admin.CapturePayment(ctx, capReq)
				if e != nil || got.Status != "success" || got.GatewayOrderRef != p.GatewayOrderRef || stub.calls != 2 {
					t.Fatal("capture", e)
				}
			}
			if mode == "late" {
				d.Client.Order.UpdateOne(o).SetExpiredAt(time.Now().Add(-time.Hour)).SaveX(ctx)
			}
			if mode == "changed" {
				d.Client.Order.UpdateOne(o).SetTotalAmount(2000).SaveX(ctx)
			}
			for i := 0; i < 2; i++ {
				if rec := mpayHTTP(srv, path); rec.Code != 200 || rec.Body.String() != "success" {
					t.Fatal(rec.Code, rec.Body.String())
				}
			}
			for _, change := range []map[string]string{{"trade_no": "P2026121700000000002"}, {"money": "10.51"}, {"type": "bank"}} {
				if rec := mpayHTTP(srv, mpayNotice(p, change)); rec.Code == 200 {
					t.Fatal("conflicting duplicate accepted")
				}
			}
			got := d.Client.Payment.GetX(ctx, p.ID)
			if mode == "late" || mode == "changed" {
				if got.ReviewReason == "" || len(life.markPaidCalls) != 0 {
					t.Fatal("receipt not held")
				}
			} else if len(life.markPaidCalls) != 1 {
				t.Fatal("wrong settlement count")
			}
			if got.Status != "success" || strings.Contains(string(got.Raw), "sign") {
				t.Fatal("bad payment")
			}
		})
	}
}

func TestMPayMethodScenes(t *testing.T) {
	_, r, _, _, _, _ := newCallbackEnv(t)
	ch := mpayTestChannel(t, r)
	for _, method := range []string{"wxpay", "alipay", "unionpay", "bank"} {
		for _, scene := range []string{scenePurchase, sceneMemberRecharge, sceneSupplyRecharge} {
			ms, err := methodsJSON(strings.ReplaceAll(mpayTestMethods, "wxpay", method))
			if err != nil {
				t.Fatal(err)
			}
			ch.Methods = ms
			if err := r.checkPaymentUsage(ch, method, scene); err != nil {
				t.Fatal(method, scene, err)
			}
			ms[0]["allow_"+scene] = false
			if err := r.checkPaymentUsage(ch, method, scene); err == nil {
				t.Fatal("method restriction ignored", method, scene)
			}
			ms[0]["allow_"+scene] = true
			flag := map[string]*bool{scenePurchase: &ch.AllowPurchase, sceneMemberRecharge: &ch.AllowMemberRecharge, sceneSupplyRecharge: &ch.AllowSupplyRecharge}[scene]
			*flag = false
			if err := r.checkPaymentUsage(ch, method, scene); err == nil {
				t.Fatal("channel restriction ignored", method, scene)
			}
			*flag = true
		}
	}
}

func TestMPayAdminAndCurrency(t *testing.T) {
	d, r, _, _, _, _ := newCallbackEnv(t)
	ctx := checkoutUser()
	a := NewAdminPaymentService(r, d)
	ch, e := a.CreateChannel(ctx, &adminv1.CreateChannelRequest{Driver: "mpay", Name: "test", Code: "mpay", ConfigJson: "{}"})
	if e != nil {
		t.Fatal(e)
	}
	enable := checkoutPtr(true)
	for _, patch := range []*adminv1.UpdateChannelRequest{{Enabled: enable}, {Enabled: enable, ConfigJson: mpayTestCfg}, {Enabled: enable, ConfigJson: mpayTestCfg, MethodsJson: checkoutPtr(strings.ReplaceAll(mpayTestMethods, "wxpay", "invalid-code"))}} {
		patch.Id = ch.Id
		if _, e = a.UpdateChannel(ctx, patch); e == nil {
			t.Fatal("bad activation")
		}
	}
	got, e := a.UpdateChannel(ctx, &adminv1.UpdateChannelRequest{Id: ch.Id, Enabled: enable, ConfigJson: mpayTestCfg, MethodsJson: checkoutPtr(mpayTestMethods)})
	if e != nil || strings.Contains(got.ConfigJson, "test-key") {
		t.Fatal(e)
	}
	if _, e = a.UpdateChannel(ctx, &adminv1.UpdateChannelRequest{Id: ch.Id, ConfigJson: `{"key":""}`}); e != nil {
		t.Fatal(e)
	}
	if _, e = a.UpdateChannel(ctx, &adminv1.UpdateChannelRequest{Id: ch.Id, ConfigJson: `{"api_url":"https://other.example.com"}`}); e == nil {
		t.Fatal("inherited key")
	}
	row := d.Client.PaymentChannel.GetX(ctx, ch.Id)
	if !strings.Contains(string(r.DecryptConfig(row)), "test-key") {
		t.Fatal("lost key")
	}
	if _, e = r.price(ctx, row, 100, "wxpay"); e == nil {
		t.Fatal("missing trusted site origin")
	}
	r.settings = callbackURLSettings{url: "https://shop.example.com"}
	if _, e = r.price(ctx, row, adapter.MPayMaxCents+1, "wxpay"); e == nil {
		t.Fatal("over limit")
	}
	for _, currency := range []string{"AUD", "USD"} {
		if _, e = chargeCurrency("mpay", r.DecryptConfig(row), currency); e == nil {
			t.Fatal(currency)
		}
	}
}
