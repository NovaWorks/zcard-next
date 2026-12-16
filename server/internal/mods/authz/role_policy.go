package authz

import (
	"fmt"
	"slices"

	"github.com/NovaWorks/zcard-next/server/internal/mods/authz/port"
)

const PermPluginUse = "plugin:use"

// 仅新建时授予。保留运营、客服的插件页面使用权，不包含插件配置与管理。
var builtinRoles = []struct {
	code, name, desc string
	perms            []string
}{
	{port.RoleSuperAdmin, "超级管理员", "全部权限（* 通配）", []string{port.PermissionAll}},
	{port.RoleOperator, "运营", "商品、库存和订单查询，处理工单", []string{
		"auth:profile", "auth:logout", "auth:totp", PermPluginUse,
		"catalog:read", "catalog:read_detail", "catalog:category_read", "catalog:tag_read", "catalog:control_read",
		"catalog:review_read", "catalog:sku_read", "catalog:group_read", "inventory:read",
		"order:read", "order:read_detail", "memberlevel:read", "coupon:read", "dashboard:read", "ticket:read", "ticket:write",
	}},
	{port.RoleSupport, "客服", "订单、工单只读", []string{
		"auth:profile", "auth:logout", "auth:totp", PermPluginUse, "order:read", "order:read_detail", "ticket:read",
	}},
}

func (d *Directory) blockReason(code string, super bool) string {
	if code == port.PermissionAll {
		if super {
			return ""
		}
		return "普通角色通配符"
	}
	p, ok := d.Perm(code)
	switch {
	case !ok:
		return "未知权限"
	case p.Public:
		return "公开接口无需授权"
	case p.AdminOnly && !super:
		return "超管专属"
	}
	return ""
}

func (d *Directory) validateGrants(codes []string, super bool) error {
	if err := d.ValidateCodes(codes); err != nil {
		return err
	}
	seen := make(map[string]bool, len(codes))
	for _, code := range codes {
		if reason := d.blockReason(code, super); reason != "" {
			return fmt.Errorf("权限 %q 不可分配：%s", code, reason)
		}
		if seen[code] {
			return fmt.Errorf("重复授权 %q", code)
		}
		seen[code] = true
	}
	return nil
}

// ReviewRole 分开列出被拦截的存量授权和仍然有效、建议人工核对的授权。不推断客户授权意图。
func (d *Directory) ReviewRole(role *RoleDetail) (blocked, review []string) {
	var defaults []string
	for _, b := range builtinRoles {
		if b.code == role.Code {
			if !role.IsBuiltin {
				review = append(review, "非内置角色占用保留编码")
			}
			if role.IsBuiltin && !role.isSuper() {
				defaults = b.perms
			}
		}
	}
	for _, code := range role.Permissions {
		if reason := d.blockReason(code, role.isSuper()); reason != "" {
			blocked = append(blocked, fmt.Sprintf("%q (%s)", code, reason))
		} else if defaults != nil && !slices.Contains(defaults, code) {
			review = append(review, fmt.Sprintf("%q (超出新装默认权限)", code))
		} else if !role.isSuper() && defaults == nil && slices.Contains([]string{
			"settings:update", "settings:read_detail", "order:view_delivery", "wallet:withdraw", "ticket:write", "media:upload", "lottery:deliver",
		}, code) {
			review = append(review, fmt.Sprintf("%q (敏感业务授权)", code))
		}
	}
	slices.Sort(blocked)
	slices.Sort(review)
	return
}
