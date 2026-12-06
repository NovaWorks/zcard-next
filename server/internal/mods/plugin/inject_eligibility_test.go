package plugin

import (
	"crypto/ed25519"
	"encoding/json"
	"net/http"
	"testing"
)

// 终审 F4：声明了注入权限的已安装插件，后台可读到注入资格与原因（plugin:read）；没有内嵌官方档案的构建
// 给出 official_signature_required；没声明注入的插件不列出；停用时给出插件状态原因。
func TestInjectEligibilityHTTP(t *testing.T) {
	m, ctx, key := sqliteManager(t)
	m.packages.(*FilePackages).setOfficial(map[string]ed25519.PublicKey{"test-artifact": key.Public().(ed25519.PublicKey)})
	x, y, z := uniqueDriverID("ix"), uniqueDriverID("iy"), uniqueDriverID("iz")
	fz := fullUIPackage(t, key, z, "0.1.0")
	for _, f := range []packageFixture{fullUIPackage(t, key, x, "0.1.0"), adminPagePackage(t, key, y, "0.1.0"), fz} {
		installDriver(t, ctx, m, f)
	}
	if err := lifecycle(t, ctx, m, fz, "disable", 2); err != nil {
		t.Fatal(err)
	}
	list := func(h *httpHarness, admin string) (int, map[string]InjectEligibility) {
		t.Helper()
		w := h.do(httpCall{method: http.MethodGet, path: "/api/v1/admin/plugins/inject-eligibility", headers: map[string]string{"X-Test-Admin": admin}})
		var out struct {
			Plugins []PluginInjectEligibility `json:"plugins"`
		}
		got := map[string]InjectEligibility{}
		if w.Code == 200 {
			if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || out.Plugins == nil || w.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("注入资格: %s %v", w.Body.String(), w.Header())
			}
			for _, p := range out.Plugins {
				got[p.PluginID] = p.InjectEligibility
			}
		}
		return w.Code, got
	}
	h := newHTTPHarness(t, m, testAuthorizer{"plugin:read": true})
	code, got := list(h, "2")
	if code != 200 || !got[x].Eligible || got[x].Reason != "" || got[z].Eligible || got[z].Reason != "plugin_disabled" {
		t.Fatalf("官方构建: %d %+v", code, got)
	}
	if _, ok := got[y]; ok {
		t.Fatalf("没声明注入的插件不该列出: %+v", got)
	}
	if code, _ = list(newHTTPHarness(t, m, testAuthorizer{"plugin:use": true}), "2"); code != http.StatusForbidden {
		t.Fatalf("没有 plugin:read 应 403: %d", code)
	}

	// 换成没有内嵌官方档案的构建（同一数据库与安装包）：原因是需要官方签名。
	p2, _ := driverPackagesAt(t, m.packages.(*FilePackages).root)
	restarted := newDriverManager(m.repo.data, p2)
	if err := restarted.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if code, got = list(newHTTPHarness(t, restarted, testAuthorizer{"plugin:read": true}), "2"); code != 200 || got[x].Eligible || got[x].Reason != "official_signature_required" {
		t.Fatalf("无内嵌档案: %d %+v", code, got)
	}
}
