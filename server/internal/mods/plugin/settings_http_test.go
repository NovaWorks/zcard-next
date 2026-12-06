package plugin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/NovaWorks/zcard-next/server/internal/conf"
	"github.com/NovaWorks/zcard-next/server/internal/data"
	"github.com/NovaWorks/zcard-next/server/internal/platform/authn"
	rt "github.com/NovaWorks/zcard-next/server/internal/platform/pluginruntime"
	"github.com/NovaWorks/zcard-next/server/internal/platform/tenancy"
	"github.com/go-kratos/kratos/v3/middleware"
	khttp "github.com/go-kratos/kratos/v3/transport/http"
)

// 设置与删数据接口：权限点（读 plugin:use、存 plugin:configure、删 plugin:manage 且须主站实例超管）、
// 请求与响应的 JSON 形状、错误码与给管理员看的原因；响应里永远没有敏感值。
func TestSettingsHTTP(t *testing.T) {
	d, cleanup, err := data.NewData(&conf.Data{Database: &conf.Data_Database{Driver: "sqlite", Source: filepath.Join(t.TempDir(), "settings.db")}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	ctx := tenancy.WithContext(context.Background(), tenancy.Main())
	if err = d.Client.Schema.Create(ctx); err != nil {
		t.Fatal(err)
	}
	p, key := testDriverPackages(t)
	m := newDriverManager(d, p)
	m.bindingBox = testBox(t, 3)
	id := uniqueDriverID("sh")
	f := signedV3Package(t, key, settingsManifest(t, id), settingsScript)
	installDriver(t, ctx, m, f)
	const token = "tok-http-123456789"

	call := func(az testAuthorizer, roleID uint64, tc tenancy.Context, method, path, body string) (int, string) {
		claims := &authn.Claims{Subject: roleID, RoleID: roleID, Realm: authn.RealmAdmin}
		srv := khttp.NewServer(khttp.Middleware(func(next middleware.Handler) middleware.Handler {
			return func(_ context.Context, in any) (any, error) {
				return next(tenancy.WithContext(authn.WithClaims(context.Background(), claims), tc), in)
			}
		}))
		NewAdminPluginService(m, az).RegisterSettings(srv)
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
		return w.Code, w.Body.String()
	}
	user := testAuthorizer{"plugin:use": true}
	configure := testAuthorizer{"plugin:configure": true}
	manage := testAuthorizer{"plugin:manage": true}
	main := tenancy.Main()
	settingsPath := "/api/v1/admin/plugins/" + id + "/settings"

	if code, _ := call(user, 2, main, http.MethodGet, settingsPath, ""); code != 403 {
		t.Fatalf("只有 plugin:use 读设置 = %d", code)
	}
	if code, _ := call(user, 1, main, http.MethodPost, "/api/v1/admin/plugins/"+id+"/data/purge", ""); code != 403 {
		t.Fatalf("只有 plugin:use 删数据 = %d", code)
	}
	code, body := call(configure, 2, main, http.MethodGet, settingsPath, "")
	var view struct {
		PluginID string `json:"plugin_id"`
		Revision string `json:"revision"`
		Fields   []struct {
			Key      string          `json:"key"`
			Type     string          `json:"type"`
			Label    string          `json:"label"`
			Required bool            `json:"required"`
			Value    json.RawMessage `json:"value"`
			Set      bool            `json:"set"`
		} `json:"fields"`
	}
	if code != 200 || json.Unmarshal([]byte(body), &view) != nil || view.PluginID != id || view.Revision != "0" || len(view.Fields) != 6 ||
		view.Fields[0].Key != "botToken" || view.Fields[0].Type != "secret" || view.Fields[0].Label != "机器人 Token" || !view.Fields[0].Required {
		t.Fatalf("读设置 = %d %s", code, body)
	}
	if code, _ = call(manage, 1, main, http.MethodGet, settingsPath, ""); code != 403 {
		t.Fatalf("没有 plugin:configure 读设置 = %d", code)
	}
	if code, _ = call(configure, 2, tenancy.Context{SubsiteID: 7}, http.MethodGet, settingsPath, ""); code != 403 {
		t.Fatalf("分站读设置 = %d", code)
	}

	good := `{"values":{"botToken":"` + token + `","chatId":"-100","keepDays":7}}`
	if code, _ = call(user, 2, main, http.MethodPut, settingsPath, good); code != 403 {
		t.Fatalf("只有 plugin:use 不能保存 = %d", code)
	}
	if code, _ = call(configure, 2, tenancy.Context{SubsiteID: 7}, http.MethodPut, settingsPath, good); code != 403 {
		t.Fatalf("分站保存 = %d", code)
	}
	code, body = call(configure, 2, main, http.MethodPut, settingsPath, `{"values":{"botToken":"`+token+`","chatId":"bad"}}`)
	if code != 422 || !strings.Contains(body, "群 ID 无效") || !strings.Contains(body, "plugin.SETTINGS_REJECTED") || strings.Contains(body, token) {
		t.Fatalf("插件拒绝 = %d %s", code, body)
	}
	code, body = call(configure, 2, main, http.MethodPut, settingsPath, `{"values":{"botToken":"`+token+`","chatId":"boom"}}`)
	if code != 422 || !strings.Contains(body, "plugin.CONFIGURE_FAILED") || strings.Contains(body, token) || strings.Contains(body, "boom") {
		t.Fatalf("插件失败 = %d %s", code, body)
	}
	code, body = call(configure, 2, main, http.MethodPut, settingsPath, `{"values":{"botToken":"`+token+`","chatId":"-100","lang":"fr"}}`)
	if code != 400 || !strings.Contains(body, "plugin.SETTINGS_INVALID") || !strings.Contains(body, "语言") {
		t.Fatalf("校验失败 = %d %s", code, body)
	}
	if code, body = call(configure, 2, main, http.MethodPut, settingsPath, `not json`); code != 400 {
		t.Fatalf("请求体不是 JSON = %d %s", code, body)
	}
	code, body = call(configure, 2, main, http.MethodPut, settingsPath, good)
	if code != 200 || strings.Contains(body, token) || json.Unmarshal([]byte(body), &view) != nil || view.Revision != "1" || !view.Fields[0].Set || view.Fields[0].Value != nil {
		t.Fatalf("保存 = %d %s", code, body)
	}
	if code, body = call(configure, 2, main, http.MethodGet, settingsPath, ""); code != 200 || strings.Contains(body, token) || !strings.Contains(body, `"set":true`) {
		t.Fatalf("保存后读 = %d %s", code, body)
	}
	if code, _ = call(configure, 2, main, http.MethodPut, "/api/v1/admin/plugins/"+uniqueDriverID("no")+"/settings", good); code != 404 {
		t.Fatalf("未安装 = %d", code)
	}

	purgePath := "/api/v1/admin/plugins/" + id + "/data/purge"
	if code, _ = call(manage, 2, main, http.MethodPost, purgePath, ""); code != 403 {
		t.Fatalf("非实例超管删数据 = %d", code)
	}
	if code, body = call(manage, 1, main, http.MethodPost, purgePath, ""); code != 409 || !strings.Contains(body, "请先卸载") {
		t.Fatalf("未卸载删数据 = %d %s", code, body)
	}
	if err = lifecycle(t, ctx, m, f, "uninstall", 2); err != nil {
		t.Fatal(err)
	}
	if code, body = call(manage, 1, main, http.MethodPost, purgePath, ""); code != 200 || body != `{"plugin_id":"`+id+`","purged":true}` {
		t.Fatalf("删数据 = %d %s", code, body)
	}
	if code, _ = call(manage, 1, main, http.MethodPost, "/api/v1/admin/plugins/"+uniqueDriverID("no")+"/data/purge", ""); code != 404 {
		t.Fatalf("从未安装 = %d", code)
	}

	// 只有 plugin:use 的管理员（例如客服角色）：读写设置都是 403（上面已核对），但能调后台页面的 bridge 接口。
	// 后台接口的 HTTP 处理器在 Task 5，这里核对 Manager 层：角色不参与判定，鉴权只看 plugin:use。
	pid := uniqueDriverID("sp")
	installDriver(t, ctx, m, adminPagePackage(t, key, pid, "0.1.0"))
	support := RouteInvocation{Entry: RouteEntryAdmin, Caller: rt.Caller{Kind: rt.CallerAdmin, Admin: &rt.Admin{ID: 5, Role: "support"}}, Method: "POST"}
	if reply, err := m.InvokeRoute(ctx, pid, "br", support); err != nil || reply.Status != 200 {
		t.Fatalf("客服调用后台页面接口: %+v %v", reply, err)
	}
}
