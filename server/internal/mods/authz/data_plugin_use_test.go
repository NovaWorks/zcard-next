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

// P6：已有实例的运营与客服角色启动时补发一次 plugin:use（项目负责人决定）；管理员手动去掉后，再次启动不会加回。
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
	if got := c.RolePermission.Query().Where(rolepermission.RoleID(support.ID), rolepermission.PermissionCode(PermPluginUse)).CountX(ctx); got != 1 {
		t.Fatalf("补发后客服 plugin:use 条数 = %d，应为 1", got)
	}
	// 重复执行（多次重启、拆分部署多个进程）幂等：不重复写入。
	if err := BackfillPluginUse(ctx, c); err != nil {
		t.Fatal(err)
	}
	if got := c.RolePermission.Query().Where(rolepermission.PermissionCode(PermPluginUse)).CountX(ctx); got != 2 {
		t.Fatalf("重复补发后 plugin:use 总条数 = %d，应为 2", got)
	}
	// 管理员手动去掉（运营、客服各自）后，再次启动都不会加回。
	removePerm(t, ctx, c, "operator", PermPluginUse)
	removePerm(t, ctx, c, "support", PermPluginUse)
	if err := BackfillPluginUse(ctx, c); err != nil {
		t.Fatal(err)
	}
	for _, code := range []string{"operator", "support"} {
		if got := rolePerms(t, ctx, c, code); slices.Contains(got, PermPluginUse) {
			t.Fatalf("%s 手动去掉后又被加回: %v", code, got)
		}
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
	// 项目负责人决定：客服种子与运营相同，也含 plugin:use。
	support := rolePerms(t, ctx, c, "support")
	if !slices.Contains(support, PermPluginUse) || len(support) != len(rolePerms(t, ctx, c, "operator")) {
		t.Fatalf("客服种子: %v", support)
	}
	if slices.Contains(support, "plugin:configure") {
		t.Fatalf("客服不应有 plugin:configure: %v", support)
	}
	removePerm(t, ctx, c, "operator", PermPluginUse)
	removePerm(t, ctx, c, "support", PermPluginUse)
	if err := BackfillPluginUse(ctx, c); err != nil {
		t.Fatal(err)
	}
	for _, code := range []string{"operator", "support"} {
		if got := rolePerms(t, ctx, c, code); slices.Contains(got, PermPluginUse) {
			t.Fatalf("新装实例 %s 去掉后又被加回: %v", code, got)
		}
	}

	// 安装早于第一次补发（在线安装向导装好后尚未重启）：种子时记下标记，补发不再动。
	c2, ctx2 := newRoleDB(t)
	if err := EnsureBuiltinRoles(ctx2, c2); err != nil {
		t.Fatal(err)
	}
	removePerm(t, ctx2, c2, "operator", PermPluginUse)
	removePerm(t, ctx2, c2, "support", PermPluginUse)
	if err := BackfillPluginUse(ctx2, c2); err != nil {
		t.Fatal(err)
	}
	for _, code := range []string{"operator", "support"} {
		if got := rolePerms(t, ctx2, c2, code); slices.Contains(got, PermPluginUse) {
			t.Fatalf("安装后 %s 去掉又被补发: %v", code, got)
		}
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
