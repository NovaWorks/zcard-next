package identity

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/NovaWorks/zcard-next/server/internal/data"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent"
	"github.com/NovaWorks/zcard-next/server/internal/platform/events"
	"github.com/NovaWorks/zcard-next/server/internal/platform/tenancy"
)

func TestRegisterEventAtomicity(t *testing.T) {
	svc, d := newUserSvc(t)
	ctx := tenancy.WithContext(context.Background(), tenancy.Context{SubsiteID: 8})
	in := RegisterInput{Username: "new-member", Password: "private-password", Email: "member@example.com", Phone: "13800138000"}
	u, err := svc.repo.Register(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	event := d.Client.OutboxEvent.Query().OnlyX(ctx)
	var payload struct {
		UserID    uint64 `json:"user_id"`
		SubsiteID uint64 `json:"subsite_id"`
		Username  string `json:"username"`
	}
	if err := json.Unmarshal(event.Payload, &payload); err != nil {
		t.Fatal(err)
	}
	if event.Type != events.UserRegistered || payload.UserID != u.ID || payload.SubsiteID != 8 || payload.Username != in.Username {
		t.Fatal("incorrect registration event", event)
	}
	for _, secret := range []string{in.Password, u.PasswordHash, in.Phone} {
		if strings.Contains(string(event.Payload), secret) {
			t.Fatal("registration event leaked a secret")
		}
	}
	if _, err := svc.repo.Register(ctx, in); err == nil {
		t.Fatal("duplicate registration accepted")
	}
	if d.Client.OutboxEvent.Query().CountX(ctx) != 1 {
		t.Fatal("duplicate registration produced an event")
	}
	rollback := errors.New("rollback")
	if err := data.Tx(ctx, d, func(ctx context.Context) error {
		if _, err := svc.repo.Register(ctx, RegisterInput{Username: "rolled-back", Password: "pass123"}); err != nil {
			return err
		}
		return rollback
	}); !errors.Is(err, rollback) {
		t.Fatal(err)
	}
	if d.Client.User.Query().CountX(ctx) != 1 || d.Client.OutboxEvent.Query().CountX(ctx) != 1 {
		t.Fatal("rolled-back registration persisted a user or event")
	}
	d.Client.OutboxEvent.Use(func(next ent.Mutator) ent.Mutator {
		return ent.MutateFunc(func(context.Context, ent.Mutation) (ent.Value, error) { return nil, rollback })
	})
	if _, err := svc.repo.Register(ctx, RegisterInput{Username: "event-fails", Password: "pass123"}); !errors.Is(err, rollback) {
		t.Fatal("event failure not returned", err)
	}
	if d.Client.User.Query().CountX(ctx) != 1 {
		t.Fatal("registration committed without its event")
	}
}
