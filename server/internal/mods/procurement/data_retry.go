package procurement

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/NovaWorks/zcard-next/server/internal/data"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/order"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/procurementorder"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/refundorder"
)

const submitRetryPrefix = "[采购可重试] "

func safeSubmitRetry(po *ent.ProcurementOrder) bool {
	return strings.HasPrefix(po.LastError, submitRetryPrefix) ||
		po.LastError == "adapter.acgfaka: 上游拒绝(0): 订单未完成，请检查库存、规格或余额后再试"
}

func (s *ProcureService) retrySubmission(ctx context.Context, po *ent.ProcurementOrder) error {
	// Another worker may have consumed the retry proof and started the original
	// request. Respect its lease before treating the missing receipt as unknown.
	if po.Status == procurementorder.StatusPending && po.NextRetryAt.After(time.Now().UTC()) {
		return nil
	}
	if po.Status != procurementorder.StatusPending || !safeSubmitRetry(po) {
		return s.repo.MarkManual(ctx, po.ID, "上游单号缺失，请核实上游扣款和出货结果后人工补发")
	}
	if int(po.RetryCount) >= len(pollIntervals) {
		// 重试期间原因已写在 last_error 里（带内部前缀），去掉前缀后附在固定文案后面。
		return s.repo.MarkManual(ctx, po.ID, withCause(retryExhaustedReason, strings.TrimPrefix(po.LastError, submitRetryPrefix)))
	}
	it, claimed, err := s.repo.claimSubmissionRetry(ctx, po)
	if errors.Is(err, ErrOrderNotPurchasable) {
		_, err := data.Client(ctx, s.repo.data).ProcurementOrder.Update().Where(procurementorder.ID(po.ID), procurementorder.StatusEQ(procurementorder.StatusPending)).SetStatus(procurementorder.StatusManual).SetLastError("原订单已关闭、取消或正在退款，已停止采购重试").ClearNextRetryAt().Save(ctx)
		return err
	}
	if err != nil || !claimed {
		return err
	}
	return s.submitClaimed(ctx, po, it)
}

// Consume the retry proof under the same order lock used by refunds. A crash
// after this commit is uncertain and cannot trigger another purchase.
func (r *ProcureRepo) claimSubmissionRetry(ctx context.Context, po *ent.ProcurementOrder) (it *ent.OrderItem, claimed bool, err error) {
	anchor, err := data.Client(ctx, r.data).OrderItem.Get(ctx, po.OrderItemID)
	if err != nil {
		return nil, false, err
	}
	err = data.PurchaseRetry(ctx, r.data, func(ctx context.Context) error {
		claimed = false
		c := data.Client(ctx, r.data)
		if err := c.Order.UpdateOneID(anchor.OrderID).AddVersion(0).Exec(ctx); err != nil {
			return err
		}
		var err error
		it, err = c.OrderItem.Get(ctx, po.OrderItemID)
		if err != nil {
			return err
		}
		o, err := c.Order.Get(ctx, anchor.OrderID)
		if err != nil {
			return err
		}
		if it.OrderID != anchor.OrderID || it.DeliveryKind != "card" || it.CanceledQuantity > 0 || it.FulfillmentStatus == "refunded" || it.FulfillmentStatus == "delivered" ||
			(o.Status != order.StatusPaid && o.Status != order.StatusFulfilling && o.Status != order.StatusPartiallyDelivered) {
			return ErrOrderNotPurchasable
		}
		busy, err := c.RefundOrder.Query().Where(refundorder.OrderID(o.ID), refundorder.StatusIn("created", "processing")).Exist(ctx)
		if err != nil {
			return err
		}
		if busy {
			return ErrOrderNotPurchasable
		}
		now := time.Now().UTC()
		n, err := c.ProcurementOrder.Update().Where(
			procurementorder.ID(po.ID), procurementorder.StatusEQ(procurementorder.StatusPending),
			procurementorder.RetryCountEQ(po.RetryCount), procurementorder.LastErrorEQ(po.LastError),
			procurementorder.Or(procurementorder.UpstreamOrderIDIsNil(), procurementorder.UpstreamOrderIDEQ("")),
			procurementorder.NextRetryAtLTE(now),
		).SetLastError("").SetLastPollAt(now).SetNextRetryAt(now.Add(5 * time.Minute)).Save(ctx)
		claimed = n == 1
		return err
	})
	return
}

// touchPollAttempt 查单前推后下一次巡检（查单失败或超时也不会被立刻重复拉起）。
// 不刷新 last_poll_at：它记的是最近一次查到上游的时间，巡检的 24 小时兜底按它计，见 markPollAnswered。
// 例外是提交后头约 30 分钟的退避重试（BumpRetry 次数有上限），所以兜底最晚约 24.5 小时触发。
func (r *ProcureRepo) touchPollAttempt(ctx context.Context, id uint64) error {
	_, err := data.Client(ctx, r.data).ProcurementOrder.Update().Where(procurementorder.ID(id),
		procurementorder.StatusIn(procurementorder.StatusPending, procurementorder.StatusSubmitted, procurementorder.StatusPolling),
	).SetNextRetryAt(time.Now().UTC().Add(30 * time.Minute)).Save(ctx)
	return err
}

// markPollAnswered 查到上游（哪怕仍在处理中）时刷新 last_poll_at。查单持续失败时它不再前移，满 24 小时由巡检转人工。
func (r *ProcureRepo) markPollAnswered(ctx context.Context, id uint64) error {
	_, err := data.Client(ctx, r.data).ProcurementOrder.Update().Where(procurementorder.ID(id),
		procurementorder.StatusIn(procurementorder.StatusPending, procurementorder.StatusSubmitted, procurementorder.StatusPolling),
	).SetLastPollAt(time.Now().UTC()).Save(ctx)
	return err
}
