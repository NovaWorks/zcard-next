package inventory

// admin API（；薄 transport——导入预览/确认/导出/列表/操作）。

import (
	"context"
	"strings"

	adminv1 "github.com/NovaWorks/zcard-next/server/api/admin/v1"
	"github.com/NovaWorks/zcard-next/server/internal/data"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/card"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/lotterydraw"
	"github.com/NovaWorks/zcard-next/server/internal/platform/tenancy"

	"github.com/go-kratos/kratos/v3/errors"
	"google.golang.org/protobuf/types/known/emptypb"
)

// AdminInventoryService 库存管理服务。
type AdminInventoryService struct {
	adminv1.UnimplementedAdminInventoryServiceServer
	repo *CardRepoImpl
	data *data.Data
}

// NewAdminInventoryService 构造。
func NewAdminInventoryService(repo *CardRepoImpl, d *data.Data) *AdminInventoryService {
	return &AdminInventoryService{repo: repo, data: d}
}

// ImportPreview 上传预览。
func (s *AdminInventoryService) ImportPreview(ctx context.Context, req *adminv1.ImportPreviewRequest) (*adminv1.ImportPreviewReply, error) {
	if req.GetProductId() == 0 || len(req.GetLines()) == 0 {
		return nil, errors.BadRequest("inventory.INVALID_INPUT", "商品 ID 与卡密行必填")
	}
	p, err := s.repo.ParseLines(ctx, ImportInput{
		ProductID:    req.GetProductId(),
		SkuID:        req.GetSkuId(),
		ImportFormat: req.GetImportFormat(),
		Lines:        req.GetLines(),
		Dedup:        req.GetDedup(),
	})
	if err != nil {
		return nil, inventoryTransportError(err, "inventory.PREVIEW_FAILED", "预览失败")
	}
	return &adminv1.ImportPreviewReply{
		Total: int32(p.Total), DupInFile: int32(p.DupInFile), DupInDb: int32(p.DupInDB),
		Invalid: int32(p.Invalid), Sample: p.Sample, IsPremium: p.IsPremium, SkuId: p.SkuID, SkuName: p.SkuName, Revision: p.Revision,
	}, nil
}

// ImportConfirm 确认导入。
func (s *AdminInventoryService) ImportConfirm(ctx context.Context, req *adminv1.ImportConfirmRequest) (*adminv1.ImportBatch, error) {
	if req.GetProductId() == 0 || len(req.GetLines()) == 0 {
		return nil, errors.BadRequest("inventory.INVALID_INPUT", "商品 ID 与卡密行必填")
	}
	imp, err := s.repo.ImportConfirm(ctx, ImportInput{
		ProductID:        req.GetProductId(),
		SkuID:            req.GetSkuId(),
		ImportFormat:     req.GetImportFormat(),
		ExpectedRevision: req.ExpectedRevision,
		Operator:         actorID(ctx),
		Lines:            req.GetLines(),
		Dedup:            req.GetDedup(),
	})
	if err != nil {
		if data.IsProductLocked(err) || errors.Reason(err) == "inventory.PHYSICAL_PRODUCT" {
			return nil, err
		}
		return nil, inventoryTransportError(err, "inventory.IMPORT_FAILED", "导入失败")
	}
	// The write has committed; a metadata read failure must not turn it into an unknown import outcome.
	infos, e := s.batchInfos(ctx, []*ent.CardImport{imp})
	if e != nil {
		return toImportBatch(imp), nil
	}
	return infos[0], nil
}

// ListImports 批次列表。
func (s *AdminInventoryService) ListImports(ctx context.Context, req *adminv1.ListImportsRequest) (*adminv1.ListImportsReply, error) {
	if req.GetLegacyOnly() && req.SkuId != nil {
		return nil, errors.BadRequest("inventory.INVALID_INPUT", "历史未记录筛选不能同时指定导入规格")
	}
	rows, err := s.repo.ListImports(ctx, req.GetProductId(), req.SkuId, req.GetLegacyOnly())
	if err != nil {
		return nil, errors.InternalServer("inventory.LIST_FAILED", "读取批次失败")
	}
	batches, err := s.batchInfos(ctx, rows)
	if err != nil {
		return nil, errors.InternalServer("inventory.LIST_FAILED", "读取批次失败")
	}
	return &adminv1.ListImportsReply{Batches: batches}, nil
}

// CancelImport 撤销批次。
func (s *AdminInventoryService) CancelImport(ctx context.Context, req *adminv1.CancelImportRequest) (*emptypb.Empty, error) {
	if err := s.repo.CancelImport(ctx, req.GetId(), req.GetExpectedRevision()); err != nil {
		if data.IsProductLocked(err) || errors.Reason(err) == "inventory.PHYSICAL_PRODUCT" {
			return nil, err
		}
		return nil, inventoryTransportError(err, "inventory.CANCEL_FAILED", "撤销失败")
	}
	return &emptypb.Empty{}, nil
}

// ListCards 卡密列表（掩码默认）。
func (s *AdminInventoryService) ListCards(ctx context.Context, req *adminv1.ListCardsRequest) (*adminv1.ListCardsReply, error) {
	p, err := s.repo.inventoryProduct(ctx, req.GetProductId())
	if err != nil {
		return nil, inventoryTransportError(err, "inventory.LIST_FAILED", "读取商品失败")
	}
	names, err := s.skuNames(ctx, p.ID, p.SubsiteID)
	if err != nil {
		return nil, err
	}
	page := int(req.GetPage())
	size := int(req.GetPageSize())
	if page < 1 {
		page = 1
	}
	if size < 1 || size > 100 {
		size = 20
	}
	q := data.Client(ctx, s.data).Card.Query().
		Where(card.ProductID(req.GetProductId()), card.SubsiteID(p.SubsiteID), skuPredicate(req.SkuId))
	if req.ImportId != nil {
		q = q.Where(card.ImportID(req.GetImportId()))
	}
	if req.GetStatus() != "" {
		q = q.Where(card.StatusEQ(card.Status(req.GetStatus())))
	}
	total, err := q.Clone().Count(ctx)
	if err != nil {
		return nil, errors.InternalServer("inventory.LIST_FAILED", "读取卡密失败")
	}
	rows, err := q.Clone().Offset((page - 1) * size).Limit(size).Order(ent.Asc(card.FieldID)).All(ctx)
	if err != nil {
		return nil, errors.InternalServer("inventory.LIST_FAILED", "读取卡密失败")
	}
	awards := map[uint64]string{}
	ids := make([]uint64, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, row.ID)
	}
	if len(ids) > 0 {
		draws, e := data.Client(ctx, s.data).LotteryDraw.Query().Where(lotterydraw.CardIDIn(ids...)).All(ctx)
		if e != nil {
			return nil, errors.InternalServer("inventory.LIST_FAILED", "读取发奖记录失败")
		}
		for _, draw := range draws {
			if draw.CardID != nil {
				awards[*draw.CardID] = draw.DrawNo
			}
		}
	}
	reply := &adminv1.ListCardsReply{Total: int64(total)}
	for _, r := range rows {
		reply.Cards = append(reply.Cards, &adminv1.CardInfo{
			Id: r.ID, ProductId: r.ProductID, Status: string(r.Status), SkuId: r.SkuID, SkuName: skuLabel(names, r.SkuID), ImportId: r.ImportID, CreatedAt: r.CreatedAt.Unix(),
			MaskedContent: s.maskPlain(r),
			Note:          r.Note,
			LotteryDrawNo: awards[r.ID],
		})
	}
	return reply, nil
}

// maskPlain 管理员默认掩码（尾 4 位明文；解密失败降级为 ****，绝不 500——铁律 5/13）。
func (s *AdminInventoryService) maskPlain(r *ent.Card) string {
	if s.repo.Cipher == nil {
		return "****"
	}
	plain, err := s.repo.Cipher.Open(r.Content, r.ProductID, r.SubsiteID)
	if err != nil {
		return "****"
	}
	return maskContent(plain)
}

// ExportCards 导出（card:export 权限已在 middleware 校验；此处内容解密）。
func (s *AdminInventoryService) ExportCards(ctx context.Context, req *adminv1.ExportCardsRequest) (*adminv1.ExportCardsReply, error) {
	lines, err := s.repo.ExportCards(ctx, req.GetProductId(), req.SkuId)
	if err != nil {
		return nil, inventoryTransportError(err, "inventory.EXPORT_FAILED", "导出失败")
	}
	return &adminv1.ExportCardsReply{Lines: lines}, nil
}

// ListPremiumCards 靓号列表（number_hash 命中 + 可用卡；card:premium 权限已在 middleware 校验）。
func (s *AdminInventoryService) ListPremiumCards(ctx context.Context, req *adminv1.ListPremiumCardsRequest) (*adminv1.ListPremiumCardsReply, error) {
	p, err := s.repo.inventoryProduct(ctx, req.GetProductId())
	if err != nil {
		return nil, err
	}
	names, err := s.skuNames(ctx, p.ID, p.SubsiteID)
	if err != nil {
		return nil, err
	}
	q := data.Client(ctx, s.data).Card.Query().
		Where(
			card.ProductID(req.GetProductId()), card.SubsiteID(p.SubsiteID), skuPredicate(req.SkuId),
			card.StatusEQ(card.StatusAvailable),
			card.NumberHashNotNil(),
		)
	total, err := q.Clone().Count(ctx)
	if err != nil {
		return nil, errors.InternalServer("inventory.PREMIUM_LIST_FAILED", "读取靓号失败")
	}
	rows, err := q.Clone().Order(ent.Asc(card.FieldID)).Limit(500).All(ctx)
	if err != nil {
		return nil, errors.InternalServer("inventory.PREMIUM_LIST_FAILED", "读取靓号失败")
	}
	reply := &adminv1.ListPremiumCardsReply{Total: int64(total)}
	for _, r := range rows {
		reply.Cards = append(reply.Cards, &adminv1.PremiumCardInfo{
			Id: r.ID, ProductId: r.ProductID, MaskedContent: s.maskPlain(r),
			DraftPremium: r.DraftPremium, DraftCost: r.DraftCost,
			PriceCents: r.Price, Status: string(r.Status), SkuId: r.SkuID, SkuName: skuLabel(names, r.SkuID), ImportId: r.ImportID,
		})
	}
	return reply, nil
}

func nilOr(v uint64) *uint64 {
	if v == 0 {
		return nil
	}
	return &v
}

// ── 工具 ──

func toImportBatch(imp *ent.CardImport) *adminv1.ImportBatch {
	return &adminv1.ImportBatch{
		Id: imp.ID, ProductId: imp.ProductID, SkuId: imp.SkuID, SkuName: imp.SkuName,
		Total: imp.Total, Imported: imp.Imported,
		Skipped: imp.Skipped, Failed: imp.Failed,
		Status: string(imp.Status),
	}
}

// maskContent 掩码明文（尾 4 位；不足 4 位返回 ****）。
func maskContent(plain string) string {
	if len(plain) <= 4 {
		return "****"
	}
	return "****" + plain[len(plain)-4:]
}

var _ = strings.TrimSpace

func (s *AdminInventoryService) ToggleCard(ctx context.Context, req *adminv1.ToggleCardRequest) (*emptypb.Empty, error) {
	if req.Enable == nil {
		return nil, errors.BadRequest("inventory.ENABLE_REQUIRED", "请指定启用或禁用")
	}
	row, err := data.Client(ctx, s.data).Card.Query().Where(card.ID(req.Id), card.SubsiteID(tenancy.FromContext(ctx).SubsiteID)).Select(card.FieldProductID).Only(ctx)
	if ent.IsNotFound(err) {
		return nil, errors.NotFound("inventory.CARD_NOT_FOUND", "卡密不存在")
	}
	if err != nil {
		return nil, err
	}
	return s.setCardStatus(ctx, row.ProductID, []uint64{req.Id}, req.GetEnable(), true)
}

func (s *AdminInventoryService) BatchToggleCards(ctx context.Context, req *adminv1.BatchToggleCardsRequest) (*emptypb.Empty, error) {
	if req.Enable == nil || req.ProductId == 0 || len(req.CardIds) == 0 || len(req.CardIds) > 100 {
		return nil, errors.BadRequest("inventory.INVALID_INPUT", "请指定商品、操作和 1 至 100 张卡密")
	}
	seen := make(map[uint64]bool, len(req.CardIds))
	for _, id := range req.CardIds {
		if id == 0 || seen[id] {
			return nil, errors.BadRequest("inventory.INVALID_INPUT", "卡密 ID 无效或重复")
		}
		seen[id] = true
	}
	return s.setCardStatus(ctx, req.ProductId, req.CardIds, req.GetEnable(), false)
}

func (s *AdminInventoryService) setCardStatus(ctx context.Context, productID uint64, ids []uint64, enable, allowRetry bool) (*emptypb.Empty, error) {
	from, to := card.StatusAvailable, card.StatusDisabled
	if enable {
		from, to = to, from
	}
	err := data.Tx(ctx, s.data, func(ctx context.Context) error {
		p, err := data.GuardProductWrite(ctx, s.data, productID)
		if err != nil {
			return err
		}
		c := data.Client(ctx, s.data)
		refs, err := lotteryCardReferences(ctx, c, ids)
		if err != nil {
			return err
		}
		if len(refs) != 0 {
			return errors.BadRequest("inventory.STATUS_INVALID", "已发奖的卡密不能修改")
		}
		eligible := card.And(card.IDIn(ids...), card.ProductID(p.ID), card.SubsiteID(p.SubsiteID),
			card.Or(card.OrderIDIsNil(), card.OrderID(0)), card.LockedAtIsNil(), card.UsedAtIsNil())
		n, err := c.Card.Update().Where(eligible, card.StatusEQ(from)).SetStatus(to).Save(ctx)
		if err != nil || n == len(ids) {
			return err
		}
		// 单张接口允许重复请求。批量操作有任意一张状态变化时回滚全部更新。
		if allowRetry {
			ok, err := c.Card.Query().Where(eligible, card.StatusEQ(to)).Exist(ctx)
			if err != nil || ok {
				return err
			}
		}
		return errors.BadRequest("inventory.STATUS_INVALID", "卡密归属或状态已变化，本次未修改，请刷新后重试")
	})
	if err != nil {
		return nil, err
	}
	return &emptypb.Empty{}, nil
}
