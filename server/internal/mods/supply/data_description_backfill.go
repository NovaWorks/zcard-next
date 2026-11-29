package supply

import (
	"context"
	"errors"
	"fmt"
	"github.com/NovaWorks/zcard-next/server/internal/data"
	"strings"
	"time"

	"github.com/NovaWorks/zcard-next/server/internal/data/ent"
	catalogport "github.com/NovaWorks/zcard-next/server/internal/mods/catalog/port"
	"github.com/NovaWorks/zcard-next/server/internal/mods/supply/adapter"
)

type descriptionSyncReport struct {
	filled          int
	missing, failed []string
}

func (r *descriptionSyncReport) summary() string {
	var parts []string
	if r.filled > 0 {
		parts = append(parts, fmt.Sprintf("已补齐 %d 件商品的缺失详情", r.filled))
	}
	codes := func(ids []string) string {
		if len(ids) > 10 {
			ids = ids[:10]
		}
		return strings.Join(ids, "、")
	}
	if len(r.missing) > 0 {
		parts = append(parts, fmt.Sprintf("上游未返回可用详情 %d 件，商品编号（最多10件）：%s；可手动补充说明", len(r.missing), codes(r.missing)))
	}
	if len(r.failed) > 0 {
		parts = append(parts, fmt.Sprintf("详情补读失败 %d 件，商品编号（最多10件）：%s；原内容保留，可稍后重试", len(r.failed), codes(r.failed)))
	}
	return strings.Join(parts, "；")
}
func appendDescriptionSummary(summary string, report *descriptionSyncReport) string {
	extra := report.summary()
	if summary == "" {
		return extra
	}
	if extra == "" {
		return summary
	}
	return summary + "；" + extra
}

// Description I/O happens before product/pricing transactions. The catalog
// writer independently rechecks protection and binding after the network read.
func (s *SyncService) backfillDescription(ctx context.Context, conn *ent.SupplyConnection, a adapter.Adapter, p *adapter.Product) (filled, missing bool, err error) {
	if p.ProductKind != "social_service" {
		return false, false, nil
	}
	writer, ok := s.writer.(catalogport.UpstreamDescriptionBackfiller)
	if !ok {
		return false, false, nil
	}
	needed, err := writer.NeedsUpstreamDescription(ctx, conn.ID, p.ID)
	if err != nil || !needed {
		return false, false, err
	}
	copy := *p
	if strings.TrimSpace(copy.Description) == "" {
		// An explicit empty catalog field can still have a public supplemental description.
		copy.DescriptionSet = false
		if reader, ok := a.(interface {
			ReadProductDescription(context.Context, string) (string, bool, error)
		}); ok {
			readCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
			value, present, err := reader.ReadProductDescription(readCtx, p.ID)
			cancel()
			if err != nil {
				return false, false, err
			}
			copy.Description, copy.DescriptionSet = value, present
		}
	}
	if strings.TrimSpace(copy.Description) == "" {
		return false, true, nil
	}
	mapping, err := s.repo.GetMapping(ctx, conn.ID, p.ID, "")
	if err == ErrNotFound {
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	description := s.descriptionFor(ctx, mapping, conn, copy.Description)
	filled, err = writer.BackfillUpstreamDescription(ctx, conn.ID, p.ID, description)
	if data.IsProductLocked(err) || errors.Is(err, data.ErrLocalDeliveryProtected) {
		return false, false, nil
	}
	return filled, false, err
}

func importDescriptionNote(p *ent.Product) string {
	if p.ProductKind != "social_service" || strings.TrimSpace(p.Description) != "" {
		return ""
	}
	if p.DescriptionProtected {
		return "商品已保存；描述保护已开启，缺失详情未补齐"
	}
	return "商品已保存；上游未返回可用详情，可手动补充说明"
}
