package captcha

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/go-kratos/kratos/v3/errors"
)

var (
	errHumanRequired    = errors.BadRequest("captcha.REQUIRED", "请先完成人机验证")
	errHumanInvalid     = errors.BadRequest("captcha.INVALID", "人机验证失败或已过期，请重试")
	errHumanUnavailable = errors.ServiceUnavailable("captcha.UNAVAILABLE", "人机验证暂时不可用，请稍后重试")
)

func (s *Service) settingString(ctx context.Context, key string) (string, error) {
	raw, err := s.read.GetJSON(ctx, "security", key)
	if err != nil {
		return "", err
	}
	if len(raw) == 0 || string(raw) == "null" {
		return "", nil
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return "", fmt.Errorf("invalid verification setting %s", key)
	}
	return strings.TrimSpace(value), nil
}

// Turnstile tokens use captcha_code with captcha_id="turnstile", keeping the
// existing storefront request contract. The provider is always chosen server-side.
func (s *Service) verifyTurnstile(ctx context.Context, id, token string) error {
	if id != "turnstile" || strings.TrimSpace(token) == "" {
		return errHumanRequired
	}
	if len(token) > 2048 {
		return errHumanInvalid
	}
	secret, err := s.settingString(ctx, "turnstile_secret_key")
	if err != nil || secret == "" {
		return errHumanUnavailable
	}
	siteKey, err := s.settingString(ctx, "turnstile_site_key")
	if err != nil || siteKey == "" {
		return errHumanUnavailable
	}
	form := url.Values{"secret": {secret}, "response": {token}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://challenges.cloudflare.com/turnstile/v0/siteverify", strings.NewReader(form.Encode()))
	if err != nil {
		return errHumanUnavailable
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := s.humanClient.Do(req)
	if err != nil {
		return errHumanUnavailable
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return errHumanUnavailable
	}
	var result struct {
		Success bool   `json:"success"`
		Action  string `json:"action"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&result) != nil {
		return errHumanUnavailable
	}
	if !result.Success || result.Action != "storefront" {
		return errHumanInvalid
	}
	return nil
}
