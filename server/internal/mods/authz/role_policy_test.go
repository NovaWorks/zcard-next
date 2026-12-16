package authz

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	adminv1 "github.com/NovaWorks/zcard-next/server/api/admin/v1"
	"github.com/NovaWorks/zcard-next/server/internal/data"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/adminrole"
)

func TestRolePolicyFreshMatrix(t *testing.T) {
	c, ctx := newRoleDB(t)
	if err := EnsureBuiltinRoles(ctx, c); err != nil {
		t.Fatal(err)
	}
	d := BuildDirectory()
	repo := NewRoleRepoImpl(&data.Data{Client: c})
	uc := NewRbacUsecase(repo, d)
	common := "auth:profile auth:logout auth:totp plugin:use order:read order:read_detail ticket:read"
	expected := map[string]string{
		"super_admin": "*",
		"support":     common,
		"operator":    common + " catalog:read catalog:read_detail catalog:category_read catalog:tag_read catalog:control_read catalog:review_read catalog:sku_read catalog:group_read inventory:read memberlevel:read coupon:read dashboard:read ticket:write",
	}
	for code, list := range expected {
		role := c.AdminRole.Query().Where(adminrole.Code(code)).OnlyX(ctx)
		got := rolePerms(t, ctx, c, code)
		want := strings.Fields(list)
		slices.Sort(want)
		slices.Sort(got)
		if !role.IsBuiltin || !slices.Equal(got, want) {
			t.Fatalf("%s got %v want %v", code, got, want)
		}
		actual, err := uc.PermissionsOf(ctx, role.ID)
		slices.Sort(actual)
		if err != nil || !slices.Equal(actual, want) {
			t.Fatalf("%s effective %v: %v", code, actual, err)
		}
		for _, perm := range append(d.Codes(), "unknown:permission", "*") {
			p, ok := d.Perm(perm)
			allowed := ok && !p.Public && (code == "super_admin" || slices.Contains(want, perm))
			if uc.Allowed(ctx, role.ID, perm) != allowed {
				t.Errorf("%s %s want %v", code, perm, allowed)
			}
		}
	}
}

func TestRolePolicyUpgradePreservesGrants(t *testing.T) {
	c, ctx := newRoleDB(t)
	repo := NewRoleRepoImpl(&data.Data{Client: c})
	d := BuildDirectory()
	uc := NewRbacUsecase(repo, d)
	for code, perms := range map[string][]string{
		"operator":    {"settings:update", "order:read", "order:refund", "legacy:custom", "*", "auth:install"},
		"support":     {},
		"super_admin": {"order:read", "supplier:write"},
		"custom":      {"catalog:read", "settings:update", "system:update"},
	} {
		role := c.AdminRole.Create().SetCode(code).SetIsBuiltin(code != "custom").SetName("my " + code).SetDescription("custom").SaveX(ctx)
		for _, p := range perms {
			c.RolePermission.Create().SetRoleID(role.ID).SetPermissionCode(p).SaveX(ctx)
		}
	}
	snapshot := func() []*RoleDetail {
		roles, err := repo.Roles(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range roles {
			slices.Sort(r.Permissions)
		}
		return roles
	}
	before := snapshot()
	ids := c.RolePermission.Query().IDsX(ctx)
	for i := 0; i < 2; i++ {
		if err := EnsureBuiltinRoles(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	if !reflect.DeepEqual(before, snapshot()) || !slices.Equal(ids, c.RolePermission.Query().IDsX(ctx)) {
		t.Fatal("existing role or permission changed")
	}
	for _, r := range before {
		effective, err := uc.PermissionsOf(ctx, r.ID)
		if err != nil {
			t.Fatal(err)
		}
		slices.Sort(effective)
		expected := map[string][]string{"operator": {"order:read", "settings:update"}, "support": {}, "super_admin": {"order:read", "supplier:write"}, "custom": {"catalog:read", "settings:update"}}
		if !slices.Equal(effective, expected[r.Code]) {
			t.Errorf("%s effective %v", r.Code, effective)
		}
		for _, p := range d.Codes() {
			if uc.Allowed(ctx, r.ID, p) != slices.Contains(expected[r.Code], p) {
				t.Errorf("%s: inconsistent %s", r.Code, p)
			}
		}
	}
}

func TestRolePolicyGrantAndRevoke(t *testing.T) {
	c, ctx := newRoleDB(t)
	repo := NewRoleRepoImpl(&data.Data{Client: c})
	d := BuildDirectory()
	svc := NewRoleService(repo, d)
	uc := NewRbacUsecase(repo, d)
	role, err := svc.CreateRole(ctx, &adminv1.CreateRoleRequest{Name: "My role", Code: "test", Permissions: []string{"order:read"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, code := range []string{"super_admin", " Operator ", "SUPPORT"} {
		if _, err := svc.CreateRole(ctx, &adminv1.CreateRoleRequest{Name: "bad", Code: code}); err == nil {
			t.Fatal(code)
		}
	}
	for _, code := range append(d.AdminOnlyCodes(), "*", "auth:install", "invalid:permission") {
		perms := []string{"ticket:read", code}
		if _, err := svc.CreateRole(ctx, &adminv1.CreateRoleRequest{Name: "bad", Code: "bad", Permissions: perms}); err == nil {
			t.Fatal(code)
		}
		if _, err := svc.UpdateRolePermissions(ctx, &adminv1.UpdateRolePermissionsRequest{Id: role.Id, Permissions: perms}); err == nil {
			t.Fatal(code)
		}
	}
	if c.AdminRole.Query().CountX(ctx) != 1 || !uc.Allowed(ctx, role.Id, "order:read") {
		t.Fatal("rejected write had side effects")
	}
	if _, err := svc.UpdateRolePermissions(ctx, &adminv1.UpdateRolePermissionsRequest{Id: role.Id, Permissions: []string{"ticket:read"}}); err != nil {
		t.Fatal(err)
	}
	if uc.Allowed(ctx, role.Id, "order:read") || !uc.Allowed(ctx, role.Id, "ticket:read") {
		t.Fatal("stale permissions")
	}
	fake := c.AdminRole.Create().SetCode("super_admin").SetName("super_admin").SetIsBuiltin(false).SaveX(ctx)
	for _, code := range []string{"*", "authz:role_grant"} {
		c.RolePermission.Create().SetRoleID(fake.ID).SetPermissionCode(code).SaveX(ctx)
	}
	if uc.RoleCode(ctx, fake.ID) != "" || uc.Allowed(ctx, fake.ID, "authz:role_grant") || uc.Allowed(ctx, fake.ID, "ticket:read") {
		t.Fatal("non-builtin role accepted")
	}
}

func TestRolePolicyRejectMixedFlags(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("inconsistent AdminOnly accepted")
		}
	}()
	buildDirectory([]Perm{{Code: "test:read"}, {Code: "test:read", AdminOnly: true}})
}
