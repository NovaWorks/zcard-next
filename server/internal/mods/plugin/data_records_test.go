package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/NovaWorks/zcard-next/server/internal/data"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/pluginrecord"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/pluginrecordusage"
)

// recordUsage 直接读用量行；没有行视为 0。
func recordUsage(t *testing.T, ctx context.Context, d *data.Data, pluginID string, subsiteID uint64) (int64, int64) {
	t.Helper()
	row, err := d.Client.PluginRecordUsage.Query().Where(pluginrecordusage.PluginID(pluginID), pluginrecordusage.SubsiteID(subsiteID)).Only(ctx)
	if err != nil {
		if strings.Contains(err.Error(), "not found") {
			return 0, 0
		}
		t.Fatal(err)
	}
	return row.Records, row.Bytes
}

// actualUsage 按表里真实的行重新统计，用来核对用量行。
func actualUsage(t *testing.T, ctx context.Context, d *data.Data, pluginID string, subsiteID uint64) (int64, int64) {
	t.Helper()
	rows, err := d.Client.PluginRecord.Query().Where(pluginrecord.PluginID(pluginID), pluginrecord.SubsiteID(subsiteID)).All(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var size int64
	for _, r := range rows {
		size += int64(len(r.Payload))
	}
	return int64(len(rows)), size
}

func mustPut(t *testing.T, ctx context.Context, s *RecordStore, pluginID string, subsiteID uint64, r Record) {
	t.Helper()
	if err := s.Put(ctx, pluginID, subsiteID, r); err != nil {
		t.Fatal(err)
	}
}

func TestRecordStoreIsolation(t *testing.T) {
	eachDriverDatabase(t, func(t *testing.T, d *data.Data, ctx context.Context, _ string) {
		s := NewRecordStore(d)
		a, b := uniqueDriverID("rec-a"), uniqueDriverID("rec-b")
		mustPut(t, ctx, s, a, 0, Record{Collection: "msgs", Key: "k1", Ref: "s1", Seq: 1, Payload: json.RawMessage(`{"v":"a0"}`)})
		mustPut(t, ctx, s, a, 7, Record{Collection: "msgs", Key: "k1", Ref: "s1", Seq: 1, Payload: json.RawMessage(`{"v":"a7"}`)})
		mustPut(t, ctx, s, b, 0, Record{Collection: "msgs", Key: "k1", Ref: "s1", Seq: 1, Payload: json.RawMessage(`{"v":"b0"}`)})

		got, ok, err := s.Get(ctx, a, 0, "msgs", "k1")
		if err != nil || !ok || string(got.Payload) != `{"v":"a0"}` || got.Ref != "s1" || got.Seq != 1 {
			t.Fatalf("a/0 get: %+v %v %v", got, ok, err)
		}
		if got, _, _ = s.Get(ctx, a, 7, "msgs", "k1"); string(got.Payload) != `{"v":"a7"}` {
			t.Fatalf("subsite leaked: %s", got.Payload)
		}
		if got, _, _ = s.Get(ctx, b, 0, "msgs", "k1"); string(got.Payload) != `{"v":"b0"}` {
			t.Fatalf("plugin leaked: %s", got.Payload)
		}
		if _, ok, _ = s.Get(ctx, uniqueDriverID("rec-c"), 0, "msgs", "k1"); ok {
			t.Fatal("unrelated plugin sees record")
		}
		if list, err := s.List(ctx, b, 0, "msgs", "s1", 0, 10); err != nil || len(list) != 1 || string(list[0].Payload) != `{"v":"b0"}` {
			t.Fatalf("list crossed plugins: %+v %v", list, err)
		}
		if n, err := s.Count(ctx, a, 0, "msgs"); err != nil || n != 1 {
			t.Fatalf("count: %d %v", n, err)
		}
		if deleted, err := s.Delete(ctx, b, 0, "msgs", "k1"); err != nil || !deleted {
			t.Fatalf("delete b: %v %v", deleted, err)
		}
		if _, ok, _ = s.Get(ctx, a, 0, "msgs", "k1"); !ok {
			t.Fatal("delete crossed plugins")
		}
		for i := 1; i <= 3; i++ {
			if v, err := s.Incr(ctx, a, 0, "visitor"); err != nil || v != int64(i) {
				t.Fatalf("incr a: %d %v", v, err)
			}
		}
		if v, err := s.Incr(ctx, b, 0, "visitor"); err != nil || v != 1 {
			t.Fatalf("incr b: %d %v", v, err)
		}
		if v, err := s.Incr(ctx, a, 7, "visitor"); err != nil || v != 1 {
			t.Fatalf("incr a/7: %d %v", v, err)
		}
		// 计数器行不能经普通接口读写。
		if err := s.Put(ctx, a, 0, Record{Collection: counterCollection, Key: "visitor", Payload: json.RawMessage(`1`)}); !errors.Is(err, ErrRecordInvalid) {
			t.Fatalf("counter overwritten: %v", err)
		}
		if _, err := s.List(ctx, a, 0, counterCollection, "", 0, 10); !errors.Is(err, ErrRecordInvalid) {
			t.Fatalf("counter listed: %v", err)
		}
	})
}

func TestRecordStoreListOrderAndLimits(t *testing.T) {
	eachDriverDatabase(t, func(t *testing.T, d *data.Data, ctx context.Context, _ string) {
		s := NewRecordStore(d)
		p := uniqueDriverID("rec-list")
		for _, seq := range []int64{3, 1, 2, 5, 4} {
			mustPut(t, ctx, s, p, 0, Record{Collection: "msgs", Key: "m" + strconv.FormatInt(seq, 10), Ref: "s1", Seq: seq, Payload: json.RawMessage(`{}`)})
		}
		mustPut(t, ctx, s, p, 0, Record{Collection: "msgs", Key: "other", Ref: "s2", Seq: 9, Payload: json.RawMessage(`{}`)})
		page, err := s.List(ctx, p, 0, "msgs", "s1", 1, 2)
		if err != nil || len(page) != 2 || page[0].Seq != 2 || page[1].Seq != 3 {
			t.Fatalf("page: %+v %v", page, err)
		}
		page, _ = s.List(ctx, p, 0, "msgs", "s1", 3, 0)
		if len(page) != 2 || page[0].Seq != 4 || page[1].Seq != 5 {
			t.Fatalf("cursor page: %+v", page)
		}
		for name, r := range map[string]Record{
			"collection too long": {Collection: strings.Repeat("c", 33), Key: "k", Payload: json.RawMessage(`{}`)},
			"key too long":        {Collection: "c", Key: strings.Repeat("k", 65), Payload: json.RawMessage(`{}`)},
			"ref too long":        {Collection: "c", Key: "k", Ref: strings.Repeat("r", 65), Payload: json.RawMessage(`{}`)},
			"payload too large":   {Collection: "c", Key: "k", Payload: json.RawMessage(`"` + strings.Repeat("x", MaxRecordPayload-1) + `"`)},
			"payload not json":    {Collection: "c", Key: "k", Payload: json.RawMessage(`{`)},
			"empty key":           {Collection: "c", Payload: json.RawMessage(`{}`)},
			"NUL in key":          {Collection: "c", Key: "k\x00", Payload: json.RawMessage(`{}`)},
			"NUL in ref":          {Collection: "c", Key: "k", Ref: "r\x00", Payload: json.RawMessage(`{}`)},
		} {
			if err := s.Put(ctx, p, 0, r); !errors.Is(err, ErrRecordInvalid) {
				t.Fatalf("%s accepted: %v", name, err)
			}
		}
		// 恰好 16 KiB 可以写入。
		mustPut(t, ctx, s, p, 0, Record{Collection: "c", Key: "max", Payload: json.RawMessage(`"` + strings.Repeat("x", MaxRecordPayload-2) + `"`)})
		if err := s.Put(ctx, "Bad_ID", 0, Record{Collection: "c", Key: "k", Payload: json.RawMessage(`{}`)}); !errors.Is(err, ErrRecordInvalid) {
			t.Fatalf("bad plugin id accepted: %v", err)
		}
	})
}

func TestRecordStoreQuota(t *testing.T) {
	eachDriverDatabase(t, func(t *testing.T, d *data.Data, ctx context.Context, _ string) {
		s := NewRecordStore(d)
		if s.MaxRecords != 100000 || s.MaxBytes != 64<<20 {
			t.Fatalf("default quota: %d %d", s.MaxRecords, s.MaxBytes)
		}
		s.MaxRecords, s.MaxBytes = 3, 40
		p := uniqueDriverID("rec-quota")
		mustPut(t, ctx, s, p, 0, Record{Collection: "c", Key: "a", Payload: json.RawMessage(`"0123456789"`)}) // 12 字节
		mustPut(t, ctx, s, p, 0, Record{Collection: "c", Key: "b", Payload: json.RawMessage(`"0123456789"`)})
		if _, err := s.Incr(ctx, p, 0, "n"); err != nil { // 计数器占一条、0 字节
			t.Fatal(err)
		}
		records, size := recordUsage(t, ctx, d, p, 0)
		if records != 3 || size != 24 {
			t.Fatalf("usage: %d %d", records, size)
		}
		// 条数超限：新记录与新计数器都失败。
		if err := s.Put(ctx, p, 0, Record{Collection: "c", Key: "c", Payload: json.RawMessage(`1`)}); !errors.Is(err, ErrRecordQuota) {
			t.Fatalf("record quota: %v", err)
		}
		if _, err := s.Incr(ctx, p, 0, "m"); !errors.Is(err, ErrRecordQuota) {
			t.Fatalf("counter quota: %v", err)
		}
		// 容量超限：覆盖成更大的内容失败，原记录不变。
		if err := s.Put(ctx, p, 0, Record{Collection: "c", Key: "a", Payload: json.RawMessage(`"0123456789012345678901234567"`)}); !errors.Is(err, ErrRecordQuota) {
			t.Fatalf("byte quota: %v", err)
		}
		if got, _, _ := s.Get(ctx, p, 0, "c", "a"); string(got.Payload) != `"0123456789"` {
			t.Fatalf("rejected write changed record: %s", got.Payload)
		}
		if r, b := recordUsage(t, ctx, d, p, 0); r != records || b != size {
			t.Fatalf("usage changed after rejected writes: %d %d", r, b)
		}
		// 已有计数器自增、同大小覆盖、删除后再写都不受影响。
		if v, err := s.Incr(ctx, p, 0, "n"); err != nil || v != 2 {
			t.Fatalf("existing counter: %d %v", v, err)
		}
		mustPut(t, ctx, s, p, 0, Record{Collection: "c", Key: "a", Payload: json.RawMessage(`"abcdefghij"`)})
		if _, err := s.Delete(ctx, p, 0, "c", "b"); err != nil {
			t.Fatal(err)
		}
		mustPut(t, ctx, s, p, 0, Record{Collection: "c", Key: "c", Payload: json.RawMessage(`"0123456789012345678901"`)}) // 24 字节
		if r, b := recordUsage(t, ctx, d, p, 0); r != 3 || b != 36 {
			t.Fatalf("usage after delete+put: %d %d", r, b)
		}
		if r, b := actualUsage(t, ctx, d, p, 0); r != 3 || b != 36 {
			t.Fatalf("actual rows: %d %d", r, b)
		}
	})
}

func TestRecordStoreConcurrentUsage(t *testing.T) {
	eachDriverDatabase(t, func(t *testing.T, d *data.Data, ctx context.Context, _ string) {
		s := NewRecordStore(d)
		p := uniqueDriverID("rec-conc")
		const workers, each = 8, 12
		var wg sync.WaitGroup
		errs := make(chan error, workers*each*3)
		seen := sync.Map{}
		for w := 0; w < workers; w++ {
			wg.Add(1)
			go func(w int) {
				defer wg.Done()
				for i := 0; i < each; i++ {
					// 一半写独占键、一半抢写共享键（覆盖不同长度），再穿插删除与自增。
					key := "w" + strconv.Itoa(w) + "-" + strconv.Itoa(i)
					if i%2 == 1 {
						key = "shared-" + strconv.Itoa(i%3)
					}
					payload := json.RawMessage(`"` + strings.Repeat("x", w+i) + `"`)
					if err := s.Put(ctx, p, 0, Record{Collection: "c", Key: key, Payload: payload}); err != nil {
						errs <- err
					}
					if i%4 == 0 {
						if _, err := s.Delete(ctx, p, 0, "c", "shared-"+strconv.Itoa(w%3)); err != nil {
							errs <- err
						}
					}
					v, err := s.Incr(ctx, p, 0, "seq")
					if err != nil {
						errs <- err
					} else if _, dup := seen.LoadOrStore(v, true); dup {
						errs <- errors.New("duplicate counter value " + strconv.FormatInt(v, 10))
					}
				}
			}(w)
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			t.Fatal(err)
		}
		r, b := recordUsage(t, ctx, d, p, 0)
		ar, ab := actualUsage(t, ctx, d, p, 0)
		if r != ar || b != ab {
			t.Fatalf("usage drifted: stored %d/%d actual %d/%d", r, b, ar, ab)
		}
		if v, err := s.Incr(ctx, p, 0, "seq"); err != nil || v != workers*each+1 {
			t.Fatalf("counter lost increments: %d %v", v, err)
		}

		// 并发抢最后的名额：恰好名额数的写入成功，其余报超限。
		q := NewRecordStore(d)
		q.MaxRecords = 10
		qp := uniqueDriverID("rec-race")
		var ok, quota int
		var mu sync.Mutex
		var wg2 sync.WaitGroup
		for i := 0; i < 30; i++ {
			wg2.Add(1)
			go func(i int) {
				defer wg2.Done()
				err := q.Put(ctx, qp, 0, Record{Collection: "c", Key: "k" + strconv.Itoa(i), Payload: json.RawMessage(`{}`)})
				mu.Lock()
				defer mu.Unlock()
				switch {
				case err == nil:
					ok++
				case errors.Is(err, ErrRecordQuota):
					quota++
				default:
					t.Error(err)
				}
			}(i)
		}
		wg2.Wait()
		if ok != 10 || quota != 20 {
			t.Fatalf("quota race: ok=%d quota=%d", ok, quota)
		}
		if r, b := recordUsage(t, ctx, d, qp, 0); r != 10 || b != 20 {
			t.Fatalf("race usage: %d %d", r, b)
		}
	})
}

func TestRecordStoreExpiry(t *testing.T) {
	eachDriverDatabase(t, func(t *testing.T, d *data.Data, ctx context.Context, _ string) {
		s := NewRecordStore(d)
		p := uniqueDriverID("rec-exp")
		past, future := time.Now().Add(-time.Hour), time.Now().Add(time.Hour)
		mustPut(t, ctx, s, p, 0, Record{Collection: "c", Key: "old", Ref: "r", Seq: 1, Payload: json.RawMessage(`"old"`), ExpiresAt: &past})
		mustPut(t, ctx, s, p, 0, Record{Collection: "c", Key: "new", Ref: "r", Seq: 2, Payload: json.RawMessage(`"new!"`), ExpiresAt: &future})
		mustPut(t, ctx, s, p, 0, Record{Collection: "c", Key: "keep", Ref: "r", Seq: 3, Payload: json.RawMessage(`1`)})
		if _, ok, err := s.Get(ctx, p, 0, "c", "old"); err != nil || ok {
			t.Fatalf("expired record visible: %v %v", ok, err)
		}
		got, ok, err := s.Get(ctx, p, 0, "c", "new")
		if err != nil || !ok || got.ExpiresAt == nil || got.ExpiresAt.Sub(future).Abs() > time.Second {
			t.Fatalf("future record: %+v %v %v", got, ok, err)
		}
		if list, _ := s.List(ctx, p, 0, "c", "r", 0, 10); len(list) != 2 || list[0].Key != "new" {
			t.Fatalf("list includes expired: %+v", list)
		}
		if n, _ := s.Count(ctx, p, 0, "c"); n != 2 {
			t.Fatalf("count includes expired: %d", n)
		}
		if r, b := recordUsage(t, ctx, d, p, 0); r != 3 || b != 12 {
			t.Fatalf("usage before sweep: %d %d", r, b)
		}
		n, err := s.SweepExpired(ctx, time.Now())
		if err != nil || n < 1 {
			t.Fatalf("sweep: %d %v", n, err)
		}
		if r, b := recordUsage(t, ctx, d, p, 0); r != 2 || b != 7 {
			t.Fatalf("usage after sweep: %d %d", r, b)
		}
		if r, b := actualUsage(t, ctx, d, p, 0); r != 2 || b != 7 {
			t.Fatalf("rows after sweep: %d %d", r, b)
		}
		// 未到期的记录不受影响；之后到期的记录在后一次清理中删除。
		if _, err = s.SweepExpired(ctx, future.Add(time.Minute)); err != nil {
			t.Fatal(err)
		}
		if r, b := recordUsage(t, ctx, d, p, 0); r != 1 || b != 1 {
			t.Fatalf("usage after second sweep: %d %d", r, b)
		}
	})
}

// 过期清理：某一组（插件+分站）出错时记日志、继续清理其余组，并汇总返回错误（Task 2 遗留）。
func TestRecordSweepContinuesPastFailingGroup(t *testing.T) {
	eachDriverDatabase(t, func(t *testing.T, d *data.Data, ctx context.Context, _ string) {
		s := NewRecordStore(d)
		good := uniqueDriverID("rec-sw")
		past := time.Now().Add(-time.Hour)
		for _, sub := range []uint64{0, 7} {
			mustPut(t, ctx, s, good, sub, Record{Collection: "c", Key: "a", Payload: json.RawMessage(`1`), ExpiresAt: &past})
		}
		// 绕过存储直接写进库、没有用量行的过期行（用量对不上，只可能来自被改坏的库）：这一组扣减用量时失败。
		// ID 以大写开头，按插件 ID 排序时排在最前，证明出错之后还会继续清理后面的组。
		bad := "Bad_" + good
		d.Client.PluginRecord.Create().SetPluginID(bad).SetSubsiteID(0).SetCollection("c").SetRecordKey("x").SetPayload([]byte("1")).SetExpiresAt(past.UTC()).ExecX(ctx)
		t.Cleanup(func() { d.Client.PluginRecord.Delete().Where(pluginrecord.PluginID(bad)).ExecX(context.Background()) })
		n, err := s.SweepExpired(ctx, time.Now())
		if err == nil || !strings.Contains(err.Error(), bad) {
			t.Fatalf("失败的组应汇总进错误: %v", err)
		}
		if n < 2 {
			t.Fatalf("其余组应照常清理: %d", n)
		}
		for _, sub := range []uint64{0, 7} {
			if r, b := actualUsage(t, ctx, d, good, sub); r != 0 || b != 0 {
				t.Fatalf("分站 %d 过期记录未清理: %d %d", sub, r, b)
			}
			if r, b := recordUsage(t, ctx, d, good, sub); r != 0 || b != 0 {
				t.Fatalf("分站 %d 用量未扣减: %d %d", sub, r, b)
			}
		}
		if left := d.Client.PluginRecord.Query().Where(pluginrecord.PluginID(bad)).CountX(ctx); left != 1 {
			t.Fatalf("出错的组被改动: %d", left)
		}
	})
}

func TestRecordStorePurge(t *testing.T) {
	eachDriverDatabase(t, func(t *testing.T, d *data.Data, ctx context.Context, _ string) {
		s := NewRecordStore(d)
		a, b := uniqueDriverID("rec-pa"), uniqueDriverID("rec-pb")
		for _, sub := range []uint64{0, 3} {
			mustPut(t, ctx, s, a, sub, Record{Collection: "c", Key: "k", Payload: json.RawMessage(`"a"`)})
			if _, err := s.Incr(ctx, a, sub, "n"); err != nil {
				t.Fatal(err)
			}
		}
		mustPut(t, ctx, s, b, 0, Record{Collection: "c", Key: "k", Payload: json.RawMessage(`"b"`)})
		if err := s.Purge(ctx, a); err != nil {
			t.Fatal(err)
		}
		for _, sub := range []uint64{0, 3} {
			if r, _ := actualUsage(t, ctx, d, a, sub); r != 0 {
				t.Fatalf("subsite %d not purged", sub)
			}
			if r, bytes := recordUsage(t, ctx, d, a, sub); r != 0 || bytes != 0 {
				t.Fatalf("usage not purged: %d %d", r, bytes)
			}
		}
		if got, ok, _ := s.Get(ctx, b, 0, "c", "k"); !ok || string(got.Payload) != `"b"` {
			t.Fatal("purge removed another plugin's data")
		}
		if r, bytes := recordUsage(t, ctx, d, b, 0); r != 1 || bytes != 3 {
			t.Fatalf("other plugin usage changed: %d %d", r, bytes)
		}
		// 清除后计数器从头开始，重新写入正常。
		if v, err := s.Incr(ctx, a, 0, "n"); err != nil || v != 1 {
			t.Fatalf("counter after purge: %d %v", v, err)
		}
	})
}
