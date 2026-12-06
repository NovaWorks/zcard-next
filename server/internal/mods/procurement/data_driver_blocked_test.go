package procurement

import (
	"context"
	"fmt"
	"log/slog"
	"testing"
	"time"

	"github.com/NovaWorks/zcard-next/server/internal/data/ent/procurementorder"
	supplyport "github.com/NovaWorks/zcard-next/server/internal/mods/supply/port"
)

// 渠道驱动插件被停止执行时，查单失败的采购单转人工，不再安排下一次轮询。
func TestPollTurnsManualWhenDriverBlocked(t *testing.T) {
	repo, d := newProcureTestData(t)
	ctx := context.Background()
	_, itemID := seedOrderItem(t, d)
	po, err := repo.CreatePending(ctx, itemID, 1, "P1", 1, "auto_refund", "T")
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.MarkSubmitted(ctx, po.ID, "UP-1", time.Now().Add(30*time.Second)); err != nil {
		t.Fatal(err)
	}
	q := &retryRecordingQueue{}
	refund := &fakeRefund{}
	gw := &fakeGW{queryErr: fmt.Errorf("%w: adapter: security_revoked", supplyport.ErrUpstreamDriverBlocked)}
	svc := &ProcureService{repo: repo, gw: gw, enq: q, refund: refund, log: slog.Default()}
	if err := svc.PollOne(ctx, po.ID); err != nil {
		t.Fatal(err)
	}
	got, err := repo.Get(ctx, po.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != procurementorder.StatusManual || got.LastError == "" {
		t.Fatalf("应转人工: status=%s last_error=%q", got.Status, got.LastError)
	}
	if got.RetryCount != po.RetryCount || len(q.tasks) != 0 {
		t.Fatalf("不应再安排轮询: retry=%d tasks=%d", got.RetryCount, len(q.tasks))
	}
	if refund.calls != 0 {
		t.Fatal("转人工不应自动退款")
	}
}
