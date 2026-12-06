package plugin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/NovaWorks/zcard-next/server/internal/data"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/plugindata"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/pluginrecord"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/setting"
	"github.com/NovaWorks/zcard-next/server/internal/mods/plugin/port"
	"github.com/NovaWorks/zcard-next/server/internal/platform/crypto"
	pc "github.com/NovaWorks/zcard-next/server/internal/platform/plugincontract"
	rt "github.com/NovaWorks/zcard-next/server/internal/platform/pluginruntime"
)

// settingsScript：save 报告脚本读到的设置；onConfigure 按 chatId 拒绝或抛错，成功时把站点信息与看到的设置存下来。
const settingsScript = `var routes={
  save:function(req){return {body:{chat:host.config.get("chatId"), greet:host.config.get("greeting"), days:host.config.get("keepDays"), token:host.config.get("botToken")}}},
  hook:function(req){return {body:{kind:req.caller.kind}}}
};
function onConfigure(cfg, site){
  if(cfg.chatId==="bad"){host.reject("群 ID 无效，Token="+cfg.botToken)}
  if(cfg.chatId==="boom"){throw new Error("boom "+cfg.botToken)}
  host.store.put({collection:"cfg", key:"site", payload:site});
  host.store.put({collection:"cfg", key:"seen", payload:{chat:cfg.chatId, greet:cfg.greeting, days:cfg.keepDays}});
}`

// settingsManifest 是只有接口与设置的第三代清单，设置字段取自 manifest-v3-full.json（六种类型都有）。
func settingsManifest(t *testing.T, id string) pc.Manifest {
	t.Helper()
	var full pc.Manifest
	if err := json.Unmarshal(readTestdata(t, "manifest-v3-full.json"), &full); err != nil {
		t.Fatal(err)
	}
	m := storeManifest(t, id)
	m.Settings = full.Settings
	return m
}

var testAdmin = port.Actor{AdminID: 1, ScopeVerified: true, InstanceAdmin: true}

func testBox(t *testing.T, b byte) *crypto.Box {
	t.Helper()
	box, err := crypto.NewBox(bytes.Repeat([]byte{b}, 32))
	if err != nil {
		t.Fatal(err)
	}
	return box
}

// setSiteURL 写系统设置里的站点地址；外部库在用例之间共用，用完删掉。
func setSiteURL(t *testing.T, ctx context.Context, d *data.Data, url string) {
	t.Helper()
	reset := func() {
		d.Client.Setting.Delete().Where(setting.Group("site"), setting.Key("url")).ExecX(context.Background())
	}
	reset()
	t.Cleanup(reset)
	raw, _ := json.Marshal(url)
	d.Client.Setting.Create().SetGroup("site").SetKey("url").SetValue(raw).ExecX(ctx)
}

func saveSettings(ctx context.Context, m *Manager, id, values string) (SettingsView, error) {
	var in map[string]json.RawMessage
	if err := json.Unmarshal([]byte(values), &in); err != nil {
		panic(err)
	}
	return m.SaveSettings(ctx, id, in, testAdmin)
}

func fieldOf(t *testing.T, v SettingsView, key string) SettingValue {
	t.Helper()
	for _, f := range v.Fields {
		if f.Key == key {
			return f
		}
	}
	t.Fatalf("字段 %s 缺失: %+v", key, v)
	return SettingValue{}
}

// settingsRowCount 是该插件存下的设置行数（不经过 Manager）。
func settingsRowCount(t *testing.T, ctx context.Context, d *data.Data, id string) int {
	t.Helper()
	return d.Client.PluginData.Query().Where(plugindata.PluginID(id), plugindata.EntityType("plugin"), plugindata.Key("settings")).CountX(ctx)
}

func configRecord(t *testing.T, ctx context.Context, m *Manager, id, key string) string {
	t.Helper()
	r, ok, err := m.records.Get(ctx, id, 0, "cfg", key)
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		return ""
	}
	return string(r.Payload)
}

// 设置：敏感字段加密保存、不回显、留空不改；先 onConfigure，拒绝或失败不落库；成功后下一次接口调用就用新值，
// 敏感值在出参里被遮蔽；onConfigure 拿到站点地址与 webhook 地址；停用时也能保存；准备不了运行时就直接保存。
func TestPluginSettingsSaveFlow(t *testing.T) {
	eachDriverDatabase(t, func(t *testing.T, d *data.Data, ctx context.Context, _ string) {
		p, key := testDriverPackages(t)
		m := newDriverManager(d, p)
		m.bindingBox = testBox(t, 3)
		setSiteURL(t, ctx, d, "https://shop.test/")
		id := uniqueDriverID("set")
		f := signedV3Package(t, key, settingsManifest(t, id), settingsScript)
		installDriver(t, ctx, m, f)

		v, err := m.Settings(ctx, id)
		if err != nil || v.PluginID != id || v.Revision != "0" || len(v.Fields) != 6 {
			t.Fatalf("初始设置: %+v %v", v, err)
		}
		if g := fieldOf(t, v, "greeting"); g.Set || string(g.Value) != `"您好"` {
			t.Fatalf("默认值: %+v", g)
		}
		if tk := fieldOf(t, v, "botToken"); tk.Set || tk.Value != nil {
			t.Fatalf("敏感字段初始: %+v", tk)
		}

		const token = "tok-123456789-SECRET"
		// 按字段类型校验：失败时不调 onConfigure、不落库。
		long := strings.Repeat("长", 400)
		for _, bad := range []string{
			`{"chatId":"-100"}`,
			`{"botToken":"` + token + `","chatId":""}`,
			`{"botToken":"` + token + `","chatId":"-100","keepDays":"7"}`,
			`{"botToken":"` + token + `","chatId":"-100","lang":"fr"}`,
			`{"botToken":"` + token + `","chatId":"-100","notify":"yes"}`,
			`{"botToken":"` + token + `","chatId":"-100","unknown":1}`,
			`{"botToken":"` + token + `","chatId":"-100","greeting":"` + long + `"}`,
			`{"botToken":123,"chatId":"-100"}`,
			`{"botToken":"` + token + `","chatId":123}`,
		} {
			_, err = saveSettings(ctx, m, id, bad)
			var se *SettingsError
			if !errors.As(err, &se) || se.Message == "" || strings.Contains(se.Message, token) {
				t.Fatalf("%s: 应校验失败: %v", bad, err)
			}
		}
		if n := settingsRowCount(t, ctx, d, id); n != 0 || configRecord(t, ctx, m, id, "seen") != "" {
			t.Fatalf("校验失败仍落库(%d)或调用了 onConfigure", n)
		}

		// 插件拒绝：原因原样（已遮蔽）返回；脚本抛错：宿主固定文案。都不落库。
		_, err = saveSettings(ctx, m, id, `{"botToken":"`+token+`","chatId":"bad"}`)
		var reject *rt.RejectError
		if !errors.As(err, &reject) || !strings.Contains(reject.Message, "群 ID 无效") || strings.Contains(reject.Message, token) || !strings.Contains(reject.Message, "***") {
			t.Fatalf("拒绝原因: %v", err)
		}
		_, err = saveSettings(ctx, m, id, `{"botToken":"`+token+`","chatId":"boom"}`)
		if !errors.Is(err, errConfigureFailed) || errors.As(err, &reject) || strings.Contains(err.Error(), token) {
			t.Fatalf("脚本失败: %v", err)
		}
		if n := settingsRowCount(t, ctx, d, id); n != 0 {
			t.Fatalf("失败后落库了 %d 行", n)
		}

		// 成功：敏感值加密保存、不回显。
		v, err = saveSettings(ctx, m, id, `{"botToken":"`+token+`","chatId":"-100","keepDays":7}`)
		if err != nil || v.Revision != "1" {
			t.Fatalf("保存: %+v %v", v, err)
		}
		raw, _ := json.Marshal(v)
		if strings.Contains(string(raw), token) || !fieldOf(t, v, "botToken").Set || string(fieldOf(t, v, "chatId").Value) != `"-100"` || string(fieldOf(t, v, "keepDays").Value) != `7` {
			t.Fatalf("保存结果: %s", raw)
		}
		row := d.Client.PluginData.Query().Where(plugindata.PluginID(id), plugindata.EntityType("plugin")).OnlyX(ctx)
		if bytes.Contains(row.Payload, []byte(token)) || row.SubsiteID != 0 || row.EntityID != 0 || row.Key != "settings" || row.Revision != 1 {
			t.Fatalf("库里的设置: %+v %s", row, row.Payload)
		}
		// P13：onConfigure 拿到站点地址（去掉末尾斜杠）与 webhook 接口的完整地址；默认值也交给了它。
		if got := configRecord(t, ctx, m, id, "site"); got != `{"siteUrl":"https://shop.test","webhooks":{"hook":"https://shop.test/api/v1/plugins/`+id+`/routes/hook"}}` {
			t.Fatalf("站点信息: %s", got)
		}
		if got := configRecord(t, ctx, m, id, "seen"); got != `{"chat":"-100","greet":"您好","days":7}` {
			t.Fatalf("onConfigure 看到的设置: %s", got)
		}

		// 下一次接口调用就用新值，敏感值被遮蔽。
		call := RouteInvocation{Entry: RouteEntryPublic, Caller: visitorCaller, Method: "POST"}
		reply, err := m.InvokeRoute(ctx, id, "save", call)
		if err != nil || string(reply.Body) != `{"chat":"-100","greet":"您好","days":7,"token":"***"}` {
			t.Fatalf("接口读设置: %s %v", reply.Body, err)
		}

		// 敏感字段留空 = 不修改；未提交的普通字段回到默认值。
		if v, err = saveSettings(ctx, m, id, `{"botToken":"","chatId":"-200"}`); err != nil || v.Revision != "2" || !fieldOf(t, v, "botToken").Set {
			t.Fatalf("留空保存: %+v %v", v, err)
		}
		cfg, secrets, err := m.routeSettings(ctx, id, f.artifact.Manifest.Settings)
		if err != nil || !strings.Contains(string(cfg), `"botToken":"`+token+`"`) || len(secrets) != 1 || secrets[0] != token {
			t.Fatalf("留空后敏感值: %s %v %v", cfg, secrets, err)
		}
		if reply, err = m.InvokeRoute(ctx, id, "save", call); err != nil || string(reply.Body) != `{"chat":"-200","greet":"您好","days":30,"token":"***"}` {
			t.Fatalf("保存后下一次调用: %s %v", reply.Body, err)
		}

		// 按代次缓存解密结果：数据密钥换掉后，同一代次仍用缓存，不再解密。
		good := m.bindingBox
		m.bindingBox = testBox(t, 9)
		if cfg, _, err = m.routeSettings(ctx, id, f.artifact.Manifest.Settings); err != nil || !strings.Contains(string(cfg), token) {
			t.Fatalf("同代次应命中缓存: %s %v", cfg, err)
		}
		// 解不开的敏感值按未设置处理（不报错、不回显）。
		other := newDriverManager(d, p)
		other.bindingBox = testBox(t, 9)
		if v, err = other.Settings(ctx, id); err != nil || fieldOf(t, v, "botToken").Set {
			t.Fatalf("密钥不对时: %+v %v", v, err)
		}
		if cfg, secrets, err = other.routeSettings(ctx, id, f.artifact.Manifest.Settings); err != nil || strings.Contains(string(cfg), "botToken") || len(secrets) != 0 {
			t.Fatalf("密钥不对时接口设置: %s %v %v", cfg, secrets, err)
		}
		m.bindingBox = good

		// 数据密钥不可用时，在调用 onConfigure（可能有外部副作用）之前就失败，不落库。
		m.bindingBox = nil
		if _, err = saveSettings(ctx, m, id, `{"botToken":"tok-nobox-0000","chatId":"-999"}`); err == nil {
			t.Fatal("没有加密盒仍保存成功")
		}
		if got := configRecord(t, ctx, m, id, "seen"); strings.Contains(got, "-999") {
			t.Fatalf("加密不可用却先调用了 onConfigure: %s", got)
		}
		m.bindingBox = good

		// 停用后也能保存：为本次准备的运行时照样调用 onConfigure。
		if err = lifecycle(t, ctx, m, f, "disable", 2); err != nil {
			t.Fatal(err)
		}
		if _, err = saveSettings(ctx, m, id, `{"chatId":"bad"}`); !errors.As(err, &reject) {
			t.Fatalf("停用时 onConfigure 未调用: %v", err)
		}
		if v, err = saveSettings(ctx, m, id, `{"chatId":"-300"}`); err != nil || v.Revision != "3" {
			t.Fatalf("停用时保存: %+v %v", v, err)
		}
		assertNoRestrictedResidue(t, m)

		// 准备不了运行时（没有运行时后端）：直接保存，不调 onConfigure。
		m.loader = nil
		if v, err = saveSettings(ctx, m, id, `{"chatId":"bad"}`); err != nil || v.Revision != "4" {
			t.Fatalf("无运行时保存: %+v %v", v, err)
		}

		// 没有站点地址时 siteUrl 为空、webhooks 为空对象。
		m.loader = NewRuntimeLoader(p)
		d.Client.Setting.Delete().Where(setting.Group("site"), setting.Key("url")).ExecX(ctx)
		if _, err = saveSettings(ctx, m, id, `{"chatId":"-400"}`); err != nil {
			t.Fatal(err)
		}
		if got := configRecord(t, ctx, m, id, "site"); got != `{"siteUrl":"","webhooks":{}}` {
			t.Fatalf("无站点地址: %s", got)
		}

		if _, err = m.Settings(ctx, uniqueDriverID("absent")); !errors.Is(err, errPluginNotInstalled) {
			t.Fatalf("未安装: %v", err)
		}
	})
}

// 卸载时同时删除插件数据：必须先卸载；只删本插件的记录（所有分站）与设置；
// 卸载后不删数据就重新安装，仍能看到原来的记录与设置。
func TestPurgePluginData(t *testing.T) {
	eachDriverDatabase(t, func(t *testing.T, d *data.Data, ctx context.Context, _ string) {
		p, key := testDriverPackages(t)
		m := newDriverManager(d, p)
		m.bindingBox = testBox(t, 3)
		a, b := uniqueDriverID("pa"), uniqueDriverID("pb")
		fa := signedV3Package(t, key, settingsManifest(t, a), settingsScript)
		fb := signedV3Package(t, key, settingsManifest(t, b), settingsScript)
		installDriver(t, ctx, m, fa)
		installDriver(t, ctx, m, fb)
		for _, id := range []string{a, b} {
			if _, err := saveSettings(ctx, m, id, `{"botToken":"tok-0000000000","chatId":"-1"}`); err != nil {
				t.Fatal(err)
			}
		}
		for _, sub := range []uint64{0, 7} {
			mustPut(t, ctx, m.records, a, sub, Record{Collection: "msgs", Key: "k", Payload: json.RawMessage(`1`)})
		}
		mustPut(t, ctx, m.records, b, 0, Record{Collection: "msgs", Key: "k", Payload: json.RawMessage(`2`)})

		if err := m.PurgeData(ctx, a, testAdmin); !errors.Is(err, errPurgeInstalled) {
			t.Fatalf("未卸载时应冲突: %v", err)
		}
		// 停用（没有运行时）也不算卸载。
		if err := lifecycle(t, ctx, m, fa, "disable", 2); err != nil {
			t.Fatal(err)
		}
		if err := m.PurgeData(ctx, a, testAdmin); !errors.Is(err, errPurgeInstalled) {
			t.Fatalf("停用时应冲突: %v", err)
		}
		if err := lifecycle(t, ctx, m, fa, "uninstall", 3); err != nil {
			t.Fatal(err)
		}
		// 卸载后不删数据，重新安装仍能看到原来的数据。
		if _, err := m.Import(ctx, command(fa, "import", 4), fa.descriptor, fa.signature, bytes.NewReader(fa.archive)); err != nil {
			t.Fatal(err)
		}
		if _, ok, err := m.records.Get(ctx, a, 7, "msgs", "k"); err != nil || !ok {
			t.Fatalf("重新安装后记录: %v %v", ok, err)
		}
		if v, err := m.Settings(ctx, a); err != nil || !fieldOf(t, v, "botToken").Set || string(fieldOf(t, v, "chatId").Value) != `"-1"` {
			t.Fatalf("重新安装后设置: %+v %v", v, err)
		}

		if err := lifecycle(t, ctx, m, fa, "uninstall", 5); err != nil {
			t.Fatal(err)
		}
		// 删除期间重新安装同一插件被拒绝（冲突），免得新装后的数据被一并删掉。
		var during error
		purgeHook = func() {
			_, during = m.Import(ctx, command(fa, "import", 6), fa.descriptor, fa.signature, bytes.NewReader(fa.archive))
		}
		err := m.PurgeData(ctx, a, testAdmin)
		purgeHook = nil
		if err != nil {
			t.Fatal(err)
		}
		wantContractError(t, during, pc.Conflict, "plugin data is being purged")
		for _, sub := range []uint64{0, 7} {
			if r, by := actualUsage(t, ctx, d, a, sub); r != 0 || by != 0 {
				t.Fatalf("分站 %d 记录未删: %d %d", sub, r, by)
			}
			if r, by := recordUsage(t, ctx, d, a, sub); r != 0 || by != 0 {
				t.Fatalf("分站 %d 用量未删: %d %d", sub, r, by)
			}
		}
		if n := settingsRowCount(t, ctx, d, a); n != 0 {
			t.Fatalf("设置未删: %d", n)
		}
		// 别的插件不受影响。
		if n := d.Client.PluginRecord.Query().Where(pluginrecord.PluginID(b), pluginrecord.Collection("msgs")).CountX(ctx); n != 1 || settingsRowCount(t, ctx, d, b) != 1 {
			t.Fatalf("插件 %s 的数据被删: 记录 %d", b, n)
		}
		// 删除后重新安装：一切从空开始。
		if _, err := m.Import(ctx, command(fa, "import", 6), fa.descriptor, fa.signature, bytes.NewReader(fa.archive)); err != nil {
			t.Fatal(err)
		}
		if v, err := m.Settings(ctx, a); err != nil || fieldOf(t, v, "botToken").Set || v.Revision != "0" {
			t.Fatalf("删除后重新安装的设置: %+v %v", v, err)
		}
		if err := m.PurgeData(ctx, uniqueDriverID("absent"), testAdmin); !errors.Is(err, errPluginNotInstalled) {
			t.Fatalf("从未安装: %v", err)
		}
	})
}
