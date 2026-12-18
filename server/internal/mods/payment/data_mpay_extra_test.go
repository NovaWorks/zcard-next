package payment

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	adminv1 "github.com/NovaWorks/zcard-next/server/api/admin/v1"
	storefrontv1 "github.com/NovaWorks/zcard-next/server/api/storefront/v1"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/rechargeorder"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/setting"
	"github.com/NovaWorks/zcard-next/server/internal/mods/payment/adapter"
	"github.com/NovaWorks/zcard-next/server/internal/mods/payment/port"
	"github.com/NovaWorks/zcard-next/server/internal/platform/checkoutguard"
	"github.com/NovaWorks/zcard-next/server/internal/platform/tenancy"
	khttp "github.com/go-kratos/kratos/v3/transport/http"
)

func TestMPayForeignRecharge(t *testing.T) {
	d, r, w, _, _, _ := newCallbackEnv(t)
	ctx := checkoutUser()
	ch := mpayTestChannel(t, r)
	s := NewStorePaymentService(r, d)
	r.currency = precisionCurrency{rate: "7.2", precision: 5}
	if msg, err := s.USDCheckoutBlocker(ctx); err != nil || msg == "" {
		t.Fatal("implicit FX", msg, err)
	}
	admin := NewAdminPaymentService(r, d)
	if _, err := admin.UpdateChannel(ctx, &adminv1.UpdateChannelRequest{Id: ch.ID, ConfigJson: `{"fx":"convert"}`}); err != nil {
		t.Fatal(err)
	}
	if msg, err := s.USDCheckoutBlocker(ctx); err != nil || msg != "" {
		t.Fatal("USD", msg, err)
	}
	for _, base := range []string{"AUD", "HKD", "USD"} {
		for _, rate := range []string{"0", "7.2"} {
			r.currency = precisionCurrency{rate: rate, precision: 5}
			list, err := s.listChannelsForCurrency(ctx, scenePurchase, base, true)
			if err != nil || (len(list.Channels) == 1) != (rate != "0") {
				t.Fatal(base, rate, list, err)
			}
		}
	}
	d.Client.Setting.Update().Where(setting.Group("i18n"), setting.Key("base_currency")).SetValue(json.RawMessage(`"USD"`)).ExecX(ctx)
	srv := khttp.NewServer()
	RegisterPaymentCallback(srv, r, d)
	for i, target := range []rechargeorder.Target{rechargeorder.TargetBalance, rechargeorder.TargetSupply} {
		r.currency = precisionCurrency{rate: "7.2", precision: 5}
		scene := sceneMemberRecharge
		if i == 1 {
			scene = sceneSupplyRecharge
		}
		q, err := s.QuotePayment(ctx, &storefrontv1.PaymentQuoteRequest{Channel: ch.Code, Method: "wxpay", Scene: scene, AmountCents: 1000})
		if err != nil || q.ChargedUnits != 7560 || q.ChargedPrecision != 2 || q.ChargedCurrency != "CNY" || q.TotalCents != 1050 {
			t.Fatal(q, err)
		}
		ro := d.Client.RechargeOrder.Create().SetUserID(1).SetBaseCurrency("USD").SetAmount(1000).SetTarget(target).SetSupplierAccountID(19).SaveX(ctx)
		info, err := r.CreateRechargePayment(port.WithQuoteKey(ctx, q.QuoteKey), ro.ID, ch.Code, "wxpay", 0)
		if err != nil || info.ChargedUnits != q.ChargedUnits || info.ChargedCurrency != q.ChargedCurrency || info.ChargedPrecision != q.ChargedPrecision || !strings.Contains(info.Payload, `"money":"75.60"`) {
			t.Fatal(info, err)
		}
		p := d.Client.Payment.GetX(ctx, info.PaymentID)
		r.currency = precisionCurrency{rate: "8", precision: 2}
		v := admin.adminPayment(ctx, p)
		if v.MpayCnyCents != 7560 || v.MpayRate != "7.2" || v.Currency != "USD" {
			t.Fatal(v)
		}
		if mpayHTTP(srv, mpayNotice(p, nil)).Code == 200 {
			t.Fatal("accepted original amount as CNY")
		}
		path := mpayNotice(p, map[string]string{"money": "75.60", "trade_no": fmt.Sprintf("P%019d", i+1)})
		for j := 0; j < 2; j++ {
			if rec := mpayHTTP(srv, path); rec.Body.String() != "success" {
				t.Fatal(rec.Code, rec.Body.String())
			}
		}
		if b, _, err := w.GetBalance(ctx, 1); err != nil || b != 1000 {
			t.Fatal("wallet", b, err)
		}
		if i == 1 {
			sp := r.supplier.(*fakeSupplierRecharger)
			if sp.calls != 1 || sp.amount != 1000 {
				t.Fatal(sp)
			}
		}
	}
}

type mpayAPIStub struct {
	*adapter.MPayAdapter
	orders []adapter.MPayOrder
	calls  int
	ip     string
}

func (a *mpayAPIStub) TestApplication(_ context.Context, c adapter.MPayConfig) error {
	if c.PID != "1001" || c.Key != "test-key" {
		return fmt.Errorf("unexpected credential")
	}
	return nil
}
func (a *mpayAPIStub) Orders(_ context.Context, c adapter.MPayConfig, page int) ([]adapter.MPayOrder, error) {
	if c.PID != "1001" || page != 2 {
		return nil, fmt.Errorf("unexpected query")
	}
	return a.orders, nil
}
func (a *mpayAPIStub) CreatePayment(_ context.Context, req port.CreatePaymentRequest) (*port.RedirectInfo, error) {
	a.ip = req.ClientIP
	a.calls++
	return &port.RedirectInfo{ChannelOrderNo: mpayTestTrade, Type: "redirect", Payload: json.RawMessage(`{"url":"https://pay.example.com/cashier/pay/B1/token"}`)}, nil
}

func TestMPayAPIAndComparison(t *testing.T) {
	d, r, _, _, life, _ := newCallbackEnv(t)
	ctx := checkoutguard.WithHTTPPeer(checkoutUser(), "203.0.113.2:1234", []string{"203.0.113.3"})
	ch := mpayTestChannel(t, r)
	a := &mpayAPIStub{MPayAdapter: adapter.NewMPay()}
	r.reg.Register(a)
	admin := NewAdminPaymentService(r, d)
	if _, err := admin.UpdateChannel(ctx, &adminv1.UpdateChannelRequest{Id: ch.ID, ConfigJson: `{"fx":"convert","mode":"mapi"}`}); err != nil {
		t.Fatal(err)
	}
	test := &adminv1.MPayChannelRequest{Id: ch.ID}
	if v, err := admin.TestMPayConnection(ctx, test); err != nil || !v.Active || v.Pid != "1001" {
		t.Fatal(v, err)
	}
	foreign := tenancy.WithContext(ctx, tenancy.Context{SubsiteID: 999})
	if _, err := admin.TestMPayConnection(foreign, test); err == nil {
		t.Fatal("foreign channel")
	}
	r.currency = precisionCurrency{rate: "0.101", precision: 5}
	d.Client.Setting.Update().Where(setting.Group("i18n"), setting.Key("base_currency")).SetValue(json.RawMessage(`"USD"`)).ExecX(ctx)
	o, _ := seedPendingOrder(t, d, ch.Code, 1000)
	d.Client.Order.UpdateOne(o).SetBaseCurrency("USD").SetTotalUnits(1000000).ExecX(ctx)
	s := NewStorePaymentService(r, d)
	q, err := s.QuotePayment(ctx, &storefrontv1.PaymentQuoteRequest{Channel: ch.Code, Method: "wxpay", OrderNo: o.OrderNo})
	if err != nil || q.ChargedUnits != 106 {
		t.Fatal(q, err)
	}
	req := &storefrontv1.CreatePaymentRequest{OrderNo: o.OrderNo, Channel: ch.Code, Method: "wxpay", QuoteKey: q.QuoteKey}
	info, err := s.CreatePayment(ctx, req)
	if err != nil || info.Type != "redirect" || a.ip != "203.0.113.2" {
		t.Fatal(info, err, a.ip)
	}
	if again, err := s.CreatePayment(ctx, req); err != nil || again.PaymentId != info.PaymentId || a.calls != 1 {
		t.Fatal(again, err, a.calls)
	}
	p := d.Client.Payment.GetX(ctx, info.PaymentId)
	paid := 1
	row := adapter.MPayOrder{PID: "1001", Ref: p.GatewayOrderRef, Trade: mpayTestTrade, Money: "1.06", Status: &paid, Type: "wxpay"}
	a.orders = []adapter.MPayOrder{row, {Ref: "external-ref", Trade: "external-trade", Status: &paid}}
	check := func(result string) {
		t.Helper()
		reply, err := admin.ReconcileMPay(ctx, &adminv1.MPayReconcileRequest{Id: ch.ID, Page: 2})
		if err != nil || len(reply.Items) != 2 || reply.Items[0].Result != result || reply.Items[1].Result != "unmatched" || strings.Contains(reply.String(), "external") {
			t.Fatal(reply, err, result)
		}
	}
	check("paid_pending")
	a.orders[0].Money = "1.05"
	check("amount_mismatch")
	a.orders[0] = row
	a.orders[0].Type = "bank"
	check("method_mismatch")
	a.orders[0] = row
	a.orders[0].Trade = "P2026121700000000002"
	check("trade_mismatch")
	a.orders[0] = row
	if len(life.markPaidCalls) != 0 || d.Client.Payment.GetX(ctx, p.ID).Status != "pending" {
		t.Fatal("report triggered settlement")
	}
	srv := khttp.NewServer()
	RegisterPaymentCallback(srv, r, d)
	if rec := mpayHTTP(srv, mpayNotice(p, map[string]string{"money": "1.06"})); rec.Body.String() != "success" {
		t.Fatal(rec.Code, rec.Body.String())
	}
	check("matched")
	if len(life.markPaidCalls) != 1 || d.Client.Payment.GetX(ctx, p.ID).ChargedAmount != 1050 {
		t.Fatal("incorrect rounding")
	}
}

func TestMPayCashier(t *testing.T) {
	d, r, _, _, life, _ := newCallbackEnv(t)
	ctx := checkoutUser()
	ch := mpayTestChannel(t, r)
	admin := NewAdminPaymentService(r, d)
	cashier := strings.ReplaceAll(mpayTestMethods, "wxpay", adapter.MPayCashier)
	mixed := strings.TrimSuffix(cashier, "]") + "," + mpayTestMethods[1:]
	for _, req := range []*adminv1.UpdateChannelRequest{{Id: ch.ID, MethodsJson: &mixed}, {Id: ch.ID, MethodsJson: &cashier, ConfigJson: `{"mode":"mapi"}`}} {
		if _, err := admin.UpdateChannel(ctx, req); err == nil {
			t.Fatal("accepted incompatible cashier")
		}
	}
	if _, err := admin.UpdateChannel(ctx, &adminv1.UpdateChannelRequest{Id: ch.ID, MethodsJson: &cashier}); err != nil {
		t.Fatal(err)
	}
	o, _ := seedPendingOrder(t, d, ch.Code, 1000)
	s := NewStorePaymentService(r, d)
	q, err := s.QuotePayment(ctx, &storefrontv1.PaymentQuoteRequest{Channel: ch.Code, Method: adapter.MPayCashier, OrderNo: o.OrderNo})
	if err != nil {
		t.Fatal(err)
	}
	info, err := s.CreatePayment(ctx, &storefrontv1.CreatePaymentRequest{OrderNo: o.OrderNo, Channel: ch.Code, Method: adapter.MPayCashier, QuoteKey: q.QuoteKey})
	if err != nil || strings.Contains(info.Payload, `"type"`) {
		t.Fatal(info, err)
	}
	p := d.Client.Payment.GetX(ctx, info.PaymentId)
	srv := khttp.NewServer()
	RegisterPaymentCallback(srv, r, d)
	for _, method := range []string{"qqpay", "qqpay", "bank"} {
		rec := mpayHTTP(srv, mpayNotice(p, map[string]string{"type": method}))
		if (rec.Body.String() == "success") != (method == "qqpay") {
			t.Fatal(method, rec.Body.String())
		}
	}
	if len(life.markPaidCalls) != 1 {
		t.Fatal("duplicate settlement")
	}
}

func TestMPayForeignCapture(t *testing.T) {
	for _, base := range []string{"AUD", "HKD"} {
		t.Run(base, func(t *testing.T) {
			d, r, _, _, life, _ := newCallbackEnv(t)
			ctx := checkoutUser()
			ch := mpayTestChannel(t, r)
			s := NewStorePaymentService(r, d)
			admin := NewAdminPaymentService(r, d)
			d.Client.Setting.Update().Where(setting.Group("i18n"), setting.Key("base_currency")).SetValue(json.RawMessage(fmt.Sprintf("%q", base))).ExecX(ctx)
			if _, err := admin.UpdateChannel(ctx, &adminv1.UpdateChannelRequest{Id: ch.ID, ConfigJson: `{"fx":"convert"}`}); err != nil {
				t.Fatal(err)
			}
			o, _ := seedPendingOrder(t, d, ch.Code, 2050)
			d.Client.Order.UpdateOne(o).SetBaseCurrency(base).SetTotalUnits(2050000).ExecX(ctx)
			quoteReq := &storefrontv1.PaymentQuoteRequest{Channel: ch.Code, Method: "wxpay", OrderNo: o.OrderNo}
			for _, rate := range []string{"0.00000001", "500000"} {
				r.currency = precisionCurrency{rate: rate, precision: 2}
				if q, err := s.QuotePayment(ctx, quoteReq); err == nil {
					t.Fatal("zero or excessive CNY amount", rate, q)
				}
			}
			r.currency = precisionCurrency{rate: "0.5", precision: 2}
			q, err := s.QuotePayment(ctx, quoteReq)
			if err != nil || q.TotalCents != 2100 || q.ChargedUnits != 1050 {
				t.Fatal(q, err)
			}
			req := &storefrontv1.CreatePaymentRequest{OrderNo: o.OrderNo, Channel: ch.Code, Method: "wxpay", QuoteKey: q.QuoteKey}
			r.currency = precisionCurrency{rate: "0.6", precision: 2}
			if _, err := s.CreatePayment(ctx, req); err == nil {
				t.Fatal("stale quote")
			}
			r.currency = precisionCurrency{rate: "0.5", precision: 2}
			info, err := s.CreatePayment(ctx, req)
			if err != nil {
				t.Fatal(err)
			}
			// Changing the channel's future behavior must not alter the old payment.
			if _, err := admin.UpdateChannel(ctx, &adminv1.UpdateChannelRequest{Id: ch.ID, ConfigJson: `{"fx":"cny","mode":"mapi"}`}); err != nil {
				t.Fatal(err)
			}
			r.currency = nil
			stub := &mpayCaptureStub{MPayAdapter: adapter.NewMPay(), method: "wxpay"}
			r.reg.Register(stub)
			capture := &adminv1.CapturePaymentRequest{Id: info.PaymentId}
			v, err := admin.CapturePayment(ctx, capture)
			if err != nil || v.Status != "success" || v.Currency != base || v.ChargedCents != 2100 || v.MpayCnyCents != 1050 || v.MpayRate != "0.5" {
				t.Fatal(v, err)
			}
			if _, err := admin.CapturePayment(ctx, capture); err == nil || stub.calls != 1 || len(life.markPaidCalls) != 1 {
				t.Fatal("repeat capture", err)
			}
		})
	}
}

type mpayRetryStub struct {
	*adapter.MPayAdapter
	attempts []port.CreatePaymentRequest
}

func (a *mpayRetryStub) CreatePayment(_ context.Context, req port.CreatePaymentRequest) (*port.RedirectInfo, error) {
	a.attempts = append(a.attempts, req)
	if len(a.attempts) == 1 {
		return nil, context.DeadlineExceeded
	}
	return &port.RedirectInfo{ChannelOrderNo: mpayTestTrade, Type: "redirect", Payload: json.RawMessage(`{"url":"https://pay.example.com/cashier/pay/B1/token"}`)}, nil
}

func TestMPayAPIRetryKeepsFingerprint(t *testing.T) {
	d, r, _, _, _, _ := newCallbackEnv(t)
	ctx := checkoutUser()
	ch := mpayTestChannel(t, r)
	d.Client.PaymentChannel.UpdateOne(ch).SetFee(0).ExecX(ctx)
	if _, err := NewAdminPaymentService(r, d).UpdateChannel(ctx, &adminv1.UpdateChannelRequest{Id: ch.ID, ConfigJson: `{"mode":"mapi"}`}); err != nil {
		t.Fatal(err)
	}
	o, _ := seedPendingOrder(t, d, ch.Code, 1000)
	s := NewStorePaymentService(r, d)
	a := &mpayRetryStub{MPayAdapter: adapter.NewMPay()}
	r.reg.Register(a)
	q, err := s.QuotePayment(ctx, &storefrontv1.PaymentQuoteRequest{Channel: ch.Code, Method: "wxpay", OrderNo: o.OrderNo})
	if err != nil || q.FeeCents != 0 {
		t.Fatal(q, err)
	}
	req := &storefrontv1.CreatePaymentRequest{OrderNo: o.OrderNo, Channel: ch.Code, Method: "wxpay"}
	if _, err := s.CreatePayment(ctx, req); err == nil || len(a.attempts) != 0 {
		t.Fatal("API order without quote")
	}
	req.QuoteKey = q.QuoteKey
	upTestRequest(func(ctx context.Context) {
		h, ok := khttp.RequestFromServerContext(ctx)
		if !ok {
			t.Fatal("no request")
		}
		h.Header.Set("User-Agent", "MicroMessenger/8.0")
		if _, err := s.CreatePayment(ctx, req); err == nil || len(a.attempts) != 1 {
			t.Fatal("timeout", err)
		}
	})
	r.settings = callbackURLSettings{url: "https://new-shop.example.com"}
	info, err := s.CreatePayment(checkoutguard.WithHTTPPeer(ctx, "203.0.113.2:3456", nil), req)
	if err != nil || len(a.attempts) != 2 {
		t.Fatal(err, len(a.attempts))
	}
	first, second := a.attempts[0], a.attempts[1]
	if first.MPayDevice != "wechat" || first.MPayDevice != second.MPayDevice || first.NotifyBaseURL != second.NotifyBaseURL || first.ReturnURL != second.ReturnURL || first.GatewayOrderRef != second.GatewayOrderRef {
		t.Fatal("changed MPAY fingerprint")
	}
	raw := string(d.Client.Payment.GetX(ctx, info.PaymentId).GatewayContext)
	if strings.Contains(raw, "test-key") || strings.Contains(raw, "203.0.113.2") {
		t.Fatal("stored credentials or peer")
	}
}

func TestMPayZeroFeeForeignRechargeRequiresQuote(t *testing.T) {
	d, r, _, _, _, _ := newCallbackEnv(t)
	ctx := checkoutUser()
	ch := mpayTestChannel(t, r)
	d.Client.PaymentChannel.UpdateOne(ch).SetFee(0).ExecX(ctx)
	if _, err := NewAdminPaymentService(r, d).UpdateChannel(ctx, &adminv1.UpdateChannelRequest{Id: ch.ID, ConfigJson: `{"fx":"convert"}`}); err != nil {
		t.Fatal(err)
	}
	d.Client.Setting.Update().Where(setting.Group("i18n"), setting.Key("base_currency")).SetValue(json.RawMessage(`"USD"`)).ExecX(ctx)
	r.currency = precisionCurrency{rate: "7.2", precision: 2}
	ro := d.Client.RechargeOrder.Create().SetUserID(1).SetBaseCurrency("USD").SetAmount(1000).SaveX(ctx)
	if _, err := r.CreateRechargePayment(ctx, ro.ID, ch.Code, "wxpay", 0); err == nil {
		t.Fatal("unconfirmed FX")
	}
	q, err := NewStorePaymentService(r, d).QuotePayment(ctx, &storefrontv1.PaymentQuoteRequest{Scene: sceneMemberRecharge, AmountCents: 1000, Channel: ch.Code, Method: "wxpay"})
	if err != nil || q.FeeCents != 0 || q.ChargedUnits != 7200 {
		t.Fatal(q, err)
	}
	if _, err := r.CreateRechargePayment(port.WithQuoteKey(ctx, q.QuoteKey), ro.ID, ch.Code, "wxpay", 0); err != nil {
		t.Fatal(err)
	}
}
