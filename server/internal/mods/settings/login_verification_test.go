package settings

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	adminv1 "github.com/NovaWorks/zcard-next/server/api/admin/v1"
	"google.golang.org/protobuf/types/known/emptypb"
)

func TestLoginTemplateAndTurnstileSettings(t *testing.T) {
	ctx := context.Background()
	repo := &themeMemoryRepo{values: map[string]json.RawMessage{}}
	svc := NewAdminSettingsService(NewSettingsUsecase(repo))
	items := []*adminv1.SettingUpdate{
		{Group: "template", Key: "login_template", ValueJson: `"brand"`},
		{Group: "template", Key: "login_title", ValueJson: `"商城登录"`},
		{Group: "security", Key: "captcha_provider", ValueJson: `"turnstile"`},
		{Group: "security", Key: "turnstile_site_key", ValueJson: `"public-key"`},
		{Group: "security", Key: "turnstile_secret_key", ValueJson: `"private-key"`},
	}
	if _, err := svc.UpdateSettings(ctx, &adminv1.UpdateSettingsRequest{Items: items}); err != nil {
		t.Fatal(err)
	}
	secret, err := svc.GetSetting(ctx, &adminv1.GetSettingRequest{Group: "security", Key: "turnstile_secret_key"})
	if err != nil || secret.ValueJson != `"****"` {
		t.Fatalf("secret not masked: %v %v", secret, err)
	}
	if _, err := svc.UpdateSetting(ctx, &adminv1.UpdateSettingRequest{Group: "security", Key: "turnstile_secret_key", ValueJson: `"****"`}); err != nil {
		t.Fatal(err)
	}
	if string(repo.values["security.turnstile_secret_key"]) != `"private-key"` {
		t.Fatal("masked roundtrip overwrote secret")
	}
	config, err := NewStorefrontConfigService(repo).GetPublicConfig(ctx, &emptypb.Empty{})
	if err != nil {
		t.Fatal(err)
	}
	values := map[string]string{}
	for _, entry := range config.Entries {
		values[entry.Key] = entry.ValueJson
		if strings.Contains(entry.ValueJson, "private-key") {
			t.Fatal("secret leaked")
		}
	}
	for _, item := range items[:4] {
		if values[item.Group+"."+item.Key] != item.ValueJson {
			t.Fatalf("public setting missing: %s.%s", item.Group, item.Key)
		}
	}
	if _, exists := values["security.turnstile_secret_key"]; exists {
		t.Fatal("secret key exposed")
	}
}

func TestLoginVerificationRejectsInvalidSettings(t *testing.T) {
	for _, tc := range []struct {
		group, key string
		values     []string
	}{
		{"template", "login_template", []string{`null`, `true`, `"other"`, `[]`}},
		{"template", "login_title", []string{`null`, `1`, `true`, `"` + strings.Repeat("a", 501) + `"`}},
		{"template", "login_description", []string{`null`, `{}`}},
		{"security", "captcha_provider", []string{`null`, `false`, `"other"`}},
		{"security", "turnstile_site_key", []string{`null`, `[]`, `"has space"`}},
		{"security", "turnstile_secret_key", []string{`null`, `true`, `"key\n"`}},
		{"security", "geetest_captcha_id", []string{`null`, `false`, `"has space"`}},
		{"security", "geetest_captcha_key", []string{`null`, `{}`, `"key\n"`}},
	} {
		for _, value := range tc.values {
			repo := &themeMemoryRepo{values: map[string]json.RawMessage{}}
			svc := NewAdminSettingsService(NewSettingsUsecase(repo))
			if _, err := svc.UpdateSetting(context.Background(), &adminv1.UpdateSettingRequest{Group: tc.group, Key: tc.key, ValueJson: value}); err == nil {
				t.Fatalf("invalid %s.%s=%s accepted", tc.group, tc.key, value)
			}
			if _, err := svc.UpdateSettings(context.Background(), &adminv1.UpdateSettingsRequest{Items: []*adminv1.SettingUpdate{
				{Group: "site", Key: "name", ValueJson: `"changed"`}, {Group: tc.group, Key: tc.key, ValueJson: value},
			}}); err == nil || len(repo.values) != 0 {
				t.Fatalf("invalid batch was persisted: %s.%s=%s", tc.group, tc.key, value)
			}
		}
	}
}

func TestGeetestSettingsSecretAndPublicContract(t *testing.T) {
	ctx := context.Background()
	repo := &themeMemoryRepo{values: map[string]json.RawMessage{}}
	svc := NewAdminSettingsService(NewSettingsUsecase(repo))
	if _, err := svc.UpdateSettings(ctx, &adminv1.UpdateSettingsRequest{Items: []*adminv1.SettingUpdate{
		{Group: "security", Key: "captcha_provider", ValueJson: `"geetest"`},
		{Group: "security", Key: "geetest_captcha_id", ValueJson: `"configured-id"`},
		{Group: "security", Key: "geetest_captcha_key", ValueJson: `"private-geetest-key"`},
	}}); err != nil {
		t.Fatal(err)
	}
	settings, err := svc.ListSettings(ctx, &adminv1.ListSettingsRequest{Group: "security"})
	if err != nil {
		t.Fatal(err)
	}
	secretFound, optionFound := false, false
	for _, item := range settings.Items {
		if item.Key == "geetest_captcha_key" {
			secretFound = item.Secret && item.ValueJson == `"****"`
		}
		if item.Key == "captcha_provider" {
			for _, option := range item.Options {
				if option.Value == "geetest" {
					optionFound = true
				}
			}
		}
	}
	if !secretFound || !optionFound {
		t.Fatal("admin secret or provider option missing")
	}
	if _, err := svc.UpdateSetting(ctx, &adminv1.UpdateSettingRequest{Group: "security", Key: "geetest_captcha_key", ValueJson: `"****"`}); err != nil {
		t.Fatal(err)
	}
	if string(repo.values["security.geetest_captcha_key"]) != `"private-geetest-key"` {
		t.Fatal("masked value overwrote secret")
	}
	config, err := NewStorefrontConfigService(repo).GetPublicConfig(ctx, &emptypb.Empty{})
	if err != nil {
		t.Fatal(err)
	}
	idFound := false
	for _, entry := range config.Entries {
		if entry.Key == "security.geetest_captcha_key" || strings.Contains(entry.ValueJson, "private-geetest-key") {
			t.Fatal("secret leaked")
		}
		if entry.Key == "security.geetest_captcha_id" && entry.ValueJson == `"configured-id"` {
			idFound = true
		}
	}
	if !idFound {
		t.Fatal("public ID missing")
	}
}
