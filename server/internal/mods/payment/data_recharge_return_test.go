package payment

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/NovaWorks/zcard-next/server/internal/data/ent/rechargeorder"
	"github.com/NovaWorks/zcard-next/server/internal/mods/payment/port"
)

// 充值回跳：调用方可指定同站相对路径（市场结账页据此回到原处）；
// 其他任何形式都回落为原来的会员中心充值页。
func TestRechargeReturnPathOnlySameSiteRelative(t *testing.T) {
	d, repo, _, _, _, _ := newCallbackEnv(t)
	ctx := context.Background()
	const fallback = "/member?tab=recharge"
	for _, tc := range []struct{ in, want string }{
		{"", fallback},
		{"/checkout?plugin=p&instance=i&nonce=n", "/checkout?plugin=p&instance=i&nonce=n"},
		{"//evil.example/checkout", fallback},
		{"/\\evil.example", fallback},
		{"https://evil.example/checkout", fallback},
		{"checkout", fallback},
		{"javascript:alert(1)", fallback},
		{"/checkout\r\nX: y", fallback},
		{"/checkout\t", fallback},
		{"/" + strings.Repeat("a", 2048), fallback},
	} {
		ro := d.Client.RechargeOrder.Create().SetUserID(1).SetAmount(100).SetTarget(rechargeorder.TargetBalance).SaveX(ctx)
		call := ctx
		if tc.in != "" {
			call = port.WithRechargeReturnPath(ctx, tc.in)
		}
		info, err := repo.CreateRechargePayment(call, ro.ID, "epay", "", 100)
		if err != nil {
			t.Fatal(tc.in, err)
		}
		var payload struct {
			Params map[string]string `json:"params"`
		}
		if err = json.Unmarshal([]byte(info.Payload), &payload); err != nil {
			t.Fatal(err)
		}
		if got := payload.Params["return_url"]; got != tc.want {
			t.Fatalf("return path %q → %q, want %q", tc.in, got, tc.want)
		}
	}
}
