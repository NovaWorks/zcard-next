package catalog

import (
	"github.com/NovaWorks/zcard-next/server/internal/mods/catalog/port"
	"github.com/NovaWorks/zcard-next/server/internal/platform/cardpurchase"
	"testing"
)

func TestACGDeliveryPreference(t *testing.T) {
	ctx := t.Context()
	d, r := newMaintainEnv(t)
	p, _, _ := seedUpstream(t, d)
	d.Client.SupplyConnection.Create().SetID(9).SetName("acg").SetDriver("acg_faka").SetBaseURL("https://example.com").SetCredentials([]byte("test")).SaveX(ctx)
	d.Client.Product.UpdateOneID(p.ID).SetControlConfig(map[string]any{"other": "kept"}).ExecX(ctx)
	on, off := true, false
	for _, v := range []*bool{&on, nil, &off} {
		updated, err := r.UpdateProduct(ctx, p.ID, port.ProductInput{ACGWholeDelivery: v, Status: -1, Sort: -1})
		if err != nil {
			t.Fatal(err)
		}
		if updated.LockVersion != p.LockVersion || ToAdminPB(updated).AcgWholeDelivery != (v != &off) || updated.ControlConfig["other"] != "kept" {
			t.Fatal("wrong config")
		}
	}
	d.Client.SupplyConnection.UpdateOneID(9).SetDriver("zcard").ExecX(ctx)
	if _, err := r.UpdateProduct(ctx, p.ID, port.ProductInput{ACGWholeDelivery: &on}); err == nil {
		t.Fatal("enabled on another driver")
	}
	if d.Client.Product.GetX(ctx, p.ID).ControlConfig[cardpurchase.ACGWholeDelivery] != nil {
		t.Fatal("configuration leaked")
	}
}
