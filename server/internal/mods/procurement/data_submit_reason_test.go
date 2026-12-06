package procurement

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/NovaWorks/zcard-next/server/internal/data/ent/orderstatusevent"
	supplyport "github.com/NovaWorks/zcard-next/server/internal/mods/supply/port"
)

const uncertainManualText = "上游采购结果无法确认，可能已扣款或发货；请核实原上游订单后处理，系统不会重新采购或自动退款"
const exhaustedManualText = "采购提交重试已耗尽，请检查库存、规格和余额后人工处理"

// I2：网关对插件驱动带出的未确认原因写进 last_error（截断到 200 个字符）；内置适配器的裸哨兵只有固定文案。
// 两种情况都转人工、不重试、不退款。
func TestUncertainSubmitReasonInLastError(t *testing.T) {
	long := strings.Repeat("长", 300)
	for name, tc := range map[string]struct {
		err  error
		want string
	}{
		"插件驱动带原因": {fmt.Errorf("%w: 已发出 1 个请求后失败: 驱动暂不可用: operation timeout", supplyport.ErrUpstreamUncertain),
			uncertainManualText + "；原因：已发出 1 个请求后失败: 驱动暂不可用: operation timeout"},
		"原因超长截断": {fmt.Errorf("%w: %s", supplyport.ErrUpstreamUncertain, long), uncertainManualText + "；原因：" + strings.Repeat("长", 200)},
		"内置裸哨兵":  {supplyport.ErrUpstreamUncertain, uncertainManualText},
	} {
		t.Run(name, func(t *testing.T) {
			s, d, payload, iid := submitFixture(t)
			ctx := context.Background()
			q := &retryRecordingQueue{}
			s.enq = q
			g := &fakeGW{submitErr: tc.err}
			s.gw = g
			if err := s.processItem(ctx, payload, iid, 10, 0, 2); err != nil {
				t.Fatal(err)
			}
			po, _ := s.repo.GetByOrderItem(ctx, iid)
			if po.Status != "manual" || po.LastError != tc.want {
				t.Fatalf("status=%s last_error=%q", po.Status, po.LastError)
			}
			if g.submitCalls != 1 || len(q.tasks) != 0 || d.Client.RefundOrder.Query().CountX(ctx) != 0 {
				t.Fatalf("未确认后不得重试或退款: submits=%d tasks=%d", g.submitCalls, len(q.tasks))
			}
			// 订单状态事件的 reason 列只有 255 字节：按字节截断、不切坏字符，全文留在 last_error。
			ev := d.Client.OrderStatusEvent.Query().Where(orderstatusevent.Event("fulfillment_manual")).OnlyX(ctx)
			if len(ev.Reason) > 255 || !utf8.ValidString(ev.Reason) || !strings.HasPrefix(tc.want, ev.Reason) || !strings.HasPrefix(ev.Reason, uncertainManualText) {
				t.Fatalf("事件原因 %q", ev.Reason)
			}
		})
	}
}

// M1：重试耗尽转人工时，last_error 保留最后一次重试的原因（去掉内部前缀，截断到 200 个字符）。
// 覆盖两个出口：轮询发现已耗尽（data_retry.go）与最后一次提交仍可重试（data_submit.go）。
func TestExhaustedRetryKeepsLastReason(t *testing.T) {
	cause := fmt.Errorf("%w: 购买资料无效（FORM_REJECTED）", supplyport.ErrUpstreamRetryable)
	t.Run("轮询发现已耗尽", func(t *testing.T) {
		s, d, payload, iid := submitFixture(t)
		ctx := context.Background()
		s.enq = &retryRecordingQueue{}
		g := &fakeGW{submitErr: cause}
		s.gw = g
		if err := s.processItem(ctx, payload, iid, 10, 0, 2); err != nil {
			t.Fatal(err)
		}
		po, _ := s.repo.GetByOrderItem(ctx, iid)
		d.Client.ProcurementOrder.UpdateOneID(po.ID).SetRetryCount(int32(len(pollIntervals))).SetNextRetryAt(time.Now().UTC().Add(-time.Second)).ExecX(ctx)
		if err := s.PollOne(ctx, po.ID); err != nil {
			t.Fatal(err)
		}
		po, _ = s.repo.Get(ctx, po.ID)
		if want := exhaustedManualText + "；原因：" + cause.Error(); po.Status != "manual" || po.LastError != want || g.submitCalls != 1 {
			t.Fatalf("status=%s last_error=%q submits=%d", po.Status, po.LastError, g.submitCalls)
		}
	})
	t.Run("最后一次提交仍可重试", func(t *testing.T) {
		s, d, payload, iid := submitFixture(t)
		ctx := context.Background()
		s.enq = &retryRecordingQueue{}
		g := &fakeGW{submitErr: cause}
		s.gw = g
		if err := s.processItem(ctx, payload, iid, 10, 0, 2); err != nil {
			t.Fatal(err)
		}
		po, _ := s.repo.GetByOrderItem(ctx, iid)
		// 已用尽退避档位时又一次可重试的失败：这次的原因就是最后一次重试记录的原因。
		long := fmt.Errorf("%w: %s", supplyport.ErrUpstreamRetryable, strings.Repeat("长", 300))
		d.Client.ProcurementOrder.UpdateOneID(po.ID).SetRetryCount(int32(len(pollIntervals))).ExecX(ctx)
		if err := s.handleSubmitError(ctx, po.ID, long); err != nil {
			t.Fatal(err)
		}
		po, _ = s.repo.Get(ctx, po.ID)
		got, ok := strings.CutPrefix(po.LastError, exhaustedManualText+"；原因：")
		if po.Status != "manual" || !ok || utf8.RuneCountInString(got) != 200 || !strings.HasPrefix(long.Error(), got) || g.submitCalls != 1 {
			t.Fatalf("status=%s last_error=%q submits=%d", po.Status, po.LastError, g.submitCalls)
		}
	})
}
