package plugin

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/NovaWorks/zcard-next/server/internal/conf"
	"github.com/NovaWorks/zcard-next/server/internal/data"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/procurementorder"
	"github.com/NovaWorks/zcard-next/server/internal/mods/plugin/port"
	pc "github.com/NovaWorks/zcard-next/server/internal/platform/plugincontract"
	pl "github.com/NovaWorks/zcard-next/server/internal/platform/pluginlicense"
	"github.com/NovaWorks/zcard-next/server/internal/platform/tenancy"
)

// okDriverScript 定义五个必选操作，外加夹具清单声明的 listCategories 与 verifyCallback。
const okDriverScript = `var driver={
  ping:function(c,i){return {balanceCents:-1}},
  listProducts:function(c,i){return {total:0,items:[]}},
  getStock:function(c,i){return {stock:1}},
  createOrder:function(c,i){return {upstreamOrderId:"A",status:"pending",amountCents:1}},
  getOrder:function(c,i){return {upstreamOrderId:i.upstreamOrderId,status:"pending",amountCents:1}},
  listCategories:function(c,i){return {items:[]}},
  verifyCallback:function(c,i){return {orderNo:"PO-1",status:"pending"}}
};`

// testDriverPackages 与 testPackages 用同一把签名钥匙，但宿主是当前版本（接口 2、提供货源驱动能力）。
func testDriverPackages(t *testing.T) (*FilePackages, ed25519.PrivateKey) {
	t.Helper()
	return driverPackagesAt(t, t.TempDir())
}
func driverPackagesAt(t *testing.T, root string) (*FilePackages, ed25519.PrivateKey) {
	t.Helper()
	seed := sha256.Sum256([]byte("zcard P1 TEST ONLY signing key"))
	key := ed25519.NewKeyFromSeed(seed[:])
	p, err := NewFilePackages(root, map[string]ed25519.PublicKey{"test-artifact": key.Public().(ed25519.PublicKey)}, pc.CurrentHost("1.2.144", true))
	if err != nil {
		t.Fatal(err)
	}
	return p, key
}
func driverManifest(t *testing.T, id, version string) pc.Manifest {
	t.Helper()
	raw, err := os.ReadFile("../../platform/plugincontract/testdata/manifest-v2-driver.json")
	if err != nil {
		t.Fatal(err)
	}
	var m pc.Manifest
	if err = json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	m.ID, m.Version = id, version
	return m
}
func signedDriverPackage(t *testing.T, key ed25519.PrivateKey, id, version, script string) packageFixture {
	t.Helper()
	return signedManifestPackage(t, key, driverManifest(t, id, version), script)
}
func signedManifestPackage(t *testing.T, key ed25519.PrivateKey, m pc.Manifest, script string) packageFixture {
	t.Helper()
	manifest, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for _, f := range []struct {
		name string
		body []byte
	}{{"manifest.json", manifest}, {"main.js", []byte(script)}} {
		fw, e := w.Create(f.name)
		if e != nil {
			t.Fatal(e)
		}
		if _, e = fw.Write(f.body); e != nil {
			t.Fatal(e)
		}
	}
	if err = w.Close(); err != nil {
		t.Fatal(err)
	}
	d := pc.ArtifactDescriptor{SchemaVersion: 1, PluginID: m.ID, Version: m.Version, ManifestSHA256: pcDigest(manifest), ArchiveSHA256: pcDigest(buf.Bytes()), ArchiveBytes: pc.Decimal(strconv.Itoa(buf.Len())), KeyID: "test-artifact"}
	desc, _ := json.Marshal(d)
	msg, err := pc.SigningMessage(d)
	if err != nil {
		t.Fatal(err)
	}
	return packageFixture{desc, ed25519.Sign(key, msg), buf.Bytes(), port.Artifact{Descriptor: d, Manifest: m}}
}

// eachDriverDatabase 照 TestFoundation 的写法在三种数据库上运行；外部库共用，所以插件 ID 带随机后缀。
func eachDriverDatabase(t *testing.T, fn func(t *testing.T, d *data.Data, ctx context.Context, driver string)) {
	for _, driver := range []string{"sqlite", "mysql", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			source := filepath.Join(t.TempDir(), "driver.db")
			if driver != "sqlite" {
				source = os.Getenv("ZCARD_P1_" + strings.ToUpper(driver) + "_DSN")
				if source == "" {
					t.Skip("isolated P1 database not configured")
				}
			}
			d, cleanup, err := data.NewData(&conf.Data{Database: &conf.Data_Database{Driver: driver, Source: source}})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(cleanup)
			ctx := tenancy.WithContext(context.Background(), tenancy.Main())
			if err = d.Client.Schema.Create(ctx); err != nil {
				t.Fatal(err)
			}
			fn(t, d, ctx, driver)
		})
	}
}

// uniqueDriverID 不超过 23 个字符（渠道驱动字段的列宽限制）。
func uniqueDriverID(prefix string) string {
	var b [5]byte
	_, _ = rand.Read(b[:])
	return prefix + "-" + strconv.FormatUint(uint64(b[0])<<32|uint64(b[1])<<24|uint64(b[2])<<16|uint64(b[3])<<8|uint64(b[4]), 36)
}
func newDriverManager(d *data.Data, p *FilePackages) *Manager {
	return NewManager(NewRepo(d, NewCoordinator(), nil), p, NewRuntimeLoader(p))
}
func installDriver(t *testing.T, ctx context.Context, m *Manager, f packageFixture) {
	t.Helper()
	if _, err := m.Import(ctx, command(f, "import", 0), f.descriptor, f.signature, bytes.NewReader(f.archive)); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Operate(ctx, command(f, "enable", 1)); err != nil {
		t.Fatal(err)
	}
}
func lifecycle(t *testing.T, ctx context.Context, m *Manager, f packageFixture, action string, generation uint64) error {
	t.Helper()
	c := command(f, action, generation)
	if action == "disable" || action == "uninstall" {
		c.TargetDigest = ""
	}
	_, err := m.Operate(ctx, c)
	return err
}
func supplyCall(op string) pc.Call {
	return pc.Call{Capability: pc.CapabilitySupplyAdapter, Operation: op, Input: json.RawMessage(`{"upstreamOrderId":"A"}`)}
}
func wantContractError(t *testing.T, err error, code pc.ErrorCode, detail string) {
	t.Helper()
	var ce *pc.Error
	if !errors.As(err, &ce) || ce.Code != code || (detail != "" && ce.Detail != detail) {
		t.Fatalf("want %s/%s, got %v", code, detail, err)
	}
}
func mustInvoke(t *testing.T, ctx context.Context, m *Manager, id, op string) pc.Reply {
	t.Helper()
	reply, err := m.Invoke(ctx, id, supplyCall(op))
	if err != nil || reply.Error != nil {
		t.Fatalf("%s: %+v %v", op, reply, err)
	}
	return reply
}
func assertNoRestrictedResidue(t *testing.T, m *Manager) {
	t.Helper()
	c := m.coordinator
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.restricted) != 0 || c.draining != 0 {
		t.Fatalf("restricted=%d draining=%d", len(c.restricted), c.draining)
	}
}

func TestClassifyDriver(t *testing.T) {
	ok := driverFacts{Installed: true, Enabled: true, PackageOK: true, IdentityOK: true, IsDriver: true, License: pl.Valid}
	with := func(change func(*driverFacts)) driverFacts { f := ok; change(&f); return f }
	for _, tc := range []struct {
		name   string
		facts  driverFacts
		state  DriverState
		reason string
		code   pc.ErrorCode
	}{
		{"active", ok, DriverActive, "", ""},
		{"disabled", with(func(f *driverFacts) { f.Enabled = false }), DriverRestricted, "plugin_disabled", pc.Unavailable},
		{"expired", with(func(f *driverFacts) { f.License = pl.Expired }), DriverRestricted, string(pl.Expired), pc.Unavailable},
		{"revoked", with(func(f *driverFacts) { f.License = pl.Revoked }), DriverRestricted, string(pl.Revoked), pc.Unavailable},
		{"missing-license", with(func(f *driverFacts) { f.License = pl.Missing }), DriverRestricted, string(pl.Missing), pc.Unavailable},
		{"not-yet-valid", with(func(f *driverFacts) { f.License = pl.NotYetValid }), DriverRestricted, string(pl.NotYetValid), pc.Unavailable},
		{"security", with(func(f *driverFacts) { f.License = pl.SafetyRevoked }), DriverBlocked, "security_revoked", pc.Forbidden},
		{"disabled-security", with(func(f *driverFacts) { f.Enabled = false; f.License = pl.SafetyRevoked }), DriverBlocked, "security_revoked", pc.Forbidden},
		{"security-over-blocks", with(func(f *driverFacts) { f.License = pl.SafetyRevoked; f.Blocks = []port.BlockReason{port.BlockRuntime} }), DriverBlocked, "security_revoked", pc.Forbidden},
		{"license-incompatible", with(func(f *driverFacts) { f.License = pl.Incompatible }), DriverBlocked, "incompatible", pc.Incompatible},
		{"block-incompatible", with(func(f *driverFacts) { f.Blocks = []port.BlockReason{port.BlockIncompatible} }), DriverBlocked, "incompatible", pc.Incompatible},
		{"identity-mismatch", with(func(f *driverFacts) { f.IdentityOK = false }), DriverBlocked, "incompatible", pc.Incompatible},
		{"package-unreadable", with(func(f *driverFacts) { f.PackageOK = false; f.IdentityOK = false; f.IsDriver = false }), DriverBlocked, "package_missing", pc.Incompatible},
		{"block-missing", with(func(f *driverFacts) { f.Blocks = []port.BlockReason{port.BlockMissing} }), DriverBlocked, "package_missing", pc.Incompatible},
		{"runtime-fault", with(func(f *driverFacts) { f.Blocks = []port.BlockReason{port.BlockRuntime} }), DriverBlocked, "runtime_fault", pc.Incompatible},
		{"not-installed", driverFacts{}, DriverBlocked, "not_installed", pc.Incompatible},
		{"not-a-driver", with(func(f *driverFacts) { f.IsDriver = false }), DriverBlocked, "not_a_driver", pc.Incompatible},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state, reason := classifyDriver(tc.facts)
			if state != tc.state || reason != tc.reason {
				t.Fatalf("got %s/%q", state, reason)
			}
			err := driverDenial(state, reason)
			if tc.code == "" {
				if err != nil {
					t.Fatalf("active denied: %v", err)
				}
				return
			}
			wantContractError(t, err, tc.code, tc.reason)
		})
	}
}

func TestDriverLeaseLifecycle(t *testing.T) {
	eachDriverDatabase(t, func(t *testing.T, d *data.Data, ctx context.Context, _ string) {
		root := t.TempDir()
		p, key := driverPackagesAt(t, root)
		id := uniqueDriverID("dj")
		f := signedDriverPackage(t, key, id, "0.1.0", okDriverScript)
		m := newDriverManager(d, p)
		installDriver(t, ctx, m, f)
		// 1) 正常状态下全部操作可用。
		mustInvoke(t, ctx, m, id, pc.OpCreateOrder)
		if out := mustInvoke(t, ctx, m, id, pc.OpGetOrder); !strings.Contains(string(out.Output), `"upstreamOrderId":"A"`) {
			t.Fatalf("getOrder output %s", out.Output)
		}
		// 2) 停用后只放行查单与回调验签。
		if err := lifecycle(t, ctx, m, f, "disable", 2); err != nil {
			t.Fatal(err)
		}
		reply, err := m.Invoke(ctx, id, supplyCall(pc.OpCreateOrder))
		wantContractError(t, err, pc.Unavailable, "plugin_disabled")
		if reply.RequestsSent != 0 {
			t.Fatal("denied call sent requests")
		}
		mustInvoke(t, ctx, m, id, pc.OpGetOrder)
		mustInvoke(t, ctx, m, id, pc.OpVerifyCallback)
		// 3) 模拟重启：同一数据库与安装包目录，什么都不预加载。
		p2, _ := driverPackagesAt(t, root)
		restarted := newDriverManager(d, p2)
		if err = restarted.Reconcile(ctx); err != nil {
			t.Fatal(err)
		}
		mustInvoke(t, ctx, restarted, id, pc.OpGetOrder)
		_, err = restarted.Invoke(ctx, id, supplyCall(pc.OpPing))
		wantContractError(t, err, pc.Unavailable, "plugin_disabled")
		// 4) 重新启用：恢复全部操作，受限运行时退役且排空。
		if err = lifecycle(t, ctx, restarted, f, "enable", 3); err != nil {
			t.Fatal(err)
		}
		mustInvoke(t, ctx, restarted, id, pc.OpCreateOrder)
		assertNoRestrictedResidue(t, restarted)
	})
}

func TestRestrictedLeaseHonoursSafetyRevocation(t *testing.T) {
	eachDriverDatabase(t, func(t *testing.T, d *data.Data, ctx context.Context, _ string) {
		p, artifactKey := testDriverPackages(t)
		m := newDriverManager(d, p)
		pub, key, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		now := time.Now().UTC().Truncate(time.Second)
		instance := "instance-" + uniqueDriverID("x")
		m.licensing = &licensePolicy{identity: fixedIdentity(instance), issuer: "https://market.example", roots: map[string]pl.Root{"license-test": {Issuer: "https://market.example", PublicKey: pub}}, state: pl.NewState(), now: func() time.Time { return now }}
		if err = m.loadLicensing(ctx); err != nil {
			t.Fatal(err)
		}
		id := uniqueDriverID("paid")
		manifest := driverManifest(t, id, "0.1.0")
		manifest.Entitlement.Mode = "paid"
		f := signedManifestPackage(t, artifactKey, manifest, okDriverScript)
		l := pl.License{SchemaVersion: 1, KeyID: "license-test", Issuer: "https://market.example", LicenseID: "license-" + id, PluginID: id, InstanceID: instance, Revision: "1", IssuedAt: now.Unix(), NotBefore: now.Unix(), ExpiresAt: now.Unix() + 60, Status: "active", MinVersion: "0.1.0", MaxVersionExclusive: "1.0.0"}
		env, err := pl.Sign(l, key)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(env)
		if err = m.installSecurity(ctx, raw, false, LocalActor()); err != nil {
			t.Fatal(err)
		}
		imp := command(f, "import", 0)
		imp.ConfirmPaid = true
		if _, err = m.Import(ctx, imp, f.descriptor, f.signature, bytes.NewReader(f.archive)); err != nil {
			t.Fatal(err)
		}
		if err = lifecycle(t, ctx, m, f, "enable", 1); err != nil {
			t.Fatal(err)
		}
		mustInvoke(t, ctx, m, id, pc.OpCreateOrder)
		mustInvoke(t, ctx, m, id, pc.OpGetOrder)
		// 授权到期：下单被拒，查单复用正常槽位继续可用。
		now = time.Unix(l.ExpiresAt, 0)
		_, err = m.Invoke(ctx, id, supplyCall(pc.OpCreateOrder))
		wantContractError(t, err, pc.Unavailable, string(pl.Expired))
		mustInvoke(t, ctx, m, id, pc.OpGetOrder)
		// 停用后查单走受限运行时缓存。
		if err = lifecycle(t, ctx, m, f, "disable", 2); err != nil {
			t.Fatal(err)
		}
		mustInvoke(t, ctx, m, id, pc.OpGetOrder)
		m.coordinator.mu.Lock()
		cached := len(m.coordinator.restricted)
		m.coordinator.mu.Unlock()
		if cached != 1 {
			t.Fatalf("restricted runtime not cached: %d", cached)
		}
		// 安全撤销到达后，已缓存的受限运行时也不能再用。
		list := pl.RevocationList{SchemaVersion: 1, Issuer: l.Issuer, KeyID: l.KeyID, Sequence: "1", IssuedAt: now.Unix(), Entries: []pl.Revocation{{PluginID: id, Reason: "unsafe implementation"}}}
		renv, err := pl.SignRevocations(list, key)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ = json.Marshal(renv)
		if err = m.installSecurity(ctx, raw, true, LocalActor()); err != nil {
			t.Fatal(err)
		}
		_, err = m.Invoke(ctx, id, supplyCall(pc.OpGetOrder))
		wantContractError(t, err, pc.Forbidden, "security_revoked")
		_, err = m.Invoke(ctx, id, supplyCall(pc.OpVerifyCallback))
		wantContractError(t, err, pc.Forbidden, "security_revoked")
	})
}

// Review Focus 5。
func TestInvokeOnAbsentOrNonDriverPlugin(t *testing.T) {
	eachDriverDatabase(t, func(t *testing.T, d *data.Data, ctx context.Context, _ string) {
		p, key := testDriverPackages(t)
		m := newDriverManager(d, p)
		_, err := m.Invoke(ctx, uniqueDriverID("absent"), supplyCall(pc.OpGetOrder))
		wantContractError(t, err, pc.Incompatible, "not_installed")
		if _, err = m.DriverSpec(ctx, uniqueDriverID("absent")); err == nil {
			t.Fatal("absent driver spec")
		}
		gate := signedPackageID(t, key, uniqueDriverID("gate"), "0.1.0", nil)
		installDriver(t, ctx, m, gate)
		_, err = m.Invoke(ctx, gate.artifact.Manifest.ID, supplyCall(pc.OpGetOrder))
		wantContractError(t, err, pc.Incompatible, "not_a_driver")
		_, err = m.DriverSpec(ctx, gate.artifact.Manifest.ID)
		wantContractError(t, err, pc.Incompatible, "not_a_driver")
		id := uniqueDriverID("dj")
		f := signedDriverPackage(t, key, id, "0.1.0", okDriverScript)
		installDriver(t, ctx, m, f)
		reply, err := m.Invoke(ctx, id, supplyCall(pc.OpRefundOrder))
		if err != nil || reply.Error == nil || reply.Error.Code != pc.CodeNotSupported {
			t.Fatalf("undeclared refund: %+v %v", reply, err)
		}
		// 停用后同样直接答复未支持，不取租约。
		if err = lifecycle(t, ctx, m, f, "disable", 2); err != nil {
			t.Fatal(err)
		}
		reply, err = m.Invoke(ctx, id, supplyCall(pc.OpRefundOrder))
		if err != nil || reply.Error == nil || reply.Error.Code != pc.CodeNotSupported {
			t.Fatalf("undeclared refund while disabled: %+v %v", reply, err)
		}
		// 停用的驱动仍能取到凭据表单，并出现在驱动列表里。
		spec, err := m.DriverSpec(ctx, id)
		if err != nil || len(spec.Credentials) != 2 {
			t.Fatalf("spec %+v %v", spec, err)
		}
		views, err := m.Drivers(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var found bool
		for _, v := range views {
			if v.PluginID == gate.artifact.Manifest.ID {
				t.Fatal("non-driver listed")
			}
			if v.PluginID == id {
				found = v.State == DriverRestricted && v.Reason == "plugin_disabled" && v.Version == "0.1.0"
			}
		}
		if !found {
			t.Fatalf("driver view %+v", views)
		}
	})
}

// 验收 9。
func TestUpgradeWhileDriverCallInFlight(t *testing.T) {
	eachDriverDatabase(t, func(t *testing.T, d *data.Data, ctx context.Context, _ string) {
		p, key := testDriverPackages(t)
		m := newDriverManager(d, p)
		id := uniqueDriverID("dj")
		slow := strings.Replace(okDriverScript, `getOrder:function(c,i){`, `getOrder:function(c,i){var s=Date.now();while(Date.now()-s<60){}`, 1)
		fast := strings.Replace(okDriverScript, `status:"pending",amountCents:1}},
  listCategories`, `status:"delivered",amountCents:1}},
  listCategories`, 1)
		if slow == okDriverScript || fast == okDriverScript {
			t.Fatal("fixture script not rewritten")
		}
		old := signedDriverPackage(t, key, id, "0.1.0", slow)
		next := signedDriverPackage(t, key, id, "0.1.1", fast)
		installDriver(t, ctx, m, old)
		type result struct {
			reply pc.Reply
			err   error
		}
		done := make(chan result, 1)
		go func() {
			r, e := m.Invoke(ctx, id, supplyCall(pc.OpGetOrder))
			done <- result{r, e}
		}()
		// 等协程 A 拿到租约后再升级。
		for deadline := time.Now().Add(5 * time.Second); ; {
			m.coordinator.mu.Lock()
			refs := m.coordinator.slots[id].refs
			m.coordinator.mu.Unlock()
			if refs > 0 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("call never started")
			}
			time.Sleep(time.Millisecond)
		}
		if _, err := m.Import(ctx, command(next, "upgrade", 2), next.descriptor, next.signature, bytes.NewReader(next.archive)); err != nil {
			t.Fatal(err)
		}
		a := <-done
		if a.err != nil || !strings.Contains(string(a.reply.Output), `"pending"`) {
			t.Fatalf("in-flight call: %+v %v", a.reply, a.err)
		}
		if out := mustInvoke(t, ctx, m, id, pc.OpGetOrder); !strings.Contains(string(out.Output), `"delivered"`) {
			t.Fatalf("new version not used: %s", out.Output)
		}
		assertNoRestrictedResidue(t, m)
	})
}

// M7：人工采购单只有在订单项尚未交付也尚未退款时才算未完结；订单以退款或补发了结后，不再挡卸载、不进影响清单。
func TestManualProcurementOpenOnlyWhileItemUnsettled(t *testing.T) {
	eachDriverDatabase(t, func(t *testing.T, d *data.Data, ctx context.Context, _ string) {
		p, key := testDriverPackages(t)
		m := newDriverManager(d, p)
		id := uniqueDriverID("mn")
		f := signedDriverPackage(t, key, id, "0.1.0", okDriverScript)
		installDriver(t, ctx, m, f)
		conn := d.Client.SupplyConnection.Create().SetName("插件渠道").SetDriver("plugin:" + id).SetBaseURL("https://upstream.example").SetCredentials([]byte("{}")).SaveX(ctx)
		o := d.Client.Order.Create().SetOrderNo("M7-" + id).SetTotalAmount(100).SaveX(ctx)
		item := d.Client.OrderItem.Create().SetOrderID(o.ID).SetProductID(1).SetQuantity(1).SetUnitPrice(100).SetAmount(100).SetFulfillmentType("auto").SetFulfillmentStatus("manual").SaveX(ctx)
		po := d.Client.ProcurementOrder.Create().SetOrderItemID(item.ID).SetConnectionID(conn.ID).SetDedupeKey("dedupe-" + id).SetStatus(procurementorder.StatusManual).SaveX(ctx)
		impact := func() (int, []uint64) {
			total, ids, err := m.repo.openDriverOrders(ctx, id, 10)
			if err != nil {
				t.Fatal(err)
			}
			return total, ids
		}
		// 同一订单里别的订单项已交付，不影响这张单：判定只看采购单自己对应的订单项。
		d.Client.OrderItem.Create().SetOrderID(o.ID).SetProductID(2).SetQuantity(1).SetUnitPrice(100).SetAmount(100).SetFulfillmentType("auto").SetFulfillmentStatus("delivered").SaveX(ctx)
		// 订单项未了结：仍算未完结，挡卸载。
		if total, ids := impact(); total != 1 || len(ids) != 1 || ids[0] != po.ID {
			t.Fatalf("未了结的人工单应算未完结: %d %v", total, ids)
		}
		err := lifecycle(t, ctx, m, f, "uninstall", 2)
		wantContractError(t, err, pc.Conflict, "")
		// 订单项已退款：不再算未完结。
		d.Client.OrderItem.UpdateOneID(item.ID).SetFulfillmentStatus("refunded").ExecX(ctx)
		if total, ids := impact(); total != 0 || len(ids) != 0 {
			t.Fatalf("已退款的人工单不应算未完结: %d %v", total, ids)
		}
		// 其余状态的判定不变：轮询中的单不看订单项。
		d.Client.ProcurementOrder.UpdateOneID(po.ID).SetStatus(procurementorder.StatusPolling).ExecX(ctx)
		if total, _ := impact(); total != 1 {
			t.Fatalf("轮询中的单应算未完结: %d", total)
		}
		d.Client.ProcurementOrder.UpdateOneID(po.ID).SetStatus(procurementorder.StatusManual).ExecX(ctx)
		if err = lifecycle(t, ctx, m, f, "uninstall", 2); err != nil {
			t.Fatal(err)
		}
	})
}

func TestUninstallGuardAndSplitMode(t *testing.T) {
	eachDriverDatabase(t, func(t *testing.T, d *data.Data, ctx context.Context, driver string) {
		p, key := testDriverPackages(t)
		m := newDriverManager(d, p)
		id := uniqueDriverID("dj")
		f := signedDriverPackage(t, key, id, "0.1.0", okDriverScript)
		installDriver(t, ctx, m, f)
		conn := d.Client.SupplyConnection.Create().SetName("插件渠道").SetDriver("plugin:" + id).SetBaseURL("https://upstream.example").SetCredentials([]byte("{}")).SaveX(ctx)
		po := d.Client.ProcurementOrder.Create().SetOrderItemID(uint64(time.Now().UnixNano())).SetConnectionID(conn.ID).SetDedupeKey("dedupe-" + id).SetStatus(procurementorder.StatusPolling).SaveX(ctx)
		total, ids, err := m.repo.openDriverOrders(ctx, id, 1)
		if err != nil || total != 1 || len(ids) != 1 || ids[0] != po.ID {
			t.Fatalf("open orders %d %v %v", total, ids, err)
		}
		// 停用后查一次单，留下受限运行时，卸载时必须一并退役。
		if err = lifecycle(t, ctx, m, f, "disable", 2); err != nil {
			t.Fatal(err)
		}
		mustInvoke(t, ctx, m, id, pc.OpGetOrder)
		err = lifecycle(t, ctx, m, f, "uninstall", 3)
		wantContractError(t, err, pc.Conflict, "")
		d.Client.ProcurementOrder.UpdateOneID(po.ID).SetStatus(procurementorder.StatusFulfilled).ExecX(ctx)
		if err = lifecycle(t, ctx, m, f, "uninstall", 3); err != nil {
			t.Fatal(err)
		}
		assertNoRestrictedResidue(t, m)
		conns, err := m.repo.driverConnections(ctx, id)
		if err != nil || len(conns) != 1 || conns[0].ID != conn.ID || conns[0].Name != "插件渠道" {
			t.Fatalf("connections after uninstall %+v %v", conns, err)
		}
		_, err = m.Invoke(ctx, id, supplyCall(pc.OpGetOrder))
		wantContractError(t, err, pc.Incompatible, "not_installed")
		exists, err := m.repo.hasPluginDriverConnections(ctx)
		if err != nil || !exists {
			t.Fatalf("driver connection not detected %v", err)
		}
		if err = m.ValidateSplitMode(ctx); err == nil || !strings.Contains(err.Error(), "plugin drivers require single-process all mode") {
			t.Fatalf("split mode: %v", err)
		}
		d.Client.ProcurementOrder.DeleteOneID(po.ID).ExecX(ctx)
		d.Client.SupplyConnection.DeleteOneID(conn.ID).ExecX(ctx)
		err = m.ValidateSplitMode(ctx)
		if driver == "sqlite" && err != nil {
			t.Fatalf("split mode after delete: %v", err)
		}
		// 外部库可能残留其他用例的数据，只确认不再因本渠道报错。
		if driver != "sqlite" && err != nil && strings.Contains(err.Error(), "plugin drivers") {
			if again, _ := m.repo.driverConnections(ctx, id); len(again) != 0 {
				t.Fatalf("split mode after delete: %v", err)
			}
		}
	})
}

// blockingLoader 让受限准备卡住，用来证明准备期间不持有协调器锁。
type blockingLoader struct {
	inner   port.RuntimeLoader
	block   atomic.Bool
	entered chan struct{}
	release chan struct{}
}

func (l *blockingLoader) Prepare(ctx context.Context, a port.Artifact) (port.PreparedRuntime, error) {
	if l.block.Load() {
		l.entered <- struct{}{}
		<-l.release
	}
	return l.inner.Prepare(ctx, a)
}

func TestRestrictedPreparationDoesNotHoldCoordinatorLock(t *testing.T) {
	eachDriverDatabase(t, func(t *testing.T, d *data.Data, ctx context.Context, _ string) {
		p, key := testDriverPackages(t)
		loader := &blockingLoader{inner: NewRuntimeLoader(p), entered: make(chan struct{}, 1), release: make(chan struct{})}
		repo := NewRepo(d, NewCoordinator(), nil)
		m := NewManager(repo, p, loader)
		id := uniqueDriverID("dj")
		f := signedDriverPackage(t, key, id, "0.1.0", okDriverScript)
		installDriver(t, ctx, m, f)
		if err := lifecycle(t, ctx, m, f, "disable", 2); err != nil {
			t.Fatal(err)
		}
		var unblock sync.Once
		release := func() { unblock.Do(func() { close(loader.release) }) }
		t.Cleanup(release) // 断言失败时也放开卡住的准备
		loader.block.Store(true)
		done := make(chan error, 1)
		go func() {
			_, err := m.Invoke(ctx, id, supplyCall(pc.OpGetOrder))
			done <- err
		}()
		select {
		case <-loader.entered:
		case <-time.After(5 * time.Second):
			t.Fatal("restricted preparation never started")
		}
		var wg sync.WaitGroup
		wg.Add(1)
		began := make(chan time.Duration, 1)
		go func() {
			defer wg.Done()
			start := time.Now()
			s, err := NewRequiredGate(repo).Begin(ctx)
			if err == nil {
				s.Release()
			}
			began <- time.Since(start)
		}()
		select {
		case elapsed := <-began:
			if elapsed > 200*time.Millisecond {
				t.Fatalf("purchase gate waited %s", elapsed)
			}
		case <-time.After(200 * time.Millisecond):
			release()
			wg.Wait()
			t.Fatal("purchase gate blocked by restricted preparation")
		}
		loader.block.Store(false)
		release()
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		mustInvoke(t, ctx, m, id, pc.OpGetOrder)
	})
}
