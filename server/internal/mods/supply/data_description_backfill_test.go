package supply

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/NovaWorks/zcard-next/server/internal/data/ent"
	"github.com/NovaWorks/zcard-next/server/internal/mods/catalog"
	"github.com/NovaWorks/zcard-next/server/internal/mods/supply/adapter"
)

type backfillDescriptionAdapter struct {
	*fakeUpstream
	value   string
	present bool
	err     error
	reads   int
}

func (a *backfillDescriptionAdapter) ReadProductDescription(context.Context, string) (string, bool, error) {
	a.reads++
	return a.value, a.present, a.err
}
func (a *backfillDescriptionAdapter) QuoteProduct(_ context.Context, p *adapter.Product) (*adapter.Product, error) {
	return p, nil
}

func TestLightweightSyncBackfillsSocialDescription(t *testing.T) {
	for _, scope := range []string{ScopePrice, ScopeStatus, ScopeListing} {
		for _, kind := range []string{"missing", "catalog-empty", "protected", "manual", "null", "failed", "limited"} {
			t.Run(scope+"/"+kind, func(t *testing.T) {
				s, r, _, _ := newTestSyncService(t)
				ctx := context.Background()
				conn := seedConnAndMapping(t, r, false, nil)
				c := r.entClient(ctx)
				mapping, _ := r.GetMapping(ctx, conn.ID, "P1", "")
				u := c.Product.UpdateOneID(mapping.LocalProductID).SetProductKind("social_service").SetDeliveryKind("social_service").SetUpstreamSourceID(conn.ID).SetUpstreamProductCode("P1")
				if kind == "protected" {
					u.SetDescriptionProtected(true)
				}
				if kind == "manual" {
					u.SetDescription("运营说明")
				}
				u.ExecX(ctx)
				writer := catalog.NewProductRepoImpl(r.data, nil)
				s.writer = writer
				s.maintainer = writer
				p := adapter.Product{ID: "P1", Name: "service", ProductKind: "social_service", DeliveryKind: "social_service", IsActive: true, Stock: -2, Price: 1000}
				if kind == "catalog-empty" {
					p.DescriptionSet = true
				}
				a := &backfillDescriptionAdapter{fakeUpstream: &fakeUpstream{products: []adapter.Product{p}, total: 1, echo: true}, value: "第一行<br>第二行", present: true}
				if kind == "null" {
					a.value = ""
					a.present = false
				}
				if kind == "failed" {
					a.err = errors.New("temporary description failure")
				}
				if kind == "limited" {
					a.err = adapter.ErrRateLimited
				}
				run := func() *ent.SupplySyncTask {
					task, err := r.CreateSyncTask(ctx, conn.ID, "full", scope, false)
					if err != nil {
						t.Fatal(err)
					}
					if err := s.runLoop(ctx, task.ID, task, conn, a, loadScheduleSettings(conn), scope, false, listOf(a)); err != nil {
						t.Fatal(err)
					}
					return c.SupplySyncTask.GetX(ctx, task.ID)
				}
				task := run()
				got := c.Product.GetX(ctx, mapping.LocalProductID)
				switch kind {
				case "missing", "catalog-empty":
					if got.Description != "第一行<br>第二行" || a.reads != 1 || task.Status != "done" || !strings.Contains(task.ErrorContext, "已补齐 1") {
						t.Fatal(got.Description, a.reads, task)
					}
					run()
					if a.reads != 1 {
						t.Fatal("description was refetched after being populated", a.reads)
					}
				case "protected", "manual":
					if a.reads != 0 {
						t.Fatal("protected/operator content caused upstream reads", a.reads)
					}
					if kind == "manual" && got.Description != "运营说明" {
						t.Fatal(got.Description)
					}
				case "null":
					if got.Description != "" || task.Status != "done" || !strings.Contains(task.ErrorContext, "上游未返回可用详情 1") || !strings.Contains(task.ErrorContext, "P1") {
						t.Fatal(task)
					}
				case "failed":
					if got.Description != "" || task.ErrorCode != "PARTIAL_SYNC_FAILED" {
						t.Fatal(task)
					}
				case "limited":
					if task.ErrorCode != "DESCRIPTION_READ_FAILED" {
						t.Fatal(task)
					}
				}
			})
		}
	}
}

func TestImportDescriptionNotes(t *testing.T) {
	for _, p := range []*ent.Product{{ProductKind: "social_service"}, {ProductKind: "social_service", DescriptionProtected: true}} {
		if note := importDescriptionNote(p); note == "" {
			t.Fatal(fmt.Sprintf("missing note for %+v", p))
		}
	}
	if importDescriptionNote(&ent.Product{ProductKind: "social_service", Description: "existing"}) != "" || importDescriptionNote(&ent.Product{ProductKind: "card"}) != "" {
		t.Fatal("unrelated products annotated")
	}
}
