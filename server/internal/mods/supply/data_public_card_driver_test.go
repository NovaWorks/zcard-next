package supply

import (
	"context"
	"strings"
	"testing"

	adminv1 "github.com/NovaWorks/zcard-next/server/api/admin/v1"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent"
	"github.com/NovaWorks/zcard-next/server/internal/mods/supply/adapter"
	pc "github.com/NovaWorks/zcard-next/server/internal/platform/plugincontract"
	kerrors "github.com/go-kratos/kratos/v3/errors"
)

func TestPublicOrdinaryCardConnectionsRemainAvailable(t *testing.T) {
	for _, driver := range []string{"zcard", "dujiao_next", "acg_faka", "mcy_shop"} {
		t.Run(driver, func(t *testing.T) {
			ctx := context.Background()
			repo, _ := newTestRepo(t)
			svc := NewAdminSupplyService(repo, nil)
			const credentials = `{"app_id":"fixture-id","app_key":"fixture-secret","api_key":"fixture-id","api_secret":"fixture-secret"}`
			reply, err := svc.CreateConnection(ctx, &adminv1.CreateConnectionRequest{
				Name: "ordinary cards", Driver: driver, BaseUrl: "https://8.8.8.8", Credentials: credentials,
			})
			if err != nil {
				t.Fatalf("ordinary card driver %s was rejected: %v", driver, err)
			}
			conn, err := repo.GetConnection(ctx, reply.Id)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(conn.Credentials), "fixture-secret") {
				t.Fatal("card connection stored plaintext credentials")
			}
			if got, err := repo.OpenCredentials(conn); err != nil || got != credentials {
				t.Fatalf("card credentials cannot be opened: %v", err)
			}
			// Address edits rebind the existing ciphertext without asking for a
			// replacement secret. This also exercises the shared credential gate.
			if _, err := svc.UpdateConnection(ctx, &adminv1.UpdateConnectionRequest{Id: conn.ID, BaseUrl: "https://8.8.8.8/cards"}); err != nil {
				t.Fatal(err)
			}
			conn, err = repo.GetConnection(ctx, conn.ID)
			if err != nil {
				t.Fatal(err)
			}
			if got, err := repo.OpenCredentials(conn); err != nil || got != credentials {
				t.Fatalf("URL edit lost card credentials: %v", err)
			}
		})
	}
}

func TestPublicMCYLegacyConnectionCredentialsRemainAvailable(t *testing.T) {
	ctx := context.Background()
	repo, _ := newTestRepo(t)
	const credentials = `{"app_id":"legacy-id","app_key":"legacy-fixture-secret"}`
	sealed, err := repo.SealCredentials("mcy_shop", "https://8.8.8.8", credentials)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := repo.CreateConnection(ctx, &ent.SupplyConnection{
		Name: "existing MCY", Driver: "mcy_shop", BaseURL: "https://8.8.8.8", Credentials: sealed,
		Status: "active", ExchangeRate: 1, PriceRoundingMode: "none", StockMode: "real",
	})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := repo.OpenCredentials(conn); err != nil || got != credentials {
		t.Fatalf("saved MCY connection was blocked before reaching its upstream: %v", err)
	}
}

func TestPublicServiceDriversStayUnavailable(t *testing.T) {
	for _, driver := range []string{"csn19", "gainsfollower", "smscode", "grizzly", "unknown"} {
		t.Run(driver, func(t *testing.T) {
			ctx := context.Background()
			repo, d := newTestRepo(t)
			svc := NewAdminSupplyService(repo, nil)
			_, err := svc.CreateConnection(ctx, &adminv1.CreateConnectionRequest{
				Name: "service", Driver: driver, BaseUrl: "https://8.8.8.8", Credentials: `{}`,
			})
			if kerrors.Reason(err) != "supply.DRIVER_UNAVAILABLE" || d.Client.SupplyConnection.Query().CountX(ctx) != 0 {
				t.Fatal("restricted service connection was accepted", err)
			}
			// A pre-existing row cannot bypass the same service boundary.
			sealed, err := repo.SealCredentials(driver, "https://8.8.8.8", `{}`)
			if err != nil {
				t.Fatal(err)
			}
			_, err = repo.OpenCredentials(&ent.SupplyConnection{Driver: driver, BaseURL: "https://8.8.8.8", Credentials: sealed})
			if kerrors.Reason(err) != "supply.DRIVER_UNAVAILABLE" {
				t.Fatal("legacy service credentials were exposed", err)
			}
		})
	}
}

// TestPublicPluginDriverConnectionAvailable 已安装插件提供的渠道驱动（plugin:<id>）能建渠道、能解开凭据；
// 宿主未登记或 ID 为空时按驱动无效拒绝，私有驱动名仍由 TestPublicServiceDriversStayUnavailable 覆盖。
func TestPublicPluginDriverConnectionAvailable(t *testing.T) {
	ctx := context.Background()
	const driver, base = "plugin:dujiao-driver", "https://8.8.8.8"
	const credentials = `{"api_key":"fixture-id","api_secret":"fixture-secret"}`

	t.Run("宿主未登记", func(t *testing.T) {
		adapter.RegisterPluginHost(nil)
		repo, d := newTestRepo(t)
		svc := NewAdminSupplyService(repo, nil)
		_, err := svc.CreateConnection(ctx, &adminv1.CreateConnectionRequest{
			Name: "plugin", Driver: driver, BaseUrl: base, Credentials: credentials,
		})
		if err == nil || !strings.Contains(err.Error(), "supply.DRIVER_INVALID") || d.Client.SupplyConnection.Query().CountX(ctx) != 0 {
			t.Fatal("宿主未登记时不应建出插件渠道", err)
		}
	})

	host := &pluginHostStub{replies: map[string]pc.Reply{}, errs: map[string]error{}}
	adapter.RegisterPluginHost(host)
	t.Cleanup(func() { adapter.RegisterPluginHost(nil) })

	t.Run("空插件ID", func(t *testing.T) {
		repo, d := newTestRepo(t)
		svc := NewAdminSupplyService(repo, nil)
		_, err := svc.CreateConnection(ctx, &adminv1.CreateConnectionRequest{
			Name: "plugin", Driver: "plugin:", BaseUrl: base, Credentials: credentials,
		})
		if err == nil || !strings.Contains(err.Error(), "supply.DRIVER_INVALID") || d.Client.SupplyConnection.Query().CountX(ctx) != 0 {
			t.Fatal("空插件 ID 不应建出渠道", err)
		}
	})

	t.Run("建渠道并解开凭据", func(t *testing.T) {
		repo, _ := newTestRepo(t)
		svc := NewAdminSupplyService(repo, nil)
		reply, err := svc.CreateConnection(ctx, &adminv1.CreateConnectionRequest{
			Name: "plugin", Driver: driver, BaseUrl: base, Credentials: credentials,
		})
		if err != nil {
			t.Fatalf("插件驱动被拒: %v", err)
		}
		conn, err := repo.GetConnection(ctx, reply.Id)
		if err != nil {
			t.Fatal(err)
		}
		if conn.Driver != driver || strings.Contains(string(conn.Credentials), "fixture-secret") {
			t.Fatalf("插件渠道落库不对: driver=%q", conn.Driver)
		}
		if got, err := repo.OpenCredentials(conn); err != nil || got != credentials {
			t.Fatalf("插件渠道凭据解不开: %v", err)
		}
		// 更新凭据同样按驱动声明校验：缺必填项拒绝，原凭据不变。
		if _, err := svc.UpdateConnection(ctx, &adminv1.UpdateConnectionRequest{Id: conn.ID, Credentials: `{"api_key":"only"}`}); err == nil || !strings.Contains(err.Error(), "supply.CREDENTIALS_INVALID") {
			t.Fatal("缺必填项的插件凭据被接受", err)
		}
		conn, err = repo.GetConnection(ctx, conn.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := repo.OpenCredentials(conn); err != nil || got != credentials {
			t.Fatalf("被拒的更新改动了凭据: %v", err)
		}
	})

	t.Run("驱动标识超长", func(t *testing.T) {
		repo, d := newTestRepo(t)
		svc := NewAdminSupplyService(repo, nil)
		_, err := svc.CreateConnection(ctx, &adminv1.CreateConnectionRequest{
			Name: "plugin", Driver: "plugin:" + strings.Repeat("a", maxDriverLen), BaseUrl: base, Credentials: credentials,
		})
		if err == nil || !strings.Contains(err.Error(), "supply.DRIVER_INVALID") || d.Client.SupplyConnection.Query().CountX(ctx) != 0 {
			t.Fatal("超长驱动标识被接受", err)
		}
	})
}
