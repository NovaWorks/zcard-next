package catalog

import (
	"context"
	"testing"

	storefrontv1 "github.com/NovaWorks/zcard-next/server/api/storefront/v1"
	"github.com/NovaWorks/zcard-next/server/internal/data"
	"github.com/NovaWorks/zcard-next/server/internal/mods/catalog/port"
)

func TestProductNameSearchIgnoresCase(t *testing.T) {
	d, _ := newStatsEnv(t)
	d.DB.SetMaxOpenConns(1)
	if _, err := d.DB.Exec("PRAGMA case_sensitive_like = ON"); err != nil {
		t.Fatal(err)
	}
	checkProductNameSearch(t, d)
}

func checkProductNameSearch(t *testing.T, d *data.Data) {
	t.Helper()
	ctx := context.Background()
	apple := d.Client.Product.Create().SetName("礼品卡 Apple 充值").SetSlug("search-apple").SetStatus(1).SaveX(ctx)
	discount := d.Client.Product.Create().SetName("Save 10%_APPLE").SetSlug("search-apple-discount").SetStatus(1).SaveX(ctx)
	d.Client.Product.Create().SetName("Apple 下架").SetSlug("search-apple-unlisted").SetStatus(0).SaveX(ctx)
	d.Client.Product.Create().SetName("Other coupon").SetSlug("search-other").SetStatus(1).SaveX(ctx)
	repo := NewProductRepoImpl(d, nil)
	store := NewStoreCatalogService(NewCatalogUsecase(repo), nil, nil)
	for _, tc := range []struct {
		keyword string
		want    []uint64
	}{
		{"apple", []uint64{discount.ID, apple.ID}},
		{"Apple", []uint64{discount.ID, apple.ID}},
		{"APPLE", []uint64{discount.ID, apple.ID}},
		{"10%_apple", []uint64{discount.ID}},
		{"%_", []uint64{discount.ID}},
	} {
		t.Run(tc.keyword, func(t *testing.T) {
			reply, err := store.ListProducts(ctx, &storefrontv1.ListProductsRequest{
				Keyword: tc.keyword, Page: 1, PageSize: 1,
			})
			if err != nil || reply.GetTotal() != int64(len(tc.want)) || len(reply.GetItems()) != 1 || reply.GetItems()[0].GetId() != tc.want[0] {
				t.Fatalf("storefront search: got %v, err %v", reply, err)
			}
			products, total, err := repo.ListAdmin(ctx, port.AdminFilter{Keyword: tc.keyword, Status: 1})
			if err != nil || total != int64(len(tc.want)) || len(products) != len(tc.want) {
				t.Fatalf("admin search: got %d items, total %d, err %v", len(products), total, err)
			}
			for i, product := range products {
				if product.ID != tc.want[i] {
					t.Errorf("admin search: got product %d, want %d", product.ID, tc.want[i])
				}
			}
		})
	}
}
