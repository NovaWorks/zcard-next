package plugin

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/NovaWorks/zcard-next/server/internal/data"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/setting"
	pc "github.com/NovaWorks/zcard-next/server/internal/platform/plugincontract"
	pl "github.com/NovaWorks/zcard-next/server/internal/platform/pluginlicense"
	rt "github.com/NovaWorks/zcard-next/server/internal/platform/pluginruntime"
	"github.com/NovaWorks/zcard-next/server/internal/platform/tenancy"
)

// echoRoutes 让每个接口原样报告调用方，便于核对宿主交给脚本的身份。
const echoRoutes = `function echo(req){return {body:{kind:req.caller.kind, visitor:req.caller.visitorId, member:req.caller.member, admin:req.caller.admin}}}
var routes={wh:echo, sf:echo, ad:echo, br:echo, bf:echo};`

// hybridManifest 同时声明渠道驱动与四种调用方的插件接口（bridge 各挂一个后台页面、一个前台悬浮窗）。
func hybridManifest(t *testing.T, id string) pc.Manifest {
	t.Helper()
	m := driverManifest(t, id, "0.1.0")
	m.SchemaVersion, m.HostAPIVersion = pc.SchemaVersionV3, pc.HostAPIVersionV3
	m.RequiredCapabilities = append(m.RequiredCapabilities, pc.CapabilityHTTPRoute)
	m.Routes = []pc.Route{
		{ID: "wh", Audience: pc.AudienceWebhook},
		{ID: "sf", Audience: pc.AudienceStorefront},
		{ID: "ad", Audience: pc.AudienceAdmin},
		{ID: "br", Audience: pc.AudienceBridge, Page: "panel"},
		{ID: "bf", Audience: pc.AudienceBridge, Page: "chat"},
	}
	m.UIPages = []pc.UIPage{
		{ID: "panel", Mount: pc.MountAdminPage, Entry: "ui/panel.html", Title: "面板"},
		{ID: "chat", Mount: pc.MountStorefrontFloating, Entry: "ui/chat.html", Title: "聊天"},
	}
	return m
}

// signedV3Package 打包清单、脚本与额外的 ui/ 文件，用 test-artifact 钥匙签名。
func signedV3Package(t *testing.T, key ed25519.PrivateKey, m pc.Manifest, script string, ui ...zipEntry) packageFixture {
	t.Helper()
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return signedEntries(t, key, raw, append([]zipEntry{{"manifest.json", raw}, {"main.js", []byte(script)}}, ui...))
}

func hybridPackage(t *testing.T, key ed25519.PrivateKey, m pc.Manifest) packageFixture {
	t.Helper()
	return signedV3Package(t, key, m, okDriverScript+echoRoutes,
		zipEntry{"ui/panel.html", []byte("<!doctype html>")}, zipEntry{"ui/chat.html", []byte("<!doctype html>")})
}

var (
	visitorCaller = rt.Caller{Kind: rt.CallerVisitor, VisitorID: "v-1"}
	adminCaller   = rt.Caller{Kind: rt.CallerAdmin, Admin: &rt.Admin{ID: 1, Role: "super_admin"}}
)

// routeAs 按接口的调用方从正确的入口、以正确的身份调用。
func routeAs(ctx context.Context, m *Manager, id, route string) (rt.RouteReply, error) {
	in := RouteInvocation{Entry: RouteEntryPublic, Caller: visitorCaller, Method: "POST"}
	if route == "ad" || route == "br" {
		in.Entry, in.Caller = RouteEntryAdmin, adminCaller
	}
	return m.InvokeRoute(ctx, id, route, in)
}

// checkMatrix 逐个核对驱动操作与插件接口在当前状态下是否放行；拒绝时核对错误码与原因。
func checkMatrix(t *testing.T, ctx context.Context, m *Manager, id string, allowed map[string]bool, code pc.ErrorCode, reason string) {
	t.Helper()
	for _, op := range []string{pc.OpGetOrder, pc.OpVerifyCallback, pc.OpCreateOrder} {
		reply, err := m.Invoke(ctx, id, supplyCall(op))
		if allowed[op] {
			if err != nil || reply.Error != nil {
				t.Fatalf("%s 应放行: %+v %v", op, reply, err)
			}
			continue
		}
		wantContractError(t, err, code, reason)
	}
	for _, route := range []string{"wh", "sf", "ad", "br", "bf"} {
		reply, err := routeAs(ctx, m, id, route)
		if allowed[route] {
			if err != nil || reply.Status != 200 {
				t.Fatalf("接口 %s 应放行: %+v %v", route, reply, err)
			}
			continue
		}
		wantContractError(t, err, code, reason)
	}
}

// 受限判定矩阵：正常、停用、授权到期、安全撤销 × 驱动查单/回调/其余操作 × 四种调用方的接口。
func TestRouteRestrictionMatrix(t *testing.T) {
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
		// 外部库在用例之间共用：授权状态按实例只存一份，先后清掉，免得读到别的用例用别的钥匙签的授权。
		clearLicenses := func() {
			d.Client.Setting.Delete().Where(setting.Group("plugin_entitlements"), setting.Key("state")).ExecX(ctx)
		}
		clearLicenses()
		t.Cleanup(clearLicenses)
		if err = m.loadLicensing(ctx); err != nil {
			t.Fatal(err)
		}
		id := uniqueDriverID("hy")
		manifest := hybridManifest(t, id)
		manifest.Entitlement.Mode = "paid"
		f := hybridPackage(t, artifactKey, manifest)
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
		all := map[string]bool{pc.OpGetOrder: true, pc.OpVerifyCallback: true, pc.OpCreateOrder: true, "wh": true, "sf": true, "ad": true, "br": true, "bf": true}
		restricted := map[string]bool{pc.OpGetOrder: true, pc.OpVerifyCallback: true, "wh": true}

		t.Run("正常", func(t *testing.T) { checkMatrix(t, ctx, m, id, all, "", "") })
		if err = lifecycle(t, ctx, m, f, "disable", 2); err != nil {
			t.Fatal(err)
		}
		t.Run("停用", func(t *testing.T) { checkMatrix(t, ctx, m, id, restricted, pc.Unavailable, "plugin_disabled") })
		// 受限租约上的二次检查：非 webhook 接口不执行脚本。
		t.Run("受限租约二次检查", func(t *testing.T) {
			ls, err := m.coordinator.acquire(ctx, id, true)
			if err != nil {
				t.Fatal(err)
			}
			defer ls.Release()
			_, err = ls.invokeRoute(ctx, pc.Route{ID: "sf", Audience: pc.AudienceStorefront}, rt.RouteRequest{Method: "GET", Caller: visitorCaller})
			wantContractError(t, err, pc.Unavailable, "operation restricted")
		})
		if err = lifecycle(t, ctx, m, f, "enable", 3); err != nil {
			t.Fatal(err)
		}
		t.Run("重新启用", func(t *testing.T) { checkMatrix(t, ctx, m, id, all, "", "") })
		now = time.Unix(l.ExpiresAt, 0)
		t.Run("授权到期", func(t *testing.T) { checkMatrix(t, ctx, m, id, restricted, pc.Unavailable, string(pl.Expired)) })
		list := pl.RevocationList{SchemaVersion: 1, Issuer: l.Issuer, KeyID: l.KeyID, Sequence: "1", IssuedAt: now.Unix(), Entries: []pl.Revocation{{PluginID: id, Reason: "unsafe implementation"}}}
		renv, err := pl.SignRevocations(list, key)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ = json.Marshal(renv)
		if err = m.installSecurity(ctx, raw, true, LocalActor()); err != nil {
			t.Fatal(err)
		}
		t.Run("安全撤销", func(t *testing.T) { checkMatrix(t, ctx, m, id, nil, pc.Forbidden, "security_revoked") })
	})
}

// 调用方与接口的 audience 不符一律拒绝；bridge 接口按所属页面的挂载位置区分前台与后台；
// 未声明 storefront:member:read 的插件拿不到会员信息；webhook 不带任何登录身份。
func TestRouteCallerMustMatchAudience(t *testing.T) {
	eachDriverDatabase(t, func(t *testing.T, d *data.Data, ctx context.Context, _ string) {
		p, key := testDriverPackages(t)
		m := newDriverManager(d, p)
		id := uniqueDriverID("au")
		f := hybridPackage(t, key, hybridManifest(t, id))
		installDriver(t, ctx, m, f)
		member := rt.Caller{Kind: rt.CallerMember, VisitorID: "v-2", Member: &rt.Member{ID: 9, Nickname: "小明"}}
		for _, tc := range []struct {
			name, route string
			entry       RouteEntry
			caller      rt.Caller
		}{
			{"前台身份调后台接口", "ad", RouteEntryPublic, visitorCaller},
			{"前台身份调后台页面的通道接口", "br", RouteEntryPublic, visitorCaller},
			{"后台入口调前台接口", "sf", RouteEntryAdmin, adminCaller},
			{"后台入口调前台页面的通道接口", "bf", RouteEntryAdmin, adminCaller},
			{"后台入口调回调接口", "wh", RouteEntryAdmin, adminCaller},
			{"后台入口缺管理员身份", "ad", RouteEntryAdmin, rt.Caller{Kind: rt.CallerAdmin}},
			{"前台入口冒充管理员", "sf", RouteEntryPublic, adminCaller},
			{"前台缺访客标识", "sf", RouteEntryPublic, rt.Caller{Kind: rt.CallerVisitor}},
			{"前台冒充回调", "sf", RouteEntryPublic, rt.Caller{Kind: rt.CallerWebhook, VisitorID: "v-1"}},
			{"未知入口", "wh", RouteEntry("other"), visitorCaller},
		} {
			_, err := m.InvokeRoute(ctx, id, tc.route, RouteInvocation{Entry: tc.entry, Caller: tc.caller, Method: "POST"})
			if !errors.Is(err, ErrRouteCaller) {
				t.Fatalf("%s: %v", tc.name, err)
			}
		}
		for _, route := range []string{"nope", ""} {
			if _, err := m.InvokeRoute(ctx, id, route, RouteInvocation{Entry: RouteEntryPublic, Caller: visitorCaller}); !errors.Is(err, ErrRouteNotFound) {
				t.Fatalf("未声明的接口 %q: %v", route, err)
			}
		}
		if _, err := m.InvokeRoute(ctx, uniqueDriverID("absent"), "wh", RouteInvocation{Entry: RouteEntryPublic, Caller: visitorCaller}); !errors.Is(err, ErrRouteNotFound) {
			t.Fatalf("未安装的插件: %v", err)
		}
		// 没有声明 storefront:member:read：会员按访客处理。
		reply, err := m.InvokeRoute(ctx, id, "bf", RouteInvocation{Entry: RouteEntryPublic, Caller: member, Method: "GET"})
		if err != nil || string(reply.Body) != `{"kind":"visitor","visitor":"v-2","member":null,"admin":null}` {
			t.Fatalf("会员降为访客: %s %v", reply.Body, err)
		}
		// webhook 丢弃宿主给的任何身份。
		reply, err = m.InvokeRoute(ctx, id, "wh", RouteInvocation{Entry: RouteEntryPublic, Caller: member, Method: "POST"})
		if err != nil || string(reply.Body) != `{"kind":"webhook","visitor":"","member":null,"admin":null}` {
			t.Fatalf("webhook 身份: %s %v", reply.Body, err)
		}
		reply, err = m.InvokeRoute(ctx, id, "br", RouteInvocation{Entry: RouteEntryAdmin, Caller: adminCaller, Method: "POST"})
		if err != nil || string(reply.Body) != `{"kind":"admin","visitor":"","member":null,"admin":{"id":1,"role":"super_admin"}}` {
			t.Fatalf("后台通道接口: %s %v", reply.Body, err)
		}
		// 分站域名上的请求一律拒绝（本切片只在主站生效）。
		sub := tenancy.WithContext(context.Background(), tenancy.Context{SubsiteID: 3})
		if _, err = m.InvokeRoute(sub, id, "wh", RouteInvocation{Entry: RouteEntryPublic, Caller: visitorCaller}); !errors.Is(err, ErrRouteCaller) {
			t.Fatalf("分站请求: %v", err)
		}
		// 拆分部署（只读）时不可用。
		m.coordinator.readOnly = true
		_, err = routeAs(ctx, m, id, "wh")
		wantContractError(t, err, pc.Unavailable, "single-process mode required")
		m.coordinator.readOnly = false
	})
}

// storeRoutes：save 写入并读回记录，带出设置与分站；hook 是 webhook。
const storeRoutes = `var routes={
  save:function(req){
    host.store.put({collection:"msgs", key:"k1", payload:{text:req.body.text}});
    var got=host.store.get("msgs","k1");
    return {status:201, body:{text:got.payload.text, subsite:req.subsiteId, kind:req.caller.kind, member:req.caller.member,
      greeting:host.config.get("greeting"), token:host.config.get("token")}};
  },
  hook:function(req){return {body:{kind:req.caller.kind}}}
};`

func storeManifest(t *testing.T, id string) pc.Manifest {
	t.Helper()
	var m pc.Manifest
	if err := json.Unmarshal(readTestdata(t, "manifest-v3-full.json"), &m); err != nil {
		t.Fatal(err)
	}
	m.ID = id
	m.Scopes = []string{pc.ScopeMemberRead}
	m.Routes = []pc.Route{{ID: "save", Audience: pc.AudienceStorefront}, {ID: "hook", Audience: pc.AudienceWebhook}}
	m.UIPages, m.UIInject, m.Settings = nil, nil, nil
	return m
}

// 只声明 http.route.v1 的插件：调用接口时记录存储绑定插件与分站，设置经宿主钩子提供；
// 停用后 webhook 仍可用（不会被当成“不是驱动”而阻断），重启后同样。
func TestInvokeRouteStoreAndRoutesOnlyPlugin(t *testing.T) {
	eachDriverDatabase(t, func(t *testing.T, d *data.Data, ctx context.Context, _ string) {
		root := t.TempDir()
		p, key := driverPackagesAt(t, root)
		m := newDriverManager(d, p)
		id := uniqueDriverID("st")
		f := signedV3Package(t, key, storeManifest(t, id), storeRoutes)
		installDriver(t, ctx, m, f)
		member := rt.Caller{Kind: rt.CallerMember, VisitorID: "v-9", Member: &rt.Member{ID: 9, Nickname: "小明"}}
		save := RouteInvocation{Entry: RouteEntryPublic, Caller: member, Method: "POST", Body: json.RawMessage(`{"text":"你好"}`)}

		// 还没保存过设置（清单也没有设置字段）时，设置为空。
		reply, err := m.InvokeRoute(ctx, id, "save", save)
		if err != nil || reply.Status != 201 || string(reply.Body) != `{"text":"你好","subsite":0,"kind":"member","member":{"id":9,"nickname":"小明"},"greeting":null,"token":null}` {
			t.Fatalf("%+v %s %v", reply, reply.Body, err)
		}
		const token = "secret-token-123"
		m.settingsReader = func(_ context.Context, pluginID string, _ []pc.SettingField) (json.RawMessage, []string, error) {
			if pluginID != id {
				t.Errorf("设置读取的插件 %q", pluginID)
			}
			return json.RawMessage(`{"greeting":"您好","token":"` + token + `"}`), []string{token}, nil
		}
		reply, err = m.InvokeRoute(ctx, id, "save", save)
		if err != nil || !strings.Contains(string(reply.Body), `"greeting":"您好","token":"***"`) || strings.Contains(string(reply.Body), token) {
			t.Fatalf("设置与遮蔽: %s %v", reply.Body, err)
		}
		m.settingsReader = func(context.Context, string, []pc.SettingField) (json.RawMessage, []string, error) {
			return nil, nil, errors.New("boom")
		}
		if _, err = m.InvokeRoute(ctx, id, "save", save); err == nil {
			t.Fatal("设置读取失败时仍执行了脚本")
		}
		m.settingsReader = nil

		store := NewRecordStore(d)
		if r, ok, err := store.Get(ctx, id, tenancy.MainSubsiteID, "msgs", "k1"); err != nil || !ok || string(r.Payload) != `{"text":"你好"}` {
			t.Fatalf("记录未落在插件与主站下: %+v %v %v", r, ok, err)
		}
		if _, ok, _ := store.Get(ctx, id, 7, "msgs", "k1"); ok {
			t.Fatal("记录落到了别的分站")
		}

		// 只声明接口的插件不是驱动：驱动调用仍按 not_a_driver 拒绝。
		_, err = m.Invoke(ctx, id, supplyCall(pc.OpGetOrder))
		wantContractError(t, err, pc.Incompatible, "not_a_driver")

		if err = lifecycle(t, ctx, m, f, "disable", 2); err != nil {
			t.Fatal(err)
		}
		hook := RouteInvocation{Entry: RouteEntryPublic, Caller: visitorCaller, Method: "POST"}
		if reply, err = m.InvokeRoute(ctx, id, "hook", hook); err != nil || string(reply.Body) != `{"kind":"webhook"}` {
			t.Fatalf("停用后 webhook: %s %v", reply.Body, err)
		}
		_, err = m.InvokeRoute(ctx, id, "save", save)
		wantContractError(t, err, pc.Unavailable, "plugin_disabled")

		p2, _ := driverPackagesAt(t, root)
		restarted := newDriverManager(d, p2)
		if err = restarted.Reconcile(ctx); err != nil {
			t.Fatal(err)
		}
		if reply, err = restarted.InvokeRoute(ctx, id, "hook", hook); err != nil || string(reply.Body) != `{"kind":"webhook"}` {
			t.Fatalf("重启后 webhook: %s %v", reply.Body, err)
		}
		_, err = restarted.InvokeRoute(ctx, id, "save", save)
		wantContractError(t, err, pc.Unavailable, "plugin_disabled")
		if err = lifecycle(t, ctx, restarted, f, "enable", 3); err != nil {
			t.Fatal(err)
		}
		if _, err = restarted.InvokeRoute(ctx, id, "save", save); err != nil {
			t.Fatal(err)
		}
		assertNoRestrictedResidue(t, restarted)
	})
}

// 记录存储适配器：字段逐一转换，参数错误与超额映射到运行时的哨兵错误。
func TestRecordStoreAdapter(t *testing.T) {
	eachDriverDatabase(t, func(t *testing.T, d *data.Data, ctx context.Context, _ string) {
		s := NewRecordStore(d)
		s.MaxRecords = 2
		a := recordStoreAdapter{s: s}
		id := uniqueDriverID("ad")
		exp := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
		if err := a.Put(ctx, id, 0, rt.Record{Collection: "c", Key: "k", Ref: "r", Seq: 5, Payload: json.RawMessage(`{"a":1}`), ExpiresAt: &exp}); err != nil {
			t.Fatal(err)
		}
		got, ok, err := a.Get(ctx, id, 0, "c", "k")
		if err != nil || !ok || got.Ref != "r" || got.Seq != 5 || string(got.Payload) != `{"a":1}` || got.ExpiresAt == nil || !got.ExpiresAt.Equal(exp) || got.CreatedAt.IsZero() || got.UpdatedAt.IsZero() {
			t.Fatalf("%+v %v %v", got, ok, err)
		}
		list, err := a.List(ctx, id, 0, "c", "r", 0, 10)
		if err != nil || len(list) != 1 || list[0].Key != "k" {
			t.Fatalf("%+v %v", list, err)
		}
		if n, err := a.Count(ctx, id, 0, "c"); err != nil || n != 1 {
			t.Fatal(n, err)
		}
		if n, err := a.Incr(ctx, id, 0, "hits"); err != nil || n != 1 {
			t.Fatal(n, err)
		}
		err = a.Put(ctx, id, 0, rt.Record{Collection: "c", Key: "k2", Payload: json.RawMessage(`1`)})
		if !errors.Is(err, rt.ErrStoreQuota) {
			t.Fatalf("超额: %v", err)
		}
		if err = a.Put(ctx, id, 0, rt.Record{Collection: "bad collection", Key: "k", Payload: json.RawMessage(`1`)}); !errors.Is(err, rt.ErrStoreInvalid) {
			t.Fatalf("参数不合法: %v", err)
		}
		if _, _, err = a.Get(ctx, id, 0, "c", "k\x00"); !errors.Is(err, rt.ErrStoreInvalid) {
			t.Fatalf("含 NUL 的键: %v", err)
		}
		if ok, err := a.Delete(ctx, id, 0, "c", "k"); err != nil || !ok {
			t.Fatal(ok, err)
		}
	})
}
