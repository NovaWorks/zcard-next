package procurement

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	adminv1 "github.com/NovaWorks/zcard-next/server/api/admin/v1"
	storefrontv1 "github.com/NovaWorks/zcard-next/server/api/storefront/v1"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/refundorder"
	"github.com/NovaWorks/zcard-next/server/internal/mods/fulfillment"
	supplyport "github.com/NovaWorks/zcard-next/server/internal/mods/supply/port"
	"github.com/NovaWorks/zcard-next/server/internal/platform/orderaccess"
)

const acgRaw = "  A-account\r\nA-password  \n\nB-account\rB-password\n"

func TestACGDeliveryThroughBuyerFetch(t *testing.T) {
	for _, mode := range []string{"single", "single_poll", "standard", "whole", "whole_poll", "short", "unconfirmed", "mismatch", "failed_write"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			s, d, payload, iid := submitFixture(t)
			qty := int32(2)
			if strings.HasPrefix(mode, "single") {
				qty = 1
			}
			whole := mode != "standard" && mode != "mismatch" && qty > 1
			d.Client.SupplyConnection.Create().SetID(1).SetName("acg").SetDriver("acg_faka").SetBaseURL("https://acg.example").SetCredentials([]byte("test")).SaveX(ctx)
			d.Client.OrderItem.UpdateOneID(iid).SetQuantity(qty).SetUpstreamSourceSnapshot(map[string]any{"connection_id": "1", "product_code": "P1", "sku_id": "", "driver": "acg_faka", "acg_whole_delivery": whole}).ExecX(ctx)
			token, _ := orderaccess.NewToken()
			d.Client.Order.UpdateOneID(payload.OrderID).SetOrderAccessTokenHash(orderaccess.TokenHash(0, payload.OrderNo, token)).ExecX(ctx)
			lines := strings.Fields(acgRaw)
			receipt := &supplyport.ACGReceipt{Secret: acgRaw, Confirmed: mode != "unconfirmed"}
			if mode == "short" {
				lines = lines[:1]
				receipt.Secret = lines[0]
			}
			if mode == "standard" {
				lines = lines[:2]
				receipt.Secret = strings.Join(lines, "\n")
			}
			g := &submitGateway{}
			s.gw = g
			queries := 0
			g.submit = func(ctx context.Context, req supplyport.PurchaseRequest) (*supplyport.PurchaseResult, error) {
				if req.Quantity != int(qty) || req.DownstreamOrderNo == "" {
					t.Fatal("bad request")
				}
				if strings.HasSuffix(mode, "_poll") {
					return &supplyport.PurchaseResult{Status: "pending", UpstreamOrderID: "T"}, nil
				}
				return &supplyport.PurchaseResult{Status: "delivered", UpstreamOrderID: "T", ACG: receipt, Cards: lines}, nil
			}
			g.query = func(ctx context.Context, id uint64, no string) (*supplyport.PurchaseOrderInfo, error) {
				queries++
				if id != 1 || no != "T" {
					t.Fatal("wrong trade")
				}
				return &supplyport.PurchaseOrderInfo{Status: "delivered", ACG: receipt, Cards: lines}, nil
			}
			fail := mode == "failed_write"
			d.Client.OrderDelivery.Use(func(next ent.Mutator) ent.Mutator {
				return ent.MutateFunc(func(ctx context.Context, m ent.Mutation) (ent.Value, error) {
					if fail {
						return nil, errors.New("delivery unavailable")
					}
					return next.Mutate(ctx, m)
				})
			})
			err := s.processItem(ctx, payload, iid, 10, 0, qty)
			if (err != nil) != fail {
				t.Fatalf("unexpected submit result %v", err)
			}
			fail = false
			po := d.Client.ProcurementOrder.Query().OnlyX(ctx)
			if err := s.PollOne(ctx, po.ID); err != nil {
				t.Fatal(err)
			}
			if err := s.processItem(ctx, payload, iid, 10, 0, qty); err != nil {
				t.Fatal(err)
			}
			if err := s.PollOne(ctx, po.ID); err != nil {
				t.Fatal(err)
			}
			if g.submitCalls != 1 || (queries == 1) != strings.HasSuffix(mode, "_poll") || queries > 1 || d.Client.RefundOrder.Query().CountX(ctx) != 0 {
				t.Fatal("unexpected purchase/query/refund")
			}
			po = d.Client.ProcurementOrder.GetX(ctx, po.ID)
			if mode == "short" || mode == "mismatch" || mode == "unconfirmed" {
				if po.Status != "manual" || d.Client.OrderDelivery.Query().CountX(ctx) != 0 {
					t.Fatal("unverified content auto-delivered")
				}
				saved, err := s.repo.ReceivedContent(ctx, po.ID)
				if err != nil || len(saved) != 1 {
					t.Fatal("review receipt missing")
				}
				v, err := s.cipher.Open(saved[0], 10, 0)
				if err != nil || v != receipt.Secret {
					t.Fatal("review text lost")
				}
				return
			}
			want := 1
			if mode == "standard" {
				want = 2
			}
			n, err := s.repo.deliveredCount(ctx, iid, qty)
			if err != nil || n != int(qty) || po.Status != "fulfilled" || d.Client.OrderDelivery.Query().CountX(ctx) != want || d.Client.Card.Query().CountX(ctx) != want || d.Client.Order.GetX(ctx, payload.OrderID).Status != "delivered" {
				t.Fatal("incorrect delivery progress")
			}
			buyer := fulfillment.NewStoreDeliveryService(s.attach.(*fulfillment.DeliveryRepoImpl))
			for i := 0; i < 2; i++ {
				got, err := buyer.FetchDelivery(ctx, &storefrontv1.FetchDeliveryRequest{OrderNo: payload.OrderNo, OrderAccessToken: token})
				if err != nil || len(got.GetItems()) != want {
					t.Fatal("fetch failed", err)
				}
				for j, item := range got.Items {
					expected := acgRaw
					if mode == "standard" {
						expected = lines[j]
					}
					if item.Content != expected || item.Masked {
						t.Fatal("buyer lost multi-line text")
					}
				}
			}
		})
	}
}

func TestACGRecoverOriginalReceipt(t *testing.T) {
	for _, mode := range []string{"single", "bundle", "manual", "fulfilled", "raw", "changed", "pending", "partial", "refund", "canceled", "wrong_request", "other_driver", "missing_trade", "query_failed", "rollback", "race", "short"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			s, d, _, oid, iid, pid := recoveryFixture(t)
			driver := "acg_faka"
			if mode == "other_driver" {
				driver = "zcard"
			}
			qty := int32(2)
			if mode == "single" {
				qty = 1
			}
			d.Client.OrderItem.UpdateOneID(iid).SetQuantity(qty).ExecX(ctx)
			d.Client.ProcurementItem.Update().SetQuantity(qty).SaveX(ctx)
			d.Client.SupplyConnection.Create().SetID(1).SetName("acg").SetDriver(driver).SetBaseURL("https://acg.example").SetCredentials([]byte("test")).SaveX(ctx)
			trade := "ORIGINAL"
			if mode == "missing_trade" {
				trade = ""
			}
			po := d.Client.ProcurementOrder.UpdateOneID(pid).SetStatus("polling").SetUpstreamOrderID(trade).SetUpstreamSourceSnapshot(map[string]any{"driver": "acg_faka"}).SaveX(ctx)
			lines := strings.Fields(acgRaw)
			legacy := lines
			if mode == "raw" {
				legacy = []string{acgRaw}
			}
			var saved [][]byte
			for _, v := range legacy {
				ct, e := s.cipher.Seal(v, 10, 0)
				if e != nil {
					t.Fatal(e)
				}
				saved = append(saved, ct)
			}
			if err := s.repo.AttachReceivedContent(ctx, pid, saved); err != nil {
				t.Fatal(err)
			}
			info := &supplyport.PurchaseOrderInfo{Status: "delivered", ACG: &supplyport.ACGReceipt{Secret: acgRaw, RequestNo: po.DedupeKey}, Cards: lines}
			switch mode {
			case "wrong_request":
				info.ACG.RequestNo = "other"
			case "short":
				info.Cards = lines[:1]
			case "changed":
				info.Cards[1] = "different"
				info.ACG.Secret = strings.Join(info.Cards, "\n")
			case "pending":
				info.Status = "pending"
			case "fulfilled":
				d.Client.ProcurementOrder.UpdateOneID(pid).SetStatus("fulfilled").ExecX(ctx)
			case "manual", "raw":
				if err := s.repo.MarkManual(ctx, pid, "checked"); err != nil {
					t.Fatal(err)
				}
			case "partial":
				d.Client.OrderDelivery.Create().SetOrderID(oid).SetItemID(iid).SetCardID(0).SetDeliveryTokenHash("partial").SetDeliveredMode("status").SetDeliveredAt(time.Now()).SaveX(ctx)
			case "refund":
				d.Client.RefundOrder.Create().SetOrderID(oid).SetAmount(1000).SetChannel(refundorder.ChannelUpstream).SetStatus(refundorder.StatusCreated).SaveX(ctx)
			case "canceled":
				d.Client.OrderItem.UpdateOneID(iid).SetCanceledQuantity(1).ExecX(ctx)
			case "rollback":
				d.Client.OrderDelivery.Use(func(next ent.Mutator) ent.Mutator {
					return ent.MutateFunc(func(context.Context, ent.Mutation) (ent.Value, error) { return nil, errors.New("fail delivery") })
				})
			}
			queries := 0
			gw := &submitGateway{}
			s.gw = gw
			gw.query = func(ctx context.Context, id uint64, no string) (*supplyport.PurchaseOrderInfo, error) {
				queries++
				if id != 1 || no != "ORIGINAL" {
					t.Fatal("wrong original order")
				}
				if mode == "race" {
					if err := s.repo.MarkManual(ctx, pid, "concurrent"); err != nil {
						t.Fatal(err)
					}
				}
				if mode == "query_failed" {
					return nil, errors.New("unavailable")
				}
				return info, nil
			}
			svc := NewAdminProcurementService(s.repo, s)
			req := &adminv1.RetryProcurementRequest{Id: pid, RecoverAcg: true}
			_, err := svc.RetryProcurement(ctx, req)
			switch mode {
			case "single", "bundle", "manual", "raw", "fulfilled":
				if err != nil {
					t.Fatal(err)
				}
				if _, err = svc.RetryProcurement(ctx, req); err != nil {
					t.Fatal(err)
				}
				if err = s.PollOne(ctx, pid); err != nil {
					t.Fatal(err)
				}
				if queries != 1 || d.Client.OrderDelivery.Query().CountX(ctx) != 1 || d.Client.Order.GetX(ctx, oid).Status != "delivered" {
					t.Fatal("non-idempotent recovery")
				}
				card := d.Client.Card.Query().OnlyX(ctx)
				if plain, err := s.cipher.Open(card.Content, 10, 0); err != nil || plain != acgRaw {
					t.Fatal("did not recover original text")
				}
			default:
				if err == nil || d.Client.Card.Query().CountX(ctx) != 0 {
					t.Fatal("unsafe recovery")
				}
				actual, err := s.repo.ReceivedContent(ctx, pid)
				if err != nil || len(actual) != len(saved) {
					t.Fatal("lost old receipt")
				}
				for i := range saved {
					if string(actual[i]) != string(saved[i]) {
						t.Fatal("replaced old receipt")
					}
				}
			}
			if gw.submitCalls != 0 || d.Client.ProcurementOrder.GetX(ctx, pid).DedupeKey != po.DedupeKey {
				t.Fatal("repurchased")
			}
		})
	}
}

func TestZCardExplicitBundleCount(t *testing.T) {
	for _, mode := range []string{"sync", "poll", "mismatch", "missing"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			s, d, payload, iid := submitFixture(t)
			d.Client.SupplyConnection.Create().SetID(1).SetName("supply").SetDriver("zcard").SetBaseURL("https://example.com").SetCredentials([]byte("test")).SaveX(ctx)
			qty := int32(2)
			if mode == "mismatch" {
				qty = 3
			}
			if mode == "missing" {
				qty = 0
			}
			gw := &fakeGW{submitRes: &supplyport.PurchaseResult{UpstreamOrderID: "42", Status: "delivered", BundleQuantity: qty, Cards: []string{acgRaw}}}
			if mode == "poll" {
				gw.submitRes.Status = "pending"
				gw.queryRes = &supplyport.PurchaseOrderInfo{Status: "delivered", BundleQuantity: qty, Cards: []string{acgRaw}}
			}
			s.gw = gw
			err := s.processItem(ctx, payload, iid, 10, 0, 2)
			if err != nil && mode != "missing" {
				t.Fatal(err)
			}
			po := d.Client.ProcurementOrder.Query().OnlyX(ctx)
			for range 2 {
				if err = s.PollOne(ctx, po.ID); err != nil && mode != "missing" {
					t.Fatal(err)
				}
			}
			n, e := s.repo.deliveredCount(ctx, iid, 2)
			if e != nil || gw.submitCalls != 1 {
				t.Fatal("invalid purchase", e)
			}
			if mode == "sync" || mode == "poll" {
				if n != 2 || d.Client.OrderDelivery.Query().CountX(ctx) != 1 || d.Client.ProcurementOrder.GetX(ctx, po.ID).UpstreamSourceSnapshot["driver"] != "zcard" {
					t.Fatal("bundle not recorded")
				}
			} else if n != 0 {
				t.Fatal("missing or incorrect count accepted")
			}
		})
	}
}
