package admincmd

import (
	"bytes"
	"context"
	"fmt"
	"github.com/NovaWorks/zcard-next/server/internal/conf"
	"github.com/NovaWorks/zcard-next/server/internal/data"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRolePolicyAuditReadOnly(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(t.TempDir(), "recovery.db")
	cfg := fmt.Sprintf("data:\n  database:\n    driver: sqlite\n    source: %s\n", dbPath)
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(cfg), 0600); err != nil {
		t.Fatal(err)
	}
	d, close, err := data.NewData(&conf.Data{Database: &conf.Data_Database{Driver: "sqlite", Source: dbPath}})
	if err != nil {
		t.Fatal(err)
	}
	defer close()
	ctx := context.Background()
	if err = d.Client.Schema.Create(ctx); err != nil {
		t.Fatal(err)
	}

	role := d.Client.AdminRole.Create().SetCode("support").SetName("Private staff name").SetIsBuiltin(true).SaveX(ctx)
	for _, code := range []string{"order:read", "settings:update", "authz:role_grant", "*", "legacy:unknown"} {
		d.Client.RolePermission.Create().SetRoleID(role.ID).SetPermissionCode(code).SaveX(ctx)
	}
	before := d.Client.RolePermission.Query().IDsX(ctx)
	var buf bytes.Buffer
	if err := runRoleAudit([]string{"--conf", dir}, &buf); err != nil {
		t.Fatal(err)
	}
	for _, needle := range []string{"support", "已拦截 3 项", "建议复核 1 项", "settings:update", "authz:role_grant", "legacy:unknown"} {
		if !strings.Contains(buf.String(), needle) {
			t.Fatalf("missing %q: %s", needle, buf.String())
		}
	}
	if strings.Contains(buf.String(), "Private staff name") || strings.Contains(buf.String(), "order:read") {
		t.Fatal(buf.String())
	}
	if d.Client.AdminRole.Query().CountX(ctx) != 1 || fmt.Sprint(before) != fmt.Sprint(d.Client.RolePermission.Query().IDsX(ctx)) {
		t.Fatal("audit modified database")
	}
	if err := Run([]string{"audit-roles", "--conf", dir}); err != nil {
		t.Fatal(err)
	}
	if err := Run([]string{"audit-roles", "--conf", dir, "--yes"}); err == nil {
		t.Fatal("unexpected option accepted")
	}
}
