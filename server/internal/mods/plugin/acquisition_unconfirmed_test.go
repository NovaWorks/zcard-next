package plugin

import (
	"net/url"
	"slices"
	"strings"
	"testing"
)

// 两段式（裁定 R29，推翻 R19）：实例未绑定时，付费的购买、试用、续费意向只做“绑定”：
// 结账地址带 bind=1 与 #pair=，不带付款所需的价格修订与随机数；绑定后不等许可，
// 从签名付费目录解析锁定版本的摘要与权限，停在 needs_confirmation/scopes_unconfirmed，永不安装、启用或进入付款。

// bindOnlyRequest 是未绑定时后台发出的请求：只带插件与公开版本号（看不到付费条目的摘要与权限）。
func bindOnlyRequest(kind string) acquisitionRequest {
	return acquisitionRequest{PluginID: "paid-gate", Version: "1.0.0", PriceRevision: "3", ReturnOrigin: acqAdminOrigin, Kind: kind}
}

// assertBindOnlyURL 检查结账地址是“仅绑定”地址：bind=1、带配对码片段、不含任何付款参数。
func assertBindOnlyURL(t *testing.T, f *acqFixture, created acquisitionCreated) {
	t.Helper()
	u, e := url.Parse(created.CheckoutURL)
	if e != nil || u.Scheme+"://"+u.Host != f.origin || u.Path != "/checkout" || u.Fragment != "pair="+f.userCode {
		t.Fatalf("bind-only url %q", created.CheckoutURL)
	}
	q := u.Query()
	if q.Get("bind") != "1" || q.Get("plugin") != "paid-gate" || q.Get("instance") != f.instance || q.Get("intent") != created.Acquisition.ID || q.Get("return") != acqAdminOrigin {
		t.Fatalf("bind-only query %v", q)
	}
	for _, payment := range []string{"revision", "nonce", "trial"} {
		if q.Has(payment) {
			t.Fatalf("bind-only url carries payment parameter %s: %q", payment, created.CheckoutURL)
		}
	}
	if created.Nonce != "" && strings.Contains(created.CheckoutURL, created.Nonce) {
		t.Fatal("nonce in bind-only url")
	}
	if created.Owned || !created.Acquisition.BindOnly || created.Acquisition.Phase != acqAwaitingPayment {
		t.Fatalf("bind-only created %+v", created)
	}
}

// 未绑定创建：购买、试用都返回仅绑定地址；即使请求带了摘要与权限（例如旧页面），同样只做绑定。
func TestAcquisitionUnboundPaidCreatesBindOnlyCheckout(t *testing.T) {
	for _, tc := range []struct {
		name   string
		digest bool
		kind   string
	}{{"purchase", false, "purchase"}, {"trial", false, "trial"}, {"purchase-with-digest", true, "purchase"}, {"renew-with-digest", true, "renew"}} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAcqFixture(t, false)
			pkg := f.add("paid-gate", "1.0.0", true, []string{"order:validate"})
			req := bindOnlyRequest(tc.kind)
			if tc.digest {
				req = f.request(pkg, tc.kind)
			}
			created, e := f.s.createAcquisition(f.ctx, req, f.actor())
			if e != nil {
				t.Fatal(e)
			}
			assertBindOnlyURL(t, f, created)
		})
	}
}

// 绑定后不等许可：停在 scopes_unconfirmed 并给出 requiredScopes；查进度、重试、后台循环都不会下载、安装或启用。
func TestAcquisitionBindOnlyStopsForScopesWithoutLicense(t *testing.T) {
	f := newAcqFixture(t, false)
	pkg := f.add("paid-gate", "1.0.0", true, []string{"order:validate", "plugin:config:read"})
	created, e := f.s.createAcquisition(f.ctx, bindOnlyRequest("purchase"), f.actor())
	if e != nil {
		t.Fatal(e)
	}
	id := created.Acquisition.ID
	if v := f.progress(id); v.Phase != acqAwaitingPayment || v.BindingState == "bound" {
		t.Fatalf("before pairing: %+v", v)
	}
	f.mu.Lock()
	f.pairStatus = "approved"
	f.mu.Unlock()
	// 没有任何许可：绑定完成即解析权限并停下。
	untouched := func(stage string) {
		t.Helper()
		if st := f.installed("paid-gate"); st.State.DesiredGeneration != 0 || st.State.DesiredEnabled {
			t.Fatalf("%s: installed %+v", stage, st)
		}
		if n := f.count("artifact"); n != 0 {
			t.Fatalf("%s: downloaded %d times", stage, n)
		}
	}
	for i := 0; i < 2; i++ {
		v := f.progress(id)
		if v.Phase != acqNeedsConfirmation || v.Reason != "scopes_unconfirmed" || v.BindingState != "bound" || !v.BindOnly {
			t.Fatalf("after binding: %+v", v)
		}
		if !slices.Equal(v.RequiredScopes, pkg.artifact.Manifest.Scopes) || v.Digest != pkg.artifact.Descriptor.ArchiveSHA256 || len(v.ApprovedScopes) != 0 {
			t.Fatalf("resolved view %+v", v)
		}
		untouched("progress")
	}
	if f.count("confirm") != 1 {
		t.Fatalf("auto confirm %d", f.count("confirm"))
	}
	// 重试只会重新解析并停下；之后即使许可到达，后台循环与重试也不会安装。
	v, e := f.s.retryAcquisition(f.ctx, id, acquisitionRetry{}, f.actor())
	if e != nil || v.Phase != acqNeedsConfirmation || v.Reason != "scopes_unconfirmed" {
		t.Fatalf("retry %+v %v", v, e)
	}
	untouched("retry")
	f.grant("paid-gate", "1.0.0", "2.0.0", "1")
	f.s.advanceAcquisitions(f.ctx)
	if v, e = f.s.retryAcquisition(f.ctx, id, acquisitionRetry{OrderID: "M1"}, f.actor()); e != nil || v.Phase != acqNeedsConfirmation || v.Reason != "scopes_unconfirmed" {
		t.Fatalf("retry with license %+v %v", v, e)
	}
	untouched("retry with license")
	if n := len(f.audit.find("plugin.acquisition_enabled")); n != 0 {
		t.Fatalf("enabled audit %d", n)
	}
}

// 管理员确认后：用带摘要与权限的新购买意向（已绑定）。没有许可时返回正常付款地址（第二个小窗）；
// 恰好已有许可时走已拥有路径。试用确认后仍是试用地址。
func TestAcquisitionConfirmedAfterBindingOpensPayment(t *testing.T) {
	f := newAcqFixture(t, false)
	pkg := f.add("paid-gate", "1.0.0", true, []string{"order:validate", "plugin:config:read"})
	created, e := f.s.createAcquisition(f.ctx, bindOnlyRequest("purchase"), f.actor())
	if e != nil {
		t.Fatal(e)
	}
	f.mu.Lock()
	f.pairStatus = "approved"
	f.mu.Unlock()
	if v := f.progress(created.Acquisition.ID); v.Reason != "scopes_unconfirmed" {
		t.Fatalf("%+v", v)
	}
	pay, e := f.s.createAcquisition(f.ctx, f.request(pkg, "purchase"), f.actor())
	if e != nil || pay.Owned || pay.Acquisition.BindOnly || !hex32.MatchString(pay.Nonce) {
		t.Fatalf("payment intent %+v %v", pay, e)
	}
	u, _ := url.Parse(pay.CheckoutURL)
	q := u.Query()
	if q.Has("bind") || u.Fragment != "" || q.Get("revision") != "3" || q.Get("nonce") != pay.Nonce || q.Get("intent") != pay.Acquisition.ID {
		t.Fatalf("payment url %q", pay.CheckoutURL)
	}
	trial, e := f.s.createAcquisition(f.ctx, f.request(pkg, "trial"), f.actor())
	if u, _ = url.Parse(trial.CheckoutURL); e != nil || u.Query().Get("trial") != "1" || u.Query().Has("bind") {
		t.Fatalf("trial url %+v %v", trial, e)
	}
	// 付款后许可到达：第二个意向照常安装启用，权限与确认的一致。
	f.grant("paid-gate", "1.0.0", "2.0.0", "1")
	if v := f.progress(pay.Acquisition.ID); v.Phase != acqEnabled {
		t.Fatalf("after payment %+v", v)
	}
	if st := f.installed("paid-gate"); !st.State.DesiredEnabled || !sameScopes(st.ApprovedScopes, pkg.artifact.Manifest.Scopes) {
		t.Fatalf("installed %+v", st)
	}
	// 此后再确认同一版本：许可已在，已拥有、不结账。
	owned, e := f.s.createAcquisition(f.ctx, f.request(pkg, "purchase"), f.actor())
	if e != nil || !owned.Owned || owned.CheckoutURL != "" {
		t.Fatalf("owned %+v %v", owned, e)
	}
}

// 锁定的公开版本号在签名付费目录里找不到时，绑定后同样停在待确认（不等许可）。
func TestAcquisitionUnboundPurchaseMissingVersionNeedsConfirmation(t *testing.T) {
	f := newAcqFixture(t, false)
	f.add("paid-gate", "1.1.0", true, nil)
	created, e := f.s.createAcquisition(f.ctx, bindOnlyRequest("purchase"), f.actor())
	if e != nil {
		t.Fatal(e)
	}
	f.mu.Lock()
	f.pairStatus = "approved"
	f.mu.Unlock()
	v := f.progress(created.Acquisition.ID)
	if v.Phase != acqNeedsConfirmation || v.Reason != "version_withdrawn" || v.NewerVersion != "1.1.0" || f.installed("paid-gate").State.DesiredGeneration != 0 {
		t.Fatalf("%+v", v)
	}
}

// 已绑定时仍必须带摘要与权限（付款前确认权限的原流程不变）。
func TestAcquisitionBoundPurchaseRequiresDigest(t *testing.T) {
	f := newAcqFixture(t, true)
	f.add("paid-gate", "1.0.0", true, nil)
	if _, e := f.s.createAcquisition(f.ctx, bindOnlyRequest("purchase"), f.actor()); e == nil {
		t.Fatal("bound purchase without digest accepted")
	}
}

// 试用走同一结账小窗，地址带 trial=1（裁定 R20）；购买与续费不带。已绑定时都不是仅绑定地址。
func TestAcquisitionTrialCheckoutCarriesTrialFlag(t *testing.T) {
	f := newAcqFixture(t, true)
	pkg := f.add("paid-gate", "1.0.0", true, nil)
	for kind, want := range map[string]string{"trial": "1", "purchase": "", "renew": ""} {
		created, e := f.s.createAcquisition(f.ctx, f.request(pkg, kind), f.actor())
		if e != nil {
			t.Fatal(e)
		}
		u, _ := url.Parse(created.CheckoutURL)
		if got := u.Query().Get("trial"); got != want || u.Query().Has("bind") || created.Acquisition.BindOnly {
			t.Fatalf("%s: trial=%q url=%q", kind, got, created.CheckoutURL)
		}
	}
}
