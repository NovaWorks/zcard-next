package supply

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"

	adminv1 "github.com/NovaWorks/zcard-next/server/api/admin/v1"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent"
	"github.com/NovaWorks/zcard-next/server/internal/platform/mcysign"
)

// Run separately with ZCARD_HTTPX_ALLOW_PRIVATE=1; all credentials and balances
// belong to this loopback fixture. No real supplier is contacted or purchased.
func TestPublicMCYConnectionHTTP(t *testing.T) {
	if os.Getenv("ZCARD_HTTPX_ALLOW_PRIVATE") != "1" {
		t.Skip("requires the isolated loopback HTTP process")
	}
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != http.MethodPost || r.URL.Path != "/plugin/open-api/connect" || r.Header.Get("Api-Id") != "fixture-id" || r.Header.Get("Api-Signature") != mcysign.Sign(nil, "fixture-secret") {
			t.Error("MCY connection lost its endpoint or signed headers")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":200,"data":{"username":"MCY fixture","balance":"123.45"}}`))
	}))
	defer srv.Close()
	for _, mode := range []string{"existing", "new"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			repo, _ := newTestRepo(t)
			sync := NewSyncService(repo, nil, nil, nil, nil, nil, nil)
			svc := NewAdminSupplyService(repo, sync)
			const credentials = `{"app_id":"fixture-id","app_key":"fixture-secret"}`
			var id uint64
			if mode == "existing" {
				sealed, err := repo.SealCredentials("mcy_shop", srv.URL, credentials)
				if err != nil {
					t.Fatal(err)
				}
				conn, err := repo.CreateConnection(ctx, &ent.SupplyConnection{
					Name: "saved MCY", Driver: "mcy_shop", BaseURL: srv.URL, Credentials: sealed,
					Status: "active", ExchangeRate: 1, PriceRoundingMode: "none", StockMode: "real",
				})
				if err != nil {
					t.Fatal(err)
				}
				id = conn.ID
			} else {
				conn, err := svc.CreateConnection(ctx, &adminv1.CreateConnectionRequest{
					Name: "new MCY", Driver: "mcy_shop", BaseUrl: srv.URL, Credentials: credentials,
				})
				if err != nil {
					t.Fatal(err)
				}
				id = conn.Id
			}
			reply, err := svc.PingConnection(ctx, &adminv1.PingConnectionRequest{Id: id})
			if err != nil || !reply.GetOk() || reply.GetSiteName() != "MCY fixture" || reply.GetBalance() != 12345 {
				t.Fatalf("saved MCY credentials did not reach their upstream: %v %v", reply, err)
			}
			stored, err := repo.GetConnection(ctx, id)
			if err != nil || !stored.LastPingOk || stored.BalanceCache != 12345 || stored.LastError != "" {
				t.Fatalf("MCY connection health not updated: %v", err)
			}
		})
	}
	if calls.Load() != 2 {
		t.Fatalf("expected exactly one connect request per connection, got %d", calls.Load())
	}
}
