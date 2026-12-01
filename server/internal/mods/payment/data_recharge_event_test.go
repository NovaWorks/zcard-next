package payment

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/NovaWorks/zcard-next/server/internal/data"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/outboxevent"
	"github.com/NovaWorks/zcard-next/server/internal/platform/events"
)

func TestRechargeOutboxFailureRollsBackCredit(t *testing.T) {
	d, repo, walletRepo, _, _, _ := newCallbackEnv(t)
	ctx := context.Background()
	ro := d.Client.RechargeOrder.Create().SetUserID(1).SetAmount(10000).SetGiftAmount(500).SaveX(ctx)
	p := d.Client.Payment.Create().SetRechargeOrderID(ro.ID).SetChannel("epay").SetAmount(10000).SaveX(ctx)
	repo.outbox = data.NewOutboxWriter(d)
	wantErr := errors.New("outbox unavailable")
	fail := true
	d.Client.OutboxEvent.Use(func(next ent.Mutator) ent.Mutator {
		return ent.MutateFunc(func(ctx context.Context, m ent.Mutation) (ent.Value, error) {
			if fail {
				return nil, wantErr
			}
			return next.Mutate(ctx, m)
		})
	})
	fact := CallbackFact{Channel: "epay", ChannelOrderNo: "R-event", Amount: 10000, Currency: "CNY", Success: true}
	if err := repo.HandleCallback(ctx, p.ID, fact); !errors.Is(err, wantErr) {
		t.Fatal("outbox failure not propagated", err)
	}
	if got := d.Client.Payment.GetX(ctx, p.ID); string(got.Status) != "pending" {
		t.Fatal("payment committed without recharge event")
	}
	if got := d.Client.RechargeOrder.GetX(ctx, ro.ID); string(got.Status) != "pending" || got.PaymentID != 0 {
		t.Fatal("recharge committed without event")
	}
	if balance, _, err := walletRepo.GetBalance(ctx, 1); err != nil || balance != 0 {
		t.Fatal("wallet credit survived rollback", balance, err)
	}
	// A callback retried after recovery credits once and emits one durable event.
	fail = false
	for i := 0; i < 2; i++ {
		if err := repo.HandleCallback(ctx, p.ID, fact); err != nil {
			t.Fatal(err)
		}
	}
	event := d.Client.OutboxEvent.Query().Where(outboxevent.Type(events.RechargeSucceeded)).OnlyX(ctx)
	var payload map[string]uint64
	if err := json.Unmarshal(event.Payload, &payload); err != nil {
		t.Fatal(err)
	}
	if payload["user_id"] != 1 || payload["recharge_id"] != ro.ID || payload["payment_id"] != p.ID {
		t.Fatal(payload)
	}
	if _, ok := payload["subsite_id"]; !ok {
		t.Fatal("missing event scope")
	}
	if balance, _, err := walletRepo.GetBalance(ctx, 1); err != nil || balance != 10500 {
		t.Fatal("recharge replay credited twice", balance, err)
	}
}
