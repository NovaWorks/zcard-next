package settings

import (
	"context"
	"encoding/json"
	"testing"

	adminv1 "github.com/NovaWorks/zcard-next/server/api/admin/v1"
	"github.com/NovaWorks/zcard-next/server/internal/platform/checkoutguard"
	"github.com/go-kratos/kratos/v3/errors"
	"google.golang.org/protobuf/types/known/emptypb"
)

func TestCheckoutRiskSettings(t *testing.T) {
	ctx := context.Background()
	repo := &themeMemoryRepo{values: map[string]json.RawMessage{}}
	svc := NewAdminSettingsService(NewSettingsUsecase(repo))
	set := func(key, value string) *adminv1.SettingUpdate {
		return &adminv1.SettingUpdate{Group: checkoutguard.Group, Key: key, ValueJson: value}
	}
	_, err := svc.UpdateSettings(ctx, &adminv1.UpdateSettingsRequest{Items: []*adminv1.SettingUpdate{
		set(checkoutguard.PaymentIPKey, "25"), set(checkoutguard.PaymentWindowKey, "30"),
		set(checkoutguard.ProxiesKey, `"10.0.0.1/32"`),
	}})
	if err != nil || string(repo.values["security.max_payments_per_ip"]) != "25" {
		t.Fatalf("valid batch save failed: %v", err)
	}
	for _, bad := range []*adminv1.SettingUpdate{
		set(checkoutguard.PaymentUserKey, "3.5"), set(checkoutguard.PaymentWindowKey, "0"),
		set(checkoutguard.PendingIPKey, "-1"), set(checkoutguard.ProxiesKey, `"0.0.0.0/0"`),
		set(checkoutguard.EnabledKey, "null"),
	} {
		_, err := svc.UpdateSettings(ctx, &adminv1.UpdateSettingsRequest{Items: []*adminv1.SettingUpdate{
			set(checkoutguard.PaymentIPKey, "5"), bad,
		}})
		if errors.Code(err) != 400 || string(repo.values["security.max_payments_per_ip"]) != "25" {
			t.Fatalf("invalid batch modified settings: key=%s err=%v", bad.Key, err)
		}
	}
	cfg, err := NewStorefrontConfigService(repo).GetPublicConfig(ctx, &emptypb.Empty{})
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range cfg.Entries {
		for _, key := range checkoutguard.Keys() {
			if entry.Key == checkoutguard.Group+"."+key {
				t.Fatalf("private risk settings leaked through public config: %s", entry.Key)
			}
		}
	}
}
