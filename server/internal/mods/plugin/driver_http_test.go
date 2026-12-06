package plugin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/NovaWorks/zcard-next/server/internal/data"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/procurementorder"
	"github.com/NovaWorks/zcard-next/server/internal/platform/authn"
	"github.com/NovaWorks/zcard-next/server/internal/platform/tenancy"
	"github.com/go-kratos/kratos/v3/middleware"
	khttp "github.com/go-kratos/kratos/v3/transport/http"
)

func TestDriverRoutes(t *testing.T) {
	eachDriverDatabase(t, func(t *testing.T, d *data.Data, ctx context.Context, _ string) {
		p, key := testDriverPackages(t)
		m := newDriverManager(d, p)
		id := uniqueDriverID("dj")
		f := signedDriverPackage(t, key, id, "0.1.0", okDriverScript)
		installDriver(t, ctx, m, f)
		if err := lifecycle(t, ctx, m, f, "disable", 2); err != nil {
			t.Fatal(err)
		}
		conn := d.Client.SupplyConnection.Create().SetName("上游 A").SetDriver("plugin:" + id).SetBaseURL("https://upstream.example").SetCredentials([]byte("{}")).SaveX(ctx)
		var orders []uint64
		for i := 0; i < 2; i++ {
			po := d.Client.ProcurementOrder.Create().SetOrderItemID(uint64(time.Now().UnixNano()) + uint64(i)).SetConnectionID(conn.ID).SetDedupeKey("dedupe-" + id + strconv.Itoa(i)).SetStatus(procurementorder.StatusPolling).SaveX(ctx)
			orders = append(orders, po.ID)
		}

		get := func(az testAuthorizer, roleID uint64, path string) *httptest.ResponseRecorder {
			claims := &authn.Claims{Subject: roleID, RoleID: roleID, Realm: authn.RealmAdmin}
			srv := khttp.NewServer(khttp.Middleware(func(next middleware.Handler) middleware.Handler {
				return func(_ context.Context, in any) (any, error) {
					return next(tenancy.WithContext(authn.WithClaims(context.Background(), claims), tenancy.Main()), in)
				}
			}))
			NewAdminPluginService(m, az).RegisterDrivers(srv)
			w := httptest.NewRecorder()
			srv.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
			return w
		}
		reader := testAuthorizer{"supply:read": true}
		manager := testAuthorizer{"plugin:manage": true}

		w := get(reader, 2, "/api/v1/admin/plugins/drivers")
		if w.Code != 200 {
			t.Fatalf("drivers = %d %s", w.Code, w.Body)
		}
		var list struct {
			Drivers []struct {
				PluginID string `json:"plugin_id"`
				State    string `json:"state"`
				Reason   string `json:"reason"`
				Spec     struct {
					Credentials []struct {
						Secret bool `json:"secret"`
					} `json:"credentials"`
				} `json:"spec"`
			} `json:"drivers"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil {
			t.Fatal(err)
		}
		found := false
		for _, v := range list.Drivers {
			if v.PluginID != id {
				continue
			}
			found = true
			if v.State != "restricted" || v.Reason != "plugin_disabled" || len(v.Spec.Credentials) != 2 || !v.Spec.Credentials[1].Secret {
				t.Fatalf("driver view: %+v", v)
			}
		}
		if !found {
			t.Fatalf("driver %s missing: %s", id, w.Body)
		}
		if w = get(manager, 2, "/api/v1/admin/plugins/drivers"); w.Code != 403 {
			t.Fatalf("no supply:read = %d", w.Code)
		}

		var impact struct {
			Connections []struct {
				ID   string `json:"id"`
				Name string `json:"name"`
			} `json:"connections"`
			Total     int      `json:"open_orders_total"`
			IDs       []string `json:"open_order_ids"`
			Truncated bool     `json:"truncated"`
		}
		w = get(manager, 1, "/api/v1/admin/plugins/"+id+"/driver-impact")
		if w.Code != 200 {
			t.Fatalf("impact = %d %s", w.Code, w.Body)
		}
		if err := json.Unmarshal(w.Body.Bytes(), &impact); err != nil {
			t.Fatal(err)
		}
		if len(impact.Connections) != 1 || impact.Connections[0].ID != strconv.FormatUint(conn.ID, 10) || impact.Connections[0].Name != "上游 A" ||
			impact.Total != 2 || len(impact.IDs) != 2 || impact.IDs[0] != strconv.FormatUint(orders[0], 10) || impact.IDs[1] != strconv.FormatUint(orders[1], 10) || impact.Truncated {
			t.Fatalf("impact: %s", w.Body)
		}
		if w = get(manager, 2, "/api/v1/admin/plugins/"+id+"/driver-impact"); w.Code != 403 {
			t.Fatalf("non-instance admin = %d", w.Code)
		}

		w = get(manager, 1, "/api/v1/admin/plugins/never-installed/driver-impact")
		if w.Code != 200 {
			t.Fatalf("absent = %d %s", w.Code, w.Body)
		}
		impact.Connections, impact.IDs = nil, nil
		if err := json.Unmarshal(w.Body.Bytes(), &impact); err != nil || impact.Connections == nil || len(impact.Connections) != 0 || impact.Total != 0 || impact.IDs == nil || len(impact.IDs) != 0 {
			t.Fatalf("absent impact: %s %v", w.Body, err)
		}
	})
}
