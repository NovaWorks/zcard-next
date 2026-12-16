package notify

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"time"

	"github.com/NovaWorks/zcard-next/server/internal/data"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent"
	"github.com/NovaWorks/zcard-next/server/internal/platform/events"
)

// Both accounts share the same outbox event. Keep a distinct delivery type
// so the sender can recheck the correct subscription on every retry.
const telegramSupplyRecharge = "recharge.supply_succeeded"

func (d *Dispatcher) RegisterTelegramMembers(bus *data.Dispatcher) {
	for _, typ := range []string{events.UserRegistered, events.RechargeSucceeded, events.RechargeReview} {
		bus.Register(data.HandlerReg{Consumer: "notify.telegram_members", Type: typ, Fn: d.EnqueueTelegramMember, Transactional: true})
	}
}

// Reconcile committed credits independently of Telegram configuration.
func (d *Dispatcher) EnqueueTelegramMember(ctx context.Context, env events.Envelope) error {
	if env.SubsiteID != 0 || (env.EventID == 0 && len(env.Payload) == 0) {
		return nil
	}
	var payload struct {
		UserID     uint64 `json:"user_id"`
		RechargeID uint64 `json:"recharge_id"`
		PaymentID  uint64 `json:"payment_id"`
		SubsiteID  uint64 `json:"subsite_id"`
		Category   string `json:"category"`
	}
	if err := json.Unmarshal(env.Payload, &payload); err != nil {
		return err
	}
	if payload.SubsiteID != 0 {
		return nil
	}
	if env.EventID == 0 {
		return fmt.Errorf("会员通知缺少事件标识")
	}
	client := data.Client(ctx, d.repo.data)
	event, err := client.OutboxEvent.Get(ctx, env.EventID)
	if err != nil {
		return err
	}
	if event.Type != env.Type {
		return fmt.Errorf("会员通知事件类型不一致")
	}
	typ, label, body, bizType, bizID := env.Type, "", "", "user", payload.UserID
	switch env.Type {
	case events.UserRegistered:
		if payload.UserID == 0 {
			return fmt.Errorf("会员通知缺少会员标识")
		}
		u, err := client.User.Get(ctx, payload.UserID)
		if ent.IsNotFound(err) {
			return nil
		}
		if err != nil {
			return err
		}
		label = "新会员注册"
		body = fmt.Sprintf("会员 ID：%d\n用户名：%s\n事件时间：%s", u.ID, html.EscapeString(u.Username), event.CreatedAt.Format(time.RFC3339))
	case events.RechargeSucceeded:
		if payload.UserID == 0 || payload.RechargeID == 0 || payload.PaymentID == 0 {
			return fmt.Errorf("充值通知缺少关联标识")
		}
		n, err := d.repo.rechargeCredit(ctx, payload.RechargeID, payload.UserID, payload.PaymentID)
		if err != nil || n == nil {
			return err
		}
		typ, label, body, bizType, bizID = n.typ, n.label, n.body, "recharge", payload.RechargeID
	case events.RechargeReview:
		p, err := client.Payment.Get(ctx, payload.PaymentID)
		if err != nil {
			return err
		}
		if p.SubsiteID != 0 || p.ReviewReason == "" || p.RechargeOrderID == 0 || p.RechargeOrderID != payload.RechargeID || p.OrderID != 0 {
			return nil
		}
		reason := map[string]string{
			data.ReviewReceipt:   "回执金额、币种或单位异常",
			data.ReviewDuplicate: "同一充值单存在其他付款或已关闭",
			data.ReviewHold:      "付款已确认，入账暂缓",
			data.ReviewLedger:    "入账流水或支付快照异常",
		}[payload.Category]
		if reason == "" {
			return fmt.Errorf("充值复核类别无效")
		}
		label, bizType, bizID = "充值异常待复核", "recharge_review", p.ID
		body = fmt.Sprintf("充值单：#%d\n支付单：#%d\n%s\n请登录后台核对支付流水和账本。", p.RechargeOrderID, p.ID, reason)
	default:
		return nil
	}
	c := d.telegram()
	if c == nil {
		return nil
	}
	cfg, err := c.tgConfig(ctx)
	if err != nil {
		return err
	}
	targets := telegramTargets(cfg)
	if !telegramEnabled(cfg, typ) || len(targets) == 0 {
		return nil
	}
	raw, err := c.settings.GetJSON(ctx, "site", "name")
	if err != nil {
		return err
	}
	name := "ZCard"
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &name); err != nil {
			return err
		}
	}
	if len([]rune(name)) > 30 {
		name = string([]rune(name)[:30])
	}
	return d.repo.enqueueTelegram(ctx, env.EventID, typ, bizID,
		html.EscapeString(name+" · "+label), body, targets, bizType)
}
