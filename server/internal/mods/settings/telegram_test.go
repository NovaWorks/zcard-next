package settings

import (
	"context"
	"encoding/json"
	"github.com/NovaWorks/zcard-next/server/internal/mods/settings/port"
	"testing"
)

func TestTelegramDestinationValidation(t *testing.T) {
	s := NewAdminSettingsService(nil)
	for _, raw := range []string{`null`, `{}`, `[{"chat_id":"0"}]`, `[{"chat_id":"-100","topic_id":-1}]`, `[{"chat_id":"-100","topic_id":1.2}]`, `[{"chat_id":"-100","topic_id":2147483648}]`, `[{"chat_id":"@Abcde","topic_id":1},{"chat_id":"@abcde","topic_id":1}]`, `[{"chat_id":"11"},{"chat_id":"011"}]`} {
		if e := s.validateSettingValue(context.Background(), "notify", "telegram_targets", json.RawMessage(raw)); e == nil {
			t.Errorf("accepted %s", raw)
		}
	}
	for _, raw := range []string{`[]`, `[{"chat_id":"-100"}]`, `[{"chat_id":"-100","topic_id":1},{"chat_id":"-100","topic_id":2}]`} {
		if e := s.validateSettingValue(context.Background(), "notify", "telegram_targets", json.RawMessage(raw)); e != nil {
			t.Fatal(raw, e)
		}
	}
}
func TestTelegramLegacyFormDoesNotExposeToken(t *testing.T) {
	items := []port.Item{{Group: "notify", Key: "telegram", Value: json.RawMessage(`{"enabled":true,"bot_token":"123:legacy","chat_ids":"11"}`)}}
	items = SanitizeGroup(withDefaults("notify", telegramLegacyDefaults(items)))
	got := map[string]string{}
	for _, it := range items {
		got[it.Key] = string(it.Value)
	}
	if got["telegram_bot_token"] != `"****"` || got["telegram_chat_ids"] != `"11"` || got["telegram_enabled"] != "true" {
		t.Fatal("legacy form defaults", got)
	}
	items = SanitizeGroup(withDefaults("notify", nil))
	for _, it := range items {
		if it.Key == "telegram_bot_token" && string(it.Value) != `""` {
			t.Fatal("unconfigured token shown configured")
		}
	}
}

func TestTelegramTicketSettingsValidation(t *testing.T) {
	s := NewAdminSettingsService(nil)
	for key, values := range map[string][]string{"telegram_ticket_enabled": {"true", "false"}, "telegram_ticket_events": {`[]`, `["ticket.created","ticket.replied","ticket.urgent"]`}} {
		for _, raw := range values {
			if err := s.validateSettingValue(context.Background(), "notify", key, json.RawMessage(raw)); err != nil {
				t.Fatal(key, raw, err)
			}
		}
	}
	for key, values := range map[string][]string{"telegram_ticket_enabled": {"null", `"true"`}, "telegram_ticket_events": {`null`, `{}`, `["order.paid"]`, `["ticket.deleted"]`}, "telegram_events": {`["ticket.created"]`}} {
		for _, raw := range values {
			if err := s.validateSettingValue(context.Background(), "notify", key, json.RawMessage(raw)); err == nil {
				t.Fatal("accepted invalid", key, raw)
			}
		}
	}
}

func TestTelegramMemberSettings(t *testing.T) {
	s := NewAdminSettingsService(nil)
	for _, key := range []string{"telegram_register_enabled", "telegram_recharge_enabled", "telegram_supply_recharge_enabled", "telegram_recharge_review_enabled"} {
		for _, raw := range []string{"true", "false"} {
			if err := s.validateSettingValue(context.Background(), "notify", key, json.RawMessage(raw)); err != nil {
				t.Fatal(key, raw, err)
			}
		}
		for _, raw := range []string{"null", `"true"`, "1", "{}"} {
			if err := s.validateSettingValue(context.Background(), "notify", key, json.RawMessage(raw)); err == nil {
				t.Fatal("accepted invalid flag", key, raw)
			}
		}
		found := false
		for _, item := range withDefaults("notify", nil) {
			if item.Key == key {
				found = true
				if string(item.Value) != "false" {
					t.Fatal("new flag must default off", key)
				}
			}
		}
		if !found {
			t.Fatal("missing default", key)
		}
	}
}
