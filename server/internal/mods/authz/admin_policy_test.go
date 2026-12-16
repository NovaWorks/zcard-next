package authz

import "testing"

func TestAdminPolicyDeclarations(t *testing.T) {
	login := Perm{Code: "auth:login", Op: "zcard.api.admin.v1.AdminAuthService/Login", Method: "POST", Path: "/api/v1/admin/auth/login", Public: true}
	changedPath, changedMethod, changedOp, alias := login, login, login, login
	changedPath.Path = "/api/v1/admin/test"
	changedMethod.Method = "GET"
	changedOp.Op = "zcard.api.admin.v1.AdminAuthService/Other"
	alias.Op = changedOp.Op
	alias.Public = false
	alias.Path = changedPath.Path
	for name, ps := range map[string][]Perm{
		"new public path":      {changedPath},
		"new public method":    {changedMethod},
		"new public operation": {changedOp},
		"public code reused":   {login, alias},
		"duplicate route":      {login, login},
		"missing operation":    {{Code: "test:read", Method: "GET", Path: "/api/v1/admin/test"}},
	} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Fatal("invalid permission declaration accepted")
				}
			}()
			buildDirectory(ps)
		})
	}
}

func TestAdminPolicySupplierPermission(t *testing.T) {
	d := BuildDirectory()
	code, public, ok := d.PermissionForRoute("PUT", "/api/v1/admin/supplier/accounts/{id}/ip-whitelist", "/zcard.api.admin.v1.AdminSupplierService/SetSupplierIPWhitelist")
	p, exists := d.Perm(code)
	if !ok || public || !exists || !p.AdminOnly || code != "supplier:write" {
		t.Fatalf("unexpected permission %q", code)
	}
}
