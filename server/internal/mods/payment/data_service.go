package payment

// 支付服务（；admin 渠道/支付单/退款 + storefront 创建支付 + 回调入口）。

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	stderrors "errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	adminv1 "github.com/NovaWorks/zcard-next/server/api/admin/v1"
	storefrontv1 "github.com/NovaWorks/zcard-next/server/api/storefront/v1"
	"github.com/NovaWorks/zcard-next/server/internal/data"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/order"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/payment"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/paymentchannel"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/refundorder"
	"github.com/NovaWorks/zcard-next/server/internal/mods/identity"
	"github.com/NovaWorks/zcard-next/server/internal/mods/payment/adapter"
	"github.com/NovaWorks/zcard-next/server/internal/mods/payment/port"
	walletport "github.com/NovaWorks/zcard-next/server/internal/mods/wallet/port"
	"github.com/NovaWorks/zcard-next/server/internal/platform/checkoutguard"
	"github.com/NovaWorks/zcard-next/server/internal/platform/money"
	"github.com/NovaWorks/zcard-next/server/internal/platform/tenancy"

	"github.com/go-kratos/kratos/v3/errors"
	khttp "github.com/go-kratos/kratos/v3/transport/http"
	"google.golang.org/protobuf/types/known/emptypb"
)

// ── Admin ──

// AdminPaymentService 管理面支付服务。
type AdminPaymentService struct {
	adminv1.UnimplementedAdminPaymentServiceServer
	mpayCaptures sync.Map // reject concurrent administrator queries for the same payment
	mpayChecks   sync.Map
	repo         *PaymentRepoImpl
	data         *data.Data
}

// NewAdminPaymentService 构造。
func NewAdminPaymentService(repo *PaymentRepoImpl, d *data.Data) *AdminPaymentService {
	return &AdminPaymentService{repo: repo, data: d}
}

// ListChannels 渠道列表（凭据脱敏）。
func (s *AdminPaymentService) ListChannels(ctx context.Context, _ *emptypb.Empty) (*adminv1.ChannelList, error) {
	rows, err := s.repo.ListChannels(ctx)
	if err != nil {
		return nil, errors.InternalServer("payment.LIST_FAILED", "读取渠道失败")
	}
	reply := &adminv1.ChannelList{}
	for _, ch := range rows {
		reply.Channels = append(reply.Channels, s.channelPB(ctx, ch))
	}
	return reply, nil
}

func (s *AdminPaymentService) CreateChannel(ctx context.Context, req *adminv1.CreateChannelRequest) (*adminv1.Channel, error) {
	var out *adminv1.Channel
	err := data.Tx(ctx, s.data, func(tx context.Context) error { var err error; out, err = s.createChannel(tx, req); return err })
	return out, err
}

// CreateChannel 创建渠道（：驱动存在性 + 凭据即时校验——创建即反馈）。
func (s *AdminPaymentService) createChannel(ctx context.Context, req *adminv1.CreateChannelRequest) (*adminv1.Channel, error) {
	if req.GetName() == "" || req.GetCode() == "" || req.GetDriver() == "" {
		return nil, errors.BadRequest("payment.INVALID_INPUT", "名称/编码/驱动必填")
	}
	if req.GetDriver() != "wallet" { // wallet 为内置驱动（service 层直接 markPaid）
		provider, err := s.repo.reg.Provider(req.GetDriver())
		if err != nil {
			return nil, errors.BadRequest("payment.DRIVER_UNSUPPORTED", "渠道驱动未实现: "+req.GetDriver())
		}
		// 创建允许空凭据（待配置状态——勾选式添加后引导补凭据）；
		// 仅提交了实际配置时校验，填写支付信息保存那一步即时反馈
		if strings.TrimSpace(req.GetConfigJson()) != "" && req.GetConfigJson() != "{}" {
			if err := provider.ValidateConfig(json.RawMessage(req.GetConfigJson())); err != nil {
				return nil, errors.BadRequest("payment.CHANNEL_CONFIG_INVALID", err.Error())
			}
		}
	}
	feeType := req.GetFeeType()
	if feeType == "" {
		feeType = string(paymentchannel.FeeTypeFixed) // ent enum 拒绝空值——默认固定费率
	}
	methods, err := methodsJSON(req.GetMethodsJson())
	if err != nil {
		return nil, errors.BadRequest("payment.METHODS_INVALID", "支付方式列表格式错误")
	}
	ch, err := s.repo.CreateChannel(ctx, req.GetName(), req.GetCode(), req.GetDriver(),
		req.GetConfigJson(), req.GetFee(), feeType, req.GetEnabled(), req.GetSort(),
		req.GetIcon(), methods, ChannelUsage{req.AllowPurchase, req.AllowMemberRecharge, req.AllowSupplyRecharge})
	if err != nil {
		if errors.Code(err) == 400 {
			return nil, err
		}
		return nil, errors.InternalServer("payment.CREATE_FAILED", "创建失败（code 可能重复）")
	}
	ch, err = s.saveCheckout(ctx, ch, req.GetFeeBearer(), req.GetRecommended(), req.GetRecommendLabel(), req.GetRecommendDescription())
	if err != nil {
		return nil, err
	}
	return s.channelPB(ctx, ch), nil
}

// ListDrivers 驱动元数据（：admin 配置面动态表单渲染的数据源）。
func (s *AdminPaymentService) ListDrivers(ctx context.Context, _ *emptypb.Empty) (*adminv1.DriverList, error) {
	drivers := []*adminv1.Driver{{
		Code: "wallet", Name: "余额支付", Icon: "wallet",
		Description: "站内余额支付（无需外部凭据）",
	}}
	for _, p := range s.repo.reg.All() {
		d := &adminv1.Driver{Code: p.Type()}
		if m, ok := p.(port.MetaProvider); ok {
			meta := m.Meta()
			d.Name, d.Icon, d.Description = meta.Name, meta.Icon, meta.Description
		} else {
			d.Name = p.Type() // 未声明元数据的驱动回落驱动码
		}
		if f, ok := p.(port.FieldProvider); ok {
			for _, cf := range f.ConfigFields() {
				fd := &adminv1.ConfigField{
					Key: cf.Key, Label: cf.Label, Type: cf.Type, Required: cf.Required,
					Placeholder: cf.Placeholder, Help: cf.Help, Sensitive: cf.Sensitive,
					Dynamic: cf.Dynamic, Multiple: cf.Multiple, Default: cf.Default,
				}
				for _, o := range cf.Options {
					fd.Options = append(fd.Options, &adminv1.Option{Label: o.Label, Value: o.Value})
				}
				d.Fields = append(d.Fields, fd)
			}
		} else {
			// 未声明 schema 的驱动（自定义）——默认 JSON 文本框
			d.Fields = append(d.Fields, &adminv1.ConfigField{
				Key: "config", Label: "凭据 JSON", Type: "textarea", Required: true,
				Help: "该驱动未声明字段模板，直接填写 JSON",
			})
		}
		drivers = append(drivers, d)
	}
	return &adminv1.DriverList{Drivers: drivers}, nil
}

// FieldOptions 驱动字段动态选项（ 修复：epusdt network/token 以网关
// supported_assets 为准——转发适配器 OptionProvider，失败回落静态矩阵）。
func (s *AdminPaymentService) FieldOptions(ctx context.Context, req *adminv1.FieldOptionsRequest) (*adminv1.FieldOptionsReply, error) {
	if req.GetCode() == "" || req.GetField() == "" {
		return nil, errors.BadRequest("payment.INVALID_INPUT", "code/field 必填")
	}
	provider, err := s.repo.reg.Provider(req.GetCode())
	if err != nil {
		return nil, errors.BadRequest("payment.DRIVER_UNSUPPORTED", "渠道驱动未实现: "+req.GetCode())
	}
	op, ok := provider.(port.OptionProvider)
	if !ok {
		return nil, errors.BadRequest("payment.OPTIONS_UNSUPPORTED", "驱动不支持动态选项")
	}
	res, err := op.FieldOptions(ctx, req.GetField(), json.RawMessage(req.GetConfigJson()))
	if err != nil {
		return nil, errors.InternalServer("payment.OPTIONS_FAILED", "加载选项失败: "+err.Error())
	}
	reply := &adminv1.FieldOptionsReply{Fallback: res.Fallback}
	for _, o := range res.Options {
		reply.Options = append(reply.Options, &adminv1.Option{Label: o.Label, Value: o.Value})
	}
	return reply, nil
}

// channelPB 渠道协议对象（）：
// 补充已配置字段名 + 回调地址；凭据脱敏回显——敏感字段掩码 ****
// （编辑体验：非敏感字段可回显，敏感字段留空不覆盖）。
func (s *AdminPaymentService) channelPB(ctx context.Context, ch *ent.PaymentChannel) *adminv1.Channel {
	pb := ToChannelPB(ch)
	pb.ConfiguredFields = s.repo.ConfiguredFields(ch)
	pb.CallbackUrl = s.repo.callbackURLFor(ctx, ch)
	if ch.Driver != "wallet" {
		if p, err := s.repo.reg.Provider(ch.Driver); err == nil {
			if fp, ok := p.(port.FieldProvider); ok {
				sensitive := map[string]bool{}
				for _, f := range fp.ConfigFields() {
					if f.Sensitive {
						sensitive[f.Key] = true
					}
				}
				var m map[string]json.RawMessage
				if json.Unmarshal(s.repo.DecryptConfig(ch), &m) == nil {
					for k := range m {
						if sensitive[k] {
							m[k] = json.RawMessage(`"****"`)
						}
					}
					if b, err := json.Marshal(m); err == nil {
						pb.ConfigJson = string(b)
					}
				}
			}
		}
	}
	return pb
}

// UpdateChannel 更新渠道（：fee_type 更新 + 凭据变更即时校验；
// config_json=**** 跳过凭据修改——敏感字段留空不覆盖）。
func (s *AdminPaymentService) updateChannel(ctx context.Context, req *adminv1.UpdateChannelRequest) (*adminv1.Channel, error) {
	if ft := req.GetFeeType(); ft != "" && ft != string(paymentchannel.FeeTypePercent) && ft != string(paymentchannel.FeeTypeFixed) {
		return nil, errors.BadRequest("payment.INVALID_INPUT", "fee_type 须为 percent/fixed")
	}
	configJSON := req.GetConfigJson()
	if req.GetConfigJson() != "" && req.GetConfigJson() != `"****"` {
		old, err := data.Client(ctx, s.data).PaymentChannel.Get(ctx, req.GetId())
		if ent.IsNotFound(err) {
			return nil, errors.NotFound("payment.CHANNEL_NOT_FOUND", "渠道不存在")
		}
		if err != nil {
			return nil, errors.InternalServer("payment.UPDATE_FAILED", "读取渠道失败")
		}
		if old.Driver != "wallet" {
			provider, err := s.repo.reg.Provider(old.Driver)
			if err != nil {
				return nil, errors.BadRequest("payment.DRIVER_UNSUPPORTED", "渠道驱动未实现: "+old.Driver)
			}
			// 编辑表单只提交变更字段；先合并旧凭据，再校验完整配置。
			merged := map[string]json.RawMessage{}
			oldConfig := s.repo.DecryptConfig(old)
			_ = json.Unmarshal(oldConfig, &merged)
			if merged == nil {
				merged = map[string]json.RawMessage{}
			}
			var patch map[string]json.RawMessage
			if err := json.Unmarshal([]byte(configJSON), &patch); err != nil || patch == nil {
				return nil, errors.BadRequest("payment.CHANNEL_CONFIG_INVALID", "凭据必须为 JSON 对象")
			}
			sensitive := map[string]bool{}
			if fp, ok := provider.(port.FieldProvider); ok {
				for _, f := range fp.ConfigFields() {
					sensitive[f.Key] = f.Sensitive
				}
			}
			for key, value := range patch {
				var text string
				if sensitive[key] && json.Unmarshal(value, &text) == nil && (text == "****" || strings.TrimSpace(text) == "") {
					continue
				}
				merged[key] = value
			}
			// Older admin clients omit the help fields. Never carry an opt-in
			// over to another network without an explicit choice.
			if old.Driver == "bepusdt" {
				var before, after adapter.BepusdtConfig
				_ = json.Unmarshal(oldConfig, &before)
				after = before
				_ = json.Unmarshal([]byte(configJSON), &after)
				changed := before.CheckoutMode != after.CheckoutMode || before.TradeType != after.TradeType
				if after.CheckoutMode == "cashier" || (changed && patch["swap_help_enabled"] == nil) {
					delete(merged, "swap_help_enabled")
					delete(merged, "swap_help_url")
					delete(merged, "swap_help_text")
				}
			}
			encoded, err := json.Marshal(merged)
			if err != nil {
				return nil, errors.BadRequest("payment.CHANNEL_CONFIG_INVALID", "凭据格式错误")
			}
			configJSON = string(encoded)
			if err := provider.ValidateConfig(encoded); err != nil {
				return nil, errors.BadRequest("payment.CHANNEL_CONFIG_INVALID", err.Error())
			}
		}
	}
	var methods []map[string]any
	if req.MethodsJson != nil { // optional：缺省=不修改
		var mErr error
		methods, mErr = methodsJSON(req.GetMethodsJson())
		if mErr != nil {
			return nil, errors.BadRequest("payment.METHODS_INVALID", "支付方式列表格式错误")
		}
	}
	ch, err := s.repo.UpdateChannel(ctx, req.GetId(), req.GetName(), configJSON,
		req.GetFee(), req.GetFeeType(), req.GetEnabled(), req.GetSort(),
		req.Icon != nil, req.GetIcon(), req.MethodsJson != nil, methods, ChannelUsage{req.AllowPurchase, req.AllowMemberRecharge, req.AllowSupplyRecharge})
	if ent.IsNotFound(err) {
		return nil, errors.NotFound("payment.CHANNEL_NOT_FOUND", "渠道不存在")
	}
	if err != nil {
		if errors.Code(err) == 400 {
			return nil, err
		}
		if strings.HasPrefix(err.Error(), "payment.CHANNEL_BUSY") || strings.HasPrefix(err.Error(), "payment.CHANNEL_DELETED") || strings.HasPrefix(err.Error(), "payment.METHODS_INVALID") {
			return nil, errors.BadRequest("payment.UPDATE_FAILED", err.Error())
		}
		return nil, errors.InternalServer("payment.UPDATE_FAILED", "更新失败")
	}
	ch, err = s.saveCheckout(ctx, ch, req.GetFeeBearer(), req.GetRecommended(), req.GetRecommendLabel(), req.GetRecommendDescription())
	if err != nil {
		return nil, err
	}
	return s.channelPB(ctx, ch), nil
}

// DeleteChannel 删除渠道。
func (s *AdminPaymentService) DeleteChannel(ctx context.Context, req *adminv1.DeleteChannelRequest) (*emptypb.Empty, error) {
	if err := s.repo.DeleteChannel(ctx, req.GetId()); err != nil {
		if strings.HasPrefix(err.Error(), "payment.CHANNEL_ENABLED") {
			return nil, errors.BadRequest("payment.CHANNEL_ENABLED", err.Error())
		}
		return nil, errors.NotFound("payment.CHANNEL_NOT_FOUND", "渠道不存在")
	}
	return &emptypb.Empty{}, nil
}

// ListPayments 支付单列表。
func (s *AdminPaymentService) ListPayments(ctx context.Context, req *adminv1.ListPaymentsRequest) (*adminv1.ListPaymentsReply, error) {
	limit := req.GetLimit()
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	rows, err := s.repo.ListPayments(ctx, req.GetStatus(), req.GetOrderNo(), req.GetCursor(), limit, req.GetReviewOnly())
	if err != nil {
		return nil, errors.InternalServer("payment.LIST_FAILED", "读取支付单失败")
	}
	reply := &adminv1.ListPaymentsReply{}
	for _, p := range rows {
		reply.Payments = append(reply.Payments, s.adminPayment(ctx, p))
	}
	if len(rows) == int(limit) {
		reply.NextCursor = rows[len(rows)-1].ID
	}
	return reply, nil
}

// GetPayment 支付单详情。
func (s *AdminPaymentService) GetPayment(ctx context.Context, req *adminv1.GetPaymentRequest) (*adminv1.Payment, error) {
	p, err := s.repo.GetPayment(ctx, req.GetId())
	if ent.IsNotFound(err) {
		return nil, errors.NotFound("payment.NOT_FOUND", "支付单不存在")
	}
	if err != nil {
		return nil, errors.InternalServer("payment.GET_FAILED", "查询失败")
	}
	return s.adminPayment(ctx, p), nil
}

func (s *AdminPaymentService) adminPayment(ctx context.Context, p *ent.Payment) *adminv1.Payment {
	out := ToPaymentPB(p, s.getOrderNo(ctx, p.OrderID))
	out.Currency, _ = s.repo.paymentBaseCurrency(ctx, p)
	if p.Status != payment.StatusPending {
		return out
	}
	if ch, err := s.repo.channelForPayment(ctx, p); err == nil {
		if provider, err := s.repo.reg.Provider(ch.Driver); err == nil {
			_, out.CaptureSupported = provider.(port.Capturer)
		}
	}
	out.CanCloseUnpaid = canCloseUnpaid(p, time.Now())
	return out
}

func canCloseUnpaid(p *ent.Payment, now time.Time) bool {
	return p.DriverSnapshot == "upay" && p.GatewayOrderRef != "" &&
		p.Status == payment.StatusPending && p.ReviewReason != "" &&
		!strings.HasPrefix(p.ReviewReason, data.RechargeReviewPrefix) &&
		p.PaidAt.IsZero() && p.ChargedAmount == 0 &&
		!p.ExpiresAt.IsZero() && !p.ExpiresAt.After(now)
}

// CloseUnpaidPayment retains the attempt and its reference for any late callback.
func (s *AdminPaymentService) CloseUnpaidPayment(ctx context.Context, req *adminv1.CloseUnpaidPaymentRequest) (*emptypb.Empty, error) {
	subsiteID := tenancy.FromContext(ctx).SubsiteID
	err := data.Tx(ctx, s.data, func(txCtx context.Context) error {
		p, err := s.repo.lockPaymentAttempt(txCtx, req.GetId())
		if ent.IsNotFound(err) {
			return errors.NotFound("payment.NOT_FOUND", "支付单不存在")
		}
		if err != nil {
			return err
		}
		if p.SubsiteID != subsiteID {
			return errors.NotFound("payment.NOT_FOUND", "支付单不存在")
		}
		if p.DriverSnapshot == "upay" && p.Status == payment.StatusFailed && p.ReviewReason == "" {
			return nil
		}
		if !canCloseUnpaid(p, time.Now()) {
			return errors.Conflict("payment.CANNOT_CLOSE_UNPAID", "仅可关闭已过期、待核对且未入账的 UPAY PRO 支付单")
		}
		return data.Client(txCtx, s.data).Payment.UpdateOneID(p.ID).SetStatus(payment.StatusFailed).SetReviewReason("").Exec(txCtx)
	})
	if err != nil {
		return nil, err
	}
	return &emptypb.Empty{}, nil
}

// CapturePayment 补单（M1a 框架——真实渠道拉取 接入）。
func (s *AdminPaymentService) CapturePayment(ctx context.Context, req *adminv1.CapturePaymentRequest) (*adminv1.Payment, error) {
	p, err := s.repo.GetPayment(ctx, req.GetId())
	if ent.IsNotFound(err) {
		return nil, errors.NotFound("payment.NOT_FOUND", "支付单不存在")
	}
	if err != nil {
		return nil, err
	}
	ch, err := s.repo.channelForPayment(ctx, p)
	if err != nil {
		return nil, errors.BadRequest("payment.CHANNEL_INVALID", "无法确定原支付渠道，请核对流水")
	}
	if ch.Driver == "mpay" && (p.SubsiteID != tenancy.FromContext(ctx).SubsiteID || p.DriverSnapshot != "mpay" || p.ChannelID != ch.ID || p.GatewayOrderRef == "" || p.Status != payment.StatusPending) {
		return nil, errors.BadRequest("payment.CAPTURE_INVALID", "请核对原 MPAY 支付单与所属站点")
	}
	provider, err := s.repo.reg.Provider(ch.Driver)
	if err != nil {
		return nil, errors.BadRequest("payment.CHANNEL_UNSUPPORTED", "原支付驱动不可用")
	}
	capr, ok := provider.(port.Capturer)
	if !ok {
		return nil, errors.BadRequest("payment.CAPTURE_UNSUPPORTED", "渠道不支持主动查单，请到网关核对到账")
	}
	if ch.Driver == "mpay" {
		if _, busy := s.mpayCaptures.LoadOrStore(p.ID, struct{}{}); busy {
			return nil, errors.Conflict("payment.IN_PROGRESS", "正在核对 MPAY 支付结果，请稍候")
		}
		defer s.mpayCaptures.Delete(p.ID)
	}
	var f *port.CallbackFact
	if orderCapturer, ok := provider.(port.OrderCapturer); ok {
		ref := p.GatewayOrderRef
		if ref == "" && p.ChannelOrderNo == "" {
			if p.OrderID != 0 {
				ref = s.getOrderNo(ctx, p.OrderID)
			} else if p.RechargeOrderID != 0 {
				ref = fmt.Sprintf("RCH%d", p.RechargeOrderID)
			}
		}
		if ref != "" {
			f, err = orderCapturer.QueryPaymentByOrderNo(ctx, ref, s.repo.DecryptConfig(ch))
		} else if p.ChannelOrderNo != "" {
			f, err = capr.QueryPayment(ctx, p.ChannelOrderNo, s.repo.DecryptConfig(ch))
		} else {
			return nil, errors.BadRequest("payment.GATEWAY_ORDER_MISSING", "缺少可查询订单号，请到网关核对到账")
		}
	} else {
		if p.ChannelOrderNo == "" {
			return nil, errors.BadRequest("payment.GATEWAY_ORDER_MISSING", "缺少网关单号，请到网关核对到账")
		}
		f, err = capr.QueryPayment(ctx, p.ChannelOrderNo, s.repo.DecryptConfig(ch))
	}
	if err != nil {
		return nil, errors.InternalServer("payment.CAPTURE_FAILED", "查单失败: "+err.Error())
	}
	if f == nil || !f.Success {
		return nil, errors.BadRequest("payment.NOT_PAID", "上游尚未确认支付")
	}
	fact := CallbackFact{ChannelID: ch.ID, Method: f.Method, GatewayOrderRef: f.GatewayOrderRef, Channel: p.Channel, OrderNo: f.OrderNo, Amount: int64(f.Amount), Currency: f.Currency, Success: true, ChannelOrderNo: f.ChannelOrderNo, Raw: f.Raw}
	if err := s.repo.HandleCallback(ctx, p.ID, fact); err != nil {
		if ch.Driver == "mpay" {
			if errors.Code(err) == 400 {
				return nil, err
			}
			return nil, errors.InternalServer("payment.CAPTURE_FAILED", "MPAY 补单失败，请核对原支付记录")
		}
		return nil, errors.InternalServer("payment.CAPTURE_FAILED", "补单失败: "+err.Error())
	}
	updated, err := s.repo.GetPayment(ctx, req.GetId())
	if err != nil {
		return nil, errors.InternalServer("payment.GET_FAILED", "读取补单结果失败，请刷新支付流水核对")
	}
	return s.adminPayment(ctx, updated), nil
}

// CreateRefund 创建退款单。
func (s *AdminPaymentService) CreateRefund(ctx context.Context, req *adminv1.CreateRefundRequest) (*adminv1.RefundOrder, error) {
	o, err := data.Client(ctx, s.data).Order.Query().Where(order.OrderNo(req.GetOrderNo()), order.SubsiteID(tenancy.FromContext(ctx).SubsiteID)).Only(ctx)
	if ent.IsNotFound(err) {
		return nil, errors.NotFound("order.NOT_FOUND", "订单不存在")
	}
	if err != nil {
		return nil, err
	}
	if o.CommerceVersion == 1 {
		var actor uint64
		if cl := identity.ClaimsFromContext(ctx); cl != nil {
			actor = cl.Subject
		}
		rf, e := s.repo.RefundPhysical(ctx, o.ID, actor, req)
		if e != nil {
			return nil, e
		}
		return ToRefundPB(rf, o), nil
	}
	if req.GetChannel() != "wallet" {
		return nil, errors.BadRequest("payment.REFUND_CHANNEL_UNSUPPORTED", "当前仅支持自动退至会员余额；原路或上游退款请先向渠道核实")
	}
	var operatorID uint64
	if claims := identity.ClaimsFromContext(ctx); claims != nil {
		operatorID = claims.Subject
	}
	rf, err := s.repo.RefundToWallet(ctx, o.ID, req.GetAmountCents(), req.ExpectedRefundedCents, req.GetReason(), operatorID, RefundFeeInput{Amount: req.GetFeeCents(), Expected: req.ExpectedRefundedFeeCents})
	if err != nil {
		return nil, err
	}
	return ToRefundPB(rf, o), nil
}

// ListRefunds 退款列表。
func (s *AdminPaymentService) ListRefunds(ctx context.Context, req *adminv1.ListRefundsRequest) (*adminv1.ListRefundsReply, error) {
	rows, err := s.repo.ListRefunds(ctx, req.GetStatus(), req)
	if err != nil {
		return nil, errors.InternalServer("payment.LIST_FAILED", "读取退款失败")
	}
	reply := &adminv1.ListRefundsReply{}
	for _, rf := range rows {
		o, err := rf.Edges.OrderOrErr()
		if err != nil {
			return nil, errors.InternalServer("payment.LIST_FAILED", "无法核对退款原订单的币种")
		}
		reply.Refunds = append(reply.Refunds, ToRefundPB(rf, o))
	}
	return reply, nil
}

func (s *AdminPaymentService) getOrderNo(ctx context.Context, orderID uint64) string {
	o, err := data.Client(ctx, s.data).Order.Get(ctx, orderID)
	if err != nil {
		return ""
	}
	return o.OrderNo
}

// requestBaseURL 从 kratos transport 取 scheme://host（支付回跳/回调绝对化：
// 外部网关只认绝对地址）。scheme 优先 X-Forwarded-Proto（反代 https），host 优先
// Host 回落 X-Forwarded-Host。用 RequestFromServerContext 而非断言 khttp.Context
// 巨型接口（同 affiliate requestHost 教训）。
func requestBaseURL(ctx context.Context) string {
	r, ok := khttp.RequestFromServerContext(ctx)
	if !ok {
		return ""
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	if proto := r.Header.Get("X-Forwarded-Proto"); proto != "" {
		scheme = proto
	}
	host := r.Host
	if host == "" {
		host = r.Header.Get("X-Forwarded-Host")
	}
	if host == "" {
		return ""
	}
	return scheme + "://" + host
}

// absolutePayURL 相对支付 URL 绝对化（已绝对原样返回；无请求上下文时保持相对
// ——此时适配器回落值/渠道显式配置兜底）。
func absolutePayURL(ctx context.Context, path string) string {
	if path == "" || strings.HasPrefix(path, "http") {
		return path
	}
	if base := requestBaseURL(ctx); base != "" {
		return base + path
	}
	return path
}

// ── Storefront ──

// StorePaymentService 顾客支付服务。
type StorePaymentService struct {
	storefrontv1.UnimplementedStorePaymentServiceServer
	repo *PaymentRepoImpl
	data *data.Data
}

// NewStorePaymentService 构造。
func NewStorePaymentService(repo *PaymentRepoImpl, d *data.Data) *StorePaymentService {
	return &StorePaymentService{repo: repo, data: d}
}

// ListChannels 启用渠道列表（：渠道下拉数据源——替代前端硬编码枚举）。
// 过滤：启用 + 已配置（空凭据的「待配置」渠道不对顾客展示；wallet 内置无需配置）。
// 游客不下发 wallet（余额支付需登录态；游客仅可用真实支付渠道）。
func (s *StorePaymentService) ListChannels(ctx context.Context, req *storefrontv1.ListPaymentChannelsRequest) (*storefrontv1.ChannelListReply, error) {
	scene := req.GetScene()
	if scene == "" {
		scene = scenePurchase
	}
	if scene != scenePurchase && scene != sceneMemberRecharge && scene != sceneSupplyRecharge {
		return nil, errors.BadRequest("payment.SCENE_INVALID", "不支持的支付用途")
	}
	baseCurrency, err := data.BaseCurrency(ctx, s.data)
	if err != nil {
		return nil, err
	}
	// 游客不使用会员余额渠道。
	return s.listChannelsForCurrency(ctx, scene, baseCurrency, identity.ClaimsFromContext(ctx) == nil)
}

// USDCheckoutBlocker prevents a store with online checkout from losing its
// last usable external purchase channel during the currency cutover.
func (s *StorePaymentService) USDCheckoutBlocker(ctx context.Context) (string, error) {
	current, err := s.listChannelsForCurrency(ctx, scenePurchase, "CNY", true)
	if err != nil || len(current.Channels) == 0 {
		return "", err
	}
	target, err := s.listChannelsForCurrency(ctx, scenePurchase, "USD", true)
	if err != nil {
		return "", err
	}
	if len(target.Channels) == 0 {
		return "切换 USD 后没有可用的在线购买渠道。请先配置可用于 USD 订单的店铺收款渠道；使用 UPAY PRO 或 MPAY 换算时请保留已启用的 CNY 货币。", nil
	}
	return "", nil
}

func (s *StorePaymentService) listChannelsForCurrency(ctx context.Context, scene, baseCurrency string, guest bool) (*storefrontv1.ChannelListReply, error) {
	rows, err := data.Client(ctx, s.data).PaymentChannel.Query().
		Where(paymentchannel.Enabled(true), paymentchannel.DeletedAtIsNil()).
		Order(ent.Asc(paymentchannel.FieldSort), ent.Asc(paymentchannel.FieldID)).
		All(ctx)
	if err != nil {
		return nil, errors.InternalServer("payment.LIST_FAILED", "读取渠道失败")
	}
	var cnyFXReady bool
	if baseCurrency != "CNY" && s.repo.currency != nil {
		rate, _, err := s.repo.currency.CurrencyByCode(ctx, "CNY")
		cnyFXReady = err == nil && usableChargeRate(rate)
	}
	reply := &storefrontv1.ChannelListReply{}
	for _, ch := range rows {
		if (ch.Driver == "upay" || ch.Driver == "mpay") && baseCurrency != "CNY" && !cnyFXReady {
			continue
		}
		if _, err := chargeCurrency(ch.Driver, s.repo.DecryptConfig(ch), baseCurrency); err != nil {
			continue
		}
		if ch.Driver == "mpay" && (validateMPayChannel(ch, s.repo.DecryptConfig(ch)) != nil || adapter.ValidateMPayNotifyURL(s.repo.callbackURLFor(ctx, ch)) != nil) {
			continue
		}
		if !channelAllows(ch, scene) {
			continue
		}
		if guest && ch.Driver == "wallet" {
			continue // 游客不可用余额支付
		}
		if ch.Driver != "wallet" && len(s.repo.ConfiguredFields(ch)) == 0 {
			continue // 待配置渠道不下发
		}
		item := &storefrontv1.ChannelItem{Code: ch.Code, Name: paymentChannelName(ch), Driver: ch.Driver, Icon: ch.Icon, Fee: ch.Fee, FeeType: string(ch.FeeType), FeeBearer: string(ch.FeeBearer), Recommended: ch.Recommended, RecommendLabel: ch.RecommendLabel, RecommendDescription: ch.RecommendDescription}
		methods := parseMethods(ch)
		if ch.Driver == "upay" {
			cfg, e := adapter.ParseUpayConfig(s.repo.DecryptConfig(ch))
			if e != nil {
				continue
			}
			for _, option := range cfg.Options() {
				methods = append(methods, ChannelMethod{Code: option.Value, Name: option.Label, Enabled: true})
			}
		}
		for _, m := range methods {
			if !m.Enabled || !m.ChannelUsage.allows(scene) {
				continue
			}
			item.Methods = append(item.Methods, &storefrontv1.MethodItem{Code: m.Code, Name: m.Name, Icon: m.Icon, Recommended: m.Recommended, RecommendLabel: m.RecommendLabel, RecommendDescription: m.RecommendDescription})
		}
		if len(ch.Methods) > 0 && len(item.Methods) == 0 {
			continue
		}
		reply.Channels = append(reply.Channels, item)
	}
	return reply, nil
}

// CreatePayment 创建支付。
func (s *StorePaymentService) CreatePayment(ctx context.Context, req *storefrontv1.CreatePaymentRequest) (*storefrontv1.CreatePaymentReply, error) {
	ctx = port.WithQuoteKey(ctx, req.GetQuoteKey())
	if req.GetOrderNo() == "" || req.GetChannel() == "" {
		return nil, errors.BadRequest("payment.INVALID_INPUT", "订单号与渠道必填")
	}
	client := data.Client(ctx, s.data)

	// 查订单
	o, err := s.paymentOrder(ctx, req.GetOrderNo(), req.GetQueryPassword(), req.GetOrderAccessToken())
	if err != nil {
		return nil, err
	}
	if o.Status != order.StatusPendingPayment {
		return nil, errors.BadRequest("payment.ORDER_NOT_PENDING", "订单不在待支付状态")
	}

	if o.ExpiredAt.IsZero() || !time.Now().UTC().Before(o.ExpiredAt) || o.ExpiryReview {
		return nil, errors.BadRequest("payment.ORDER_EXPIRED", "订单已过期或待核对，请重新下单")
	}

	if err := s.repo.verifySupplyBeforePayment(ctx, o); err != nil {
		return nil, err
	}

	// 检查渠道启用
	ch, err := resolveChannel(ctx, s.data, o.SubsiteID, req.GetChannel())
	if ent.IsNotFound(err) {
		return nil, errors.NotFound("payment.CHANNEL_NOT_FOUND", "支付渠道不存在或未启用")
	}
	if err != nil {
		return nil, err
	}

	if !ch.Enabled {
		return nil, errors.BadRequest("payment.CHANNEL_DISABLED", "支付渠道已停用")
	}
	if err := s.repo.checkPaymentUsage(ch, req.GetMethod(), scenePurchase); err != nil {
		return nil, errors.BadRequest("payment.SCENE_DISABLED", err.Error())
	}
	// wallet 渠道：余额支付（直接 markPaid—— 接 wallet.DebitInTx）
	if ch.Driver == "wallet" {
		if err := authorizeWalletPayment(ctx, o); err != nil {
			return nil, err
		}
		p, err := s.repo.CreatePayment(ctx, o.ID, ch.Code, o.TotalAmount, "", req.GetMethod())
		if err != nil {
			return nil, paymentCreationError(err)
		}
		// 直接标记成功
		fact := CallbackFact{
			Channel: ch.Code, Amount: o.TotalAmount, Currency: orderBaseCurrency(o),
			Success: true, ChannelOrderNo: fmt.Sprintf("wallet-%d", p.ID),
		}
		if err := s.repo.HandleCallback(ctx, p.ID, fact); err != nil {
			if stderrors.Is(err, walletport.ErrInsufficientBalance) {
				return nil, errors.BadRequest("payment.BALANCE_INSUFFICIENT", "可用余额不足，请充值或更换支付方式")
			}
			return nil, errors.InternalServer("payment.WALLET_FAILED", "余额支付暂时失败，请刷新订单状态后重试")
		}
		// 余额支付同步完成：payload 指向支付页（该页会呈现成功态/卡密）——
		// 曾返回 /order/success?no=（前端无此路由，弹窗即 404）
		return &storefrontv1.CreatePaymentReply{
			PaymentId: p.ID, Type: "redirect", Payload: "/payment/" + o.OrderNo,
		}, nil
	}

	// 外部渠道：走 adapter 创建支付（返回收银台/二维码/参数包）
	provider, err := s.repo.reg.Provider(ch.Driver)
	if err != nil {
		return nil, errors.BadRequest("payment.CHANNEL_UNSUPPORTED", "渠道驱动未实现: "+ch.Driver)
	}
	cfg := s.repo.DecryptConfig(ch)
	if err := provider.ValidateConfig(cfg); err != nil {
		return nil, errors.InternalServer("payment.CHANNEL_CONFIG_INVALID", "渠道配置无效: "+err.Error())
	}
	// 方式级参数（收银台顾客所选支付方式：易支付支付宝/微信、USDT 选链）：
	// 渠道配置了 methods 时 method 必填且须在启用列表内；params 透传适配器路由网关。
	var methodCode string
	var methodParams map[string]string
	if ms := parseMethods(ch); len(ms) > 0 {
		found := false
		for _, m := range ms {
			if m.Enabled && m.Code == req.GetMethod() {
				found = true
				methodCode = m.Code
				methodParams = m.Params
				break
			}
		}
		if !found {
			return nil, errors.BadRequest("payment.METHOD_INVALID", "请选择该渠道支持的支付方式")
		}
	}
	if isNativeCryptoDriver(ch.Driver) {
		if ch.Driver == "bepusdt" && req.GetQuoteKey() == "" {
			return nil, errors.BadRequest("payment.QUOTE_CHANGED", "请刷新并确认收款币种、网络和金额")
		}
		info, err := s.repo.createBepusdtPayment(ctx, ch.ID, o.ID, 0, req.GetMethod())
		if err != nil {
			if ch.Driver == "bepusdt" && errors.Reason(err) == "payment.QUOTE_CHANGED" {
				return nil, errors.BadRequest("payment.QUOTE_CHANGED", "请刷新并确认收款币种、网络和金额")
			}
			if checkoutguard.IsError(err) {
				return nil, err
			}
			return nil, errors.BadRequest("payment.CREATE_FAILED", err.Error())
		}
		q := &storefrontv1.PaymentQuote{BaseCents: info.BaseCents, FeeCents: info.FeeCents, TotalCents: info.TotalCents}
		if ch.Driver == "bepusdt" {
			q.BepusdtCheckout = &storefrontv1.BepusdtCheckout{ExpiresAt: info.ExpiresAt.Unix()}
		}
		setCryptoPayment(q, info.CryptoPayment)
		return &storefrontv1.CreatePaymentReply{PaymentId: info.PaymentID, Type: info.Type, Payload: info.Payload, Quote: q}, nil
	}
	p, err := s.repo.CreatePayment(ctx, o.ID, ch.Code, o.TotalAmount, "", req.GetMethod())
	if err != nil {
		return nil, paymentCreationError(err)
	}
	snap := pricingOf(p).Charge
	// 回跳/回调绝对化（易支付/Stripe/PayPal 等外部网关只认绝对地址）：
	// notify 用 site/url 前缀（CallbackURL；未配置时请求 Host 兜底）；
	// return 回支付页（轮询出结果并展示卡密）——曾传空值，客户付完被
	// 网关回跳到空地址弹 404
	info, err := s.repo.dispatchPayment(ctx, p, provider, port.CreatePaymentRequest{
		OrderNo: p.GatewayOrderRef, GatewayOrderRef: p.GatewayOrderRef,
		Channel:       ch.Code,
		Amount:        money.Cents(p.Amount),
		Subject:       "订单 " + o.OrderNo,
		ReturnURL:     absolutePayURL(ctx, "/payment/"+o.OrderNo),
		NotifyBaseURL: absolutePayURL(ctx, s.repo.callbackURLFor(ctx, ch)),
		Config:        cfg,
		ChargedUnits:  snap.Units, ChargedCurrency: snap.Currency,
		MethodCode: methodCode, MethodParams: methodParams,
	})
	if err != nil {
		return nil, errors.InternalServer("payment.CREATE_FAILED", "发起支付失败: "+err.Error())
	}
	current, err := client.Order.Get(ctx, o.ID)
	if err != nil {
		return nil, err
	}
	if current.Status != order.StatusPendingPayment || !time.Now().UTC().Before(current.ExpiredAt) {
		return nil, errors.BadRequest("payment.ORDER_EXPIRED", "订单已过期，请重新下单；已付款请联系售后核对")
	}
	return &storefrontv1.CreatePaymentReply{
		PaymentId: p.ID, Type: info.Type, Payload: string(info.Payload), Quote: pricingQuote(pricingOf(p), p.Channel, p.ChannelID, o.OrderNo, p.ID),
	}, nil
}

// ── 回调路由（免鉴权——架构测试规则 9）────────────────────

// RegisterPaymentCallback 支付回调入口（POST /payments/callback/{channel_code}）
// + PayPal return 同步捕获（GET /payments/return/{channel}?token=<order_id>）。
// 均不挂 JWT；验签由各渠道适配器完成。ACK 语义：验签失败 401，状态冲突 200，
// 系统错误 500 触发重试。
func RegisterPaymentCallback(srv *khttp.Server, repo *PaymentRepoImpl, d *data.Data) {
	payments := srv.Route("/payments")
	// GET+POST 双注册：易支付族网关异步通知多为 GET（query 参数），ParseForm
	// 本就合并 query/body，同一 handler 即可
	handler := func(ctx khttp.Context) error {
		channelCode := ctx.Vars().Get("channel")
		r := ctx.Request()

		// 1) 读 body（上限 1MB）
		body := make([]byte, 0)
		if r.Body != nil {
			b, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
			if err != nil {
				return ctx.JSON(http.StatusBadRequest, map[string]string{"error": "body read failed"})
			}
			body = b
		}

		// 2) 查渠道（按 code；停用渠道拒绝）
		ch, err := callbackChannel(ctx, d, channelCode, r.URL.Query().Get("channel_id"))
		if ent.IsNotFound(err) {
			return ctx.JSON(http.StatusNotFound, map[string]string{"error": "channel not found"})
		}
		if err != nil {
			return ctx.JSON(http.StatusInternalServerError, map[string]string{"error": "channel lookup failed"})
		}

		// 3) 取 adapter + 解密凭据
		provider, err := repo.reg.Provider(ch.Driver)
		if err != nil {
			return ctx.JSON(http.StatusBadRequest, map[string]string{"error": "unsupported driver"})
		}
		cfg := repo.DecryptConfig(ch)

		// 4/5) 解析 + 验签 → CallbackFact：
		// Webhooker 分支（stripe/paypal——JSON body + 签名头，SDK 验签需凭据）
		// 优先于表单分支（alipay/wechat/epay/epusdt）
		var f *port.CallbackFact
		if hooker, ok := provider.(port.Webhooker); ok && isWebhookRequest(r, ch.Driver) {
			headers := map[string]string{}
			for k, vv := range r.Header {
				if len(vv) > 0 {
					headers[k] = vv[0]
				}
			}
			fact, err := hooker.ParseWebhook(headers, body, cfg)
			if err != nil {
				return ctx.JSON(http.StatusUnauthorized, map[string]string{"error": "verify failed"})
			}
			f = fact
		} else {
			verifier, ok := provider.(port.CallbackVerifier)
			if !ok {
				return ctx.JSON(http.StatusBadRequest, map[string]string{"error": "driver has no callback verifier"})
			}
			var form map[string]string
			if ch.Driver == "mpay" {
				form, err = mpayCallbackForm(r, body, ch.ID)
			} else {
				form, err = parseCallbackForm(r, body)
				delete(form, "channel_id")
			}
			if err != nil {
				return ctx.JSON(http.StatusBadRequest, map[string]string{"error": "parse failed"})
			}

			f, err = verifier.VerifyCallback(form, cfg)
			if err != nil {
				return ctx.JSON(http.StatusUnauthorized, map[string]string{"error": "verify failed"})
			}
		}
		if !f.Success && !isNativeCryptoDriver(ch.Driver) {
			if ch.Driver == "xunhupay" || ch.Driver == "alipay" {
				return ctx.String(http.StatusOK, "success")
			}
			return ctx.JSON(http.StatusOK, map[string]string{"status": "ignored"})
		}

		// 6) 定位支付单（订单号定位；充值单 RCH<id> 前缀走 recharge 关联）
		paymentID := uint64(0)
		if isNativeCryptoDriver(ch.Driver) || ch.Driver == "mpay" {
			matched, lookupErr := data.Client(ctx, d).Payment.Query().Where(payment.ChannelID(ch.ID), payment.DriverSnapshot(ch.Driver), payment.GatewayOrderRef(f.GatewayOrderRef)).Only(ctx)
			if lookupErr == nil {
				paymentID = matched.ID
			} else if !ent.IsNotFound(lookupErr) {
				return ctx.JSON(http.StatusInternalServerError, map[string]string{"error": "payment lookup failed"})
			}
		} else {
			paymentID = locatePaymentByFact(ctx, d, channelCode, f)
		}
		if paymentID == 0 {
			return ctx.JSON(http.StatusBadRequest, map[string]string{"error": "payment not found"})
		}

		// 7) 走回调管线（四重校验 + 幂等 + markPaid）
		fact := CallbackFact{
			Channel:         channelCode,
			GatewayOrderRef: f.GatewayOrderRef,
			ChannelID:       ch.ID,
			Method:          f.Method,
			ChannelOrderNo:  f.ChannelOrderNo,
			OrderNo:         f.OrderNo,
			Amount:          int64(f.Amount),
			Currency:        f.Currency,
			Success:         f.Success,
			Raw:             f.Raw,
		}
		p, checkErr := repo.GetPayment(ctx, paymentID)
		if checkErr != nil {
			return ctx.JSON(http.StatusInternalServerError, map[string]string{"error": "payment lookup failed"})
		}
		resolved, checkErr := repo.channelForPayment(ctx, p)
		if checkErr != nil || resolved.ID != ch.ID {
			return ctx.JSON(http.StatusBadRequest, map[string]string{"error": "payment channel mismatch"})
		}
		if !f.Success {
			if p.GatewayOrderRef != f.GatewayOrderRef || (p.ChannelOrderNo != "" && p.ChannelOrderNo != f.ChannelOrderNo) || !nativeReceiptMatches(p, fact) {
				return ctx.JSON(http.StatusBadRequest, map[string]string{"error": "payment mismatch"})
			}
			return ctx.String(http.StatusOK, "success")
		}
		if err := repo.HandleCallback(ctx, paymentID, fact); err != nil {
			if ch.Driver == "mpay" {
				if errors.Code(err) == 400 || ent.IsConstraintError(err) {
					return ctx.JSON(http.StatusConflict, map[string]string{"error": "receipt mismatch"})
				}
				return ctx.JSON(http.StatusInternalServerError, map[string]string{"error": "settlement failed"})
			}
			return ctx.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
		}
		// 应答体渠道感知（Acker 能力位）：epusdt 类网关要求纯文本 "ok"；
		// 易支付返回 success；未实现 Acker 的渠道维持 JSON。
		if acker, ok := provider.(port.Acker); ok {
			return ctx.String(http.StatusOK, acker.SuccessAck())
		}
		return ctx.JSON(http.StatusOK, map[string]string{"status": "ok"})
	}
	payments.POST("/callback/{channel}", handler)
	payments.GET("/callback/{channel}", handler)
	// PayPal return 同步捕获（）：买家在 PayPal 授权后跳回
	// return_url（PayPal 追加 token=<order_id>，1.x 生产依赖）——
	// 先查后捕（Capturer），成功后走回调管线 markPaid，302 回店铺页。
	payments.GET("/return/{channel}", func(ctx khttp.Context) error {
		channelCode := ctx.Vars().Get("channel")
		token := strings.TrimSpace(ctx.Request().URL.Query().Get("token"))
		// 单号白名单（匿名端点出站放大器——1.x M-11）
		if !paypalOrderIDTokenRe.MatchString(token) {
			return ctx.JSON(http.StatusBadRequest, map[string]string{"error": "invalid token"})
		}
		ch, err := callbackChannel(ctx, d, channelCode, ctx.Request().URL.Query().Get("channel_id"))
		if ent.IsNotFound(err) {
			return ctx.JSON(http.StatusNotFound, map[string]string{"error": "channel not found"})
		}
		if err != nil {
			return ctx.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
		}
		provider, err := repo.reg.Provider(ch.Driver)
		if err != nil {
			return ctx.JSON(http.StatusBadRequest, map[string]string{"error": "unsupported driver"})
		}
		if ch.Driver != "paypal" {
			return ctx.JSON(http.StatusBadRequest, map[string]string{"error": "unsupported return driver"})
		}
		capturer, ok := provider.(port.Capturer)
		if !ok {
			return ctx.JSON(http.StatusBadRequest, map[string]string{"error": "driver has no capturer"})
		}
		f, err := capturer.QueryPayment(ctx, token, repo.DecryptConfig(ch))
		if err != nil {
			return ctx.JSON(http.StatusBadGateway, map[string]string{"error": "capture failed"})
		}
		paymentID := locatePaymentByFact(ctx, d, channelCode, f)
		if paymentID == 0 {
			return ctx.JSON(http.StatusBadRequest, map[string]string{"error": "payment not found"})
		}
		p, checkErr := repo.GetPayment(ctx, paymentID)
		if checkErr != nil {
			return ctx.JSON(http.StatusInternalServerError, map[string]string{"error": "payment lookup failed"})
		}
		original, checkErr := repo.channelForPayment(ctx, p)
		if checkErr != nil || original.ID != ch.ID {
			return ctx.JSON(http.StatusBadRequest, map[string]string{"error": "payment channel mismatch"})
		}
		fallback := "/member?tab=recharge"
		if p.OrderID > 0 {
			o, e := data.Client(ctx, d).Order.Get(ctx, p.OrderID)
			if e != nil {
				return e
			}
			fallback = "/payment/" + o.OrderNo
		}
		if !f.Success {
			return ctx.JSON(http.StatusFound, khttp.NewRedirect(fallback, http.StatusFound))
		}
		if err := repo.HandleCallback(ctx, paymentID, CallbackFact{
			Channel:        channelCode,
			ChannelOrderNo: f.ChannelOrderNo,
			OrderNo:        f.OrderNo,
			Amount:         int64(f.Amount),
			Currency:       f.Currency,
			Success:        f.Success,
			Raw:            f.Raw,
		}); err != nil {
			return ctx.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
		}
		return ctx.JSON(http.StatusFound, khttp.NewRedirect(fallback, http.StatusFound))
	})
}

// locatePaymentByFact 按回调事实定位支付单（订单号定位；充值单 RCH<id> 前缀走
// recharge 关联）。回调路由与 PayPal return 捕获端点共用。
func locatePaymentByFact(ctx context.Context, d *data.Data, channelCode string, f *port.CallbackFact) uint64 {
	if f == nil || f.OrderNo == "" {
		return 0
	}
	client := data.Client(ctx, d)
	if strings.HasPrefix(f.OrderNo, "ZP") {
		p, err := client.Payment.Query().Where(payment.Channel(channelCode), payment.GatewayOrderRef(f.OrderNo)).Only(ctx)
		if err != nil {
			return 0
		}
		return p.ID
	}
	query := client.Payment.Query().Where(payment.Channel(channelCode))
	if rid, ok := strings.CutPrefix(f.OrderNo, "RCH"); ok {
		id, err := strconv.ParseUint(rid, 10, 64)
		if err != nil {
			return 0
		}
		query.Where(payment.RechargeOrderID(id))
	} else {
		o, err := client.Order.Query().Where(order.OrderNo(f.OrderNo)).Only(ctx)
		if err != nil {
			return 0
		}
		query.Where(payment.OrderID(o.ID))
	}
	// 重复回调先找已登记的网关流水，保持幂等；发起重试会产生多笔
	// pending 流水，不能使用 Only（多行即报错，导致已付款回调找不到单）。
	if f.ChannelOrderNo != "" {
		p, err := query.Clone().Where(payment.ChannelOrderNo(f.ChannelOrderNo)).First(ctx)
		if err == nil {
			return p.ID
		}
		if !ent.IsNotFound(err) {
			return 0
		}
	}
	p, err := query.Where(payment.GatewayOrderRefIsNil(), payment.StatusNEQ(payment.StatusSuccess)).Order(ent.Desc(payment.FieldID)).First(ctx)
	if err != nil {
		return 0
	}
	return p.ID
}

// parseCallbackForm 解析回调为扁平 map：XML（wechat）→ 元素名→文本；否则表单/查询串。
func parseCallbackForm(r *http.Request, body []byte) (map[string]string, error) {
	ct := r.Header.Get("Content-Type")
	if strings.Contains(ct, "xml") {
		return parseXMLMap(body)
	}
	// 入口已读取 body 供 webhook 验签使用，表单解析必须从保存的原文重读。
	r.Body = io.NopCloser(bytes.NewReader(body))
	if err := r.ParseForm(); err != nil {
		return nil, err
	}
	m := map[string]string{}
	for k := range r.Form {
		m[k] = r.Form.Get(k)
	}
	delete(m, "channel_id")
	if strings.Contains(ct, "json") {
		m = map[string]string{}
	}
	// JSON 回调体（epusdt 类）：UseNumber 保留原始字面——10.00 不得塌成 10
	//（验签按原文重算，签名不变式 ）
	if len(m) == 0 && len(body) > 0 {
		dec := json.NewDecoder(bytes.NewReader(body))
		dec.UseNumber()
		var j map[string]any
		if dec.Decode(&j) == nil {
			for k, v := range j {
				switch tv := v.(type) {
				case json.Number:
					m[k] = tv.String()
				case string:
					m[k] = tv
				case bool:
					m[k] = fmt.Sprintf("%v", tv)
				default:
					_ = tv
					if b, err := json.Marshal(v); err == nil {
						m[k] = string(b)
					}
				}
			}
		}
	}
	return m, nil
}

// isWebhookRequest webhook 分支判定：JSON 内容或渠道专属签名头存在。
// （stripe：Stripe-Signature；paypal：Paypal-Transmission-*——均为表单分支不可达的头）
func isWebhookRequest(r *http.Request, driver string) bool {
	if strings.Contains(r.Header.Get("Content-Type"), "json") {
		return true
	}
	return r.Header.Get("Stripe-Signature") != "" ||
		r.Header.Get("Paypal-Transmission-Id") != ""
}

// paypalOrderIDTokenRe PayPal return 捕获 token 白名单（匿名端点出站放大器——1.x M-11）。
var paypalOrderIDTokenRe = regexp.MustCompile(`^[A-Z0-9]{5,30}$`)

// parseXMLMap 扁平 XML（wechat 回调 <xml><k>v</k>...</xml>）→ map。
func parseXMLMap(body []byte) (map[string]string, error) {
	dec := xml.NewDecoder(bytes.NewReader(body))
	m := map[string]string{}
	var cur string
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			cur = t.Name.Local
		case xml.CharData:
			if cur != "" {
				m[cur] = string(t)
			}
		case xml.EndElement:
			cur = ""
		}
	}
	return m, nil
}

var _ = refundorder.ChannelWallet // 保持引用
