package procurement

// 管理面 API（）：采购单列表/详情/手动重试/手动标记完成。

import (
	"context"
	"errors"
	"github.com/NovaWorks/zcard-next/server/internal/platform/upstreamsource"

	adminv1 "github.com/NovaWorks/zcard-next/server/api/admin/v1"
	"github.com/NovaWorks/zcard-next/server/internal/data"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/procurementorder"

	"google.golang.org/protobuf/types/known/emptypb"
)

// AdminProcurementService 管理面采购服务。
type AdminProcurementService struct {
	adminv1.UnimplementedAdminProcurementServiceServer
	repo *ProcureRepo
	svc  *ProcureService
}

// NewAdminProcurementService 构造。
func NewAdminProcurementService(repo *ProcureRepo, svc *ProcureService) *AdminProcurementService {
	return &AdminProcurementService{repo: repo, svc: svc}
}

// ListProcurements 列表。
func (s *AdminProcurementService) ListProcurements(ctx context.Context, req *adminv1.ListProcurementsRequest) (*adminv1.ListProcurementsReply, error) {
	page, pageSize := procurePageParams(req.GetPage(), req.GetPageSize())
	rows, total, err := s.repo.List(ctx, req.GetStatus(), page, pageSize, req.GetOrderNo())
	if err != nil {
		return nil, err
	}
	sources, err := data.ProcurementSources(ctx, data.Client(ctx, s.repo.data), rows)
	if err != nil {
		return nil, err
	}
	reply := &adminv1.ListProcurementsReply{Total: int64(total), Page: int32(page), PageSize: int32(pageSize)}
	for _, po := range rows {
		item := s.toProto(ctx, po)
		item.UpstreamSource = upstreamsource.Proto(sources[po.ID])
		reply.Procurements = append(reply.Procurements, item)
	}
	return reply, nil
}

// GetProcurement 详情。
func (s *AdminProcurementService) GetProcurement(ctx context.Context, req *adminv1.GetProcurementRequest) (*adminv1.ProcurementOrder, error) {
	po, err := s.repo.Get(ctx, req.GetId())
	if err != nil {
		return nil, err
	}
	return s.detail(ctx, po)
}

// RetryProcurement 恢复本地交付或查询已有上游订单。
func (s *AdminProcurementService) RetryProcurement(ctx context.Context, req *adminv1.RetryProcurementRequest) (*adminv1.ProcurementOrder, error) {
	po, err := s.repo.Get(ctx, req.GetId())
	if err != nil {
		return nil, err
	}
	if req.GetRecoverAcg() {
		if err := s.svc.recoverACG(ctx, po); err != nil {
			return nil, err
		}
		return s.GetProcurement(ctx, &adminv1.GetProcurementRequest{Id: po.ID})
	}
	switch string(po.Status) {
	case "rejected", "refunding", "refunded", "manual":
		return nil, errors.New("procurement.ALREADY_TERMINAL: 采购单已终态")
	}
	// 有采购回执时只恢复本地交付；没有回执时仅查询上游，绝不重新购买。
	if err := s.svc.pollOne(ctx, req.GetId(), false); err != nil {
		return nil, err
	}
	po, err = s.repo.Get(ctx, req.GetId())
	if err != nil {
		return nil, err
	}
	return s.toProto(ctx, po), nil
}

// MarkProcurementManual 停止自动采购并转人工，后续通过订单人工补发完成交付。
func (s *AdminProcurementService) MarkProcurementManual(ctx context.Context, req *adminv1.MarkProcurementManualRequest) (*adminv1.ProcurementOrder, error) {
	po, err := s.repo.Get(ctx, req.GetId())
	if err != nil {
		return nil, err
	}
	if string(po.Status) == "manual" {
		return s.toProto(ctx, po), nil
	}
	if err := s.repo.MarkManual(ctx, req.GetId(), orEmpty(req.GetRemark(), "管理员手动转人工")); err != nil {
		return nil, err
	}
	po, _ = s.repo.Get(ctx, req.GetId())
	return s.toProto(ctx, po), nil
}

// toProto 转协议（含采购项信息）。
func (s *AdminProcurementService) toProto(ctx context.Context, po *ent.ProcurementOrder) *adminv1.ProcurementOrder {
	out := &adminv1.ProcurementOrder{
		Id:               po.ID,
		OrderItemId:      po.OrderItemID,
		ConnectionId:     po.ConnectionID,
		UpstreamOrderId:  po.UpstreamOrderID,
		Status:           string(po.Status),
		FailStrategy:     string(po.FailStrategy),
		RetryCount:       po.RetryCount,
		DedupeKey:        po.DedupeKey,
		TraceId:          po.TraceID,
		LastError:        po.LastError,
		UpstreamRefundId: po.UpstreamRefundID,
		CreatedAt:        po.CreatedAt.Unix(),
		UpdatedAt:        po.UpdatedAt.Unix(),
	}
	if !po.NextRetryAt.IsZero() {
		out.NextRetryAt = po.NextRetryAt.Unix()
	}
	if !po.LastPollAt.IsZero() {
		out.LastPollAt = po.LastPollAt.Unix()
	}
	if oi, err := s.repo.OrderItemInfo(ctx, po.OrderItemID); err == nil {
		if o, e := data.Client(ctx, s.repo.data).Order.Get(ctx, oi.OrderID); e == nil {
			out.ProductId = oi.ProductID
			out.ProductName = oi.ProductName
			out.SkuName = oi.SkuName
			out.OrderNo = o.OrderNo
			out.OrderStatus = string(o.Status)
			if count, e := s.repo.deliveredCount(ctx, po.OrderItemID, oi.Quantity); e == nil {
				out.DeliveredQuantity = int32(count)
				out.DeliveryIncomplete = count < int(oi.Quantity) && (out.OrderStatus == "paid" || out.OrderStatus == "fulfilling" || out.OrderStatus == "partially_delivered")
			}
		}
	}
	// 采购项（数量/成本/到手卡密行数）
	if item, err := s.repo.ItemByProcurement(ctx, po.ID); err == nil {
		out.ItemQuantity = item.Quantity
		out.ItemUnitCost = item.UnitCost
		out.ReceivedCards = int32(len(item.ReceivedContent))
	}
	return out
}

func procurePageParams(page, pageSize int32) (int, int) {
	p := int(page)
	if p < 1 {
		p = 1
	}
	ps := int(pageSize)
	if ps < 1 {
		ps = 20
	}
	if ps > 100 {
		ps = 100
	}
	return p, ps
}

func orEmpty(v, def string) string {
	if v == "" {
		return def
	}
	return v
}

// 编译期保证：procurementorder 包被引用（状态过滤语义）。
var _ = procurementorder.StatusPending
var _ = emptypb.Empty{}
