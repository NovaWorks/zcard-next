package adapter

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

// ACG does not replay a successful order for request_no. Repeating a trade
// after a lost response only hides the original failure behind a duplicate.
func TestAcgTradeDoesNotRetryUncertainResponse(t *testing.T) {
	for _, mode := range []string{"502", "429", "html", "disconnect"} {
		t.Run(mode, func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/shared/commodity/trade" {
					t.Errorf("unexpected path %s", r.URL.Path)
				}
				if calls.Add(1) > 1 {
					_, _ = w.Write([]byte(`{"code":0,"msg":"The request ID already exists"}`))
					return
				}
				switch mode {
				case "502":
					w.WriteHeader(http.StatusBadGateway)
				case "429":
					w.WriteHeader(http.StatusTooManyRequests)
				case "html":
					_, _ = w.Write([]byte("<html>Gateway unavailable</html>"))
				case "disconnect":
					conn, _, err := w.(http.Hijacker).Hijack()
					if err != nil {
						t.Error(err)
						return
					}
					_ = conn.Close()
				}
			}))
			defer srv.Close()
			a := &acgFakaAdapter{creds: Credentials{AppID: "1", AppKey: "K"}, t: newTransportWithClient(srv.URL, []int{0}, nil, srv.Client())}
			_, err := a.CreateOrder(context.Background(), CreateOrderReq{ProductCode: "P", Quantity: 1, DownstreamOrderNo: "ABCDEFGHIJKLMNOPQRS"})
			if err == nil {
				t.Fatal("uncertain response accepted")
			}
			if calls.Load() != 1 || err == ErrDuplicateSubmit {
				t.Fatalf("trade repeated and obscured first response: calls=%d err=%v", calls.Load(), err)
			}
		})
	}
}

func TestAcgOrderQueryStillRetries(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/shared/commodity/query" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		_, _ = w.Write([]byte(`{"code":200,"data":{"status":1,"secret":"CARD"}}`))
	}))
	defer srv.Close()
	a := &acgFakaAdapter{creds: Credentials{AppID: "1", AppKey: "K"}, t: newTransportWithClient(srv.URL, []int{0}, nil, srv.Client())}
	res, err := a.GetOrder(context.Background(), "UP-1")
	if err != nil || calls.Load() != 2 || res.Status != "delivered" {
		t.Fatalf("read-only query retry broken: calls=%d result=%+v err=%v", calls.Load(), res, err)
	}
}

func TestACGMultilineAndDeliveryStatus(t *testing.T) {
	for _, tc := range []struct {
		name, status, secret string
		delivered, confirmed bool
	}{
		{"multiline", `,"delivery_status":1`, "  demo-A\r\ndemo-B  \n\n说明\r", true, true},
		{"legacy", "", "first\rsecond\n", true, false},
		{"string flag", `,"delivery_status":"1"`, "one", true, true},
		{"held", `,"delivery_status":0`, "自定义等待\n请稍后", false, false},
		{"unknown", `,"delivery_status":null`, "waiting", false, false},
		{"blank", `,"delivery_status":1`, " \r\n", false, false},
		{"review", "", "订单正在人工审核中，通过后会立即发货，请耐心等待。", false, false},
		{"hold", "", "上游发货遇到问题，商家正在处理，请稍后刷新查看或联系客服", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, _ := json.Marshal(tc.secret)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				paid := "1"
				if r.FormValue("tradeNo") == "UNPAID" {
					paid = "0"
				}
				fmt.Fprintf(w, `{"code":200,"data":{"status":%s,"request_no":"original","tradeNo":"T","amount":1,"secret":%s%s}}`, paid, raw, tc.status)
			}))
			defer srv.Close()
			a := &acgFakaAdapter{creds: Credentials{AppID: "1", AppKey: "K"}, t: newTransportWithClient(srv.URL, []int{0}, nil, srv.Client())}
			tr, err := a.CreateOrder(t.Context(), CreateOrderReq{ProductCode: "P", Quantity: 1, DownstreamOrderNo: "original"})
			if err != nil {
				t.Fatal(err)
			}
			q, err := a.GetOrder(t.Context(), "T")
			if err != nil {
				t.Fatal(err)
			}
			if tc.delivered {
				if tr.Status != "delivered" || q.Status != "delivered" || len(tr.Cards) != 1 || tr.Cards[0] != tc.secret || q.ACG == nil || tr.ACG == nil || q.ACG.Secret != tc.secret || q.ACG.RequestNo != "original" || q.ACG.Confirmed != tc.confirmed || tr.ACG.Confirmed != tc.confirmed {
					t.Fatal("receipt or formatting lost")
				}
			} else if tr.Status != "pending" || q.Status != "pending" || len(tr.Cards)+len(q.Cards) != 0 || tr.ACG != nil || q.ACG != nil {
				t.Fatal("pending content released")
			}
			if tc.name == "multiline" {
				if _, err := a.CreateOrder(t.Context(), CreateOrderReq{ProductCode: "P", Quantity: 1, DownstreamOrderNo: "other"}); !errors.Is(err, ErrPurchaseUncertain) {
					t.Fatal("wrong request accepted", err)
				}
				if _, err := a.GetOrder(t.Context(), "OTHER"); err == nil {
					t.Fatal("wrong trade accepted")
				}
			}
			unpaid, err := a.GetOrder(t.Context(), "UNPAID")
			if err != nil || unpaid.Status != "pending" || unpaid.ACG != nil || len(unpaid.Cards) > 0 {
				t.Fatal("unpaid content released")
			}
		})
	}
}
