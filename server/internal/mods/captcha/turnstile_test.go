package captcha

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

type turnstileTransport func(*http.Request) (*http.Response, error)

func (f turnstileTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func turnstileSettings() jsonSettings {
	return jsonSettings{
		"captcha_login": "true", "captcha_register": "true", "captcha_order": "true", "captcha_reset": "true", "captcha_admin_login": "true",
		"captcha_provider": `"turnstile"`, "turnstile_site_key": `"public-key"`, "turnstile_secret_key": `"private-key"`,
	}
}

func TestTurnstileSceneValidation(t *testing.T) {
	for _, scene := range []string{SceneLogin, SceneRegister, SceneOrder, SceneReset} {
		t.Run(scene, func(t *testing.T) {
			svc := New(turnstileSettings())
			calls := 0
			svc.humanClient.Transport = turnstileTransport(func(r *http.Request) (*http.Response, error) {
				calls++
				if r.Method != http.MethodPost || r.URL.String() != "https://challenges.cloudflare.com/turnstile/v0/siteverify" {
					t.Fatalf("unexpected verification request %s %s", r.Method, r.URL)
				}
				if err := r.ParseForm(); err != nil || r.Form.Get("secret") != "private-key" || r.Form.Get("response") != "valid-token" {
					t.Fatalf("invalid verification payload: %v", err)
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"success":true,"action":"storefront"}`)), Header: http.Header{}}, nil
			})
			if err := svc.VerifyScene(context.Background(), scene, "turnstile", "valid-token"); err != nil || calls != 1 {
				t.Fatalf("valid token rejected: %v (%d calls)", err, calls)
			}
			for _, input := range [][2]string{{"", ""}, {"turnstile", ""}, {"image-id", "1234"}, {"turnstile", strings.Repeat("x", 2049)}} {
				if err := svc.VerifyScene(context.Background(), scene, input[0], input[1]); err == nil {
					t.Fatal("missing, image, or oversized token accepted")
				}
			}
			if calls != 1 {
				t.Fatal("invalid local inputs contacted Cloudflare")
			}
		})
	}
}

func TestTurnstileFailuresDoNotFallBackToImage(t *testing.T) {
	for _, tc := range []struct {
		name, body   string
		status       int
		networkError bool
	}{
		{"rejected", `{"success":false,"error-codes":["invalid-input-response"]}`, 200, false},
		{"expired-or-replayed", `{"success":false,"error-codes":["timeout-or-duplicate"]}`, 200, false},
		{"wrong-action", `{"success":true,"action":"other"}`, 200, false},
		{"missing-action", `{"success":true}`, 200, false},
		{"malformed-json", `not-json`, 200, false},
		{"provider-unavailable", `{}`, 503, false},
		{"network-error", ``, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := New(turnstileSettings())
			svc.humanClient.Transport = turnstileTransport(func(*http.Request) (*http.Response, error) {
				if tc.networkError {
					return nil, errors.New("network failed")
				}
				return &http.Response{StatusCode: tc.status, Body: io.NopCloser(strings.NewReader(tc.body)), Header: http.Header{}}, nil
			})
			if err := svc.VerifyScene(context.Background(), SceneLogin, "turnstile", "token"); err == nil {
				t.Fatal("failed verification accepted")
			}
		})
	}
	for _, key := range []string{"turnstile_site_key", "turnstile_secret_key"} {
		settings := turnstileSettings()
		settings[key] = `""`
		svc := New(settings)
		svc.humanClient.Transport = turnstileTransport(func(*http.Request) (*http.Response, error) {
			t.Fatal("missing keys contacted Cloudflare")
			return nil, nil
		})
		if err := svc.VerifyScene(context.Background(), SceneLogin, "turnstile", "token"); err == nil {
			t.Fatal("missing key accepted")
		}
	}
}

func TestTurnstilePreservesSceneSwitchesAndAdminImage(t *testing.T) {
	settings := turnstileSettings()
	settings["captcha_login"] = "false"
	svc := New(settings)
	if err := svc.VerifyScene(context.Background(), SceneLogin, "", ""); err != nil {
		t.Fatal(err)
	}
	if err := svc.VerifyScene(context.Background(), SceneAdminLogin, "turnstile", "token"); !errors.Is(err, ErrCaptchaInvalid) {
		t.Fatalf("admin accepted human token: %v", err)
	}
	img, err := svc.Get(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	answer := svc.store.Get(img.ID, false)
	if err := svc.VerifyScene(context.Background(), SceneAdminLogin, img.ID, answer); err != nil {
		t.Fatal(err)
	}
	settings["captcha_login"] = "true"
	img, err = svc.Get(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	answer = svc.store.Get(img.ID, false)
	if err := svc.VerifyScene(context.Background(), SceneLogin, img.ID, answer); err == nil {
		t.Fatal("image bypassed Turnstile")
	}
}

type unavailableVerificationSettings struct{}

func (unavailableVerificationSettings) GetJSON(context.Context, string, string) ([]byte, error) {
	return nil, errors.New("settings unavailable")
}

func TestVerificationSettingsFailureRejectsSubmission(t *testing.T) {
	if err := New(unavailableVerificationSettings{}).VerifyScene(context.Background(), SceneLogin, "", ""); err == nil {
		t.Fatal("settings outage bypassed verification")
	}
	for _, provider := range []string{`true`, `"unknown"`} {
		settings := turnstileSettings()
		settings["captcha_provider"] = provider
		if err := New(settings).VerifyScene(context.Background(), SceneLogin, "turnstile", "token"); err == nil {
			t.Fatal("invalid provider bypassed verification")
		}
	}
}
