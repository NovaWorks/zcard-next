package adapter

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestZCardBundleBinding(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"supply_order_id":"42","downstream_order_no":"original","amount":100,"status":"fulfilled","fulfillment":{"status":"delivered","bundle_quantity":2,"cards":[" a\r\nb\n\nc\nd "]}}`))
	}))
	defer srv.Close()
	a := &zCardAdapter{protocol: "zcard", creds: Credentials{APIKey: "k", APISecret: "s"}, t: newTransportWithClient(srv.URL, nil, nil, srv.Client())}
	req := CreateOrderReq{Quantity: 2, ProductCode: "1", DownstreamOrderNo: "original"}
	created, e := a.CreateOrder(t.Context(), req)
	if e != nil || created.BundleQuantity != 2 || created.Status != "delivered" || len(created.Cards) != 1 || created.Cards[0] != " a\r\nb\n\nc\nd " {
		t.Fatal("invalid create receipt", e)
	}
	queried, e := a.GetOrder(t.Context(), "42")
	if e != nil || queried.BundleQuantity != 2 || queried.Status != "delivered" || len(queried.Cards) != 1 || queried.Cards[0] != created.Cards[0] {
		t.Fatal("invalid query receipt", e)
	}
	req.DownstreamOrderNo = "other"
	if _, err := a.CreateOrder(t.Context(), req); err == nil {
		t.Fatal("wrong request accepted")
	}
	if _, err := a.GetOrder(t.Context(), "43"); err == nil {
		t.Fatal("wrong order accepted")
	}
}
