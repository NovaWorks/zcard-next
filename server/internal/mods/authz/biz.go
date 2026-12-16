// Package authz 自建 RBAC（）：admin_roles + role_permissions，权限目录自动生成。
//
// 发卡系统权限模型简单，自建 RBAC 比 Casbin 更轻可控（规划 ）；
// 「域内角色」（分站主只见自己分站）由 subsite_id 租户隔离实现，不做双套权限源。
package authz

import (
	"context"
	"slices"

	"github.com/NovaWorks/zcard-next/server/internal/mods/authz/port"
)

// RoleRepo 角色仓储（模块内端口，实现于 data.go；管理方法仅供 service 层消费）。
type RoleRepo interface {
	// PermissionCodes 返回角色的全部权限点编码。
	PermissionCodes(ctx context.Context, roleID uint64) ([]string, error)
	// Role 角色名（不存在返回空串）。
	Role(ctx context.Context, roleID uint64) (name string, err error)

	// ── 管理面（RoleService 消费）──
	Roles(ctx context.Context) ([]*RoleDetail, error)
	RoleByID(ctx context.Context, id uint64) (*RoleDetail, error)
	CreateRole(ctx context.Context, name, code, desc string, perms []string) (*RoleDetail, error)
	UpdateRole(ctx context.Context, id uint64, name, desc string) (*RoleDetail, error)
	DeleteRole(ctx context.Context, id uint64) error
	SetPermissions(ctx context.Context, id uint64, perms []string) (*RoleDetail, error)
}

// RbacUsecase 使用当前角色及其授权，跨实例撤权不依赖进程缓存过期。
type RbacUsecase struct {
	repo RoleRepo
	dir  *Directory
}

func NewRbacUsecase(repo RoleRepo, dir *Directory) *RbacUsecase {
	return &RbacUsecase{repo: repo, dir: dir}
}

func (role *RoleDetail) isSuper() bool {
	return role != nil && role.IsBuiltin && role.Code == port.RoleSuperAdmin
}

// Allowed 同时校验目录、角色身份和具体授权。通配符不覆盖未知或公开操作。
func (uc *RbacUsecase) Allowed(ctx context.Context, roleID uint64, permission string) bool {
	p, ok := uc.dir.Perm(permission)
	if !ok || p.Public {
		return false
	}
	role, err := uc.repo.RoleByID(ctx, roleID)
	if err != nil || role == nil || (p.AdminOnly && !role.isSuper()) {
		return false
	}
	return slices.Contains(role.Permissions, permission) ||
		(role.isSuper() && slices.Contains(role.Permissions, port.PermissionAll))
}

// PermissionsOf 只下发有效权限，保留数据库中的原始授权供管理员复核。
func (uc *RbacUsecase) PermissionsOf(ctx context.Context, roleID uint64) ([]string, error) {
	role, err := uc.repo.RoleByID(ctx, roleID)
	if err != nil {
		return nil, err
	}
	if role == nil {
		return nil, ErrRoleNotFound
	}
	codes := make([]string, 0, len(role.Permissions))
	for _, code := range role.Permissions {
		if uc.dir.blockReason(code, role.isSuper()) == "" {
			codes = append(codes, code)
		}
	}
	return codes, nil
}

func (uc *RbacUsecase) RoleCode(ctx context.Context, roleID uint64) string {
	role, err := uc.repo.RoleByID(ctx, roleID)
	if err != nil || role == nil || (role.Code == port.RoleSuperAdmin && !role.isSuper()) {
		return ""
	}
	return role.Code
}

func (uc *RbacUsecase) RoleName(ctx context.Context, roleID uint64) string {
	name, err := uc.repo.Role(ctx, roleID)
	if err != nil {
		return ""
	}
	return name
}
