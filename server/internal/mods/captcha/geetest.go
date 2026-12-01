package captcha

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

type geetestProof struct {
	LotNumber     string `json:"lot_number"`
	CaptchaOutput string `json:"captcha_output"`
	PassToken     string `json:"pass_token"`
	GenTime       string `json:"gen_time"`
}

var geetestTimestamp = regexp.MustCompile(`^[0-9]{1,20}$`)

// The existing captcha_code carries the four official v4 proof fields as JSON;
// captcha_id="geetest" identifies the transport, not the configured account ID.
func (s *Service) verifyGeetest(ctx context.Context, id, code string) error {
	if id != "geetest" || strings.TrimSpace(code) == "" {
		return errHumanRequired
	}
	if len(code) > 8192 {
		return errHumanInvalid
	}
	var proof geetestProof
	if json.Unmarshal([]byte(code), &proof) != nil ||
		strings.TrimSpace(proof.LotNumber) == "" || len(proof.LotNumber) > 128 ||
		strings.TrimSpace(proof.CaptchaOutput) == "" || len(proof.CaptchaOutput) > 4096 ||
		strings.TrimSpace(proof.PassToken) == "" || len(proof.PassToken) > 2048 ||
		!geetestTimestamp.MatchString(proof.GenTime) {
		return errHumanInvalid
	}
	captchaID, err := s.settingString(ctx, "geetest_captcha_id")
	if err != nil || captchaID == "" {
		return errHumanUnavailable
	}
	key, err := s.settingString(ctx, "geetest_captcha_key")
	if err != nil || key == "" {
		return errHumanUnavailable
	}
	mac := hmac.New(sha256.New, []byte(key))
	_, _ = mac.Write([]byte(proof.LotNumber))
	form := url.Values{
		"lot_number": {proof.LotNumber}, "captcha_output": {proof.CaptchaOutput},
		"pass_token": {proof.PassToken}, "gen_time": {proof.GenTime},
		"sign_token": {hex.EncodeToString(mac.Sum(nil))},
	}
	endpoint := "https://gcaptcha4.geetest.com/validate?" + url.Values{"captcha_id": {captchaID}}.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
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
		Status string `json:"status"`
		Result string `json:"result"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&result) != nil || result.Status != "success" {
		return errHumanUnavailable
	}
	if result.Result != "success" {
		return errHumanInvalid
	}
	return nil
}
