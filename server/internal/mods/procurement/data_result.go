package procurement

// 三通道结果获取（友商标准照搬 + 间隔表）：
// 1. 轮询：指数退避间隔表 [30s×2, 1m×2, 2m×2, 5m×2, 10m]（约 30 分钟）；
// 耗尽不标记失败，移交巡检（cron 30min）
// 2. 巡检：拉 polling/submitted 单查上游；超 24h 卡死 → manual + 告警事件
// 3. 回调：上游主动通知（ 自家协议回调）；三通道汇聚同一
// confirmResult 入口，状态机 + dedupe 幂等（并发到达同一终态只生效一次）
//
// PollTaskType 任务类型（critical 队列；worker mux 注册）。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	supplyport "github.com/NovaWorks/zcard-next/server/internal/mods/supply/port"
	"github.com/NovaWorks/zcard-next/server/internal/platform/events"
)

// PollTaskType 轮询任务类型（asynq mux 精确匹配）。
const PollTaskType = "procurement.poll"

// pollIntervals 指数退避间隔表（秒）：30s×2, 1m×2, 2m×2, 5m×2, 10m×1。
var patrolSlots = make(chan struct{}, 8)

var pollIntervals = []int{30, 30, 60, 60, 120, 120, 300, 300, 600}

// PollOne 轮询单张采购单（退避表按 retry_count 取间隔；耗尽移交巡检不标记失败）。
func (s *ProcureService) PollOne(ctx context.Context, poID uint64) error {
	return s.pollOne(ctx, poID, true)
}

func (s *ProcureService) pollOne(ctx context.Context, poID uint64, worker bool) error {
	po, err := s.repo.Get(ctx, poID)
	if err != nil {
		return err
	}
	switch string(po.Status) {
	case "rejected", "refunding", "refunded", "manual":
		return nil // 终态
	case "pending":
		// 提交尚未受理（上游排队中）——按退避继续
	}

	receipt, err := s.repo.ReceivedContent(ctx, poID)
	if err != nil {
		return err
	}
	if len(receipt) > 0 || string(po.Status) == "fulfilled" {
		return s.deliverReceipt(ctx, poID, 0)
	}
	if po.UpstreamOrderID == "" {
		if worker {
			return s.retrySubmission(ctx, po)
		}
		if safeSubmitRetry(po) || po.NextRetryAt.After(time.Now().UTC()) {
			return errors.New("没有可查询的上游单号，后台恢复不会重新采购")
		}
		return s.repo.MarkManual(ctx, po.ID, "上游单号缺失，请核实上游扣款和出货结果后人工补发")
	}

	// Advance the scan cursor even when the provider query fails or times out.
	if err := s.repo.touchPollAttempt(ctx, po.ID); err != nil {
		return err
	}
	// 三通道汇聚：查询上游 → 结果确认
	info, err := s.gw.Query(ctx, po.ConnectionID, po.UpstreamOrderID)
	if err != nil {
		return s.handlePollError(ctx, po.ID, err)
	}
	if err := s.repo.markPollAnswered(ctx, po.ID); err != nil {
		return err
	}
	if info.Status == "delivered" && info.BundleQuantity != 0 {
		return s.finalizeZCardBundle(ctx, po, info.BundleQuantity, info.Cards, info.Amount)
	}
	if info.Status == "delivered" && info.ACG != nil {
		return s.finalizeACG(ctx, po, info.ACG, info.Cards, info.Amount)
	}
	return s.confirmResult(ctx, po.ID, info.Status, info.Cards, info.Amount)
}

// confirmResult 三通道统一结果入口（轮询/巡检/回调汇聚）：
// 并发到达同一终态只生效一次（状态机 CAS）。
func (s *ProcureService) confirmResult(ctx context.Context, poID uint64, status string, cards []string, amount int64) error {
	switch status {
	case "delivered":
		po, err := s.repo.Get(ctx, poID)
		if err != nil {
			return err
		}
		oi, err := s.repo.OrderItemInfo(ctx, po.OrderItemID)
		if err != nil {
			return err
		}
		return s.finalizeDelivered(ctx, po.ID, oi.OrderID, po.OrderItemID, oi.ProductID, oi.SubsiteID, cards, amount)
	case "rejected", "failed":
		return s.handleSubmitError(ctx, poID, errors.New("上游返回终态失败"))
	case "refunded", "partially_refunded", "refunding", "canceled", "cancelled", "expired":
		return s.repo.MarkManual(ctx, poID, "上游订单已退款、退款中或已取消，请核对上游金额后人工处理；不会使用旧交付记录发货")
	default:
		// pending：推进轮询档位
		po, err := s.repo.Get(ctx, poID)
		if err != nil {
			return err
		}
		idx := int(po.RetryCount)
		if idx >= len(pollIntervals) {
			// 间隔表耗尽：不标记失败，移交巡检（30min cron 兜底）；
			// 已是 polling 则不再迁移（幂等）
			if string(po.Status) != "polling" {
				if err := s.repo.MarkPolling(ctx, poID); err != nil {
					return err
				}
			}
			s.log.Info("procurement.poll_exhausted_patrol", "po_id", poID)
			return nil
		}
		delay := time.Duration(pollIntervals[idx]) * time.Second
		if err := s.repo.BumpRetry(ctx, poID, time.Now().UTC().Add(delay), "pending"); err != nil {
			return err
		}
		return s.schedulePoll(ctx, poID, delay)
	}
}

// handlePollError 轮询查询失败：可重试退避；永久错误 → rejected 分流。
func (s *ProcureService) handlePollError(ctx context.Context, poID uint64, err error) error {
	if errors.Is(err, supplyport.ErrUpstreamDriverBlocked) {
		// 驱动无法再查单，上游订单状态未知：不退款、不再轮询，交人工核对。
		return s.repo.MarkManual(ctx, poID, "渠道驱动插件已被停止执行（安全撤销、不兼容或安装包缺失），请人工核对上游订单后处理")
	}
	if errors.Is(err, supplyport.ErrUpstreamDeleted) || errors.Is(err, supplyport.ErrUpstreamUnavailable) {
		reason := err.Error()
		if merr := s.repo.MarkRejected(ctx, poID, reason); merr != nil {
			return merr
		}
		return s.applyFailStrategy(ctx, poID, reason)
	}
	po, gerr := s.repo.Get(ctx, poID)
	if gerr != nil {
		return gerr
	}
	idx := int(po.RetryCount)
	if idx >= len(pollIntervals) {
		if err := s.repo.MarkPolling(ctx, poID); err != nil {
			return err
		}
		return nil // 移交巡检
	}
	delay := time.Duration(pollIntervals[idx]) * time.Second
	if err := s.repo.BumpRetry(ctx, poID, time.Now().UTC().Add(delay), err.Error()); err != nil {
		return err
	}
	return s.schedulePoll(ctx, poID, delay)
}

// Patrol 巡检：拉 polling/submitted 单逐个查上游；距最近一次查到上游超过 24h → manual + 事件。
// 上游持续答“处理中”的单会一直查下去；查单持续失败的单不刷新计时，满 24h 转人工（不退款）。
// cron 每 15 秒扫描到期单；慢查询在有界后台任务中执行。
func (s *ProcureService) Patrol(ctx context.Context) {
	if err := s.repo.reconcileMissing(ctx); err != nil {
		s.log.Warn("procurement.missing_reconcile_failed", "err", err)
	}
	rows, err := s.repo.ListPollable(ctx, 100)
	if err != nil {
		s.log.Warn("procurement.patrol_list_failed", "err", err)
		return
	}
	now := time.Now().UTC()
	for _, po := range rows {
		// 没有扫描锚点的旧单也参与超时保护。
		anchor := po.LastPollAt
		if anchor.IsZero() {
			anchor = po.CreatedAt
		}
		if now.Sub(anchor) > 24*time.Hour {
			reason := fmt.Sprintf("采购单 %d 超过 24 小时没有从上游查到结果，转人工处理；请核实上游订单后处理，系统不会自动退款", po.ID)
			if err := s.repo.MarkManual(ctx, po.ID, reason); err != nil {
				s.log.Warn("procurement.patrol_manual_failed", "po_id", po.ID, "err", err)
				continue
			}
			s.publish(ctx, events.ProcurementFailed, po.ID, map[string]any{
				"procurement_id": po.ID, "reason": reason, "strategy": "manual_24h_stale",
			})
			continue
		}
		if s.enq != nil && s.enq.Enabled() {
			if err := s.schedulePoll(ctx, po.ID, 0); err != nil {
				s.log.Warn("procurement.patrol_enqueue_failed", "po_id", po.ID, "err", err)
			}
			continue
		}
		select {
		case patrolSlots <- struct{}{}:
			go func(id uint64) {
				defer func() { <-patrolSlots }()
				runCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
				defer cancel()
				if err := s.PollOne(runCtx, id); err != nil {
					s.log.Warn("procurement.patrol_poll_failed", "po_id", id, "err", err)
				}
			}(po.ID)
		default:
			return // Remaining due rows stay eligible for the next scan.
		}
	}
}

// RunPollTask 队列任务入口（payload {"procurement_id": N}）。
func (s *ProcureService) RunPollTask(ctx context.Context, payload []byte) error {
	var req struct {
		ProcurementID uint64 `json:"procurement_id"`
	}
	if err := json.Unmarshal(payload, &req); err != nil {
		return fmt.Errorf("procurement.poll: 解析任务载荷失败: %w", err)
	}
	if req.ProcurementID == 0 {
		return nil
	}
	return s.PollOne(ctx, req.ProcurementID)
}
