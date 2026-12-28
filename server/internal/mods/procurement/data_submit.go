package procurement

// /：采购提交与到手即加密。
//
// 流程（订阅 order.paid → 逐 upstream 项）：
// 1. 幂等建单（order_item_id 唯一）pending
// 2. fail-open 库存校验（stock_mode=real 且缓存不足时实时查；失败放行）
// 3. Gateway.Submit（幂等键 = 采购单 dedupe_key，随请求发送）
// - delivered → 卡密到手即加密（CardCipher.Seal）→ 落 procurement_items
// → 交付出口与 MarkFulfilled 同事务提交 → 发布 fulfilled
// - pending → MarkSubmitted（记 upstream_order_id + 退避调度）
// - 永久错误 → MarkRejected → 失败策略分流（auto_refund / manual）
// - 可重试 → BumpRetry（退避后由轮询/巡检再试）
//
// 铁律 11（采购侧）：上游卡密内存态 → 立即 Seal → 密文落库；全程零明文落盘零日志。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/NovaWorks/zcard-next/server/internal/data"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent"
	"log/slog"
	"strings"
	"time"

	catalogport "github.com/NovaWorks/zcard-next/server/internal/mods/catalog/port"
	fulfillmentport "github.com/NovaWorks/zcard-next/server/internal/mods/fulfillment/port"
	"github.com/NovaWorks/zcard-next/server/internal/mods/inventory"
	paymentport "github.com/NovaWorks/zcard-next/server/internal/mods/payment/port"
	supplyport "github.com/NovaWorks/zcard-next/server/internal/mods/supply/port"
	"github.com/NovaWorks/zcard-next/server/internal/platform/events"
	"github.com/NovaWorks/zcard-next/server/internal/platform/queue"
)

// orderPaidPayload order.paid 事件载荷（与 order 模块发布结构对齐）。
type orderPaidPayload struct {
	OrderNo   string `json:"order_no"`
	OrderID   uint64 `json:"order_id"`
	SubsiteID uint64 `json:"subsite_id"`
	Items     []struct {
		OrderItemID     uint64 `json:"order_item_id"`
		ProductID       uint64 `json:"product_id"`
		SkuID           uint64 `json:"sku_id"`
		Quantity        int32  `json:"quantity"`
		FulfillmentType string `json:"fulfillment_type"`
	} `json:"items"`
}

// ProcureService 采购服务（ 提交 / 三通道 / 失败策略）。
type ProcureService struct {
	repo   *ProcureRepo
	gw     supplyport.UpstreamGateway
	reader catalogport.ProductReader
	cipher *inventory.CardCipher
	attach fulfillmentport.AttachUpstreamDelivery
	refund paymentport.OrderRefunder
	outbox events.Writer
	enq    queue.Enqueuer
	log    *slog.Logger
}

// NewProcureService 构造。
func NewProcureService(
	repo *ProcureRepo,
	gw supplyport.UpstreamGateway,
	reader catalogport.ProductReader,
	cipher *inventory.CardCipher,
	attach fulfillmentport.AttachUpstreamDelivery,
	refund paymentport.OrderRefunder,
	outbox events.Writer,
	enq queue.Enqueuer,
	log *slog.Logger,
) *ProcureService {
	return &ProcureService{repo: repo, gw: gw, reader: reader, cipher: cipher, attach: attach, refund: refund, outbox: outbox, enq: enq, log: log}
}

// OnOrderPaid 订阅 order.paid（Dispatcher 注册；幂等由 processed_events 兜底）。
func (s *ProcureService) OnOrderPaid(ctx context.Context, env events.Envelope) error {
	var payload orderPaidPayload
	if err := json.Unmarshal(env.Payload, &payload); err != nil {
		return fmt.Errorf("procurement: 解析 order.paid 载荷失败: %w", err)
	}
	for _, it := range payload.Items {
		if it.FulfillmentType == "reuse" {
			// Shared sources are also recovered by the durable cron worker.
			if row, e := data.Client(ctx, s.repo.data).OrderItem.Get(ctx, it.OrderItemID); e == nil {
				_ = s.processReusable(ctx, row.DeliverySourceID)
			}
			continue
		}
		if it.FulfillmentType != "upstream" {
			continue // 本地卡密项由 fulfillment 模块履约
		}
		if err := s.processItem(ctx, payload, it.OrderItemID, it.ProductID, it.SkuID, it.Quantity); err != nil {
			if errors.Is(err, ErrOrderNotPurchasable) {
				continue
			}
			// 单条失败不阻断其余（错误留痕，重试由轮询/人工兜底）
			s.log.Error("procurement.process_item_failed",
				"order_no", payload.OrderNo, "order_item_id", it.OrderItemID, "err", err)
			if e := s.repo.recordMissing(ctx, it.OrderItemID); e != nil {
				s.log.Error("procurement.record_missing_failed", "order_item_id", it.OrderItemID, "err", e)
			}
		}
	}
	return nil
}

// processItem 单上游项采购编排（幂等：已存在采购单直接跳过）。
func (s *ProcureService) processItem(ctx context.Context, payload orderPaidPayload, orderItemID, productID, skuID uint64, quantity int32) error {
	it, e := data.Client(ctx, s.repo.data).OrderItem.Get(ctx, orderItemID)
	if e != nil {
		return e
	}
	if it.DeliveryKind != "card" {
		return fmt.Errorf("接码订单不能使用卡密采购")
	}
	// 幂等：该订单项已建采购单（重复投递 / 手动重试）
	if _, err := s.repo.GetByOrderItem(ctx, orderItemID); err == nil {
		return nil
	} else if !errors.Is(err, ErrNotFound) {
		return err
	}

	// 商品上游映射（upstream_source_id + product_code 判定）
	p, err := s.reader.Get(ctx, payload.SubsiteID, productID)
	if err != nil {
		return fmt.Errorf("procurement: 商品不可读: %w", err)
	}
	if p.UpstreamSourceID == 0 || p.UpstreamProductCode == "" {
		s.log.Warn("procurement.skip_non_upstream", "order_item_id", orderItemID, "product_id", productID)
		return fmt.Errorf("procurement: 上游商品映射缺失，需要人工核实")
	}

	// 规格选择：客户所选本地 SKU 的上游标识（acg=race|k=v 编码 / dujiao=sku_id）
	upstreamSKU := ""
	if skuID > 0 {
		upstreamSKU = s.reader.SkuUpstreamCode(ctx, payload.SubsiteID, skuID)
	}

	// 建单并持久化随机请求号；失败策略取渠道级配置，默认自动退款。
	failStrategy := "auto_refund"
	if s.gw != nil {
		if fs := s.gw.FailStrategyOf(ctx, p.UpstreamSourceID); fs != "" {
			failStrategy = fs
		}
	}
	po, err := s.repo.claimPurchase(ctx, orderItemID, p.UpstreamSourceID, p.UpstreamProductCode, quantity, failStrategy, payload.OrderNo, upstreamSKU)
	if err != nil {
		if errors.Is(err, ErrDuplicatePurchase) {
			return nil // 并发已建
		}
		return err
	}

	return s.submitClaimed(ctx, po, it)
}

// submitClaimed always reuses the persisted source, SKU, quantity and request key.
func (s *ProcureService) submitClaimed(ctx context.Context, po *ent.ProcurementOrder, it *ent.OrderItem) error {
	pi, err := s.repo.ItemByProcurement(ctx, po.ID)
	if err != nil {
		return err
	}
	code, _ := po.UpstreamSourceSnapshot["product_code"].(string)
	if code == "" {
		code = pi.UpstreamSku
	}
	sku, _ := po.UpstreamSourceSnapshot["sku_id"].(string)

	traceID := po.TraceID
	tracePrefix := fmt.Sprintf("po-%d-", po.ID)
	if !strings.HasPrefix(traceID, tracePrefix) {
		traceID = tracePrefix + traceID
	}
	_ = s.repo.EnsureTraceID(ctx, po.ID, traceID)

	// 提交
	form, err := data.UpstreamFormSubmission(it.FormAnswers, po.ConnectionID, code)
	if err != nil {
		return s.repo.MarkManual(ctx, po.ID, err.Error())
	}
	request := supplyport.PurchaseRequest{
		ManualFormData:    form,
		ConnectionID:      po.ConnectionID,
		ProductCode:       code,
		UpstreamSKU:       sku,
		Quantity:          int(pi.Quantity),
		DownstreamOrderNo: po.DedupeKey,
		TraceID:           traceID,
	}
	// A late CNY retail payment must keep the legacy procurement currency.
	// A frozen supplier quote below takes precedence over the retail currency.
	parent, err := data.Client(ctx, s.repo.data).Order.Get(ctx, it.OrderID)
	if err != nil {
		return s.repo.MarkManual(ctx, po.ID, "无法核对采购订单的原币种")
	}
	request.CardCurrency = parent.BaseCurrency
	if request.CardCurrency == "" {
		request.CardCurrency = data.DefaultBaseCurrency
	}
	request, err = s.frozenCardRequest(it, request)
	if err != nil {
		return s.repo.MarkManual(ctx, po.ID, err.Error())
	}
	res, err := s.gw.Submit(ctx, request)
	// Once sent, preserve the outcome even if the caller timed out. This context
	// only covers bounded local persistence/delivery, never another purchase.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	if err != nil {
		return s.handleSubmitError(ctx, po.ID, err)
	}
	if res == nil {
		return s.repo.MarkManual(ctx, po.ID, "采购回执缺失，请核对原采购结果")
	}
	// Save the supplier order separately, BEFORE sealing/storing the receipt.
	// If local receipt persistence fails, recovery can query the original order.
	if err := s.repo.recordUpstreamOrder(ctx, po.ID, res.UpstreamOrderID); err != nil {
		return err
	}

	if err := s.recordCardReceiptCost(ctx, it, res.Amount); err != nil {
		return s.repo.MarkManual(ctx, po.ID, err.Error())
	}
	switch res.Status {
	case "delivered":
		if res.BundleQuantity != 0 {
			return s.finalizeZCardBundle(ctx, po, res.BundleQuantity, res.Cards, res.Amount)
		}
		if res.ACG != nil {
			return s.finalizeACG(ctx, po, res.ACG, res.Cards, res.Amount)
		}
		return s.finalizeDelivered(ctx, po.ID, it.OrderID, it.ID, it.ProductID, it.SubsiteID, res.Cards, res.Amount)
	case "pending", "submitted", "paid", "accepted", "processing":
		// dujiao 等上游：钱包受理即 paid（异步交付）——轮询/回调推进
		// 受理：记 upstream_order_id + 退避（默认间隔表首档 30s）
		next := time.Now().UTC().Add(30 * time.Second)
		if err := s.repo.MarkSubmitted(ctx, po.ID, res.UpstreamOrderID, next); err != nil {
			return err
		}
		s.log.Info("procurement.submitted", "id", po.ID, "upstream_order_id", res.UpstreamOrderID)
		return s.schedulePoll(ctx, po.ID, 30*time.Second)
	default:
		return fmt.Errorf("procurement: 未知上游状态 %q", res.Status)
	}
}

// finalizeDelivered 同步拿货成功：到手即加密 → 落库 → 交付出口 → 事件。
func (s *ProcureService) finalizeDelivered(ctx context.Context, poID, orderID, orderItemID, productID, subsiteID uint64, cards []string, amount int64) error {
	return s.finalizeReceipt(ctx, poID, productID, subsiteID, cards, amount, false)
}

func (s *ProcureService) finalizeReceipt(ctx context.Context, poID, productID, subsiteID uint64, cards []string, amount int64, whole bool) error {
	// Persist the encrypted receipt before attempting local delivery. Never buy again to recover it.
	sealed := make([][]byte, 0, len(cards))
	for _, plain := range cards {
		ct, err := s.cipher.Seal(plain, productID, subsiteID)
		if err != nil {
			return fmt.Errorf("procurement: 卡密加密失败: %w", err)
		}
		sealed = append(sealed, ct)
	}
	if err := s.repo.saveReceipt(ctx, poID, sealed, whole); err != nil {
		return err
	}
	err := s.deliverReceipt(ctx, poID, amount)
	if err != nil {
		s.log.Error("procurement.attach_delivery_failed", "po_id", poID, "err", err)
		// A persisted polling receipt is also recovered by patrol if enqueueing fails.
		_ = s.repo.recordDeliveryFailure(ctx, poID)
		_ = s.schedulePoll(ctx, poID, time.Minute)
	}
	return err
}

// retryExhaustedReason 是重试耗尽转人工的固定文案；maxManualCauseRunes 是其后所附原因的字符上限。
const (
	retryExhaustedReason = "采购提交重试已耗尽，请检查库存、规格和余额后人工处理"
	maxManualCauseRunes  = 200
)

// withCause 把原因按字符截断到 maxManualCauseRunes 后拼在固定文案后面；没有原因时只给固定文案。
func withCause(fixed, cause string) string {
	cause = strings.TrimSpace(cause)
	if cause == "" {
		return fixed
	}
	if r := []rune(cause); len(r) > maxManualCauseRunes {
		cause = string(r[:maxManualCauseRunes])
	}
	return fixed + "；原因：" + cause
}

// uncertainCause 取未确认错误在哨兵之后的原因。网关只对插件驱动带出原因（宿主固定串或已遮蔽凭据并截断的驱动消息），
// 内置适配器给的是裸哨兵，这里得到空串。
func uncertainCause(err error) string {
	if cause, ok := strings.CutPrefix(err.Error(), supplyport.ErrUpstreamUncertain.Error()+": "); ok {
		return cause
	}
	return ""
}

// handleSubmitError 提交失败分流：永久错误 → rejected → 失败策略；其余 → 退避重试。
func (s *ProcureService) handleSubmitError(ctx context.Context, poID uint64, err error) error {
	var cardRejection *supplyport.CardPurchaseRejection
	if errors.As(err, &cardRejection) || errors.Is(err, supplyport.ErrCardQuoteChanged) {
		if proofErr := s.recordCardRejection(ctx, poID, err); proofErr != nil {
			return s.repo.MarkManual(ctx, poID, "卡密拒绝凭证无法核对，请核实原采购结果后处理")
		}
		err = supplyport.ErrCardPurchaseRejected
	}
	if errors.Is(err, supplyport.ErrUpstreamFormInvalid) {
		return s.repo.MarkManual(ctx, poID, "上游填写资料校验未通过，请核对上游商品规则和客户资料后人工处理")
	}
	// 防重键冲突（acg request_no 重复即报错）：上游可能已受理首请求（响应丢失
	// 场景），重试永远撞墙、自动退款可能造成上游已成交却退客户款 → 立即转人工核对
	if errors.Is(err, supplyport.ErrUpstreamDuplicate) || errors.Is(err, supplyport.ErrUpstreamUncertain) {
		reason := "采购请求编号被上游判定重复，无法确认本单是否成交；请核实原上游订单后处理，系统不会重新采购"
		strategy := "manual_duplicate_submit"
		if errors.Is(err, supplyport.ErrUpstreamUncertain) {
			reason = withCause("上游采购结果无法确认，可能已扣款或发货；请核实原上游订单后处理，系统不会重新采购或自动退款", uncertainCause(err))
			strategy = "manual_uncertain_submit"
		}
		if merr := s.repo.MarkManual(ctx, poID, reason); merr != nil {
			return merr
		}
		s.log.Warn("procurement.submit_requires_review", "id", poID, "strategy", strategy, "reason", reason)
		s.publish(ctx, events.ProcurementFailed, poID, map[string]any{
			"procurement_id": poID, "reason": reason, "strategy": strategy,
		})
		return nil
	}
	if errors.Is(err, supplyport.ErrUpstreamBalance) {
		if e := s.repo.MarkManual(ctx, poID, "上游账户余额不足，等待管理员补卡或核实后退款"); e != nil {
			return e
		}
		s.publish(ctx, events.ProcurementFailed, poID, map[string]any{"procurement_id": poID, "reason": "上游账户余额不足", "strategy": "manual_balance"})
		return nil
	}
	permanent := errors.Is(err, supplyport.ErrCardPurchaseRejected) || errors.Is(err, supplyport.ErrCardPurchaseNotAccepted) || errors.Is(err, supplyport.ErrUpstreamDeleted) ||
		errors.Is(err, supplyport.ErrUpstreamUnavailable) ||
		errors.Is(err, supplyport.ErrUpstreamBalance) ||
		// 上游明确无库存：永久拒绝（否则空 upstream_order_id 进轮询死循环到 24h
		// 才转人工；即刻走失败策略让付款顾客马上退款，符合 fail-open 补偿语义）
		errors.Is(err, supplyport.ErrUpstreamNoStock)
	if permanent {
		reason := err.Error()
		if merr := s.repo.MarkRejected(ctx, poID, reason); merr != nil {
			return merr
		}
		s.log.Warn("procurement.rejected", "id", poID, "reason", reason)
		return s.applyFailStrategy(ctx, poID, reason)
	}
	if !errors.Is(err, supplyport.ErrUpstreamRetryable) {
		return s.repo.MarkManual(ctx, poID, "采购结果无法确认，请核对原上游订单后处理；系统不会重新采购")
	}
	po, getErr := s.repo.Get(ctx, poID)
	if getErr != nil {
		return getErr
	}
	if int(po.RetryCount) >= len(pollIntervals) {
		// 本次失败的原因就是最后一次重试要记下的原因（认领重试时 last_error 已被清空）。
		return s.repo.MarkManual(ctx, poID, withCause(retryExhaustedReason, err.Error()))
	}
	delay := time.Duration(pollIntervals[po.RetryCount]) * time.Second
	s.log.Warn("procurement.submit_retryable", "id", poID, "err", err)
	if err := s.repo.BumpRetry(ctx, poID, time.Now().UTC().Add(delay), submitRetryPrefix+err.Error()); err != nil {
		return err
	}
	return s.schedulePoll(ctx, poID, delay)
}

// applyFailStrategy 失败策略：auto_refund → 退款编排；manual → 人工终态 + 事件。
func (s *ProcureService) applyFailStrategy(ctx context.Context, poID uint64, reason string) error {
	po, err := s.repo.Get(ctx, poID)
	if err != nil {
		return err
	}
	if string(po.FailStrategy) == "manual" {
		if err := s.repo.MarkManual(ctx, poID, reason); err != nil {
			return err
		}
		s.publish(ctx, events.ProcurementFailed, poID, map[string]any{
			"procurement_id": poID, "reason": reason, "strategy": "manual",
		})
		return nil
	}
	// auto_refund：创建本地退款单（channel=upstream）→ 驱动订单退款流转
	if err := s.repo.MarkRefunding(ctx, poID); err != nil {
		return err
	}
	if s.refund != nil {
		// 金额 0 = 按订单实付全额退款（payment 内部核算）
		orderID, oerr := s.repo.OrderIDOf(ctx, poID)
		if oerr != nil {
			s.log.Error("procurement.order_resolve_failed", "po_id", poID, "err", oerr)
		} else if err := s.refundRejectedCard(ctx, poID, orderID, reason); err != nil {
			s.log.Error("procurement.auto_refund_failed", "po_id", poID, "order_id", orderID, "err", err)
			_ = s.repo.MarkManual(ctx, poID, "自动退款失败转人工: "+err.Error())
			s.publish(ctx, events.ProcurementFailed, poID, map[string]any{
				"procurement_id": poID, "reason": reason, "strategy": "auto_refund_failed_manual",
			})
			return nil
		}
	}
	s.publish(ctx, events.ProcurementFailed, poID, map[string]any{
		"procurement_id": poID, "reason": reason, "strategy": "auto_refund",
	})
	return nil
}

// schedulePoll 退避调度：入队轮询任务（critical 队列；降级模式进程内执行）。
func (s *ProcureService) schedulePoll(ctx context.Context, poID uint64, delay time.Duration) error {
	po, err := s.repo.Get(ctx, poID)
	if err != nil {
		return err
	}
	payload, _ := json.Marshal(map[string]uint64{"procurement_id": poID})
	if s.enq == nil || !s.enq.Enabled() {
		// 降级：直接异步轮询
		go func() {
			time.Sleep(delay)
			runCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Minute)
			defer cancel()
			if err := s.PollOne(runCtx, poID); err != nil {
				s.log.Warn("procurement.poll_failed", "po_id", poID, "err", err)
			}
		}()
		return nil
	}
	return s.enq.Enqueue(ctx, queue.Task{
		Type:      PollTaskType,
		Payload:   payload,
		Queue:     queue.QueueCritical,
		DedupeKey: fmt.Sprintf("%s:%d:%d:%d", PollTaskType, poID, po.RetryCount, po.NextRetryAt.UnixNano()),
		ProcessIn: delay,
	})
}

// publish 发布采购事件（procurement.fulfilled / procurement.failed）。
func (s *ProcureService) publish(ctx context.Context, typ string, poID uint64, payload map[string]any) {
	if s.outbox == nil {
		return
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return
	}
	agg := fmt.Sprintf("proc:%d", poID)
	_ = s.outbox.Write(ctx, "procurement", typ, agg, agg, raw)
}

func (s *ProcureService) refundRejectedCard(ctx context.Context, poID, orderID uint64, reason string) error {
	if refunder, ok := s.refund.(paymentport.RejectedCardRefunder); ok {
		return refunder.RefundRejectedCard(ctx, poID)
	}
	return s.refund.RefundOrder(ctx, orderID, 0, "上游采购失败自动退款: "+reason)
}
