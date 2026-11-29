package catalog

import (
	"context"
	"strings"
	"testing"
)

func TestDescriptionBackfillOnlyFillsMissingBoundSocialProduct(t *testing.T) {
	d, r := newMaintainEnv(t)
	ctx := context.Background()
	a, _, _ := seedUpstream(t, d)
	d.Client.Product.UpdateOneID(a.ID).SetProductKind("social_service").SetDeliveryKind("social_service").ExecX(ctx)
	needed, err := r.NeedsUpstreamDescription(ctx, 9, "A")
	if err != nil || !needed {
		t.Fatal(needed, err)
	}
	for _, wrong := range []struct {
		conn uint64
		code string
	}{{8, "A"}, {9, "absent"}} {
		needed, err := r.NeedsUpstreamDescription(ctx, wrong.conn, wrong.code)
		if err != nil || needed {
			t.Fatal("unbound product admitted", needed, err)
		}
		changed, err := r.BackfillUpstreamDescription(ctx, wrong.conn, wrong.code, "unrelated")
		if err != nil || changed {
			t.Fatal(changed, err)
		}
	}
	changed, err := r.BackfillUpstreamDescription(ctx, 9, "A", `<p>说明</p><script>alert(1)</script>`)
	if err != nil || !changed {
		t.Fatal(changed, err)
	}
	got := d.Client.Product.GetX(ctx, a.ID)
	if !strings.Contains(got.Description, "说明") || strings.Contains(got.Description, "script") || got.Price != a.Price || got.Status != a.Status {
		t.Fatal(got)
	}
	needed, err = r.NeedsUpstreamDescription(ctx, 9, "A")
	if err != nil || needed {
		t.Fatal("populated product refetched", needed, err)
	}
	changed, err = r.BackfillUpstreamDescription(ctx, 9, "A", "replacement")
	if err != nil || changed {
		t.Fatal("existing text overwritten", changed, err)
	}
}

func TestDescriptionBackfillRechecksConcurrentOperatorChanges(t *testing.T) {
	for _, kind := range []string{"manual", "protected", "locked", "rebound", "card", "empty upstream"} {
		t.Run(kind, func(t *testing.T) {
			d, r := newMaintainEnv(t)
			ctx := context.Background()
			a, _, _ := seedUpstream(t, d)
			d.Client.Product.UpdateOneID(a.ID).SetProductKind("social_service").SetDeliveryKind("social_service").ExecX(ctx)
			needed, err := r.NeedsUpstreamDescription(ctx, 9, "A")
			if err != nil || !needed {
				t.Fatal(needed, err)
			}
			text := "upstream"
			u := d.Client.Product.UpdateOneID(a.ID)
			switch kind {
			case "manual":
				u.SetDescription("运营填写")
			case "protected":
				u.SetDescriptionProtected(true)
			case "locked":
				u.SetIsLocked(true)
			case "rebound":
				u.SetUpstreamSourceID(8)
			case "card":
				u.SetProductKind("card")
			case "empty upstream":
				text = "   "
			}
			u.ExecX(ctx)
			changed, err := r.BackfillUpstreamDescription(ctx, 9, "A", text)
			if err != nil || changed {
				t.Fatal("operator change was overwritten", kind, changed, err)
			}
			got := d.Client.Product.GetX(ctx, a.ID)
			if kind == "manual" && got.Description != "运营填写" {
				t.Fatal(got)
			}
			if kind != "manual" && got.Description != "" {
				t.Fatal(got)
			}
		})
	}
}
