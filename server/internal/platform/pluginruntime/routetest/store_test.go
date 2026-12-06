package routetest

import (
	"errors"
	"testing"
	"time"

	"github.com/NovaWorks/zcard-next/server/internal/platform/pluginruntime"
)

// 内存存储的语义与插件模块的记录存储一致：隔离、覆盖保留 CreatedAt、过期不可见、List 排序与游标、Incr、参数检查。
func TestMemStore(t *testing.T) {
	ctx := t.Context()
	s := NewMemStore()
	now := time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC)
	s.SetNow(func() time.Time { return now })
	put := func(sub uint64, key, ref string, seq int64, ttl time.Duration) {
		t.Helper()
		r := pluginruntime.Record{Collection: "msgs", Key: key, Ref: ref, Seq: seq, Payload: []byte(`{"k":"` + key + `"}`)}
		if ttl > 0 {
			at := now.Add(ttl)
			r.ExpiresAt = &at
		}
		if err := s.Put(ctx, "p", sub, r); err != nil {
			t.Fatal(err)
		}
	}
	put(1, "c", "chat", 2, 0)
	put(1, "a", "chat", 1, 0)
	put(1, "b", "chat", 2, time.Minute)
	put(1, "x", "other", 1, 0)
	put(2, "a", "chat", 1, 0)

	keys := func(rs []pluginruntime.Record) (out []string) {
		for _, r := range rs {
			out = append(out, r.Key)
		}
		return out
	}
	list, err := s.List(ctx, "p", 1, "msgs", "chat", 0, 0)
	if err != nil || len(list) != 3 || list[0].Key != "a" || list[1].Key != "c" || list[2].Key != "b" {
		t.Fatalf("List = %v %v", keys(list), err)
	}
	if list, _ = s.List(ctx, "p", 1, "msgs", "chat", 1, 1); len(list) != 1 || list[0].Key != "c" {
		t.Fatalf("游标与条数 = %v", keys(list))
	}
	if n, _ := s.Count(ctx, "p", 1, "msgs"); n != 4 {
		t.Fatalf("Count = %d", n)
	}
	if n, _ := s.Count(ctx, "q", 1, "msgs"); n != 0 {
		t.Fatalf("别的插件 Count = %d", n)
	}

	// 覆盖：CreatedAt 保留、UpdatedAt 更新、去掉过期时间。
	first, _, _ := s.Get(ctx, "p", 1, "msgs", "a")
	now = now.Add(time.Second)
	put(1, "a", "chat", 1, 0)
	second, ok, _ := s.Get(ctx, "p", 1, "msgs", "a")
	if !ok || !second.CreatedAt.Equal(first.CreatedAt) || !second.UpdatedAt.After(first.UpdatedAt) {
		t.Fatalf("覆盖后的时间 = %+v / %+v", first, second)
	}

	// 过期后读不到、不计数、删除报 false。
	now = now.Add(2 * time.Minute)
	if _, ok, _ = s.Get(ctx, "p", 1, "msgs", "b"); ok {
		t.Fatal("过期记录仍可读")
	}
	if n, _ := s.Count(ctx, "p", 1, "msgs"); n != 3 {
		t.Fatalf("过期后 Count = %d", n)
	}
	if found, _ := s.Delete(ctx, "p", 1, "msgs", "b"); found {
		t.Fatal("删除过期记录应报 false")
	}
	if found, _ := s.Delete(ctx, "p", 1, "msgs", "c"); !found {
		t.Fatal("删除存在的记录应报 true")
	}

	for want := int64(1); want <= 2; want++ {
		if n, err := s.Incr(ctx, "p", 1, "seq"); err != nil || n != want {
			t.Fatalf("Incr = %d %v", n, err)
		}
	}
	if n, _ := s.Incr(ctx, "p", 2, "seq"); n != 1 {
		t.Fatalf("别的分站 Incr = %d", n)
	}

	bad := []error{
		s.Put(ctx, "p", 1, pluginruntime.Record{Collection: "$counter", Key: "k", Payload: []byte(`1`)}),
		s.Put(ctx, "p", 1, pluginruntime.Record{Collection: "c", Key: "", Payload: []byte(`1`)}),
		s.Put(ctx, "p", 1, pluginruntime.Record{Collection: "c", Key: "k", Payload: []byte(`{`)}),
		s.Put(ctx, "p", 1, pluginruntime.Record{Collection: "c", Key: "k", Payload: make([]byte, maxPayload+1)}),
	}
	_, err = s.Incr(ctx, "p", 1, string(make([]byte, maxKey+1)))
	bad = append(bad, err)
	for i, err := range bad {
		if !errors.Is(err, pluginruntime.ErrStoreInvalid) {
			t.Fatalf("第 %d 个不合法参数: %v", i, err)
		}
	}
}
