package notify

import (
	"context"
	"log/slog"
	"time"

	"entgo.io/ent/dialect/sql"
	"github.com/NovaWorks/zcard-next/server/internal/data"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/outboxevent"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/processedevent"
	"github.com/NovaWorks/zcard-next/server/internal/platform/events"
)

// ScanTelegramOrders repairs missed queue deliveries. Published only means that
// the queue accepted the task. The transactional consumer receipt is authoritative.
func (d *Dispatcher) ScanTelegramOrders(ctx context.Context) {
	if d.telegram() == nil {
		return
	}
	// Bound recovery to recent events using the (status, created_at) index.
	rows, err := data.Client(ctx, d.repo.data).OutboxEvent.Query().Where(
		outboxevent.StatusIn(outboxevent.StatusPublishing, outboxevent.StatusPublished, outboxevent.StatusFailed),
		outboxevent.CreatedAtGTE(time.Now().UTC().Add(-10*time.Minute)),
		outboxevent.TypeIn(TelegramEvents()...),
		func(s *sql.Selector) {
			p := sql.Table(processedevent.Table)
			s.Where(sql.NotExists(sql.Select(p.C(processedevent.FieldID)).From(p).Where(sql.And(
				sql.ColumnsEQ(p.C(processedevent.FieldEventID), s.C(outboxevent.FieldID)),
				sql.EQ(p.C(processedevent.FieldConsumer), telegramOrderConsumer),
			))))
		},
	).Order(ent.Asc(outboxevent.FieldCreatedAt, outboxevent.FieldID)).Limit(50).All(ctx)
	if err != nil {
		slog.ErrorContext(ctx, "notify.telegram.orders.scan", "error", err)
		return
	}
	if len(rows) == 0 {
		return
	}
	// A private dispatcher shares the worker's (event_id, consumer) lock and
	// transaction, but cannot trigger fulfillment, settlement or other consumers.
	bus := data.NewDispatcher(d.repo.data, nil)
	d.RegisterTelegramOrders(bus)
	for _, row := range rows {
		if ctx.Err() != nil {
			return
		}
		env := events.Envelope{EventID: row.ID, Type: row.Type, AggregateID: row.AggregateID, Payload: row.Payload}
		if err := bus.Dispatch(ctx, env); err != nil {
			slog.ErrorContext(ctx, "notify.telegram.orders.recover", "event_id", row.ID, "type", row.Type, "error", err)
		}
	}
}
