package procurement

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	supplyport "github.com/NovaWorks/zcard-next/server/internal/mods/supply/port"
)

// blockedQueryGW 查单固定返回驱动封禁，并记录查单次数。
type blockedQueryGW struct {
	fakeGW
	queries int
}

func (g *blockedQueryGW) Query(context.Context, uint64, string) (*supplyport.PurchaseOrderInfo, error) {
	g.queries++
	return nil, fmt.Errorf("%w: adapter: security_revoked", supplyport.ErrUpstreamDriverBlocked)
}

// 轮询中的复用货源遇到驱动封禁：转 uncertain 交人工核对，之后的周期不再查单。
func TestReusablePollingSettlesWhenDriverBlocked(t *testing.T) {
	s, d, src, _, _ := reusableFixture(t)
	ctx := context.Background()
	reusableBuyer(t, d, src, 1)
	d.Client.ProductDeliverySource.UpdateOneID(src.ID).SetStatus("polling").SetPurchaseKey("reuse:blocked").
		SetUpstreamOrderID("UP-1").SetSubmittedAt(time.Now().Unix()).SetNextCheckAt(0).ExecX(ctx)
	gw := &blockedQueryGW{}
	s.gw = gw
	if err := s.processReusable(ctx, src.ID); err != nil {
		t.Fatal(err)
	}
	got := d.Client.ProductDeliverySource.GetX(ctx, src.ID)
	if got.Status != "uncertain" || !strings.Contains(got.LastError, "驱动插件") {
		t.Fatalf("应转 uncertain: status=%s last_error=%q", got.Status, got.LastError)
	}
	for range 2 {
		d.Client.ProductDeliverySource.UpdateOneID(src.ID).SetNextCheckAt(0).ExecX(ctx)
		if err := s.processReusable(ctx, src.ID); err != nil {
			t.Fatal(err)
		}
	}
	if gw.queries != 1 {
		t.Fatalf("转 uncertain 后不应再查单: %d", gw.queries)
	}
}
