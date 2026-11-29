package catalog

import (
	"context"
	"strings"

	"github.com/NovaWorks/zcard-next/server/internal/data"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/product"
	"github.com/NovaWorks/zcard-next/server/internal/platform/sanitize"
	"github.com/NovaWorks/zcard-next/server/internal/platform/tenancy"
)

func (r *ProductRepoImpl) descriptionProduct(ctx context.Context, connectionID uint64, code string) (*ent.Product, error) {
	p, err := data.Client(ctx, r.data).Product.Query().Where(product.SubsiteID(tenancy.FromContext(ctx).SubsiteID), product.UpstreamSourceID(connectionID), product.UpstreamProductCode(code), product.StatusGTE(0)).Only(ctx)
	if ent.IsNotFound(err) {
		return nil, nil
	}
	return p, err
}
func descriptionMissing(p *ent.Product) bool {
	return p != nil && p.ProductKind == "social_service" && !p.IsLocked && !p.DescriptionProtected && strings.TrimSpace(p.Description) == ""
}

// NeedsUpstreamDescription avoids upstream reads for protected or populated products.
func (r *ProductRepoImpl) NeedsUpstreamDescription(ctx context.Context, connectionID uint64, code string) (bool, error) {
	p, err := r.descriptionProduct(ctx, connectionID, code)
	if err != nil {
		return false, err
	}
	return descriptionMissing(p), nil
}

// BackfillUpstreamDescription rechecks the binding and operator edits under the
// product write lock. A price/status refresh may fill a blank, never replace it.
func (r *ProductRepoImpl) BackfillUpstreamDescription(ctx context.Context, connectionID uint64, code, description string) (bool, error) {
	description = sanitize.RichHTML(description)
	if strings.TrimSpace(description) == "" {
		return false, nil
	}
	updated := false
	err := data.Tx(ctx, r.data, func(ctx context.Context) error {
		p, err := r.descriptionProduct(ctx, connectionID, code)
		if err != nil || p == nil {
			return err
		}
		if !descriptionMissing(p) {
			return nil
		}
		p, err = data.GuardProductWrite(ctx, r.data, p.ID)
		if err != nil {
			return err
		}
		if p.UpstreamSourceID != connectionID || p.UpstreamProductCode != code || !descriptionMissing(p) {
			return nil
		}
		if err := data.GuardUpstreamDelivery(ctx, data.Client(ctx, r.data), p); err != nil {
			return err
		}
		if err := data.Client(ctx, r.data).Product.UpdateOneID(p.ID).SetDescription(description).Exec(ctx); err != nil {
			return err
		}
		updated = true
		return nil
	})
	return updated, err
}
