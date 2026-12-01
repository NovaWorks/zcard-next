package captcha

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

func geetestSettings() jsonSettings {
	settings := turnstileSettings()
	settings["captcha_provider"] = `"geetest"`
	settings["geetest_captcha_id"] = `"configured-id"`
	settings["geetest_captcha_key"] = `"configured-secret"`
	return settings
}

func validGeetestProof() string {
	return `{"lot_number":"test-lot","captcha_output":"test-output","pass_token":"test-pass","gen_time":"1796083200","captcha_id":"untrusted-client-id"}`
}

func TestGeetestSignedSecondaryValidation(t *testing.T) {
	for _, scene := range []string{SceneLogin, SceneRegister, SceneOrder, SceneReset} {
		t.Run(scene, func(t *testing.T) {
			svc := New(geetestSettings())
			calls := 0
			svc.humanClient.Transport = turnstileTransport(func(r *http.Request) (*http.Response, error) {
				calls++
				if r.URL.Scheme != "https" || r.URL.Host != "gcaptcha4.geetest.com" || r.URL.Path != "/validate" || r.Method != "POST" || r.URL.Query().Get("captcha_id") != "configured-id" {
					t.Fatalf("unexpected validation endpoint: %s %s", r.Method, r.URL)
				}
				mac := hmac.New(sha256.New, []byte("configured-secret"))
				mac.Write([]byte("test-lot"))
				if r.ParseForm() != nil || r.Form.Get("sign_token") != hex.EncodeToString(mac.Sum(nil)) || r.Form.Get("captcha_output") != "test-output" || r.Form.Get("pass_token") != "test-pass" || r.Form.Get("gen_time") != "1796083200" {
					t.Fatal("invalid signature or proof fields")
				}
				if strings.Contains(r.PostForm.Encode(), "configured-secret") {
					t.Fatal("raw secret sent")
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"status":"success","result":"success"}`)), Header: http.Header{}}, nil
			})
			if err := svc.VerifyScene(context.Background(), scene, "geetest", validGeetestProof()); err != nil || calls != 1 {
				t.Fatalf("valid proof rejected: %v (%d calls)", err, calls)
			}
			for _, id := range []string{"image", "turnstile", ""} {
				if err := svc.VerifyScene(context.Background(), scene, id, validGeetestProof()); err == nil {
					t.Fatal("other provider bypassed GeeTest")
				}
			}
			if calls != 1 {
				t.Fatal("invalid provider contacted vendor")
			}
		})
	}
}

func TestGeetestInvalidProofAndMissingKeys(t *testing.T) {
	invalid := []string{"", "{}", "null", "[]", "not-json", strings.Repeat("x", 8193)}
	for _, field := range []string{"lot_number", "captcha_output", "pass_token", "gen_time"} {
		var proof map[string]any
		json.Unmarshal([]byte(validGeetestProof()), &proof)
		for _, value := range []any{"", true, 123, nil} {
			proof[field] = value
			raw, _ := json.Marshal(proof)
			invalid = append(invalid, string(raw))
		}
	}
	invalid = append(invalid, strings.Replace(validGeetestProof(), "1796083200", "invalid-time", 1))
	svc := New(geetestSettings())
	svc.humanClient.Transport = turnstileTransport(func(*http.Request) (*http.Response, error) {
		t.Fatal("invalid input contacted vendor")
		return nil, nil
	})
	for _, proof := range invalid {
		if err := svc.VerifyScene(context.Background(), SceneLogin, "geetest", proof); err == nil {
			t.Fatal("malformed proof accepted")
		}
	}
	for _, key := range []string{"geetest_captcha_id", "geetest_captcha_key"} {
		settings := geetestSettings()
		settings[key] = `""`
		svc := New(settings)
		svc.humanClient.Transport = turnstileTransport(func(*http.Request) (*http.Response, error) { t.Fatal("missing key contacted vendor"); return nil, nil })
		if err := svc.VerifyScene(context.Background(), SceneLogin, "geetest", validGeetestProof()); err == nil {
			t.Fatal("missing key accepted")
		}
	}
}

func TestGeetestFailureDoesNotAllowBusiness(t *testing.T) {
	for _, tc := range []struct {
		name, body   string
		status       int
		networkError bool
	}{
		{"rejected", `{"status":"success","result":"fail","reason":"pass_token error"}`, 200, false},
		{"expired-or-reused", `{"status":"success","result":"fail","reason":"pass_token expire"}`, 200, false},
		{"status-only", `{"status":"success"}`, 200, false},
		{"result-only", `{"result":"success"}`, 200, false},
		{"error", `{"status":"error","result":"success"}`, 200, false},
		{"malformed", `{`, 200, false},
		{"http-error", `{"status":"success","result":"success"}`, 503, false},
		{"network-error", ``, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := New(geetestSettings())
			svc.humanClient.Transport = turnstileTransport(func(*http.Request) (*http.Response, error) {
				if tc.networkError {
					return nil, errors.New("network unavailable")
				}
				return &http.Response{StatusCode: tc.status, Body: io.NopCloser(strings.NewReader(tc.body)), Header: http.Header{}}, nil
			})
			if err := svc.VerifyScene(context.Background(), SceneLogin, "geetest", validGeetestProof()); err == nil {
				t.Fatal("failed verification allowed business")
			}
		})
	}
	settings := geetestSettings()
	settings["captcha_login"] = "false"
	svc := New(settings)
	if err := svc.VerifyScene(context.Background(), SceneLogin, "", ""); err != nil {
		t.Fatal("disabled scene rejected", err)
	}
	image, err := svc.Get(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.VerifyScene(context.Background(), SceneAdminLogin, image.ID, svc.store.Get(image.ID, false)); err != nil {
		t.Fatal("admin image rejected", err)
	}
}
