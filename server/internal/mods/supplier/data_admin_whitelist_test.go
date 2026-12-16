package supplier

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	adminv1 "github.com/NovaWorks/zcard-next/server/api/admin/v1"
	khttp "github.com/go-kratos/kratos/v3/transport/http"
)

func TestAdminPolicySupplierWhitelist(t *testing.T) {
	repo, _ := newSupplierTestData(t)
	id := seedAccount(t, repo)
	srv := khttp.NewServer()
	adminv1.RegisterAdminSupplierServiceHTTPServer(srv, NewAdminSupplierService(repo, nil))
	url := fmt.Sprintf("/api/v1/admin/supplier/accounts/%d/ip-whitelist", id)
	put := func(body string, want int, expected ...string) {
		t.Helper()
		r := httptest.NewRequest(http.MethodPut, url, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("status %d, want %d", w.Code, want)
		}
		account, err := repo.GetAccount(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(account.IPWhitelist, expected) {
			t.Fatalf("unexpected whitelist: %v", account.IPWhitelist)
		}
	}
	put(`{"ips":[" 192.0.2.1 ","192.0.2.1","203.0.113.0/24"]}`, 200, "192.0.2.1", "203.0.113.0/24")
	put(`{"ips":["invalid"]}`, 400, "192.0.2.1", "203.0.113.0/24")
	put(`{"ips":[]}`, 200)
}
