package plugin

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/NovaWorks/zcard-next/server/internal/data"
	pc "github.com/NovaWorks/zcard-next/server/internal/platform/plugincontract"
	"github.com/NovaWorks/zcard-next/server/internal/platform/tenancy"
)

// fullUIScript 给 manifest-v3-full.json 的五个接口各一个空实现。
const fullUIScript = `function f(){return {}}; var routes={webhook:f, send:f, records:f, status:f, stats:f};`

func fullUIPackage(t *testing.T, key ed25519.PrivateKey, id, version string) packageFixture {
	t.Helper()
	var m pc.Manifest
	if err := json.Unmarshal(readTestdata(t, "manifest-v3-full.json"), &m); err != nil {
		t.Fatal(err)
	}
	m.ID, m.Version = id, version
	return signedV3Package(t, key, m, fullUIScript, v3UIFiles()...)
}

// adminPagePackage 只有一个后台页面、没有注入的插件。
func adminPagePackage(t *testing.T, key ed25519.PrivateKey, id, version string) packageFixture {
	t.Helper()
	m := storeManifest(t, id)
	m.Version = version
	m.Routes = append(m.Routes, pc.Route{ID: "br", Audience: pc.AudienceBridge, Page: "panel"})
	m.UIPages = []pc.UIPage{{ID: "panel", Mount: pc.MountAdminPage, Entry: "ui/panel.html", Title: "面板"}}
	return signedV3Package(t, key, m, storeRoutes+`routes.br=function(){return {}};`, zipEntry{"ui/panel.html", []byte("<p>" + version + "</p>")})
}

func uiPlugin(t *testing.T, list UIManifest, id string) (UIManifestPlugin, bool) {
	t.Helper()
	for _, p := range list.Plugins {
		if p.PluginID == id {
			return p, true
		}
	}
	return UIManifestPlugin{}, false
}

func mustUIManifest(t *testing.T, ctx context.Context, m *Manager, surface UISurface) UIManifest {
	t.Helper()
	list, err := m.UIManifest(ctx, surface)
	if err != nil {
		t.Fatal(err)
	}
	return list
}

// 界面清单：只列正常状态的插件；前台只给悬浮窗、后台只给后台页面；注入只在有资格时列出；分站上为空；
// 读包结果按安装包摘要缓存，反复取清单、注入资格、接口声明与界面文件都不再读包。
func TestUIManifestAndFiles(t *testing.T) {
	eachDriverDatabase(t, func(t *testing.T, d *data.Data, ctx context.Context, _ string) {
		root := t.TempDir()
		p, key := driverPackagesAt(t, root)
		p.setOfficial(map[string]ed25519.PublicKey{"test-artifact": key.Public().(ed25519.PublicKey)})
		m := newDriverManager(d, p)
		x, y, z := uniqueDriverID("ux"), uniqueDriverID("uy"), uniqueDriverID("uz")
		fx := fullUIPackage(t, key, x, "0.1.0")
		fy := adminPagePackage(t, key, y, "0.1.0")
		fz := fullUIPackage(t, key, z, "0.1.0")
		for _, f := range []packageFixture{fx, fy, fz} {
			installDriver(t, ctx, m, f)
		}
		if err := lifecycle(t, ctx, m, fz, "disable", 2); err != nil {
			t.Fatal(err)
		}
		// reads 是本用例三个插件实际读包的次数之和（外部库共用，库里可能还有别的用例装的插件）。
		reads := func() int { return m.pkgCache.readCount(x) + m.pkgCache.readCount(y) + m.pkgCache.readCount(z) }

		sf := mustUIManifest(t, ctx, m, UIStorefront)
		px, ok := uiPlugin(t, sf, x)
		if !ok || px.Digest != fx.artifact.Descriptor.ArchiveSHA256 || len(px.Pages) != 1 || px.Pages[0].ID != "chat" || px.Pages[0].Mount != pc.MountStorefrontFloating ||
			px.Pages[0].Width != 360 || len(px.Inject) != 1 || px.Inject[0].Target != pc.SlotStorefrontProductAfterBuy {
			t.Fatalf("前台清单 %s: %+v", x, sf)
		}
		if _, ok = uiPlugin(t, sf, y); ok {
			t.Fatalf("没有前台界面的插件不该出现: %+v", sf)
		}
		if _, ok = uiPlugin(t, sf, z); ok {
			t.Fatalf("停用的插件不该出现: %+v", sf)
		}
		ad := mustUIManifest(t, ctx, m, UIAdmin)
		px, _ = uiPlugin(t, ad, x)
		py, ok := uiPlugin(t, ad, y)
		if len(px.Pages) != 1 || px.Pages[0].ID != "records" || len(px.Inject) != 1 || px.Inject[0].Target != pc.SlotAdminOrderDetailActions ||
			!ok || len(py.Pages) != 1 || py.Pages[0].Title != "面板" || py.Inject == nil || len(py.Inject) != 0 {
			t.Fatalf("后台清单: %+v", ad)
		}
		if _, ok = uiPlugin(t, ad, z); ok {
			t.Fatalf("停用的插件不该出现在后台清单: %+v", ad)
		}
		// 每个页面带上属于它的 bridge 接口 ID（宿主通道只代发这些接口）；没有时是空数组而不是 null。
		sx, _ := uiPlugin(t, sf, x)
		if strings.Join(sx.Pages[0].Bridge, ",") != "send" || strings.Join(px.Pages[0].Bridge, ",") != "records" || strings.Join(py.Pages[0].Bridge, ",") != "br" {
			t.Fatalf("页面 bridge 接口: %+v %+v %+v", sx.Pages, px.Pages, py.Pages)
		}
		raw, _ := json.Marshal(ad)
		var shape struct {
			Plugins []map[string]json.RawMessage `json:"plugins"`
		}
		if json.Unmarshal(raw, &shape) != nil || len(shape.Plugins) == 0 || shape.Plugins[0]["plugin_id"] == nil || shape.Plugins[0]["digest"] == nil {
			t.Fatalf("JSON 形状: %s", raw)
		}

		// 分站：前台清单为空（设计决定 2），后台同样为空（插件接口只在主站生效）。
		sub := tenancy.WithContext(ctx, tenancy.Context{SubsiteID: 7})
		if list := mustUIManifest(t, sub, m, UIStorefront); list.Plugins == nil || len(list.Plugins) != 0 {
			t.Fatalf("分站前台清单: %+v", list)
		}
		if list := mustUIManifest(t, sub, m, UIAdmin); len(list.Plugins) != 0 {
			t.Fatalf("分站后台清单: %+v", list)
		}

		// 界面文件：摘要必须是当前生效的摘要，路径区分大小写，停用的插件不提供。
		if b, err := m.UIFile(ctx, x, fx.artifact.Descriptor.ArchiveSHA256, "chat/index.html"); err != nil || string(b) != "<!doctype html>" {
			t.Fatalf("界面文件: %q %v", b, err)
		}
		for _, bad := range []struct{ id, digest, name string }{
			{x, fy.artifact.Descriptor.ArchiveSHA256, "chat/index.html"},
			{x, fx.artifact.Descriptor.ArchiveSHA256, "Chat/index.html"},
			{x, fx.artifact.Descriptor.ArchiveSHA256, "../main.js"},
			{x, fx.artifact.Descriptor.ArchiveSHA256, "chat/"},
			{z, fz.artifact.Descriptor.ArchiveSHA256, "chat/index.html"},
			{uniqueDriverID("absent"), fx.artifact.Descriptor.ArchiveSHA256, "chat/index.html"},
		} {
			if _, err := m.UIFile(ctx, bad.id, bad.digest, bad.name); !errors.Is(err, ErrUINotFound) {
				t.Fatalf("%+v: %v", bad, err)
			}
		}

		// P14：以上每个插件只读了一次包；之后反复取清单、注入资格、接口声明（含没有槽位的停用插件）与文件都不再读包。
		if got := reads(); got != 3 {
			t.Fatalf("首轮读包 %d 次，应为 3", got)
		}
		for i := 0; i < 3; i++ {
			mustUIManifest(t, ctx, m, UIStorefront)
			mustUIManifest(t, ctx, m, UIAdmin)
			if e, err := m.InjectEligibility(ctx, x); err != nil || !e.Eligible {
				t.Fatalf("注入资格: %+v %v", e, err)
			}
			if r, err := m.RouteSpec(ctx, z, "webhook"); err != nil || r.MaxBodyBytes != 65536 {
				t.Fatalf("停用插件的接口声明: %+v %v", r, err)
			}
			if _, err := m.UIFile(ctx, y, fy.artifact.Descriptor.ArchiveSHA256, "panel.html"); err != nil {
				t.Fatal(err)
			}
		}
		if got := reads(); got != 3 {
			t.Fatalf("重复调用又读了包：共 %d 次", got)
		}

		// 升级后摘要变了：读一次新包，清单与文件地址跟着换。
		fy2 := adminPagePackage(t, key, y, "0.2.0")
		if _, err := m.Import(ctx, command(fy2, "upgrade", 2), fy2.descriptor, fy2.signature, bytes.NewReader(fy2.archive)); err != nil {
			t.Fatal(err)
		}
		ad = mustUIManifest(t, ctx, m, UIAdmin)
		if py, _ = uiPlugin(t, ad, y); py.Digest != fy2.artifact.Descriptor.ArchiveSHA256 {
			t.Fatalf("升级后清单: %+v", py)
		}
		if b, err := m.UIFile(ctx, y, fy2.artifact.Descriptor.ArchiveSHA256, "panel.html"); err != nil || string(b) != "<p>0.2.0</p>" {
			t.Fatalf("升级后文件: %q %v", b, err)
		}
		if _, err := m.UIFile(ctx, y, fy.artifact.Descriptor.ArchiveSHA256, "panel.html"); !errors.Is(err, ErrUINotFound) {
			t.Fatalf("旧摘要: %v", err)
		}
		if got := reads(); got != 4 {
			t.Fatalf("升级后读包 %d 次，应为 4", got)
		}

		// 换成没有内嵌官方档案的构建：页面照常，注入不再列出。
		p2, _ := driverPackagesAt(t, root)
		restarted := newDriverManager(d, p2)
		if err := restarted.Reconcile(ctx); err != nil {
			t.Fatal(err)
		}
		sf = mustUIManifest(t, ctx, restarted, UIStorefront)
		if px, ok = uiPlugin(t, sf, x); !ok || len(px.Pages) != 1 || px.Inject == nil || len(px.Inject) != 0 {
			t.Fatalf("非官方构建: %+v", sf)
		}

		// 拆分部署没有插件运行时：清单为空。
		m.coordinator.readOnly = true
		if list := mustUIManifest(t, ctx, m, UIStorefront); len(list.Plugins) != 0 {
			t.Fatalf("拆分部署: %+v", list)
		}
	})
}
