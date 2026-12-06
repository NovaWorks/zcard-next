package order

import (
	"context"
	"errors"
	"strings"
	"testing"

	orderent "github.com/NovaWorks/zcard-next/server/internal/data/ent/order"
	"github.com/NovaWorks/zcard-next/server/internal/mods/plugin"
	kerrors "github.com/go-kratos/kratos/v3/errors"
)

type failingMembership struct{}

func (failingMembership) EffectiveRate(context.Context, uint64) (int32, uint64, error) {
	return 0, 0, errors.New("level store unavailable")
}

// 商品存在必需插件要求、但插件未安装/未启用（或宿主未注入门禁）时，下单必须以
// PLUGIN_UNAVAILABLE 拒绝且不建单；没有要求的商品按原流程成交，门禁不改变价格与决定快照。
func TestRequiredPluginUnavailableRejectsOrder(t *testing.T) {
	d, uc, _ := newIdemEnv(t)
	ctx := context.Background()
	gate := plugin.NewRequiredGate(plugin.NewRepo(d, plugin.NewCoordinator(), nil))
	plainInput := func(user uint64) CreateOrderInput {
		return CreateOrderInput{UserID: user, Contact: "guest@example.test", QueryPassword: "test1234", Items: []OrderItemInput{{ProductID: 1, Quantity: 1}}}
	}

	// 无要求：注入门禁（与生产装配一致，但没有安装插件）与不注入门禁结果相同。
	for name, g := range map[string]*plugin.RequiredGate{"without-gate": nil, "gate-without-plugins": gate} {
		c := *uc
		if g != nil {
			c.PluginGate = g
		}
		res, err := c.CreateOrder(ctx, plainInput(3))
		if err != nil || res.TotalCents != 500 {
			t.Fatalf("%s: unrestricted order changed: %+v %v", name, res, err)
		}
		if row := d.Client.Order.Query().Where(orderent.OrderNo(res.OrderNo)).OnlyX(ctx); len(row.PluginDecisions) != 0 {
			t.Fatalf("%s: decisions recorded without requirement: %v", name, row.PluginDecisions)
		}
	}
	// 无要求时会员解析失败仍是原错误码。
	member := *uc
	member.PluginGate = gate
	member.MemberRate = failingMembership{}
	if _, err := member.CreateOrder(ctx, plainInput(3)); err == nil || !strings.Contains(err.Error(), "order.MEMBER_LEVEL_INVALID") {
		t.Fatalf("member failure code changed without plugin requirement: %v", err)
	}

	d.Client.PluginRequirement.Create().SetPluginID("member-purchase-gate").SetSubsiteID(0).SetProductID(1).SetRequired(true).SetRevision(1).SaveX(ctx)
	before := d.Client.Order.Query().CountX(ctx)
	eventsBefore := d.Client.OutboxEvent.Query().CountX(ctx)
	for name, c := range map[string]OrderUsecase{
		"without-gate":         *uc,
		"plugin-not-installed": func() OrderUsecase { c := *uc; c.PluginGate = gate; return c }(),
		"member-unresolved":    func() OrderUsecase { c := *uc; c.PluginGate = gate; c.MemberRate = failingMembership{}; return c }(),
	} {
		for _, user := range []uint64{0, 3} {
			_, err := c.CreateOrder(ctx, plainInput(user))
			if err == nil || !strings.Contains(err.Error(), "PLUGIN_UNAVAILABLE") {
				t.Fatalf("%s user=%d: required plugin bypassed: %v", name, user, err)
			}
			if reason := kerrors.FromError(mapOrderErr(err)).Reason; reason != "PLUGIN_UNAVAILABLE" {
				t.Fatalf("%s: storefront reason=%s", name, reason)
			}
		}
	}
	if after := d.Client.Order.Query().CountX(ctx); after != before {
		t.Fatalf("rejected purchases created orders: %d -> %d", before, after)
	}
	if n := d.Client.OutboxEvent.Query().CountX(ctx); n != eventsBefore {
		t.Fatalf("rejected purchases wrote events: %d -> %d", eventsBefore, n)
	}
}
