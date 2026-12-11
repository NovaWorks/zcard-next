package order

// 订单 API（；storefront 下单 + admin 管理，薄 transport）。

import (
	"context"
	"encoding/json"
	stderrors "errors"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/refundorder"
	couponport "github.com/NovaWorks/zcard-next/server/internal/mods/coupon/port"
	"github.com/NovaWorks/zcard-next/server/internal/platform/checkoutguard"
	"github.com/NovaWorks/zcard-next/server/internal/platform/sanitize"
	"github.com/NovaWorks/zcard-next/server/internal/platform/upstreamsource"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	adminv1 "github.com/NovaWorks/zcard-next/server/api/admin/v1"
	storefrontv1 "github.com/NovaWorks/zcard-next/server/api/storefront/v1"
	"github.com/NovaWorks/zcard-next/server/internal/data"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/order"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/orderamountline"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/orderitem"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/orderstatusevent"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/payment"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/predicate"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/product"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/supplyconnection"
	"github.com/NovaWorks/zcard-next/server/internal/mods/captcha"
	"github.com/NovaWorks/zcard-next/server/internal/mods/identity"
	notifyport "github.com/NovaWorks/zcard-next/server/internal/mods/notify/port"
	"github.com/NovaWorks/zcard-next/server/internal/platform/money"
	"github.com/NovaWorks/zcard-next/server/internal/platform/orderaccess"
	"github.com/NovaWorks/zcard-next/server/internal/platform/tenancy"

	"github.com/go-kratos/kratos/v3/errors"
	"github.com/go-kratos/kratos/v3/transport"
	khttp "github.com/go-kratos/kratos/v3/transport/http"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/emptypb"
)

// ── storefront ──

// StoreOrderService 顾客下单服务。
type StoreOrderService struct {
	storefrontv1.UnimplementedStoreOrderServiceServer
	uc             *OrderUsecase
	captcha        *captcha.Service // 图形验证码（captcha_order 场景）
	recoverySender notifyport.Sender
}

func (s *StoreOrderService) SetRecoverySender(sender notifyport.Sender) { s.recoverySender = sender }

// NewStoreOrderService 构造。
func NewStoreOrderService(uc *OrderUsecase, cap *captcha.Service) *StoreOrderService {
	return &StoreOrderService{uc: uc, captcha: cap}
}

// CreateOrder 下单。
func (s *StoreOrderService) CreateOrder(ctx context.Context, req *storefrontv1.CreateOrderRequest) (*storefrontv1.CreateOrderReply, error) {
	return s.createOrder(ctx, req, false)
}
func (s *StoreOrderService) QuoteOrder(ctx context.Context, req *storefrontv1.CreateOrderRequest) (*storefrontv1.CreateOrderReply, error) {
	return s.createOrder(ctx, req, true)
}
func (s *StoreOrderService) createOrder(ctx context.Context, req *storefrontv1.CreateOrderRequest, quote bool) (*storefrontv1.CreateOrderReply, error) {
	if len(req.GetItems()) == 0 {
		return nil, errors.BadRequest("order.EMPTY_ITEMS", "订单项不能为空")
	}
	items := make([]OrderItemInput, 0, len(req.GetItems()))
	for _, it := range req.GetItems() {
		if it.GetProductId() == 0 || it.GetQuantity() <= 0 {
			return nil, errors.BadRequest("order.INVALID_ITEM", "商品 ID 与数量必填")
		}
		items = append(items, OrderItemInput{
			CardSelection: it.GetCardSelection(), ProductID: it.GetProductId(), SkuID: it.GetSkuId(), Quantity: it.GetQuantity(), ControlAnswers: it.ControlAnswers,
		})
	}
	// 登录态绑定买家（userAuthMiddleware 注入的 claims；0=游客单）
	var userID uint64
	claims := identity.ClaimsFromContext(ctx)
	if claims != nil {
		userID = claims.Subject
	}
	input := CreateOrderInput{
		SMSQuoteID: req.SmsQuoteId,
		QuoteOnly:  quote, QuoteKey: req.QuoteKey, ShippingAddress: req.ShippingAddress,
		Items: items, UserID: userID, GuestContact: req.GetGuestContact(),
		QueryPassword: req.GetQueryPassword(), Contact: req.GetContact(),
		CouponCode: req.GetCouponCode(), ControlAnswers: req.GetControlAnswers(),
		UsePoints: req.GetUsePoints(),
		RefCode:   req.GetRefCode(),
		// ：Idempotency-Key 头（同 key 双击返回首单，）
		IdempotencyKey: idempotencyKeyFromContext(ctx),
	}
	input.SubsiteID = tenancy.FromContext(ctx).SubsiteID
	if replay, e := s.uc.ReplayOrder(ctx, input); e != nil {
		return nil, mapOrderErr(e)
	} else if replay != nil {
		return &storefrontv1.CreateOrderReply{PointsTotal: replay.PointsTotal, OrderNo: replay.OrderNo, TotalCents: replay.TotalCents, ShippingCents: replay.ShippingCents, ShippingCollect: replay.ShippingCollect, ExpiresAt: replay.ExpiresAt.Unix(), OrderAccessToken: replay.OrderAccessToken}, nil
	}
	if err := s.uc.requireGuestCheckout(ctx, userID); err != nil {
		return nil, err
	}
	if !quote && s.captcha != nil && claims == nil {
		if err := s.captcha.VerifyScene(ctx, captcha.SceneOrder, req.GetCaptchaId(), req.GetCaptchaCode()); err != nil {
			return nil, err
		}
	}
	res, err := s.uc.CreateOrder(ctx, input)
	if err != nil {
		return nil, mapOrderErr(err)
	}
	return &storefrontv1.CreateOrderReply{PointsTotal: res.PointsTotal,
		OrderNo: res.OrderNo, TotalCents: res.TotalCents, ShippingCents: res.ShippingCents, ShippingCollect: res.ShippingCollect, QuoteKey: res.QuoteKey, ExpiresAt: res.ExpiresAt.Unix(), OrderAccessToken: res.OrderAccessToken,
	}, nil
}

// GetOrder 查单（单号+密码）。
// 取货三重门之一二（ 补全）：查询密码 或 登录态本人——登录态本人免密码。
func (s *StoreOrderService) GetOrder(ctx context.Context, req *storefrontv1.GetOrderRequest) (*storefrontv1.GetOrderReply, error) {
	token := req.GetOrderAccessToken()
	if token == "" {
		if tr, ok := transport.FromServerContext(ctx); ok {
			token = tr.RequestHeader().Get("X-Order-Access-Token")
		}
	}
	o, err := s.uc.GetByOrderNo(ctx, req.GetOrderNo())
	if ent.IsNotFound(err) {
		if token != "" {
			return nil, orderaccess.Required(ctx)
		}
		return nil, orderaccess.PublicError(orderaccess.Verify(ctx, s.uc.Gate, req.GetOrderNo(), "", req.GetQueryPassword(), orderClientIP(ctx)))
	}
	if err != nil {
		return nil, errors.InternalServer("order.GET_FAILED", "查询失败")
	}
	if o.SubsiteID != tenancy.FromContext(ctx).SubsiteID {
		if token != "" {
			return nil, orderaccess.Required(ctx)
		}
		return nil, orderaccess.PublicError(orderaccess.Verify(ctx, s.uc.Gate, req.GetOrderNo(), "", req.GetQueryPassword(), orderClientIP(ctx)))
	}
	// 登录态本人：免查询密码（密码错与单号不存在对外表现一致的纪律不破坏——
	// 非本人登录态不泄露订单存在性，仍走密码校验路径）
	claims := identity.ClaimsFromContext(ctx)
	isOwner := claims != nil && o.UserID != 0 && claims.Subject == o.UserID
	if !isOwner && !orderaccess.VerifyToken(o.OrderAccessTokenHash, o.SubsiteID, o.OrderNo, token) {
		if (o.OrderAccessTokenHash != "" || token != "") && req.GetQueryPassword() == "" {
			return nil, orderaccess.Required(ctx)
		} else {
			// 查询密码校验（三重门之一：设置则必须匹配；错误与单号不存在表现一致）
			if err := orderaccess.Verify(ctx, s.uc.Gate, o.OrderNo, o.QueryPasswordHash, req.GetQueryPassword(), orderClientIP(ctx)); err != nil {
				return nil, orderaccess.PublicError(err)
			}
		}
	}
	reply := &storefrontv1.GetOrderReply{Currency: historicalOrderCurrency(o),
		ShippingStatus: o.ShippingStatus, ShippingCents: o.ShippingAmount, ShippingAddress: o.ShippingAddress, CommerceVersion: o.CommerceVersion,
		OrderNo: o.OrderNo, Status: string(o.Status), TotalCents: o.TotalAmount, TotalAmount: money.FormatUnits(money.ResolveUnits(o.TotalUnits, o.TotalAmount)),
		CreatedAt: o.CreatedAt.Unix(),
	}
	paid, payErr := data.Client(ctx, s.uc.Data).Payment.Query().Where(payment.OrderID(o.ID), payment.StatusEQ(payment.StatusSuccess), payment.ReviewReasonEQ("")).Order(ent.Asc(payment.FieldID)).First(ctx)
	if payErr != nil && !ent.IsNotFound(payErr) {
		return nil, payErr
	}
	if payErr == nil {
		reply.PaidTotalCents = paid.Amount
		reply.PaidTotalAmount = money.FormatUnits(money.ResolveUnits(paid.AmountUnits, paid.Amount))
		reply.PaidFeeCents = paid.Fee
	}
	if !o.ExpiredAt.IsZero() {
		reply.ExpiresAt = o.ExpiredAt.Unix()
	}
	reply.ShipmentsJson, err = data.ShipmentsJSON(ctx, s.uc.Data, o.ID)
	if err != nil {
		return nil, err
	}
	// 子项
	items, err := data.Client(ctx, s.uc.Data).OrderItem.Query().Where(orderitem.OrderID(o.ID)).All(ctx)
	if err != nil {
		return nil, errors.InternalServer("order.GET_FAILED", "读取订单商品失败")
	}
	summaries, err := data.OrderProductSummaries(ctx, s.uc.Data, []*ent.Order{o})
	if err != nil {
		return nil, errors.InternalServer("order.GET_FAILED", "读取订单商品失败")
	}
	names := map[uint64]string{}
	for _, item := range summaries[o.ID] {
		names[item.ProductID] = item.Name
	}
	for _, it := range items {
		name := it.ProductName
		if name == "" {
			name = names[it.ProductID]
		}
		if it.DeliveryKind == "sms_activation" {
			name, _ = sanitize.SMSPublicContent("sms_channel", name, "")
		}
		if it.SkuName != "" {
			name += " / " + it.SkuName
		}
		formAnswers := it.FormAnswers
		if it.DeliveryKind == "social_service" && (isOwner || o.UserID == 0) {
			formAnswers, err = s.uc.socialOrderAnswers(it)
			if err != nil {
				return nil, errors.InternalServer("order.GET_FAILED", "读取下单资料失败")
			}
		}
		reply.Items = append(reply.Items, &storefrontv1.OrderItemReply{
			ShippingCollect: shippingCollectProducts(o)[strconv.FormatUint(it.ProductID, 10)] == true,
			Amount:          money.FormatUnits(money.ResolveUnits(it.AmountUnits, it.Amount)), PaidAmount: money.FormatUnits(money.ResolveUnits(it.PaidUnits, it.PaidAmount)), RefundedAmount: money.FormatUnits(money.ResolveUnits(it.RefundedUnits, it.RefundedAmount)),
			DeliveryKind: it.DeliveryKind, SmsProduct: it.SmsProduct, GoodsType: it.GoodsType, PaidCents: it.PaidAmount, ShippingCents: it.ShippingAmount, ShippedQuantity: it.ShippedQuantity, ReceivedQuantity: it.ReceivedQuantity, CanceledQuantity: it.CanceledQuantity, ReturnedQuantity: it.ReturnedQuantity, Id: it.ID, ProductId: it.ProductID, ProductName: name, Quantity: it.Quantity, UnitPriceCents: it.UnitPrice, AmountCents: it.Amount, SkuName: it.SkuName, FulfillmentType: string(it.FulfillmentType), FulfillmentStatus: it.FulfillmentStatus, FormAnswersJson: answersJSON(formAnswers),
		})
	}
	refunds, e := data.Client(ctx, s.uc.Data).RefundOrder.Query().Where(refundorder.OrderID(o.ID), refundorder.StatusEQ(refundorder.StatusSucceeded)).All(ctx)
	if e != nil {
		return nil, e
	}
	var refundedUnits int64
	for _, rf := range refunds {
		refundedUnits += money.ResolveUnits(rf.AmountUnits, rf.Amount)
		reply.RefundedAmount = money.FormatUnits(refundedUnits)
		reply.RefundedCents += rf.Amount
		reply.RefundedFeeCents += rf.FeeAmount
	}
	return reply, nil
}

// ListMyOrders 我的订单（登录态； 补全）。
func (s *StoreOrderService) ListMyOrders(ctx context.Context, req *storefrontv1.ListMyOrdersRequest) (*storefrontv1.ListMyOrdersReply, error) {
	claims := identity.ClaimsFromContext(ctx)
	if claims == nil {
		return nil, errors.Unauthorized("identity.UNAUTHORIZED", "未登录")
	}
	rows, total, err := s.uc.ListUserOrders(ctx, claims.Subject, req.GetStatus(), int(req.GetPage()), int(req.GetPageSize()))
	if err != nil {
		return nil, errors.InternalServer("order.LIST_FAILED", "查询失败")
	}
	summaries, err := data.OrderProductSummaries(ctx, s.uc.Data, rows)
	if err != nil {
		return nil, errors.InternalServer("order.LIST_FAILED", "读取订单商品失败")
	}
	reply := &storefrontv1.ListMyOrdersReply{Total: total}
	for _, o := range rows {
		item := &storefrontv1.MyOrderItem{Currency: historicalOrderCurrency(o), TotalAmount: money.FormatUnits(money.ResolveUnits(o.TotalUnits, o.TotalAmount)), ShippingStatus: o.ShippingStatus,
			OrderNo: o.OrderNo, Status: string(o.Status), TotalCents: o.TotalAmount,
		}
		names := []string{}
		for _, line := range o.Edges.Items {
			item.ItemCount += line.Quantity
			name := line.ProductName
			if name == "" {
				name = "商品"
				for _, summary := range summaries[o.ID] {
					if summary.ProductID == line.ProductID {
						name = summary.Name
						break
					}
				}
			}
			if line.DeliveryKind == "sms_activation" {
				name, _ = sanitize.SMSPublicContent("sms_channel", name, "")
			}
			if line.SkuName != "" {
				name += " · " + line.SkuName
			}
			if line.DeliveryKind == "social_service" {
				fields, err := s.uc.socialOrderAnswers(line)
				if err != nil {
					return nil, errors.InternalServer("order.LIST_FAILED", "读取下单资料失败")
				}
				for _, field := range fields {
					if field["id"] == "link" && field["type"] == "url" {
						item.TargetLink = field["value"]
						break
					}
				}
			}
			names = append(names, name)
			if line.FulfillmentType == "manual" && (line.FulfillmentStatus == "pending" || line.FulfillmentStatus == "delivering") {
				item.ManualPendingCount++
			}
		}
		item.ProductSummary = strings.Join(names, "、")
		if !o.CreatedAt.IsZero() {
			item.CreatedAt = o.CreatedAt.Unix()
		}
		if !o.ExpiredAt.IsZero() {
			item.ExpiredAt = o.ExpiredAt.Unix()
		}
		reply.Orders = append(reply.Orders, item)
	}
	return reply, nil
}

// ListGuestOrders 游客按下单联系方式查订单列表（邮箱/手机号）。
// 安全口径：仅游客单（user_id 空）；精简信息（单号/状态/金额/时间——无卡密）；
// 卡密仍需逐单查询密码（fetchDelivery 三重门）；查不到返回空列表（防枚举与
// 查询不存在表现一致）；限最近 20 条。
func (s *StoreOrderService) ListGuestOrders(ctx context.Context, req *storefrontv1.ListGuestOrdersRequest) (*storefrontv1.ListGuestOrdersReply, error) {
	contact := strings.TrimSpace(req.GetContact())
	if contact == "" || len(contact) > 255 {
		return nil, errors.BadRequest("order.CONTACT_INVALID", "请输入下单时留的邮箱或手机号")
	}
	rows, err := data.Client(ctx, s.uc.Data).Order.Query().
		Where(
			order.SubsiteID(tenancy.FromContext(ctx).SubsiteID),
			// 游客单：user_id NULL 或 0（历史写入两种形态并存）
			order.Or(order.UserIDIsNil(), order.UserID(0)),
			order.Or(order.Contact(contact), order.GuestContact(contact)),
		).
		Order(ent.Desc(order.FieldID)).
		Limit(20).
		All(ctx)
	if err != nil {
		return nil, errors.InternalServer("order.LIST_FAILED", "查询失败")
	}
	reply := &storefrontv1.ListGuestOrdersReply{}
	for _, o := range rows {
		item := &storefrontv1.GuestOrderItem{Currency: historicalOrderCurrency(o), TotalAmount: money.FormatUnits(money.ResolveUnits(o.TotalUnits, o.TotalAmount)),
			OrderNo: o.OrderNo, Status: string(o.Status), TotalCents: o.TotalAmount,
			CreatedAt: o.CreatedAt.Unix(), ExpiresAt: o.ExpiredAt.Unix(),
		}
		reply.Orders = append(reply.Orders, item)
	}
	return reply, nil
}

// CancelMyOrder 取消本人待支付订单（ 补全；锁卡释放 + 返券）。
func (s *StoreOrderService) CancelMyOrder(ctx context.Context, req *storefrontv1.CancelMyOrderRequest) (*emptypb.Empty, error) {
	claims := identity.ClaimsFromContext(ctx)
	if claims == nil {
		return nil, errors.Unauthorized("identity.UNAUTHORIZED", "未登录")
	}
	o, err := s.uc.GetByOrderNo(ctx, req.GetOrderNo())
	if ent.IsNotFound(err) {
		return nil, errors.NotFound("order.NOT_FOUND", "订单不存在")
	}
	if err != nil {
		return nil, errors.InternalServer("order.GET_FAILED", "查询失败")
	}
	if o.UserID == 0 || o.UserID != claims.Subject {
		return nil, errors.NotFound("order.NOT_FOUND", "订单不存在") // 非本人不泄露存在性
	}
	if err := s.uc.CancelOrder(ctx, req.GetOrderNo(), "用户取消", "user", claims.Subject); err != nil {
		return nil, mapOrderErr(err)
	}
	return &emptypb.Empty{}, nil
}

// idempotencyKeyFromContext 读 Idempotency-Key 头（）。
func idempotencyKeyFromContext(ctx context.Context) string {
	if tr, ok := transport.FromServerContext(ctx); ok {
		return tr.RequestHeader().Get("Idempotency-Key")
	}
	return ""
}

// ── admin ──

// AdminOrderService 订单管理服务。
type AdminOrderService struct {
	adminv1.UnimplementedAdminOrderServiceServer
	uc   *OrderUsecase
	data *data.Data
}

// NewAdminOrderService 构造。
func NewAdminOrderService(uc *OrderUsecase, d *data.Data) *AdminOrderService {
	return &AdminOrderService{uc: uc, data: d}
}

// ListOrders 订单列表。
func (s *AdminOrderService) ListOrders(ctx context.Context, req *adminv1.ListOrdersRequest) (*adminv1.ListOrdersReply, error) {
	tc := tenancy.FromContext(ctx)
	limit := req.GetLimit()
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	keyword := strings.TrimSpace(req.GetKeyword())
	if utf8.RuneCountInString(keyword) > 150 {
		return nil, errors.BadRequest("order.INVALID_KEYWORD", "搜索关键词不能超过 150 个字符")
	}
	var filters []predicate.Order
	if req.ShippingStatus != "" {
		filters = append(filters, order.ShippingStatus(req.ShippingStatus))
	}
	if req.GetProductId() > 0 {
		filters = append(filters, order.HasItemsWith(orderitem.ProductID(req.GetProductId())))
	}
	if req.GetStartTime() != 0 || req.GetEndTime() != 0 {
		if req.GetStartTime() <= 0 || req.GetEndTime() <= req.GetStartTime() || req.GetEndTime()-req.GetStartTime() > 366*86400 {
			return nil, errors.BadRequest("order.INVALID_RANGE", "时间范围须在 1 至 366 天内")
		}
		start, end := time.Unix(req.GetStartTime(), 0).UTC(), time.Unix(req.GetEndTime(), 0).UTC()
		switch req.GetTimeField() {
		case "", "created":
			filters = append(filters, order.CreatedAtGTE(start), order.CreatedAtLT(end))
		case "paid":
			filters = append(filters, order.PaidAtGTE(start), order.PaidAtLT(end))
		default:
			return nil, errors.BadRequest("order.INVALID_RANGE", "不支持的时间类型")
		}
	}
	if req.GetChannelId() > 0 || req.GetChannelCode() != "" {
		ps := []predicate.Payment{payment.StatusEQ(payment.StatusSuccess), payment.ReviewReasonEQ(""), payment.SubsiteID(tc.SubsiteID)}
		if req.GetChannelId() > 0 {
			ps = append(ps, payment.ChannelID(req.GetChannelId()))
		} else {
			ps = append(ps, payment.ChannelID(0), payment.Channel(req.GetChannelCode()))
		}
		filters = append(filters, order.HasPaymentsWith(ps...))
	}
	rows, err := s.uc.ListOrders(ctx, tc.SubsiteID, req.GetStatus(), req.GetCursor(), limit, keyword, filters...)
	if err != nil {
		return nil, errors.InternalServer("order.LIST_FAILED", "读取订单失败")
	}
	summaries, err := data.OrderProductSummaries(ctx, s.uc.Data, rows)
	if err != nil {
		return nil, errors.InternalServer("order.LIST_FAILED", "读取订单商品失败")
	}
	reply := &adminv1.ListOrdersReply{}
	for _, o := range rows {
		pb := toAdminOrderPB(o, nil, nil, nil, nil, nil)
		for _, it := range summaries[o.ID] {
			pb.Items = append(pb.Items, &adminv1.AdminOrderItem{ProductId: it.ProductID, SkuId: it.SkuID, Name: it.Name, SkuName: it.SkuName, Quantity: it.Quantity})
		}
		reply.Orders = append(reply.Orders, pb)
	}
	if len(rows) == int(limit) {
		reply.NextCursor = rows[len(rows)-1].ID
	}
	return reply, nil
}

// GetOrder 订单详情（含金额行+状态事件）。
func (s *AdminOrderService) GetOrder(ctx context.Context, req *adminv1.GetAdminOrderRequest) (*adminv1.AdminOrder, error) {
	o, err := s.uc.GetByOrderNo(ctx, req.GetOrderNo())
	if ent.IsNotFound(err) {
		return nil, errors.NotFound("order.NOT_FOUND", "订单不存在")
	}
	if err != nil {
		return nil, errors.InternalServer("order.GET_FAILED", "查询失败")
	}
	client := data.Client(ctx, s.data)
	items, _ := client.OrderItem.Query().Where(orderitem.OrderID(o.ID)).All(ctx)
	lines, _ := client.OrderAmountLine.Query().Where(orderamountline.OrderID(o.ID)).
		Order(ent.Asc(orderamountline.FieldSeq)).All(ctx)
	events, _ := client.OrderStatusEvent.Query().Where(orderstatusevent.OrderID(o.ID)).
		Order(ent.Asc(orderstatusevent.FieldCreatedAt), ent.Asc(orderstatusevent.FieldID)).All(ctx)
	// 商品/上游联查（ 修复：订单详情展示自营/上游渠道/链接/成本——老项目同款信息区）
	products, connections := s.loadItemUpstream(ctx, items)
	out := toAdminOrderPB(o, items, lines, events, products, connections)
	sources, err := data.OrderItemSources(ctx, client, items)
	if err != nil {
		return nil, err
	}
	for _, it := range out.Items {
		source := sources[it.Id]
		it.UpstreamSource = upstreamsource.Proto(source)
		it.IsSelf = source["kind"] == "self"
		it.UpstreamSourceId = 0
		it.UpstreamSourceName = ""
		it.UpstreamDriver = ""
		it.UpstreamProductCode = ""
		it.UpstreamUrl = ""
		if it.UpstreamSource != nil {
			f := it.UpstreamSource.GetFields()
			it.UpstreamSourceId, _ = strconv.ParseUint(f["connection_id"].GetStringValue(), 10, 64)
			it.UpstreamSourceName = f["connection_name"].GetStringValue()
			it.UpstreamDriver = f["driver"].GetStringValue()
			it.UpstreamProductCode = f["product_code"].GetStringValue()
			it.UpstreamUrl = f["website_url"].GetStringValue()
		}
	}
	out.ShipmentsJson, err = data.ShipmentsJSON(ctx, s.data, o.ID)
	if err != nil {
		return nil, err
	}
	refunds, err := client.RefundOrder.Query().Where(refundorder.OrderID(o.ID), refundorder.StatusEQ(refundorder.StatusSucceeded)).All(ctx)
	if err != nil {
		return nil, errors.InternalServer("order.REFUND_QUERY_FAILED", "读取退款金额失败")
	}
	var refundUnits int64
	for _, r := range refunds {
		refundUnits += money.ResolveUnits(r.AmountUnits, r.Amount)
		out.RefundedAmount = money.FormatUnits(refundUnits)
		out.RefundedCents += r.Amount
		out.RefundedFeeCents += r.FeeAmount
	}
	paid, payErr := client.Payment.Query().Where(payment.OrderID(o.ID), payment.StatusEQ(payment.StatusSuccess), payment.ReviewReasonEQ("")).Order(ent.Asc(payment.FieldID)).First(ctx)
	if payErr != nil && !ent.IsNotFound(payErr) {
		return nil, payErr
	}
	if payErr == nil {
		out.PaidTotalCents = paid.Amount
		out.PaidTotalAmount = money.FormatUnits(money.ResolveUnits(paid.AmountUnits, paid.Amount))
		out.PaidFeeCents = paid.Fee
	}
	return out, nil
}

// loadItemUpstream 批量联查订单项的商品与上游货源连接（软外键——无 ent edge）。
func (s *AdminOrderService) loadItemUpstream(ctx context.Context, items []*ent.OrderItem) (map[uint64]*ent.Product, map[uint64]*ent.SupplyConnection) {
	products := map[uint64]*ent.Product{}
	connIDs := map[uint64]bool{}
	if len(items) > 0 {
		ids := make([]uint64, 0, len(items))
		for _, it := range items {
			ids = append(ids, it.ProductID)
		}
		rows, _ := data.Client(ctx, s.data).Product.Query().
			Where(product.IDIn(ids...)).All(ctx)
		for _, pr := range rows {
			products[pr.ID] = pr
			if pr.UpstreamSourceID != 0 {
				connIDs[pr.UpstreamSourceID] = true
			}
		}
	}
	connections := map[uint64]*ent.SupplyConnection{}
	if len(connIDs) > 0 {
		ids := make([]uint64, 0, len(connIDs))
		for id := range connIDs {
			ids = append(ids, id)
		}
		rows, _ := data.Client(ctx, s.data).SupplyConnection.Query().
			Where(supplyconnection.IDIn(ids...)).All(ctx)
		for _, conn := range rows {
			connections[conn.ID] = conn
		}
	}
	return products, connections
}

// CancelOrder 取消。
func (s *AdminOrderService) CancelOrder(ctx context.Context, req *adminv1.CancelOrderRequest) (*emptypb.Empty, error) {
	if err := s.uc.CancelOrder(ctx, req.GetOrderNo(), req.GetReason(), "admin", 0); err != nil {
		return nil, mapOrderErr(err)
	}
	return &emptypb.Empty{}, nil
}

// ── 映射 ──

func toAdminOrderPB(o *ent.Order, items []*ent.OrderItem, lines []*ent.OrderAmountLine, events []*ent.OrderStatusEvent,
	products map[uint64]*ent.Product, connections map[uint64]*ent.SupplyConnection) *adminv1.AdminOrder {
	out := &adminv1.AdminOrder{Currency: historicalOrderCurrency(o), ShippingStatus: o.ShippingStatus, ShippingCents: o.ShippingAmount, ShippingAddress: o.ShippingAddress, CommerceVersion: o.CommerceVersion,
		Id: o.ID, OrderNo: o.OrderNo, Status: string(o.Status),
		TotalCents: o.TotalAmount, CostCents: o.Cost, TotalAmount: money.FormatUnits(money.ResolveUnits(o.TotalUnits, o.TotalAmount)), CostAmount: money.FormatUnits(money.ResolveUnits(o.CostUnits, o.Cost)),
		UserId: o.UserID, GuestContact: o.GuestContact, Contact: o.Contact,
		ClientIp:  o.ClientIP,
		CreatedAt: o.CreatedAt.Unix(),
	}
	if !o.PaidAt.IsZero() {
		out.PaidAt = o.PaidAt.Unix()
	}
	if !o.ExpiredAt.IsZero() {
		out.ExpiredAt = o.ExpiredAt.Unix()
	}
	out.ExpiryReview = o.ExpiryReview
	out.ExpiryReason = o.ExpiryReason
	out.ExpiryAttempts = o.ExpiryAttempts
	if !o.ExpiryRetryAt.IsZero() {
		out.ExpiryRetryAt = o.ExpiryRetryAt.Unix()
	}
	for _, it := range items {
		pb := &adminv1.AdminOrderItem{Amount: money.FormatUnits(money.ResolveUnits(it.AmountUnits, it.Amount)), CostAmount: money.FormatUnits(money.ResolveUnits(it.CostUnits, it.Cost)), PaidAmount: money.FormatUnits(money.ResolveUnits(it.PaidUnits, it.PaidAmount)), RefundedAmount: money.FormatUnits(money.ResolveUnits(it.RefundedUnits, it.RefundedAmount)), InventoryTracked: proto.Bool(it.InventoryTracked), GoodsType: it.GoodsType, PaidCents: it.PaidAmount, ShippingCents: it.ShippingAmount, RefundedCents: it.RefundedAmount, RefundedShippingCents: it.RefundedShipping, ShippedQuantity: it.ShippedQuantity, ReceivedQuantity: it.ReceivedQuantity, CanceledQuantity: it.CanceledQuantity, ReturnedQuantity: it.ReturnedQuantity,
			ShippingCollect: shippingCollectProducts(o)[strconv.FormatUint(it.ProductID, 10)] == true,
			FormAnswersJson: answersJSON(it.FormAnswers), AssignedAdminId: it.AssignedAdminID,
			ProductId: it.ProductID, SkuId: it.SkuID, Quantity: it.Quantity,
			UnitPriceCents: it.UnitPrice, AmountCents: it.Amount,
			Id: it.ID, FulfillmentType: string(it.FulfillmentType), FulfillmentStatus: it.FulfillmentStatus,
			SkuName: it.SkuName, CostCents: it.Cost,
		}
		// 自营/上游信息（商品快照缺失时回落商品当前态——订单详情以商品为准）
		if pr := products[it.ProductID]; pr != nil {
			pb.Name = pr.Name
			pb.IsSelf = pr.UpstreamSourceID == 0 // 0=自营
			if pr.UpstreamSourceID != 0 {
				pb.UpstreamSourceId = pr.UpstreamSourceID
				pb.UpstreamProductCode = pr.UpstreamProductCode
				if conn := connections[pr.UpstreamSourceID]; conn != nil {
					pb.UpstreamSourceName = conn.Name
					pb.UpstreamDriver = conn.Driver
					pb.UpstreamUrl = conn.BaseURL
				}
			}
		}
		if it.ProductName != "" {
			pb.Name = it.ProductName
		}
		out.Items = append(out.Items, pb)
	}
	for _, l := range lines {
		out.AmountLines = append(out.AmountLines, &adminv1.AmountLine{Amount: money.FormatUnits(money.ResolveUnits(l.AmountUnits, l.Amount)),
			Type: string(l.Type), AmountCents: l.Amount,
			SourceType: l.SourceType, SourceId: l.SourceID, Seq: l.Seq,
		})
	}
	for _, e := range events {
		out.StatusEvents = append(out.StatusEvents, &adminv1.StatusEvent{
			FromStatus: e.FromStatus, ToStatus: e.ToStatus, Event: e.Event,
			Operator: string(e.Operator), Reason: e.Reason,
			CreatedAt: e.CreatedAt.Unix(),
		})
	}
	return out
}

func mapOrderErr(err error) error {
	if checkoutguard.IsError(err) {
		return err
	}
	msg := err.Error()
	switch {
	case contains(msg, "QUOTE_CHANGED"):
		return errors.BadRequest("order.QUOTE_CHANGED", "商品或价格已变化，请重新确认金额")
	case contains(msg, "QUOTE_EXPIRED"):
		return errors.BadRequest("order.QUOTE_EXPIRED", "报价已过期，请重新确认金额")
	case contains(msg, "QUOTE_UNAVAILABLE"):
		return errors.BadRequest("order.QUOTE_UNAVAILABLE", strings.TrimPrefix(msg, "order.QUOTE_UNAVAILABLE: "))
	case contains(msg, "CONCURRENT_UPDATE"):
		return errors.Conflict("order.CONCURRENT_UPDATE", "交易状态已变化，请重试")
	case contains(msg, "PLUGIN_UNAVAILABLE"):
		return errors.ServiceUnavailable("PLUGIN_UNAVAILABLE", "购买校验暂不可用，请稍后重试")
	case msg == "LOGIN_REQUIRED":
		return errors.Unauthorized("LOGIN_REQUIRED", "请登录后购买")
	case msg == "MEMBER_LEVEL_DENIED" || msg == "SUPPLY_RESTRICTED":
		return errors.Forbidden(msg, "当前资格不可购买")
	case contains(msg, "PLUGIN_FORBIDDEN"):
		return errors.Forbidden("PLUGIN_FORBIDDEN", "资源不在当前范围")
	case contains(msg, "FORM_INVALID"):
		return errors.BadRequest("order.FORM_INVALID", strings.TrimPrefix(msg, "order.FORM_INVALID: "))
	case stderrors.Is(err, couponport.ErrFlashReserved):
		return errors.BadRequest("order.FLASH_RESERVED", "秒杀名额暂被待付款订单占用，请稍后重试")
	case stderrors.Is(err, couponport.ErrFlashSoldOut):
		return errors.BadRequest("order.FLASH_SOLD_OUT", "秒杀已抢完")
	case stderrors.Is(err, couponport.ErrFlashUserLimit):
		return errors.BadRequest("order.FLASH_USER_LIMIT", "已达到本次秒杀限购数量")
	case contains(msg, "STOCK_UNAVAILABLE"):
		return errors.BadRequest("order.STOCK_UNAVAILABLE", "暂时无法确认库存，请稍后重试")
	case contains(msg, "INSUFFICIENT"):
		return errors.BadRequest("order.INSUFFICIENT_STOCK", "库存不足")
	case contains(msg, "PRODUCT_NOT"):
		return errors.NotFound("order.PRODUCT_NOT_FOUND", "商品不存在或不可购买")
	case contains(msg, "EMPTY"):
		return errors.BadRequest("order.EMPTY_ITEMS", "订单项不能为空")
	case contains(msg, "COUPON"):
		return errors.BadRequest("order.COUPON_INVALID", "优惠券无效或不可用")
	case contains(msg, "POINTS_LOGIN"):
		return errors.Unauthorized("order.POINTS_LOGIN_REQUIRED", "积分兑换需登录")
	case contains(msg, "POINTS_MIXED"):
		return errors.BadRequest("order.POINTS_MIXED_CART", "积分兑换订单须全部为积分商品")
	case contains(msg, "POINTS"):
		return errors.BadRequest("order.POINTS_INSUFFICIENT", "积分不足")
	case contains(msg, "CANNOT_CANCEL"):
		return errors.BadRequest("order.CANNOT_CANCEL", "订单当前状态不可取消")
	case contains(msg, "TRANSITION"):
		return errors.BadRequest("order.TRANSITION_NOT_ALLOWED", "状态迁移不允许")
	case contains(msg, "NOT_FOUND"):
		return errors.NotFound("order.NOT_FOUND", "订单不存在")
	case contains(msg, "QUERY_PASSWORD_REQUIRED"):
		return errors.BadRequest("order.QUERY_PASSWORD_REQUIRED", "请设置查询密码（至少 4 位，取货时使用）")
	case contains(msg, "CONTACT_REQUIRED"), contains(msg, "CONTACT_INVALID"):
		// 透出 usecase 校验文案（含联系方式模式说明）
		if idx := strings.Index(msg, ": "); idx >= 0 && idx+2 < len(msg) {
			return errors.BadRequest("order.CONTACT_INVALID", msg[idx+2:])
		}
		return errors.BadRequest("order.CONTACT_INVALID", "请填写有效的联系方式")
	default:
		return errors.InternalServer("order.CREATE_FAILED", "下单失败")
	}
}

func contains(s, sub string) bool {
	return len(s) >= len(sub) && (s == sub || searchString(s, sub))
}

func searchString(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

func answersJSON(v []map[string]string) string { b, _ := json.Marshal(v); return string(b) }

func orderClientIP(ctx context.Context) string {
	if r, ok := khttp.RequestFromServerContext(ctx); ok {
		return r.RemoteAddr
	}
	return ""
}

func historicalOrderCurrency(o *ent.Order) string {
	if o.BaseCurrency == "" {
		return data.DefaultBaseCurrency
	}
	return o.BaseCurrency
}
