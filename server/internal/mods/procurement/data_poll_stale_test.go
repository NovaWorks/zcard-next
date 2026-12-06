package procurement

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/NovaWorks/zcard-next/server/internal/data"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/procurementorder"
	supplyport "github.com/NovaWorks/zcard-next/server/internal/mods/supply/port"
)

// stalePollFixture 准备一张已移交巡检的采购单：轮询档位已用完，最近一次查到上游是 lastAnswered。
func stalePollFixture(t *testing.T, gw *fakeGW, lastAnswered time.Time) (*ProcureService, *ProcureRepo, *data.Data, *fakeRefund, *ent.ProcurementOrder) {
	t.Helper()
	repo, d := newProcureTestData(t)
	ctx := context.Background()
	_, itemID := seedOrderItem(t, d)
	po, err := repo.CreatePending(ctx, itemID, 1, "P1", 1, "auto_refund", "T")
	if err != nil {
		t.Fatal(err)
	}
	if err = repo.MarkSubmitted(ctx, po.ID, "UP-1", time.Now().Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err = repo.MarkPolling(ctx, po.ID); err != nil {
		t.Fatal(err)
	}
	d.Client.ProcurementOrder.UpdateOneID(po.ID).SetRetryCount(int32(len(pollIntervals))).SetLastPollAt(lastAnswered).ExecX(ctx)
	refund := &fakeRefund{}
	svc := &ProcureService{repo: repo, gw: gw, enq: &retryRecordingQueue{}, refund: refund, log: slog.Default()}
	return svc, repo, d, refund, po
}

// 查单一直失败时，24 小时兜底按“最近一次查到上游”计时：失败的查单只推后下一次巡检，不刷新这个时间，
// 所以持续失败满 24 小时后巡检会把它转人工（以前每次失败都刷新，兜底永远不触发）。
func TestFailedPollDoesNotResetStaleClock(t *testing.T) {
	ctx := context.Background()
	lastAnswered := time.Now().UTC().Add(-23 * time.Hour).Truncate(time.Second)
	gw := &fakeGW{queryErr: fmt.Errorf("%w: 上游超时", supplyport.ErrUpstreamRetryable)}
	svc, repo, d, refund, po := stalePollFixture(t, gw, lastAnswered)

	_ = svc.PollOne(ctx, po.ID) // 失败的查单交回巡检，返回值不是这里的断言对象
	got, err := repo.Get(ctx, po.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !got.LastPollAt.Equal(lastAnswered) {
		t.Fatalf("失败的查单不应刷新最近查到上游的时间: %v → %v", lastAnswered, got.LastPollAt)
	}
	if got.Status != procurementorder.StatusPolling || got.NextRetryAt.Before(time.Now().Add(20*time.Minute)) {
		t.Fatalf("应留在巡检中并推后下一次巡检: status=%s next=%v", got.Status, got.NextRetryAt)
	}

	// 持续失败满 24 小时：巡检转人工，不退款。
	d.Client.ProcurementOrder.UpdateOneID(po.ID).SetLastPollAt(time.Now().UTC().Add(-25 * time.Hour)).SetNextRetryAt(time.Now().UTC().Add(-time.Minute)).ExecX(ctx)
	svc.Patrol(ctx)
	got, err = repo.Get(ctx, po.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != procurementorder.StatusManual || !strings.Contains(got.LastError, "24 小时") {
		t.Fatalf("持续失败满 24 小时应转人工: status=%s last_error=%q", got.Status, got.LastError)
	}
	if refund.calls != 0 {
		t.Fatal("转人工不应自动退款")
	}
}

// 查到上游（哪怕仍在处理中）才刷新最近查到上游的时间：长时间处理中的上游单照旧一直查下去，不会被兜底转人工。
func TestAnsweredPollRefreshesStaleClock(t *testing.T) {
	ctx := context.Background()
	lastAnswered := time.Now().UTC().Add(-23 * time.Hour).Truncate(time.Second)
	gw := &fakeGW{queryRes: &supplyport.PurchaseOrderInfo{Status: "pending"}}
	svc, repo, _, _, po := stalePollFixture(t, gw, lastAnswered)

	if err := svc.PollOne(ctx, po.ID); err != nil {
		t.Fatal(err)
	}
	got, err := repo.Get(ctx, po.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != procurementorder.StatusPolling || time.Since(got.LastPollAt) > time.Minute {
		t.Fatalf("查到上游应刷新时间并继续巡检: status=%s last_poll_at=%v", got.Status, got.LastPollAt)
	}
}
