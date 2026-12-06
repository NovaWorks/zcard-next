package authz

import (
	"context"
	"encoding/json"

	"github.com/NovaWorks/zcard-next/server/internal/data/ent"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/adminrole"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/rolepermission"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/setting"
)

// PermPluginUse 是后台使用插件的统一权限（设计决定 5）：插件后台页面、后台插件接口、界面清单与读取插件设置。
const PermPluginUse = "plugin:use"

// plugin:use 补发标记（settings 表 authz/plugin_use_backfilled）：存在即表示补发已做过，以后不再补。
const (
	pluginUseGroup = "authz"
	pluginUseKey   = "plugin_use_backfilled"
)

// BackfillPluginUse 在启动时给已有实例的内置运营与客服角色补发一次 plugin:use（P6）。
// 种子只在角色新建时写入，老实例的运营角色拿不到新权限点，所以补一次并记下标记；
// 之后管理员手动去掉不会被加回。还没有对应角色（尚未安装）时只记标记，安装时由种子授予。
// 可重复执行，拆分部署的多个进程同时启动也安全（唯一索引冲突忽略）。
func BackfillPluginUse(ctx context.Context, client *ent.Client) error {
	tx, err := client.Tx(ctx)
	if err != nil {
		return err
	}
	if err = backfillPluginUse(ctx, tx.Client()); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

func backfillPluginUse(ctx context.Context, c *ent.Client) error {
	done, err := c.Setting.Query().Where(setting.Group(pluginUseGroup), setting.Key(pluginUseKey)).Exist(ctx)
	if err != nil || done {
		return err
	}
	// 项目负责人决定：运营与客服两个内置角色都补发（同一个标记，只补这一次）。
	for _, code := range []string{"operator", "support"} {
		role, err := c.AdminRole.Query().Where(adminrole.Code(code)).Only(ctx)
		switch {
		case err == nil:
			err = c.RolePermission.Create().SetRoleID(role.ID).SetPermissionCode(PermPluginUse).
				OnConflictColumns(rolepermission.FieldRoleID, rolepermission.FieldPermissionCode).Ignore().Exec(ctx)
		case ent.IsNotFound(err):
			err = nil
		}
		if err != nil {
			return err
		}
	}
	return markPluginUseBackfilled(ctx, c)
}

// markPluginUseBackfilled 记下补发标记；新建内置角色时也调用（种子已含 plugin:use）。
func markPluginUseBackfilled(ctx context.Context, c *ent.Client) error {
	return c.Setting.Create().SetGroup(pluginUseGroup).SetKey(pluginUseKey).SetValue(json.RawMessage("true")).
		OnConflictColumns(setting.FieldGroup, setting.FieldKey).Ignore().Exec(ctx)
}
