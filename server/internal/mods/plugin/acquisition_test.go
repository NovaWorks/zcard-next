package plugin

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	auditport "github.com/NovaWorks/zcard-next/server/internal/mods/audit/port"
	"github.com/NovaWorks/zcard-next/server/internal/mods/plugin/port"
	"github.com/NovaWorks/zcard-next/server/internal/platform/authn"
	"github.com/NovaWorks/zcard-next/server/internal/platform/crypto"
	mb "github.com/NovaWorks/zcard-next/server/internal/platform/marketbinding"
	mc "github.com/NovaWorks/zcard-next/server/internal/platform/marketcontract"
	mx "github.com/NovaWorks/zcard-next/server/internal/platform/marketextended"
	pc "github.com/NovaWorks/zcard-next/server/internal/platform/plugincontract"
	pl "github.com/NovaWorks/zcard-next/server/internal/platform/pluginlicense"
	"github.com/NovaWorks/zcard-next/server/internal/platform/tenancy"
	"github.com/go-kratos/kratos/v3/middleware"
	khttp "github.com/go-kratos/kratos/v3/transport/http"
)

// auditRecorder 记下安全审计条目，供断言“记发起人、不记配对码与随机数”。
type auditRecorder struct {
	mu      sync.Mutex
	entries []auditport.SecurityEntry
}

func (a *auditRecorder) Security(_ context.Context, e auditport.SecurityEntry) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.entries = append(a.entries, e)
}
func (a *auditRecorder) find(action string) []auditport.SecurityEntry {
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []auditport.SecurityEntry
	for _, e := range a.entries {
		if e.Action == action {
			out = append(out, e)
		}
	}
	return out
}

// acqFixture 是一个假市场：免费目录 v3、付费目录 v4、工件下载、实例绑定与授权同步。
type acqFixture struct {
	t        *testing.T
	s        *AdminPluginService
	ctx      context.Context
	origin   string
	key      ed25519.PrivateKey
	licKey   ed25519.PrivateKey
	issuer   string
	instance string
	token    string
	audit    *auditRecorder

	mu         sync.Mutex
	revision   int
	entries    []packageFixture
	withdrawn  map[string]bool
	licenses   []pl.Envelope
	pairStatus string
	userCode   string
	starts     []mb.Start
	calls      map[string]int
	// failConfirm、failArtifact 让接下来的若干次确认或下载返回 503，模拟丢失的响应。
	failConfirm  int
	failArtifact int
	// badArtifact 模拟永久的下载失败：corrupt 返回与摘要不符的内容，forbidden 返回 403。
	badArtifact string
}

const acqAdminOrigin = "https://admin.example"

func newAcqFixture(t *testing.T, bound bool) *acqFixture {
	t.Helper()
	s, _, ctx, _ := serviceFixture(t)
	m := s.manager
	p := m.packages.(*FilePackages)
	p.host.PaidEntitlements = true
	m.loader = NewRuntimeLoader(p)
	box, e := crypto.NewBox(bytes.Repeat([]byte{5}, 32))
	if e != nil {
		t.Fatal(e)
	}
	m.bindingBox = box
	_, key := testPackages(t)
	pub, licKey, _ := ed25519.GenerateKey(rand.Reader)
	token, _ := mb.Random()
	f := &acqFixture{t: t, s: s, ctx: ctx, key: key, licKey: licKey, issuer: "https://market.example", instance: "instance-acq", token: token, audit: &auditRecorder{}, withdrawn: map[string]bool{}, pairStatus: "pending", userCode: "ab0123456789", calls: map[string]int{}}
	m.repo.audit = f.audit
	s.syncEvery = 0 // 用例默认不节流；节流用例自己设
	m.licensing = &licensePolicy{identity: fixedIdentity(f.instance), issuer: f.issuer, roots: map[string]pl.Root{"license-test": {Issuer: f.issuer, PublicKey: pub}}, state: pl.NewState(), now: time.Now}
	if e = m.loadLicensing(ctx); e != nil {
		t.Fatal(e)
	}
	server := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(server.Close)
	f.origin = server.URL
	t.Setenv("ZCARD_MARKET_TEST_ORIGIN", f.origin)
	if e = m.repo.configureMarket(ctx, f.origin); e != nil {
		t.Fatal(e)
	}
	if bound {
		v, e := m.repo.readMarket(ctx)
		if e != nil {
			t.Fatal(e)
		}
		if e = m.saveBinding(ctx, &v, bindingContext{Credential: mb.Credential{Token: token, AccountID: "17", AccountName: "buyer", Version: "1", ExpiresAt: time.Now().Add(20 * 24 * time.Hour).Unix()}}, f.instance); e != nil {
			t.Fatal(e)
		}
	}
	return f
}

func (f *acqFixture) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	path := r.URL.Path
	if action, ok := strings.CutPrefix(path, mb.Prefix+"/"); ok {
		f.calls[action]++
		switch action {
		case "start":
			var in mb.Start
			json.NewDecoder(r.Body).Decode(&in)
			f.starts = append(f.starts, in)
			device, _ := mb.Random()
			json.NewEncoder(w).Encode(mb.Pair{PairID: in.RequestID, DeviceSecret: device, UserCode: f.userCode, ExpiresAt: time.Now().Add(9 * time.Minute).Unix(), PollSeconds: mb.PollSeconds})
		case "poll":
			out := mb.PairStatus{Status: f.pairStatus, ExpiresAt: time.Now().Add(9 * time.Minute).Unix()}
			if f.pairStatus == "approved" {
				out.AccountID, out.AccountName = "17", "buyer"
			}
			json.NewEncoder(w).Encode(out)
		case "confirm":
			if f.failConfirm > 0 {
				f.failConfirm--
				http.Error(w, "lost response", 503)
				return
			}
			json.NewEncoder(w).Encode(mb.Credential{Token: f.token, AccountID: "17", AccountName: "buyer", Version: "1", ExpiresAt: time.Now().Add(29 * 24 * time.Hour).Unix()})
		case "sync":
			if r.Header.Get("Authorization") != "Bearer "+f.token {
				http.Error(w, "unauthorized", 401)
				return
			}
			json.NewEncoder(w).Encode(mb.Sync{Licenses: append([]pl.Envelope{}, f.licenses...)})
		case "safety":
			json.NewEncoder(w).Encode(mb.Sync{Licenses: []pl.Envelope{}})
		default:
			http.NotFound(w, r)
		}
		return
	}
	paid := strings.HasPrefix(path, mx.PaidPrefix)
	if paid && r.Header.Get("Authorization") != "Bearer "+f.token {
		http.Error(w, "unauthorized", 401)
		return
	}
	prefix, version := mx.FreePrefix, mx.FreeAPIVersion
	if paid {
		prefix, version = mx.PaidPrefix, mx.PaidAPIVersion
	}
	switch {
	case path == prefix+"/plugins":
		f.calls["catalog"]++
		entries := []mc.Entry{}
		for _, e := range f.entries {
			if f.withdrawn[e.artifact.Descriptor.ArchiveSHA256] || (!paid && e.artifact.Manifest.Entitlement.Mode != "free") {
				continue
			}
			entries = append(entries, mc.Entry{Name: e.artifact.Manifest.ID, Descriptor: e.artifact.Descriptor, Signature: e.signature, Manifest: e.artifact.Manifest, ArtifactPath: prefix + "/artifacts/" + e.artifact.Descriptor.ArchiveSHA256})
		}
		f.revision++
		env, e := mx.Sign(mc.Catalog{APIVersion: version, Origin: f.origin, Revision: pc.Decimal(strconv.Itoa(f.revision)), IssuedAt: time.Now().Unix(), ExpiresAt: time.Now().Add(time.Minute).Unix(), Entries: entries}, "test-artifact", f.key)
		if e != nil {
			f.t.Error(e)
		}
		json.NewEncoder(w).Encode(env)
	case strings.HasPrefix(path, prefix+"/artifacts/"):
		f.calls["artifact"]++
		switch f.badArtifact {
		case "forbidden":
			http.Error(w, "forbidden", 403)
			return
		case "corrupt":
			w.Write([]byte("not the signed archive"))
			return
		}
		if f.failArtifact > 0 {
			f.failArtifact--
			http.Error(w, "busy", 503)
			return
		}
		digest := strings.TrimPrefix(path, prefix+"/artifacts/")
		for _, e := range f.entries {
			if e.artifact.Descriptor.ArchiveSHA256 == digest {
				w.Write(e.archive)
				return
			}
		}
		http.NotFound(w, r)
	default:
		http.NotFound(w, r)
	}
}

func (f *acqFixture) add(id, version string, paid bool, scopes []string) packageFixture {
	f.t.Helper()
	pkg := signedPackageID(f.t, f.key, id, version, func(files map[string][]byte) {
		var v pc.Manifest
		if e := json.Unmarshal(files["manifest.json"], &v); e != nil {
			f.t.Fatal(e)
		}
		if paid {
			v.Entitlement.Mode = "paid"
		}
		if scopes != nil {
			v.Scopes = scopes
		}
		files["manifest.json"], _ = json.Marshal(v)
	})
	// signedPackageID 的 artifact.Manifest 是改动前的清单，这里同步改动。
	if paid {
		pkg.artifact.Manifest.Entitlement.Mode = "paid"
	}
	if scopes != nil {
		pkg.artifact.Manifest.Scopes = scopes
	}
	f.mu.Lock()
	f.entries = append(f.entries, pkg)
	f.mu.Unlock()
	return pkg
}

func (f *acqFixture) grant(pluginID, min, max, revision string) {
	f.t.Helper()
	now := time.Now().Unix()
	env, e := pl.Sign(pl.License{SchemaVersion: 1, KeyID: "license-test", Issuer: f.issuer, LicenseID: "lic-" + pluginID, PluginID: pluginID, InstanceID: f.instance, Revision: revision, IssuedAt: now, NotBefore: now, ExpiresAt: now + 3600, Status: "active", MinVersion: min, MaxVersionExclusive: max}, f.licKey)
	if e != nil {
		f.t.Fatal(e)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	kept := []pl.Envelope{env}
	for _, old := range f.licenses {
		if old.License.PluginID != pluginID {
			kept = append(kept, old)
		}
	}
	f.licenses = kept
}

func (f *acqFixture) count(action string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[action]
}

func (f *acqFixture) request(pkg packageFixture, kind string) acquisitionRequest {
	return acquisitionRequest{PluginID: pkg.artifact.Manifest.ID, Version: pkg.artifact.Manifest.Version, Digest: pkg.artifact.Descriptor.ArchiveSHA256, ApprovedScopes: append([]string(nil), pkg.artifact.Manifest.Scopes...), PriceRevision: "3", ReturnOrigin: acqAdminOrigin, Kind: kind}
}

func (f *acqFixture) actor() port.Actor {
	a, e := f.s.authorize(f.ctx, "plugin:manage", true, false)
	if e != nil {
		f.t.Fatal(e)
	}
	return a
}

func (f *acqFixture) installed(id string) Status {
	f.t.Helper()
	st, e := f.s.manager.Status(f.ctx, id)
	if e != nil {
		f.t.Fatal(e)
	}
	return st
}

func (f *acqFixture) progress(id string) acquisitionView {
	f.t.Helper()
	v, e := f.s.acquisitionProgress(f.ctx, id)
	if e != nil {
		f.t.Fatal(e)
	}
	return v
}

// at 把服务时钟固定到 base 之后 offset 处，用于退避用例。
func (f *acqFixture) at(base time.Time, offset time.Duration) {
	f.s.now = func() time.Time { return base.Add(offset) }
}

var hex32 = regexp.MustCompile(`^[0-9a-f]{32}$`)

// 简报 1、2：签名许可出现前不安装；出现后下载锁定摘要、安装、权限一致才启用；记发起人审计。
func TestAcquisitionPaidInstallsOnlyAfterSignedLicense(t *testing.T) {
	f := newAcqFixture(t, true)
	pkg := f.add("paid-gate", "1.0.0", true, nil)
	created, e := f.s.createAcquisition(f.ctx, f.request(pkg, "purchase"), f.actor())
	if e != nil {
		t.Fatal(e)
	}
	id := created.Acquisition.ID
	if !hex32.MatchString(id) || !hex32.MatchString(created.Nonce) {
		t.Fatalf("intent=%q nonce=%q", id, created.Nonce)
	}
	u, e := url.Parse(created.CheckoutURL)
	if e != nil || u.Scheme+"://"+u.Host != f.origin || u.Path != "/checkout" || u.Fragment != "" {
		t.Fatalf("checkout url %q", created.CheckoutURL)
	}
	q := u.Query()
	if q.Get("plugin") != "paid-gate" || q.Get("instance") != f.instance || q.Get("revision") != "3" || q.Get("intent") != id || q.Get("return") != acqAdminOrigin || q.Get("nonce") != created.Nonce {
		t.Fatalf("checkout query %v", q)
	}
	for i := 0; i < 2; i++ {
		v := f.progress(id)
		if v.Phase != acqAwaitingPayment || v.AccountName != "buyer" {
			t.Fatalf("before license: %+v", v)
		}
		if st := f.installed("paid-gate"); st.State.DesiredGeneration != 0 {
			t.Fatal("installed before signed license")
		}
	}
	f.grant("paid-gate", "1.0.0", "2.0.0", "1")
	v := f.progress(id)
	if v.Phase != acqEnabled || v.Reason != "" {
		t.Fatalf("after license: %+v", v)
	}
	st := f.installed("paid-gate")
	if !st.State.DesiredEnabled || st.DesiredDigest != pkg.artifact.Descriptor.ArchiveSHA256 || !sameScopes(st.ApprovedScopes, pkg.artifact.Manifest.Scopes) {
		t.Fatalf("installed state %+v", st)
	}
	gen := st.State.DesiredGeneration
	if v = f.progress(id); v.Phase != acqEnabled || f.installed("paid-gate").State.DesiredGeneration != gen {
		t.Fatal("repeated progress changed state")
	}
	if c := f.audit.find("plugin.acquisition_create"); len(c) != 1 || c[0].ActorID != 1 {
		t.Fatalf("create audit %+v", c)
	}
	if done := f.audit.find("plugin.acquisition_enabled"); len(done) != 1 || done[0].Metadata["initiator_id"] != uint64(1) {
		t.Fatalf("enabled audit %+v", done)
	}
}

// 创建时用已签名目录核对：版本摘要必须存在、批准的权限必须与清单完全相等。
func TestAcquisitionCreateRejectsUnsignedSelection(t *testing.T) {
	f := newAcqFixture(t, true)
	pkg := f.add("paid-gate", "1.0.0", true, nil)
	for name, mutate := range map[string]func(*acquisitionRequest){
		"fewer-scopes": func(r *acquisitionRequest) { r.ApprovedScopes = r.ApprovedScopes[:1] },
		"extra-scope":  func(r *acquisitionRequest) { r.ApprovedScopes = append(r.ApprovedScopes, "storefront:member:read") },
		"digest":       func(r *acquisitionRequest) { r.Digest = strings.Repeat("0", 64) },
		"version":      func(r *acquisitionRequest) { r.Version = "1.0.1" },
		"return":       func(r *acquisitionRequest) { r.ReturnOrigin = "https://admin.example/path" },
		"kind":         func(r *acquisitionRequest) { r.Kind = "gift" },
		"revision":     func(r *acquisitionRequest) { r.PriceRevision = "x" },
	} {
		req := f.request(pkg, "purchase")
		mutate(&req)
		if _, e := f.s.createAcquisition(f.ctx, req, f.actor()); e == nil {
			t.Fatal(name, "accepted")
		}
	}
	if list, e := f.s.listAcquisitions(f.ctx); e != nil || len(list) != 0 {
		t.Fatal("rejected intent persisted", list, e)
	}
}

// 简报 3：锁定版本下架、不在许可范围、权限不一致时停在待确认并给出原因，不自动换版本。
func TestAcquisitionStopsForConfirmation(t *testing.T) {
	t.Run("withdrawn", func(t *testing.T) {
		f := newAcqFixture(t, true)
		old := f.add("paid-gate", "1.0.0", true, nil)
		f.add("paid-gate", "1.1.0", true, nil)
		created, e := f.s.createAcquisition(f.ctx, f.request(old, "purchase"), f.actor())
		if e != nil {
			t.Fatal(e)
		}
		f.mu.Lock()
		f.withdrawn[old.artifact.Descriptor.ArchiveSHA256] = true
		f.mu.Unlock()
		f.grant("paid-gate", "1.0.0", "2.0.0", "1")
		v := f.progress(created.Acquisition.ID)
		if v.Phase != acqNeedsConfirmation || v.Reason != "version_withdrawn" || v.NewerVersion != "1.1.0" {
			t.Fatalf("%+v", v)
		}
		if f.installed("paid-gate").State.DesiredGeneration != 0 {
			t.Fatal("switched to another version")
		}
	})
	t.Run("out-of-license-range", func(t *testing.T) {
		f := newAcqFixture(t, true)
		pkg := f.add("paid-gate", "1.0.0", true, nil)
		created, e := f.s.createAcquisition(f.ctx, f.request(pkg, "purchase"), f.actor())
		if e != nil {
			t.Fatal(e)
		}
		f.grant("paid-gate", "2.0.0", "3.0.0", "1")
		v := f.progress(created.Acquisition.ID)
		if v.Phase != acqNeedsConfirmation || v.Reason != "version_out_of_range" {
			t.Fatalf("%+v", v)
		}
		if f.installed("paid-gate").State.DesiredGeneration != 0 {
			t.Fatal("installed outside license range")
		}
	})
	t.Run("unbound-stale-scopes", func(t *testing.T) {
		// 未绑定时付费目录不可见：带着过时权限发起的意向也只是“仅绑定”（裁定 R29），
		// 绑定后按签名目录给出真实权限并停下等确认，不会拿过时的批准去安装。
		f := newAcqFixture(t, false)
		pkg := f.add("paid-gate", "1.0.0", true, nil)
		req := f.request(pkg, "purchase")
		req.ApprovedScopes = req.ApprovedScopes[:1]
		created, e := f.s.createAcquisition(f.ctx, req, f.actor())
		if e != nil {
			t.Fatal(e)
		}
		f.mu.Lock()
		f.pairStatus = "approved"
		f.mu.Unlock()
		f.grant("paid-gate", "1.0.0", "2.0.0", "1")
		v := f.progress(created.Acquisition.ID)
		if v.Phase != acqNeedsConfirmation || v.Reason != "scopes_unconfirmed" || !sameScopes(v.RequiredScopes, pkg.artifact.Manifest.Scopes) {
			t.Fatalf("%+v", v)
		}
		if f.installed("paid-gate").State.DesiredGeneration != 0 {
			t.Fatal("installed with unapproved scopes")
		}
	})
}

// 简报 4：免费插件不等许可、不出结账地址、不发起配对。
func TestAcquisitionFreePluginSkipsCheckout(t *testing.T) {
	f := newAcqFixture(t, false)
	pkg := f.add("free-gate", "1.0.0", false, nil)
	req := f.request(pkg, "purchase")
	req.PriceRevision = ""
	created, e := f.s.createAcquisition(f.ctx, req, f.actor())
	if e != nil {
		t.Fatal(e)
	}
	if created.CheckoutURL != "" || created.Nonce != "" || !created.Acquisition.Free {
		t.Fatalf("%+v", created)
	}
	v := f.progress(created.Acquisition.ID)
	if v.Phase != acqEnabled {
		t.Fatalf("%+v", v)
	}
	if st := f.installed("free-gate"); !st.State.DesiredEnabled || st.DesiredDigest != pkg.artifact.Descriptor.ArchiveSHA256 {
		t.Fatalf("%+v", st)
	}
	if f.count("start") != 0 || f.count("sync") != 0 {
		t.Fatal("free plugin touched binding", f.calls)
	}
}

// 简报 5：进程重启后，由授权同步循环接着推进。
func TestAcquisitionResumesFromEntitlementSyncAfterRestart(t *testing.T) {
	f := newAcqFixture(t, true)
	pkg := f.add("paid-gate", "1.0.0", true, nil)
	created, e := f.s.createAcquisition(f.ctx, f.request(pkg, "purchase"), f.actor())
	if e != nil {
		t.Fatal(e)
	}
	f.grant("paid-gate", "1.0.0", "2.0.0", "1")
	old := f.s.manager
	restarted := NewManager(old.repo, old.packages, old.loader)
	restarted.bindingBox = old.bindingBox
	restarted.licensing = old.licensing
	s := NewAdminPluginService(restarted, f.s.az)
	stop := restarted.startEntitlementSync(time.Millisecond, 20*time.Millisecond)
	defer stop()
	deadline := time.Now().Add(10 * time.Second)
	// 后台先启用插件，再保存购买意向。等意向落库后再核对插件状态。
	for {
		list, e := s.listAcquisitions(f.ctx)
		if e != nil || len(list) != 1 || list[0].ID != created.Acquisition.ID {
			t.Fatal(list, e)
		}
		if list[0].Phase == acqEnabled {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("background sync did not resume acquisition: phase=%s reason=%s", list[0].Phase, list[0].Reason)
		}
		time.Sleep(20 * time.Millisecond)
	}
	st, e := restarted.Status(f.ctx, "paid-gate")
	if e != nil || !st.State.DesiredEnabled || st.DesiredDigest != pkg.artifact.Descriptor.ArchiveSHA256 {
		t.Fatal(st, e)
	}
}

// 简报 6：24 小时过期，过期后不再安装，重试也不复活。
func TestAcquisitionExpiresAfter24Hours(t *testing.T) {
	f := newAcqFixture(t, true)
	pkg := f.add("paid-gate", "1.0.0", true, nil)
	created, e := f.s.createAcquisition(f.ctx, f.request(pkg, "purchase"), f.actor())
	if e != nil {
		t.Fatal(e)
	}
	if created.Acquisition.ExpiresAt-created.Acquisition.CreatedAt != int64(24*time.Hour/time.Second) {
		t.Fatalf("%+v", created.Acquisition)
	}
	f.s.now = func() time.Time { return time.Now().Add(24*time.Hour + time.Second) }
	f.grant("paid-gate", "1.0.0", "2.0.0", "1")
	if v := f.progress(created.Acquisition.ID); v.Phase != acqExpired {
		t.Fatalf("%+v", v)
	}
	v, e := f.s.retryAcquisition(f.ctx, created.Acquisition.ID, acquisitionRetry{}, f.actor())
	if e != nil || v.Phase != acqExpired {
		t.Fatal(v, e)
	}
	if f.installed("paid-gate").State.DesiredGeneration != 0 {
		t.Fatal("expired intent installed")
	}
}

// 简报 7：伪造或重放订单号不改变状态，只作展示。
func TestAcquisitionForgedOrderIDDoesNotChangeState(t *testing.T) {
	f := newAcqFixture(t, true)
	pkg := f.add("paid-gate", "1.0.0", true, nil)
	created, e := f.s.createAcquisition(f.ctx, f.request(pkg, "purchase"), f.actor())
	if e != nil {
		t.Fatal(e)
	}
	for i := 0; i < 2; i++ {
		v, e := f.s.retryAcquisition(f.ctx, created.Acquisition.ID, acquisitionRetry{OrderID: "M20261207000001"}, f.actor())
		if e != nil {
			t.Fatal(e)
		}
		if v.Phase != acqAwaitingPayment || len(v.OrderIDs) != 1 || v.OrderIDs[0] != "M20261207000001" {
			t.Fatalf("%+v", v)
		}
	}
	if _, e = f.s.retryAcquisition(f.ctx, created.Acquisition.ID, acquisitionRetry{OrderID: "bad id\n"}, f.actor()); e == nil {
		t.Fatal("malformed order id accepted")
	}
	if f.installed("paid-gate").State.DesiredGeneration != 0 {
		t.Fatal("order id signal installed a paid plugin")
	}
}

// 简报 8：配对自动确认只对本意向发起的配对生效；配对码只在创建响应里出现。
func TestAcquisitionAutoConfirmsOnlyItsOwnPairing(t *testing.T) {
	t.Run("own-pair", func(t *testing.T) {
		f := newAcqFixture(t, false)
		pkg := f.add("paid-gate", "1.0.0", true, nil)
		created, e := f.s.createAcquisition(f.ctx, f.request(pkg, "purchase"), f.actor())
		if e != nil {
			t.Fatal(e)
		}
		u, _ := url.Parse(created.CheckoutURL)
		if u.Fragment != "pair="+f.userCode {
			t.Fatalf("checkout url %q", created.CheckoutURL)
		}
		if strings.Contains(u.RawQuery, f.userCode) {
			t.Fatal("pair code in query string")
		}
		v := f.progress(created.Acquisition.ID)
		if v.Phase != acqAwaitingPayment || f.count("confirm") != 0 {
			t.Fatalf("%+v %v", v, f.calls)
		}
		f.mu.Lock()
		f.pairStatus = "approved"
		f.mu.Unlock()
		v = f.progress(created.Acquisition.ID)
		if v.BindingState != "bound" || v.AccountName != "buyer" || f.count("confirm") != 1 {
			t.Fatalf("%+v %v", v, f.calls)
		}
		raw, _ := json.Marshal(v)
		list, _ := f.s.listAcquisitions(f.ctx)
		rawList, _ := json.Marshal(list)
		for _, leaked := range [][]byte{raw, rawList} {
			if bytes.Contains(leaked, []byte(f.userCode)) || bytes.Contains(leaked, []byte(created.Nonce)) {
				t.Fatal("pair code or nonce leaked into progress")
			}
		}
		f.audit.mu.Lock()
		rawAudit, _ := json.Marshal(f.audit.entries)
		f.audit.mu.Unlock()
		if bytes.Contains(rawAudit, []byte(f.userCode)) || bytes.Contains(rawAudit, []byte(created.Nonce)) {
			t.Fatal("pair code or nonce in audit")
		}
	})
	t.Run("other-pair", func(t *testing.T) {
		f := newAcqFixture(t, false)
		pkg := f.add("paid-gate", "1.0.0", true, nil)
		created, e := f.s.createAcquisition(f.ctx, f.request(pkg, "purchase"), f.actor())
		if e != nil {
			t.Fatal(e)
		}
		// 管理员在绑定面板取消，再手动发起另一组配对：它仍要人工二次确认。
		m := f.s.manager
		if _, e = m.bindingOperation(f.ctx, bindingAction{Action: "cancel"}, f.actor()); e != nil {
			t.Fatal(e)
		}
		if _, e = m.bindingOperation(f.ctx, bindingAction{Action: "start"}, f.actor()); e != nil {
			t.Fatal(e)
		}
		f.mu.Lock()
		f.pairStatus = "approved"
		f.mu.Unlock()
		f.progress(created.Acquisition.ID)
		if f.count("confirm") != 0 {
			t.Fatal("auto-confirmed a pairing the intent did not start")
		}
		if view, _ := m.bindingStatus(f.ctx); view.State == "bound" {
			t.Fatal("bound without manual confirmation")
		}
		// 已有其他来源的待定配对时，不能再创建会自动确认的意向。
		if _, e = f.s.createAcquisition(f.ctx, f.request(pkg, "purchase"), f.actor()); e == nil {
			t.Fatal("intent adopted a foreign pairing")
		}
	})
}

// 简报 9：非超管、分站、匿名请求被拒（在读取请求体之前）。
func TestAcquisitionRoutesRequireMainSiteSuperAdmin(t *testing.T) {
	f := newAcqFixture(t, true)
	for _, tc := range []struct {
		name   string
		ctx    context.Context
		status int
	}{{"anonymous", context.Background(), 401}, {"other-site", tenancy.WithContext(f.ctx, tenancy.Context{SubsiteID: 42}), 403}, {"operator", authn.WithClaims(f.ctx, &authn.Claims{Subject: 2, RoleID: 2, Realm: authn.RealmAdmin}), 403}} {
		t.Run(tc.name, func(t *testing.T) {
			srv := khttp.NewServer(khttp.Middleware(func(next middleware.Handler) middleware.Handler {
				return func(_ context.Context, in any) (any, error) { return next(tc.ctx, in) }
			}))
			f.s.RegisterMarket(srv)
			id := strings.Repeat("a", 32)
			for _, route := range []struct{ method, path string }{{"POST", "acquisitions"}, {"GET", "acquisitions"}, {"GET", "acquisitions/" + id}, {"POST", "acquisitions/" + id + "/retry"}} {
				w := httptest.NewRecorder()
				srv.ServeHTTP(w, httptest.NewRequest(route.method, marketPrefix+"/"+route.path, bytes.NewBufferString("bad json")))
				if w.Code != tc.status {
					t.Fatalf("%s %s = %d %s", route.method, route.path, w.Code, w.Body)
				}
			}
		})
	}
	// 超管主站：通过 HTTP 创建免费意向，响应字段名供后台界面使用。
	pkg := f.add("free-gate", "1.0.0", false, nil)
	srv := khttp.NewServer(khttp.Middleware(func(next middleware.Handler) middleware.Handler {
		return func(_ context.Context, in any) (any, error) { return next(f.ctx, in) }
	}))
	f.s.RegisterMarket(srv)
	req := f.request(pkg, "purchase")
	req.PriceRevision = ""
	body, _ := json.Marshal(req)
	w := httptest.NewRecorder()
	srv.ServeHTTP(w, httptest.NewRequest("POST", marketPrefix+"/acquisitions", bytes.NewReader(body)))
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body)
	}
	var out struct {
		Acquisition struct {
			ID    string `json:"id"`
			Phase string `json:"phase"`
		} `json:"acquisition"`
	}
	if e := json.Unmarshal(w.Body.Bytes(), &out); e != nil || !hex32.MatchString(out.Acquisition.ID) {
		t.Fatal(w.Body, e)
	}
	w = httptest.NewRecorder()
	srv.ServeHTTP(w, httptest.NewRequest("GET", marketPrefix+"/acquisitions/"+out.Acquisition.ID, nil))
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"phase":"enabled"`) {
		t.Fatal(w.Code, w.Body)
	}
}

// 设计第 5 节：续费不重装，只等付款后签发的新许可；已停用且权限未变的恢复启用。
func TestAcquisitionRenewalDoesNotReinstall(t *testing.T) {
	f := newAcqFixture(t, true)
	pkg := f.add("paid-gate", "1.0.0", true, nil)
	f.grant("paid-gate", "1.0.0", "2.0.0", "1")
	created, e := f.s.createAcquisition(f.ctx, f.request(pkg, "purchase"), f.actor())
	if e != nil {
		t.Fatal(e)
	}
	if v := f.progress(created.Acquisition.ID); v.Phase != acqEnabled {
		t.Fatalf("%+v", v)
	}
	st := f.installed("paid-gate")
	c := command(pkg, "disable", st.State.DesiredGeneration)
	c.TargetDigest = ""
	if _, e = f.s.manager.Operate(f.ctx, c); e != nil {
		t.Fatal(e)
	}
	disabled := f.installed("paid-gate").State.DesiredGeneration
	renewal, e := f.s.createAcquisition(f.ctx, f.request(pkg, "renew"), f.actor())
	if e != nil {
		t.Fatal(e)
	}
	if v := f.progress(renewal.Acquisition.ID); v.Phase != acqAwaitingPayment {
		t.Fatalf("old license treated as renewal: %+v", v)
	}
	f.grant("paid-gate", "1.0.0", "2.0.0", "2")
	if v := f.progress(renewal.Acquisition.ID); v.Phase != acqEnabled {
		t.Fatalf("%+v", v)
	}
	st = f.installed("paid-gate")
	if !st.State.DesiredEnabled || st.DesiredDigest != pkg.artifact.Descriptor.ArchiveSHA256 || st.State.DesiredGeneration != disabled+1 {
		t.Fatalf("renewal reinstalled or did not re-enable: %+v", st)
	}
}

// 审阅 Important 1：同一节流窗口内多次查进度只向市场 sync 一次；新收到订单号时立即 sync 一次；
// 后台循环刚同步过，推进时不再 sync。
func TestAcquisitionThrottlesMarketSync(t *testing.T) {
	f := newAcqFixture(t, true)
	f.s.syncEvery = time.Minute
	pkg := f.add("paid-gate", "1.0.0", true, nil)
	created, e := f.s.createAcquisition(f.ctx, f.request(pkg, "purchase"), f.actor())
	if e != nil {
		t.Fatal(e)
	}
	id := created.Acquisition.ID
	for i := 0; i < 3; i++ {
		f.progress(id)
	}
	if n := f.count("sync"); n != 1 {
		t.Fatalf("progress synced %d times in one window", n)
	}
	for i := 0; i < 2; i++ {
		if _, e = f.s.retryAcquisition(f.ctx, id, acquisitionRetry{OrderID: "M1"}, f.actor()); e != nil {
			t.Fatal(e)
		}
	}
	if n := f.count("sync"); n != 2 {
		t.Fatalf("new order signal should sync once, got %d", n)
	}
	f.s.syncEvery = 0
	f.s.advanceAcquisitions(f.ctx)
	if n := f.count("sync"); n != 2 {
		t.Fatalf("background worker re-synced after the loop: %d", n)
	}
	if f.installed("paid-gate").State.DesiredGeneration != 0 {
		t.Fatal("installed without license")
	}
}

// 审阅 Important 2：请求取消或下载暂时失败不会把可恢复的意向打成失败。
func TestAcquisitionSurvivesCancelledRequestAndTransientDownload(t *testing.T) {
	f := newAcqFixture(t, true)
	first := f.add("paid-gate", "1.0.0", true, nil)
	second := f.add("paid-two", "1.0.0", true, nil)
	a, e := f.s.createAcquisition(f.ctx, f.request(first, "purchase"), f.actor())
	if e != nil {
		t.Fatal(e)
	}
	f.grant("paid-gate", "1.0.0", "2.0.0", "1")
	f.mu.Lock()
	f.failArtifact = 1
	f.mu.Unlock()
	base := time.Now()
	f.at(base, 0)
	v := f.progress(a.Acquisition.ID)
	if v.Phase != acqInstalling || v.Reason != "market_unavailable" || f.count("artifact") != 1 {
		t.Fatalf("transient download failure: %+v %v", v, f.calls)
	}
	// 终审 F1：退避期内查进度与后台循环都不再拉目录、不再下载。
	catalogs := f.count("catalog")
	f.at(base, 59*time.Second)
	if v = f.progress(a.Acquisition.ID); v.Phase != acqInstalling || v.Reason != "market_unavailable" {
		t.Fatalf("%+v", v)
	}
	f.s.advanceAcquisitions(f.ctx)
	if f.count("artifact") != 1 || f.count("catalog") != catalogs {
		t.Fatalf("retried inside the backoff window: %v", f.calls)
	}
	f.at(base, 61*time.Second)
	if v = f.progress(a.Acquisition.ID); v.Phase != acqEnabled {
		t.Fatalf("did not recover: %+v", v)
	}
	b, e := f.s.createAcquisition(f.ctx, f.request(second, "purchase"), f.actor())
	if e != nil {
		t.Fatal(e)
	}
	f.grant("paid-two", "1.0.0", "2.0.0", "1")
	cancelled, cancel := context.WithCancel(f.ctx)
	cancel()
	v, e = f.s.acquisitionProgress(cancelled, b.Acquisition.ID)
	if e != nil || v.Phase == acqFailed {
		t.Fatalf("cancelled request broke the intent: %+v %v", v, e)
	}
	if v = f.progress(b.Acquisition.ID); v.Phase != acqEnabled {
		t.Fatalf("%+v", v)
	}
}

// 审阅 Important 2：自动确认丢了响应（绑定停在 confirming），下一轮用轮询到的账户重试确认。
func TestAcquisitionResumesInterruptedConfirm(t *testing.T) {
	f := newAcqFixture(t, false)
	pkg := f.add("paid-gate", "1.0.0", true, nil)
	created, e := f.s.createAcquisition(f.ctx, f.request(pkg, "purchase"), f.actor())
	if e != nil {
		t.Fatal(e)
	}
	f.mu.Lock()
	f.pairStatus = "approved"
	f.failConfirm = 1
	f.mu.Unlock()
	if v := f.progress(created.Acquisition.ID); v.BindingState != "confirming" || v.Phase != acqAwaitingPayment {
		t.Fatalf("%+v", v)
	}
	if v := f.progress(created.Acquisition.ID); v.BindingState != "bound" || f.count("confirm") != 2 {
		t.Fatalf("%+v %d", v, f.count("confirm"))
	}
}

// 审阅 Important 3：锁定版本已有有效许可时，购买不返回结账地址，直接安装并标记已拥有。
func TestAcquisitionPurchaseAlreadyLicensedSkipsCheckout(t *testing.T) {
	f := newAcqFixture(t, true)
	pkg := f.add("paid-gate", "1.0.0", true, nil)
	f.grant("paid-gate", "1.0.0", "2.0.0", "1")
	if _, e := f.s.manager.bindingOperation(f.ctx, bindingAction{Action: "sync"}, LocalActor()); e != nil {
		t.Fatal(e)
	}
	created, e := f.s.createAcquisition(f.ctx, f.request(pkg, "purchase"), f.actor())
	if e != nil {
		t.Fatal(e)
	}
	if created.CheckoutURL != "" || created.Nonce != "" || !created.Owned || created.Acquisition.Phase != acqEnabled {
		t.Fatalf("%+v", created)
	}
	renewal, e := f.s.createAcquisition(f.ctx, f.request(pkg, "renew"), f.actor())
	if e != nil || renewal.CheckoutURL == "" || renewal.Owned {
		t.Fatalf("renewal must still pay: %+v %v", renewal, e)
	}
}

// 终审 F1：瞬时失败按 60 秒起指数退避，封顶 5 分钟；成功后清零。
func TestAcquisitionDownloadBackoff(t *testing.T) {
	for n, want := range map[int]time.Duration{1: time.Minute, 2: 2 * time.Minute, 3: 4 * time.Minute, 4: 5 * time.Minute, 30: 5 * time.Minute} {
		if got := acquisitionBackoff(n); got != want {
			t.Fatalf("backoff(%d) = %v want %v", n, got, want)
		}
	}
	f := newAcqFixture(t, true)
	pkg := f.add("paid-gate", "1.0.0", true, nil)
	created, e := f.s.createAcquisition(f.ctx, f.request(pkg, "purchase"), f.actor())
	if e != nil {
		t.Fatal(e)
	}
	id := created.Acquisition.ID
	f.grant("paid-gate", "1.0.0", "2.0.0", "1")
	f.mu.Lock()
	f.failArtifact = 2
	f.mu.Unlock()
	base := time.Now()
	for _, step := range []struct {
		offset    time.Duration
		downloads int
		phase     string
	}{{0, 1, acqInstalling}, {61 * time.Second, 2, acqInstalling}, {61*time.Second + 119*time.Second, 2, acqInstalling}, {61*time.Second + 121*time.Second, 3, acqEnabled}} {
		f.at(base, step.offset)
		v := f.progress(id)
		if v.Phase != step.phase || f.count("artifact") != step.downloads {
			t.Fatalf("at %v: %+v downloads=%d", step.offset, v, f.count("artifact"))
		}
	}
	a, e := f.s.manager.repo.getAcquisition(f.ctx, id)
	if e != nil || a.RetryAt != 0 || a.Attempts != 0 {
		t.Fatalf("backoff not cleared: %+v %v", a, e)
	}
}

// 终审 F1：摘要不符、市场拒绝（403）等永久错误直接失败并给出原因，不再反复整包下载；修好后可重试。
func TestAcquisitionPermanentDownloadFailureStops(t *testing.T) {
	for _, bad := range []string{"corrupt", "forbidden"} {
		t.Run(bad, func(t *testing.T) {
			f := newAcqFixture(t, true)
			pkg := f.add("paid-gate", "1.0.0", true, nil)
			created, e := f.s.createAcquisition(f.ctx, f.request(pkg, "purchase"), f.actor())
			if e != nil {
				t.Fatal(e)
			}
			id := created.Acquisition.ID
			f.grant("paid-gate", "1.0.0", "2.0.0", "1")
			f.mu.Lock()
			f.badArtifact = bad
			f.mu.Unlock()
			if v := f.progress(id); v.Phase != acqFailed || v.Reason != "download_failed" {
				t.Fatalf("%+v", v)
			}
			f.progress(id)
			f.s.advanceAcquisitions(f.ctx)
			if n := f.count("artifact"); n != 1 {
				t.Fatalf("permanent failure downloaded %d times", n)
			}
			if len(f.audit.find("plugin.acquisition_failed")) != 1 {
				t.Fatal("failure not audited")
			}
			f.mu.Lock()
			f.badArtifact = ""
			f.mu.Unlock()
			v, e := f.s.retryAcquisition(f.ctx, id, acquisitionRetry{}, f.actor())
			if e != nil || v.Phase != acqEnabled {
				t.Fatalf("retry after fix: %+v %v", v, e)
			}
		})
	}
}
