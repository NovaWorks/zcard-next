package architecture

// 规则 8：普通可分配权限与超管专属权限必须显式分类。默认授权另由角色矩阵测试覆盖。

import (
	"testing"

	"github.com/NovaWorks/zcard-next/server/internal/mods/authz"
)

// 可由管理员按需分配，不能据此自动授权。
var assignablePermissions = map[string]bool{
	"auth:profile": true, "auth:logout": true, "auth:totp": true,
	"settings:read": true, "settings:read_detail": true, "settings:update": true,
	"settings:currency_read": true,
	"authz:role_read":        true, "authz:role_read_detail": true, "authz:tree": true,
	"identity:admin_read": true,
	"identity:user_read":  true,
	"catalog:read":        true, "catalog:read_detail": true,
	"catalog:category_read": true, "catalog:tag_read": true, "catalog:control_read": true,
	"catalog:review_read": true, "catalog:sku_read": true, "catalog:group_read": true,
	"inventory:read": true,
	"order:read":     true, "order:read_detail": true,
	"payment:read": true, "payment:read_detail": true,
	"wallet:read":         true,
	"wallet:withdraw":     true,
	"giftcard:read":       true,
	"license:read":        true,
	"plugin:read":         true,
	"plugin:use":          true, // P6：新装实例随种子授予，老实例启动时补发一次
	"reconcile:read":      true,
	"order:view_delivery": true,
	"memberlevel:read":    true,
	"coupon:read":         true,
	"lottery:read":        true,
	"lottery:deliver":     true,
	"dashboard:read":      true,
	// ：货源/采购/供货读权限（运营可查看，写操作超管专属）
	"supply:read":      true,
	"procurement:read": true,
	"supplier:read":    true,
	"content:read":     true,
	"notify:read":      true,
	"audit:read":       true,
	"ticket:read":      true,
	"ticket:write":     true,
	"media:read":       true,
	"media:upload":     true,
	"reseller:read":    true,
	"reseller:site":    true,
	"reseller:product": true,
}

// adminOnlyAllowlist 超管专属清单（敏感权限点不进运营种子，）。
var adminOnlyAllowlist = map[string]bool{
	// 敏感权限点（ 防偷卡四项——view_delivery 已下放运营）
	"order:refund":         true,
	"identity:user_status": true,
	"system:update":        true,
	"card:view_content":    true,
	"card:export":          true,
	// 权限与人事高危操作（超管专属）
	"authz:role_write":          true,
	"authz:role_grant":          true,
	"authz:role_delete":         true,
	"identity:admin_write":      true,
	"identity:admin_toggle":     true,
	"identity:admin_reset_pwd":  true,
	"identity:admin_totp_reset": true,
	"identity:admin_delete":     true,
	"settings:currency_write":   true,
	"settings:currency_delete":  true,
	// 商品目录写操作（超管专属， 起按角色开放）
	"catalog:write":           true,
	"catalog:lock":            true,
	"catalog:delete":          true,
	"catalog:category_write":  true,
	"catalog:category_delete": true,
	"catalog:tag_write":       true,
	"catalog:tag_delete":      true,
	// 库存写操作（超管专属）
	"inventory:import": true,
	"order:cancel":     true,
	"inventory:write":  true,
}

func TestRule8RBACCoverage(t *testing.T) {
	dir := authz.BuildDirectory()

	// 1) 敏感清单与目录 AdminOnly 标记一致性
	for code := range adminOnlyAllowlist {
		p, ok := dir.Perm(code)
		if !ok {
			t.Errorf("adminOnly 清单中的 %q 不在权限目录内（清单漂移）", code)
			continue
		}
		if !p.AdminOnly {
			t.Errorf("adminOnly 清单中的 %q 未标记 AdminOnly（目录漂移）", code)
		}
	}

	for code := range assignablePermissions {
		if p, ok := dir.Perm(code); !ok || p.Public || p.AdminOnly {
			t.Errorf("普通可分配权限分类错误: %s", code)
		}
	}
	for _, code := range dir.NonAdminOnlyCodes() {
		if !assignablePermissions[code] {
			t.Errorf("请明确审核新增的普通可分配权限 %q", code)
		}
	}
}
