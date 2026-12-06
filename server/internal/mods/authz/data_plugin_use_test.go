package authz

import (
	"context"
	"path/filepath"
	"slices"
	"testing"

	"github.com/NovaWorks/zcard-next/server/internal/conf"
	"github.com/NovaWorks/zcard-next/server/internal/data"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/adminrole"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/rolepermission"
)

func newRoleDB(t *testing.T) (*ent.Client, context.Context) {
	t.Helper()
	d, cleanup, err := data.NewData(&conf.Data{Database: &conf.Data_Database{Driver: "sqlite", Source: filepath.Join(t.TempDir(), "authz.db")}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	ctx := context.Background()
	if err = d.Client.Schema.Create(ctx); err != nil {
		t.Fatal(err)
	}
	return d.Client, ctx
}

func rolePerms(t *testing.T, ctx context.Context, c *ent.Client, code string) []string {
	t.Helper()
	role := c.AdminRole.Query().Where(adminrole.Code(code)).OnlyX(ctx)
	return c.RolePermission.Query().Where(rolepermission.RoleID(role.ID)).Select(rolepermission.FieldPermissionCode).StringsX(ctx)
}

func removePerm(t *testing.T, ctx context.Context, c *ent.Client, code, perm string) {
	t.Helper()
	role := c.AdminRole.Query().Where(adminrole.Code(code)).OnlyX(ctx)
	c.RolePermission.Delete().Where(rolepermission.RoleID(role.ID), rolepermission.PermissionCode(perm)).ExecX(ctx)
}

// P6：已有实例的运营角色启动时补发一次 plugin:use；管理员手动去掉后，再次启动不会加回。
func TestPluginUseBackfillOnce(t *testing.T) {
	c, ctx := newRoleDB(t)
	// 老实例：运营角色在加入 plugin:use 之前就已建好。
	role := c.AdminRole.Create().SetName("运营").SetCode("operator").SetIsBuiltin(true).SaveX(ctx)
	c.RolePermission.Create().SetRoleID(role.ID).SetPermissionCode("plugin:read").ExecX(ctx)
	support := c.AdminRole.Create().SetName("客服").SetCode("support").SetIsBuiltin(true).SaveX(ctx)

	if err := BackfillPluginUse(ctx, c); err != nil {
		t.Fatal(err)
	}
	if got := rolePerms(t, ctx, c, "operator"); !slices.Contains(got, PermPluginUse) || !slices.Contains(got, "plugin:read") {
		t.Fatalf("补发后运营权限 = %v", got)
	}
	if got := c.RolePermission.Query().Where(rolepermission.RoleID(support.ID)).CountX(ctx); got != 0 {
		t.Fatalf("补发只给运营角色，客服角色被改了 %d 条", got)
	}
	// 重复执行（多次重启、拆分部署多个进程）幂等。
	if err := BackfillPluginUse(ctx, c); err != nil {
		t.Fatal(err)
	}
	removePerm(t, ctx, c, "operator", PermPluginUse)
	if err := BackfillPluginUse(ctx, c); err != nil {
		t.Fatal(err)
	}
	if got := rolePerms(t, ctx, c, "operator"); slices.Contains(got, PermPluginUse) {
		t.Fatalf("手动去掉后又被加回: %v", got)
	}
}

// 新装实例：种子已含 plugin:use，并记下已补发；之后去掉同样不会被加回。
// 还没有运营角色（未安装）时补发什么也不做，安装时由种子授予。
func TestPluginUseSeedAndBackfillOnFreshInstall(t *testing.T) {
	c, ctx := newRoleDB(t)
	if err := BackfillPluginUse(ctx, c); err != nil {
		t.Fatal(err)
	}
	if err := EnsureBuiltinRoles(ctx, c); err != nil {
		t.Fatal(err)
	}
	if got := rolePerms(t, ctx, c, "operator"); !slices.Contains(got, PermPluginUse) {
		t.Fatalf("运营种子缺 plugin:use: %v", got)
	}
	// 裁定 R19：客服角色默认不给 plugin:use，其余种子与运营相同；补发也不碰客服。
	support := rolePerms(t, ctx, c, "support")
	if slices.Contains(support, PermPluginUse) || !slices.Contains(support, "plugin:read") || len(support) != len(rolePerms(t, ctx, c, "operator"))-1 {
		t.Fatalf("客服种子: %v", support)
	}
	removePerm(t, ctx, c, "operator", PermPluginUse)
	if err := BackfillPluginUse(ctx, c); err != nil {
		t.Fatal(err)
	}
	if got := rolePerms(t, ctx, c, "operator"); slices.Contains(got, PermPluginUse) {
		t.Fatalf("新装实例去掉后又被加回: %v", got)
	}
	if got := rolePerms(t, ctx, c, "support"); slices.Contains(got, PermPluginUse) {
		t.Fatalf("补发给了客服: %v", got)
	}

	// 安装早于第一次补发（在线安装向导装好后尚未重启）：种子时记下标记，补发不再动。
	c2, ctx2 := newRoleDB(t)
	if err := EnsureBuiltinRoles(ctx2, c2); err != nil {
		t.Fatal(err)
	}
	removePerm(t, ctx2, c2, "operator", PermPluginUse)
	if err := BackfillPluginUse(ctx2, c2); err != nil {
		t.Fatal(err)
	}
	if got := rolePerms(t, ctx2, c2, "operator"); slices.Contains(got, PermPluginUse) {
		t.Fatalf("安装后去掉又被补发: %v", got)
	}
}

// plugin:use 只覆盖后台插件接口与界面清单；读、存设置用 plugin:configure，删除数据用 plugin:manage。
func TestPluginUsePermissionDeclarations(t *testing.T) {
	d := BuildDirectory()
	routes := []RouteInfo{
		{"GET", "/api/v1/admin/plugins/{pluginId}/routes/{routeId}"},
		{"POST", "/api/v1/admin/plugins/{pluginId}/routes/{routeId}"},
		{"GET", "/api/v1/admin/plugins/ui"},
		{"GET", "/api/v1/admin/plugins/{pluginId}/settings"},
		{"PUT", "/api/v1/admin/plugins/{pluginId}/settings"},
		{"POST", "/api/v1/admin/plugins/{pluginId}/data/purge"},
	}
	if err := d.Reconcile(routes, "/api/v1/admin/"); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"zcard.api.admin.v1.AdminPluginService/InvokePluginRoute":  PermPluginUse,
		"zcard.api.admin.v1.AdminPluginService/ListPluginUI":       PermPluginUse,
		"zcard.api.admin.v1.AdminPluginService/GetPluginSettings":  "plugin:configure",
		"zcard.api.admin.v1.AdminPluginService/SavePluginSettings": "plugin:configure",
		"zcard.api.admin.v1.AdminPluginService/PurgePluginData":    "plugin:manage",
	}
	for op, code := range want {
		if got, public, ok := d.PermissionForOp("/" + op); !ok || public || got != code {
			t.Errorf("%s → %q public=%v ok=%v, want %q", op, got, public, ok, code)
		}
	}
	if p, ok := d.Perm(PermPluginUse); !ok || p.AdminOnly {
		t.Fatalf("plugin:use 应是非敏感权限点（进运营种子）: %+v %v", p, ok)
	}
}
