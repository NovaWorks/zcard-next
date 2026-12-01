package notify

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"strings"
	"time"

	"github.com/NovaWorks/zcard-next/server/internal/data"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/payment"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/rechargeorder"
	"github.com/NovaWorks/zcard-next/server/internal/platform/events"
	"github.com/NovaWorks/zcard-next/server/internal/platform/money"
)

func (d *Dispatcher) RegisterTelegramMembers(bus *data.Dispatcher) {
	for _, typ := range []string{events.UserRegistered, events.RechargeSucceeded} {
		bus.Register(data.HandlerReg{Consumer: "notify.telegram_members", Type: typ, Fn: d.EnqueueTelegramMember, Transactional: true})
	}
}

// EnqueueTelegramMember only writes delivery jobs. The existing sender handles
// network requests, retries, current switches and per-topic delivery keys.
func (d *Dispatcher) EnqueueTelegramMember(ctx context.Context, env events.Envelope) error {
	c := d.telegram()
	if c == nil || env.SubsiteID != 0 {
		return nil
	}
	label := map[string]string{events.UserRegistered: "新会员注册", events.RechargeSucceeded: "会员充值到账"}[env.Type]
	if label == "" {
		return nil
	}
	cfg, err := c.tgConfig(ctx)
	if err != nil {
		return err
	}
	targets := telegramTargets(cfg)
	if !telegramEnabled(cfg, env.Type) || len(targets) == 0 {
		return nil
	}
	var payload struct {
		UserID     uint64 `json:"user_id"`
		RechargeID uint64 `json:"recharge_id"`
		PaymentID  uint64 `json:"payment_id"`
		SubsiteID  uint64 `json:"subsite_id"`
	}
	if err := json.Unmarshal(env.Payload, &payload); err != nil {
		return err
	}
	if payload.SubsiteID != 0 {
		return nil
	}
	if env.EventID == 0 || payload.UserID == 0 {
		return fmt.Errorf("会员通知缺少事件或会员标识")
	}
	client := data.Client(ctx, d.repo.data)
	event, err := client.OutboxEvent.Get(ctx, env.EventID)
	if err != nil {
		return err
	}
	if event.Type != env.Type {
		return fmt.Errorf("会员通知事件类型不一致")
	}
	u, err := client.User.Get(ctx, payload.UserID)
	if ent.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	lines := []string{
		fmt.Sprintf("会员 ID：%d", u.ID),
		"用户名：" + html.EscapeString(u.Username),
		"事件时间：" + event.CreatedAt.Format(time.RFC3339),
	}
	bizType, bizID := "user", u.ID
	if env.Type == events.RechargeSucceeded {
		ro, err := client.RechargeOrder.Get(ctx, payload.RechargeID)
		if ent.IsNotFound(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if ro.Target != rechargeorder.TargetBalance || ro.Status != rechargeorder.StatusSuccess {
			return nil
		}
		if ro.UserID != u.ID || ro.PaymentID == 0 || ro.PaymentID != payload.PaymentID {
			return fmt.Errorf("充值通知事件与充值单不一致")
		}
		p, err := client.Payment.Get(ctx, ro.PaymentID)
		if err != nil {
			return err
		}
		if p.SubsiteID != 0 || p.Status != payment.StatusSuccess {
			return nil
		}
		if p.RechargeOrderID != ro.ID {
			return fmt.Errorf("充值通知事件与支付单不一致")
		}
		// Amounts are base-currency cents, not gateway charged units. Old
		// payments without a base-currency snapshot used CNY.
		var snapshot struct {
			BaseCurrency string `json:"base_currency"`
		}
		if len(p.PricingSnapshot) > 0 {
			if err := json.Unmarshal(p.PricingSnapshot, &snapshot); err != nil {
				return err
			}
		}
		if snapshot.BaseCurrency == "" {
			snapshot.BaseCurrency = data.DefaultBaseCurrency
		}
		if !money.ValidCents(ro.Amount) || !money.ValidCents(ro.GiftAmount) {
			return fmt.Errorf("充值通知金额无效")
		}
		currency := html.EscapeString(snapshot.BaseCurrency)
		lines = append(lines,
			fmt.Sprintf("充值单：#%d", ro.ID),
			"充值本金："+money.Cents(ro.Amount).Format(2)+" "+currency,
			"赠送金额："+money.Cents(ro.GiftAmount).Format(2)+" "+currency,
			"余额到账："+money.Cents(ro.Amount+ro.GiftAmount).Format(2)+" "+currency,
		)
		bizType, bizID = "recharge", ro.ID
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
	return d.repo.enqueueTelegram(ctx, env.EventID, env.Type, bizID,
		html.EscapeString(name+" · "+label), strings.Join(lines, "\n"), targets, bizType)
}
