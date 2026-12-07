package plugin

import (
	"testing"
	"time"

	"github.com/go-kratos/kratos/v3/errors"
)

// 终审 F2：结账小窗关闭时后台核对一次，允许越过 sync 节流；但不重置失败或待确认的意向，也不写重试审计。
func TestAcquisitionPopupClosedChecksOnce(t *testing.T) {
	f := newAcqFixture(t, true)
	f.s.syncEvery = time.Minute
	pkg := f.add("paid-gate", "1.0.0", true, nil)
	created, e := f.s.createAcquisition(f.ctx, f.request(pkg, "purchase"), f.actor())
	if e != nil {
		t.Fatal(e)
	}
	id := created.Acquisition.ID
	f.progress(id)
	if n := f.count("sync"); n != 1 {
		t.Fatalf("sync %d", n)
	}
	v, e := f.s.retryAcquisition(f.ctx, id, acquisitionRetry{PopupClosed: true}, f.actor())
	if e != nil || v.Phase != acqAwaitingPayment || f.count("sync") != 2 {
		t.Fatalf("popup closed should force one sync: %+v %v sync=%d", v, e, f.count("sync"))
	}
	if n := len(f.audit.find("plugin.acquisition_retry")); n != 0 {
		t.Fatalf("popup check audited as retry: %d", n)
	}

	// 已失败的意向：小窗关闭只是查看，不能当成“重试”重新下载。
	f.grant("paid-gate", "1.0.0", "2.0.0", "1")
	f.mu.Lock()
	f.badArtifact = "corrupt"
	f.mu.Unlock()
	f.s.syncEvery = 0
	if v = f.progress(id); v.Phase != acqFailed {
		t.Fatalf("%+v", v)
	}
	f.mu.Lock()
	f.badArtifact = ""
	f.mu.Unlock()
	if v, e = f.s.retryAcquisition(f.ctx, id, acquisitionRetry{PopupClosed: true}, f.actor()); e != nil || v.Phase != acqFailed || v.Reason != "download_failed" || f.count("artifact") != 1 {
		t.Fatalf("popup check reset a failed intent: %+v %v", v, e)
	}
}

// 终审 F4：配对过期、市场地址变更后沿用旧配对或旧市场必然再失败，重试接口明确要求重新发起购买。
func TestAcquisitionRetryRequiresRestartForPairAndMarketChanges(t *testing.T) {
	for _, reason := range []string{"pair_expired", "market_changed"} {
		t.Run(reason, func(t *testing.T) {
			f := newAcqFixture(t, true)
			pkg := f.add("paid-gate", "1.0.0", true, nil)
			created, e := f.s.createAcquisition(f.ctx, f.request(pkg, "purchase"), f.actor())
			if e != nil {
				t.Fatal(e)
			}
			a, e := f.s.manager.repo.getAcquisition(f.ctx, created.Acquisition.ID)
			if e != nil {
				t.Fatal(e)
			}
			a.Phase, a.Reason = acqFailed, reason
			if e = f.s.manager.repo.putAcquisition(f.ctx, a, time.Now()); e != nil {
				t.Fatal(e)
			}
			_, e = f.s.retryAcquisition(f.ctx, a.ID, acquisitionRetry{}, f.actor())
			if errors.Reason(e) != "plugin.ACQUISITION_RESTART_REQUIRED" {
				t.Fatalf("retry of %s: %v", reason, e)
			}
			if got, _ := f.s.manager.repo.getAcquisition(f.ctx, a.ID); got.Phase != acqFailed || got.Reason != reason {
				t.Fatalf("retry changed the intent: %+v", got)
			}
		})
	}
}

// 终审 F5：自动确认绑定的审计带上绑定到的账户 ID 与账户名（R3 风险的事后追查线索），不记配对码与随机数。
func TestAcquisitionPairConfirmedAuditNamesAccount(t *testing.T) {
	f := newAcqFixture(t, false)
	pkg := f.add("paid-gate", "1.0.0", true, nil)
	created, e := f.s.createAcquisition(f.ctx, f.request(pkg, "purchase"), f.actor())
	if e != nil {
		t.Fatal(e)
	}
	f.mu.Lock()
	f.pairStatus = "approved"
	f.mu.Unlock()
	f.progress(created.Acquisition.ID)
	entries := f.audit.find("plugin.acquisition_pair_confirmed")
	if len(entries) != 1 {
		t.Fatalf("audit %+v", entries)
	}
	md := entries[0].Metadata
	if md["account_id"] != "17" || md["account_name"] != "buyer" || md["intent_id"] != created.Acquisition.ID {
		t.Fatalf("metadata %+v", md)
	}
	for _, v := range md {
		if v == f.userCode || v == created.Nonce {
			t.Fatalf("secret in audit: %+v", md)
		}
	}
}

// 顺手项：配对进行中创建未确认意向，先报绑定未完成，而不是笼统的参数错误。
func TestAcquisitionUnconfirmedDuringPairingReportsBindingPending(t *testing.T) {
	f := newAcqFixture(t, false)
	f.add("paid-gate", "1.0.0", true, nil)
	if _, e := f.s.manager.bindingOperation(f.ctx, bindingAction{Action: "start"}, f.actor()); e != nil {
		t.Fatal(e)
	}
	req := acquisitionRequest{PluginID: "paid-gate", Version: "1.0.0", PriceRevision: "3", ReturnOrigin: acqAdminOrigin, Kind: "purchase"}
	if _, e := f.s.createAcquisition(f.ctx, req, f.actor()); errors.Reason(e) != "plugin.BINDING_PENDING" {
		t.Fatalf("got %v", e)
	}
}
