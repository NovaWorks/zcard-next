package plugincontract

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"
)

const v3Full = "testdata/manifest-v3-full.json"

func wantCode(t *testing.T, err error, code ErrorCode) {
	t.Helper()
	var ce *Error
	if !errors.As(err, &ce) || ce.Code != code {
		t.Fatalf("期望 %s，实际 %v", code, err)
	}
}

func TestManifestV3Accepts(t *testing.T) {
	if err := Validate(ManifestKind, mustRead(t, v3Full)); err != nil {
		t.Fatal(err)
	}
	m := mustManifest(t, v3Full)
	if len(m.Routes) != 5 || len(m.UIPages) != 2 || len(m.UIInject) != 2 || len(m.Settings) != 6 {
		t.Fatalf("第三代字段没有解码出来: %+v", m)
	}
	if m.Routes[1].Audience != AudienceBridge || m.Routes[1].Page != "chat" {
		t.Fatalf("bridge 接口 = %+v", m.Routes[1])
	}
	if m.Routes[1].BodyLimit() != DefaultRouteBodyBytes || m.Routes[2].BodyLimit() != MaxRouteBodyBytes {
		t.Fatal("请求体上限的默认值或声明值不对")
	}
	if m.UIPages[0].Mount != MountStorefrontFloating || m.UIInject[1].Target != SlotAdminOrderDetailActions {
		t.Fatal("挂载位置或挂载点解码不对")
	}
	if s := m.Settings[5]; s.Type != SettingSelect || len(s.Options) != 2 || string(s.Default) != `"zh"` {
		t.Fatalf("下拉设置 = %+v", s)
	}
	// 只有接口、没有界面与权限的最小第三代清单同样合法。
	var doc map[string]any
	mustUnmarshal(t, mustRead(t, v3Full), &doc)
	doc["scopes"] = []any{}
	doc["routes"] = []any{map[string]any{"id": "ping", "audience": "storefront"}}
	for _, k := range []string{"uiPages", "uiInject", "settings"} {
		delete(doc, k)
	}
	raw, _ := json.Marshal(doc)
	if err := Validate(ManifestKind, raw); err != nil {
		t.Fatal(err)
	}
}

func TestManifestV3Rejects(t *testing.T) {
	route := func(m map[string]any, i int) map[string]any { return m["routes"].([]any)[i].(map[string]any) }
	page := func(m map[string]any, i int) map[string]any { return m["uiPages"].([]any)[i].(map[string]any) }
	inject := func(m map[string]any, i int) map[string]any { return m["uiInject"].([]any)[i].(map[string]any) }
	setting := func(m map[string]any, i int) map[string]any { return m["settings"].([]any)[i].(map[string]any) }
	pageEntry := func(p string) func(map[string]any) {
		return func(m map[string]any) { page(m, 0)["entry"] = p }
	}
	cases := map[string]func(map[string]any){
		// 接口
		"bridge 接口不带页面":   func(m map[string]any) { delete(route(m, 1), "page") },
		"bridge 页面不存在":    func(m map[string]any) { route(m, 1)["page"] = "missing" },
		"非 bridge 接口带页面":  func(m map[string]any) { route(m, 0)["page"] = "chat" },
		"接口 ID 重复":        func(m map[string]any) { route(m, 2)["id"] = "send" },
		"未知调用方":           func(m map[string]any) { route(m, 0)["audience"] = "public" },
		"请求体上限超过 256 KiB": func(m map[string]any) { route(m, 0)["maxBodyBytes"] = MaxRouteBodyBytes + 1 },
		"请求体上限为 0":        func(m map[string]any) { route(m, 0)["maxBodyBytes"] = 0 },
		"有接口却没声明能力": func(m map[string]any) {
			m["requiredCapabilities"] = []any{"order.pre_create.v1"}
			m["scopes"] = []any{"order:validate", "plugin:config:read", "ui:inject:storefront", "ui:inject:admin"}
		},
		"声明接口能力却没有接口": func(m map[string]any) {
			delete(m, "routes")
		},
		"会员信息权限却没有接口": func(m map[string]any) {
			m["requiredCapabilities"] = []any{"order.pre_create.v1"}
			m["scopes"] = []any{"order:validate", "plugin:config:read", "storefront:member:read"}
			for _, k := range []string{"routes", "uiPages", "uiInject"} {
				delete(m, k)
			}
		},
		"只有下单钩子却带 net:outbound": func(m map[string]any) {
			m["requiredCapabilities"] = []any{"order.pre_create.v1"}
			m["scopes"] = []any{"order:validate", "plugin:config:read", "net:outbound"}
			for _, k := range []string{"routes", "uiPages", "uiInject"} {
				delete(m, k)
			}
		},
		// 页面
		"storefront.floating 多于一个": func(m map[string]any) { page(m, 1)["mount"] = "storefront.floating" },
		"页面 ID 重复":                 func(m map[string]any) { page(m, 1)["id"] = "chat" },
		"未知挂载位置":                   func(m map[string]any) { page(m, 1)["mount"] = "admin.sidebar" },
		"页面入口不是 html":              pageEntry("ui/chat/index.js"),
		"入口不在 ui/ 下":               pageEntry("index.html"),
		"入口含 ..":                   pageEntry("ui/../index.html"),
		"入口是绝对路径":                  pageEntry("/ui/chat/index.html"),
		"入口含反斜杠":                   pageEntry(`ui\chat\index.html`),
		"入口含 .":                    pageEntry("ui/./chat/index.html"),
		"入口含空段":                    pageEntry("ui//chat/index.html"),
		"图标扩展名不在白名单":               func(m map[string]any) { page(m, 0)["icon"] = "ui/chat/icon.gif" },
		"尺寸过大":                     func(m map[string]any) { page(m, 0)["width"] = 5000 },
		// 注入
		"前台注入没有权限": func(m map[string]any) {
			m["scopes"] = []any{"net:outbound", "net:host:api.telegram.org", "storefront:member:read", "ui:inject:admin"}
		},
		"后台注入没有权限": func(m map[string]any) {
			m["scopes"] = []any{"net:outbound", "net:host:api.telegram.org", "storefront:member:read", "ui:inject:storefront"}
		},
		"声明注入权限却没有注入":  func(m map[string]any) { delete(m, "uiInject") },
		"注入目标重复":       func(m map[string]any) { inject(m, 1)["target"] = "storefront.product.after-buy" },
		"未知注入目标":       func(m map[string]any) { inject(m, 1)["target"] = "admin.order.list" },
		"注入入口不是模块":     func(m map[string]any) { inject(m, 0)["entry"] = "ui/inject/storefront.html" },
		"注入入口不在 ui/ 下": func(m map[string]any) { inject(m, 0)["entry"] = "inject.mjs" },
		// 设置
		"设置键重复":     func(m map[string]any) { setting(m, 1)["key"] = "botToken" },
		"未知设置类型":    func(m map[string]any) { setting(m, 1)["type"] = "textarea" },
		"下拉没有选项":    func(m map[string]any) { delete(setting(m, 5), "options") },
		"非下拉带选项":    func(m map[string]any) { setting(m, 1)["options"] = []any{map[string]any{"value": "a", "label": "A"}} },
		"下拉默认不在选项中": func(m map[string]any) { setting(m, 5)["default"] = "fr" },
		"下拉选项值重复": func(m map[string]any) {
			setting(m, 5)["options"] = []any{map[string]any{"value": "zh", "label": "中文"}, map[string]any{"value": "zh", "label": "简体"}}
		},
		"数字默认值是字符串": func(m map[string]any) { setting(m, 3)["default"] = "30" },
		"开关默认值是字符串": func(m map[string]any) { setting(m, 4)["default"] = "yes" },
		"文本默认值是数字":  func(m map[string]any) { setting(m, 2)["default"] = 1 },
		"敏感字段带默认值":  func(m map[string]any) { setting(m, 0)["default"] = "x" },
		// 版本
		"v3 写成接口版本 2": func(m map[string]any) { m["hostApiVersion"] = "2" },
		"v2 清单带第三代字段": func(m map[string]any) {
			m["schemaVersion"] = 2
			m["hostApiVersion"] = "2"
		},
	}
	base := mustRead(t, v3Full)
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			var doc map[string]any
			mustUnmarshal(t, base, &doc)
			mutate(doc)
			raw, err := json.Marshal(doc)
			if err != nil {
				t.Fatal(err)
			}
			wantCode(t, Validate(ManifestKind, raw), InvalidContract)
		})
	}
}

// 第一、二代清单不能借 Go 结构偷带第三代字段（结构定义之外的兜底）。
func TestOlderManifestsRejectV3Fields(t *testing.T) {
	for _, path := range []string{"testdata/manifest-valid.json", "testdata/manifest-v2-driver.json"} {
		m := mustManifest(t, path)
		m.Settings = []SettingField{{Key: "a", Type: SettingText, Label: "A"}}
		_, err := CheckCompatibility(m, CurrentHost("1.2.144", true))
		wantCode(t, err, InvalidContract)
	}
}

// CheckCompatibility 先把 Manifest 结构序列化再校验，往返不能丢第三代字段。
func TestManifestV3RoundTrip(t *testing.T) {
	raw := mustRead(t, v3Full)
	m := mustManifest(t, v3Full)
	if _, err := CheckCompatibility(m, CurrentHost("1.2.144", true)); err != nil {
		t.Fatal(err)
	}
	again, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	var a, b any
	mustUnmarshal(t, raw, &a)
	mustUnmarshal(t, again, &b)
	if !reflect.DeepEqual(a, b) {
		t.Fatalf("往返后内容变了\n原: %s\n新: %s", raw, again)
	}
	var back Manifest
	mustUnmarshal(t, again, &back)
	if !reflect.DeepEqual(m, back) {
		t.Fatal("往返后 Manifest 结构不相等")
	}
}

func TestHostV3(t *testing.T) {
	now := CurrentHost("1.2.144", true)
	if now.APIVersion != "3" || !now.LegacyAPIVersions["1"] || !now.LegacyAPIVersions["2"] {
		t.Fatalf("宿主接口版本 = %q，旧版本 = %v", now.APIVersion, now.LegacyAPIVersions)
	}
	if !now.Capabilities[CapabilityHTTPRoute] || !now.UIExtensions[SettingsEditor] {
		t.Fatal("新宿主缺少插件接口能力或设置扩展点")
	}
	// 第一、二代测试数据与仓库示例在新宿主上照常通过。
	for _, path := range []string{
		"testdata/manifest-valid.json", "testdata/manifest-v2-driver.json", "testdata/manifest-v2-hybrid.json", v3Full,
		"../../../../examples/plugins/member-purchase-gate/manifest.json",
		"../../../../examples/plugins/member-purchase-gate/0.1.1/manifest.json",
		"../../../../examples/plugins/dujiao-driver/manifest.json",
		"../../../../examples/plugins/zcard-driver/manifest.json",
		"../../../../examples/plugins/sdk/driver-skeleton/manifest.json",
		"../../../../examples/plugins/sdk/ui-skeleton/manifest.json",
		"../../../../examples/plugins/inject-demo/manifest.json",
		"../../../../examples/plugins/telegram-support/manifest.json",
	} {
		if _, err := CheckCompatibility(mustManifest(t, path), now); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
	}
	v3 := mustManifest(t, v3Full)
	// 只认接口版本 2（并接受 1）的旧宿主拒绝第三代清单。
	old := Host{CoreVersion: "1.2.144", APIVersion: "2", LegacyAPIVersions: map[string]bool{"1": true},
		Capabilities: map[string]bool{HookOrderPreCreate: true, CapabilitySupplyAdapter: true}, UIExtensions: map[string]bool{ProductEditor: true}}
	_, err := CheckCompatibility(v3, old)
	wantCode(t, err, Incompatible)
	// 即使旧宿主放行了接口版本 3，缺能力也不能装。
	old.LegacyAPIVersions["3"] = true
	_, err = CheckCompatibility(v3, old)
	wantCode(t, err, Incompatible)
	// 声明了设置却没有设置扩展点的宿主不能装。
	noSettings := CurrentHost("1.2.144", true)
	delete(noSettings.UIExtensions, SettingsEditor)
	_, err = CheckCompatibility(v3, noSettings)
	wantCode(t, err, Incompatible)
	v3.Settings = nil
	if _, err = CheckCompatibility(v3, noSettings); err != nil {
		t.Fatal(err)
	}
}

func TestCapabilityGlobalRoutes(t *testing.T) {
	if g, ok := CapabilityGlobal(CapabilityHTTPRoute); !ok || g != "routes" {
		t.Fatalf("CapabilityGlobal = %q %v", g, ok)
	}
}

func TestUIFileAllowed(t *testing.T) {
	for _, p := range []string{"ui/a.html", "ui/chat/app.js", "ui/m.mjs", "ui/s.css", "ui/i.png", "ui/i.jpg", "ui/i.svg", "ui/f.woff2", "ui/d.json", "ui/a-b_c.1.js"} {
		if !UIFileAllowed(p) {
			t.Errorf("应放行 %q", p)
		}
	}
	for _, p := range []string{"", "ui/", "ui", "main.js", "ui/a.gif", "ui/a.HTML", "ui/a.jpeg", "ui/../a.js", "ui/./a.js", "ui//a.js", "/ui/a.js",
		`ui\a.js`, "ui/.hidden.js", "ui/a b.js", "ui/a.js/", "ui/a?.js", "ui/%2e%2e/a.js", "UI/a.js"} {
		if UIFileAllowed(p) {
			t.Errorf("应拒绝 %q", p)
		}
	}
}
