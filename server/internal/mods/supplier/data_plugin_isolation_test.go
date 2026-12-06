package supplier

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/url"
	"strings"
	"testing"

	"github.com/NovaWorks/zcard-next/server/internal/platform/db"
)

// isolatedPluginDSN 在共享的多方言测试库所在实例上为当前用例建独立库（MySQL）或 schema（PostgreSQL），
// 结束时删除；做法与 testint 集成线一致，避免与同包其他多方言用例的固定种子值撞唯一键。
func isolatedPluginDSN(t *testing.T, driver, base string) string {
	t.Helper()
	var suffix [6]byte
	rand.Read(suffix[:])
	name := "t4iso_" + hex.EncodeToString(suffix[:])
	dialect := db.Dialect(driver)
	admin, err := dialect.Open(base)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	switch driver {
	case "mysql":
		if _, err = admin.ExecContext(ctx, "CREATE DATABASE "+name+" CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci"); err != nil {
			admin.Close()
			t.Fatal(err)
		}
		t.Cleanup(func() { _, _ = admin.ExecContext(context.Background(), "DROP DATABASE IF EXISTS "+name); admin.Close() })
		query := ""
		dsn := base
		if i := strings.Index(dsn, "?"); i >= 0 {
			dsn, query = dsn[:i], dsn[i:]
		}
		return dsn[:strings.LastIndex(dsn, "/")+1] + name + query
	default:
		u, err := url.Parse(base)
		if err != nil {
			admin.Close()
			t.Fatal(err)
		}
		if _, err = admin.ExecContext(ctx, "CREATE SCHEMA "+name); err != nil {
			admin.Close()
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_, _ = admin.ExecContext(context.Background(), "DROP SCHEMA IF EXISTS "+name+" CASCADE")
			admin.Close()
		})
		q := u.Query()
		q.Set("search_path", name)
		u.RawQuery = q.Encode()
		return u.String()
	}
}
