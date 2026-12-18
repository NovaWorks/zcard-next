package payment

import (
	"context"
	"fmt"

	adminv1 "github.com/NovaWorks/zcard-next/server/api/admin/v1"
	"github.com/NovaWorks/zcard-next/server/internal/data"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/payment"
	"github.com/NovaWorks/zcard-next/server/internal/mods/payment/adapter"
	"github.com/NovaWorks/zcard-next/server/internal/platform/tenancy"
	"github.com/go-kratos/kratos/v3/errors"
)

type mpayInspector interface {
	TestApplication(context.Context, adapter.MPayConfig) error
	Orders(context.Context, adapter.MPayConfig, int) ([]adapter.MPayOrder, error)
}

// Only use stored credentials, including when testing a disabled channel.
func (s *AdminPaymentService) mpayInspector(ctx context.Context, id uint64) (mpayInspector, adapter.MPayConfig, error) {
	var cfg adapter.MPayConfig
	ch, err := data.Client(ctx, s.data).PaymentChannel.Get(ctx, id)
	if err != nil && !ent.IsNotFound(err) {
		return nil, cfg, err
	}
	if ch == nil || ch.Driver != "mpay" || ch.SubsiteID != tenancy.FromContext(ctx).SubsiteID || !ch.DeletedAt.IsZero() {
		return nil, cfg, errors.NotFound("payment.NOT_FOUND", "MPAY 渠道不存在")
	}
	cfg, err = adapter.ParseMPayConfig(s.repo.DecryptConfig(ch))
	if err != nil {
		return nil, cfg, errors.BadRequest("payment.CHANNEL_INVALID", "请先保存 MPAY 渠道凭据")
	}
	provider, err := s.repo.reg.Provider(ch.Driver)
	inspector, ok := provider.(mpayInspector)
	if err != nil || !ok {
		return nil, cfg, errors.BadRequest("payment.CHANNEL_UNSUPPORTED", "MPAY 查询不可用")
	}
	if _, busy := s.mpayChecks.LoadOrStore(id, struct{}{}); busy {
		return nil, cfg, errors.Conflict("payment.IN_PROGRESS", "正在查询 MPAY，请稍候")
	}
	return inspector, cfg, nil
}

func (s *AdminPaymentService) TestMPayConnection(ctx context.Context, req *adminv1.MPayChannelRequest) (*adminv1.MPayConnectionReply, error) {
	a, cfg, err := s.mpayInspector(ctx, req.GetId())
	if err != nil {
		return nil, err
	}
	defer s.mpayChecks.Delete(req.GetId())
	if err = a.TestApplication(ctx, cfg); err != nil {
		return nil, errors.BadRequest("payment.MPAY_QUERY_FAILED", err.Error())
	}
	return &adminv1.MPayConnectionReply{Pid: cfg.PID, Active: true}, nil
}

// The gateway also reports manually held or returned funds as paid. List
// results are diagnostic only and never go through the settlement path.
func (s *AdminPaymentService) ReconcileMPay(ctx context.Context, req *adminv1.MPayReconcileRequest) (*adminv1.MPayReconcileReply, error) {
	page := int(req.GetPage())
	if page == 0 {
		page = 1
	}
	if page < 1 || page > adapter.MPayMaxPage {
		return nil, errors.BadRequest("payment.INVALID_PAGE", "无效页码")
	}
	id := req.GetId()
	a, cfg, err := s.mpayInspector(ctx, id)
	if err != nil {
		return nil, err
	}
	defer s.mpayChecks.Delete(id)
	rows, err := a.Orders(ctx, cfg, page)
	if err != nil {
		return nil, errors.BadRequest("payment.MPAY_QUERY_FAILED", err.Error())
	}
	res := &adminv1.MPayReconcileReply{HasMore: len(rows) == adapter.MPayPageSize && page < adapter.MPayMaxPage}
	if len(rows) == 0 {
		return res, nil
	}
	refs := make([]string, len(rows))
	for i, row := range rows {
		refs[i] = row.Ref
	}
	local, err := data.Client(ctx, s.data).Payment.Query().Where(payment.ChannelID(id), payment.DriverSnapshot("mpay"), payment.SubsiteID(tenancy.FromContext(ctx).SubsiteID), payment.GatewayOrderRefIn(refs...)).All(ctx)
	if err != nil {
		return nil, err
	}
	byRef := map[string]*ent.Payment{}
	for _, p := range local {
		byRef[p.GatewayOrderRef] = p
	}
	for _, row := range rows {
		res.Items = append(res.Items, compareMPay(byRef[row.Ref], row))
	}
	return res, nil
}

func compareMPay(p *ent.Payment, row adapter.MPayOrder) *adminv1.MPayComparison {
	// A PID can be shared. Suppress all details from other channels or stores.
	if p == nil {
		return &adminv1.MPayComparison{Result: "unmatched"}
	}
	cents := mpayCents(p)
	price := pricingOf(p)
	v := &adminv1.MPayComparison{
		MerchantRef: row.Ref, TradeNo: row.Trade, Method: row.Type,
		Money: row.Money, Paid: *row.Status == 1,
		PaymentId: p.ID, LocalStatus: string(p.Status),
		ExpectedMoney: fmt.Sprintf("%d.%02d", cents/100, cents%100),
	}
	switch {
	case v.ExpectedMoney != row.Money || !mpayPriceValid(p, price):
		v.Result = "amount_mismatch"
	case p.ChannelOrderNo != "" && p.ChannelOrderNo != row.Trade:
		v.Result = "trade_mismatch"
	case row.Type != "" && !mpayMethodMatches(p, price.Method, row.Type):
		v.Result = "method_mismatch"
	case p.ReviewReason != "":
		v.Result = "review"
	case v.Paid && p.Status == payment.StatusPending:
		v.Result = "paid_pending"
	case v.Paid != (p.Status == payment.StatusSuccess):
		v.Result = "status_conflict"
	case v.Paid:
		v.Result = "matched"
	default:
		v.Result = "unpaid"
	}
	return v
}
