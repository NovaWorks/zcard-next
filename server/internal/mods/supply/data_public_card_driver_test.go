package supply

import (
	"context"
	"strings"
	"testing"

	adminv1 "github.com/NovaWorks/zcard-next/server/api/admin/v1"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent"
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
