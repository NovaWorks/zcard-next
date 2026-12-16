package authz

import (
	"context"
	"path/filepath"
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
