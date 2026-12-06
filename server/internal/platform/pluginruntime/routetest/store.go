package routetest

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/NovaWorks/zcard-next/server/internal/platform/pluginruntime"
)

// 取值上限与插件模块的记录存储（mods/plugin/data_records.go）一致；platform 不能引用 mods，这里照抄一份。
const (
	maxCollection = 32
	maxKey        = 64
	maxRef        = 64
	maxPayload    = 16 << 10
	maxList       = 100
)

var collectionPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:-]*$`)

// MemStore 是内存里的 pluginruntime.RecordStore，语义与插件模块的记录存储一致：按插件与分站隔离；
// Put 按 (集合, 键) 新建或整条覆盖（覆盖时保留 CreatedAt）；过期记录对读取不可见；List 按 seq 升序（同 seq 按写入先后）；
// Incr 从 1 开始。参数不合法时返回以 pluginruntime.ErrStoreInvalid 包装的错误（脚本得到 HOST_REQUEST_INVALID）。
// 不做条数与容量配额。并发安全。
type MemStore struct {
	mu       sync.Mutex
	now      func() time.Time
	next     int64
	records  map[memKey]memRecord
	counters map[memKey]int64
}

type memKey struct {
	plugin     string
	subsite    uint64
	collection string
	key        string
}

type memRecord struct {
	pluginruntime.Record
	id int64 // 写入顺序，List 在 seq 相同时按它排序
}

var _ pluginruntime.RecordStore = (*MemStore)(nil)

func NewMemStore() *MemStore {
	return &MemStore{now: time.Now, records: map[memKey]memRecord{}, counters: map[memKey]int64{}}
}

// SetNow 换掉时钟（测试过期用）；nil 恢复 time.Now。
func (s *MemStore) SetNow(now func() time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if now == nil {
		now = time.Now
	}
	s.now = now
}

func invalid(detail string) error { return fmt.Errorf("%w: %s", pluginruntime.ErrStoreInvalid, detail) }

func checkCollection(c string) error {
	if len(c) > maxCollection || !collectionPattern.MatchString(c) {
		return invalid("collection must be 1-32 characters of letters, digits and _.:-")
	}
	return nil
}

func checkName(field, v string, limit int, required bool) error {
	if (required && v == "") || len(v) > limit || !utf8.ValidString(v) || strings.ContainsRune(v, 0) {
		return invalid(fmt.Sprintf("%s must be valid text of at most %d bytes", field, limit))
	}
	return nil
}

func (s *MemStore) live(r memRecord) bool { return r.ExpiresAt == nil || r.ExpiresAt.After(s.now()) }

func (s *MemStore) Get(_ context.Context, pluginID string, subsiteID uint64, collection, key string) (pluginruntime.Record, bool, error) {
	if err := checkCollection(collection); err != nil {
		return pluginruntime.Record{}, false, err
	}
	if err := checkName("key", key, maxKey, true); err != nil {
		return pluginruntime.Record{}, false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.records[memKey{pluginID, subsiteID, collection, key}]
	if !ok || !s.live(r) {
		return pluginruntime.Record{}, false, nil
	}
	return clone(r.Record), true, nil
}

func (s *MemStore) Put(_ context.Context, pluginID string, subsiteID uint64, r pluginruntime.Record) error {
	if err := checkCollection(r.Collection); err != nil {
		return err
	}
	if err := checkName("key", r.Key, maxKey, true); err != nil {
		return err
	}
	if err := checkName("ref", r.Ref, maxRef, false); err != nil {
		return err
	}
	if len(r.Payload) > maxPayload || !json.Valid(r.Payload) {
		return invalid("payload must be JSON of at most 16 KiB")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	k := memKey{pluginID, subsiteID, r.Collection, r.Key}
	now := s.now().UTC()
	r = clone(r)
	r.CreatedAt, r.UpdatedAt = now, now
	if old, ok := s.records[k]; ok {
		r.CreatedAt = old.CreatedAt
	}
	s.next++
	s.records[k] = memRecord{Record: r, id: s.next}
	return nil
}

func (s *MemStore) Delete(_ context.Context, pluginID string, subsiteID uint64, collection, key string) (bool, error) {
	if err := checkCollection(collection); err != nil {
		return false, err
	}
	if err := checkName("key", key, maxKey, true); err != nil {
		return false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	k := memKey{pluginID, subsiteID, collection, key}
	r, ok := s.records[k]
	delete(s.records, k)
	return ok && s.live(r), nil
}

func (s *MemStore) List(_ context.Context, pluginID string, subsiteID uint64, collection, ref string, afterSeq int64, limit int) ([]pluginruntime.Record, error) {
	if err := checkCollection(collection); err != nil {
		return nil, err
	}
	if err := checkName("ref", ref, maxRef, false); err != nil {
		return nil, err
	}
	if limit <= 0 || limit > maxList {
		limit = maxList
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var hits []memRecord
	for k, r := range s.records {
		if k.plugin == pluginID && k.subsite == subsiteID && k.collection == collection && r.Ref == ref && r.Seq > afterSeq && s.live(r) {
			hits = append(hits, r)
		}
	}
	slices.SortFunc(hits, func(a, b memRecord) int { return cmp.Or(cmp.Compare(a.Seq, b.Seq), cmp.Compare(a.id, b.id)) })
	out := make([]pluginruntime.Record, 0, min(limit, len(hits)))
	for _, r := range hits[:min(limit, len(hits))] {
		out = append(out, clone(r.Record))
	}
	return out, nil
}

func (s *MemStore) Count(_ context.Context, pluginID string, subsiteID uint64, collection string) (int64, error) {
	if err := checkCollection(collection); err != nil {
		return 0, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var n int64
	for k, r := range s.records {
		if k.plugin == pluginID && k.subsite == subsiteID && k.collection == collection && s.live(r) {
			n++
		}
	}
	return n, nil
}

func (s *MemStore) Incr(_ context.Context, pluginID string, subsiteID uint64, counter string) (int64, error) {
	if err := checkName("counter", counter, maxKey, true); err != nil {
		return 0, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	k := memKey{plugin: pluginID, subsite: subsiteID, key: counter}
	s.counters[k]++
	return s.counters[k], nil
}

// clone 复制载荷与过期时间，调用方改动返回值不影响存储里的记录。
func clone(r pluginruntime.Record) pluginruntime.Record {
	r.Payload = slices.Clone(r.Payload)
	if r.ExpiresAt != nil {
		t := r.ExpiresAt.UTC()
		r.ExpiresAt = &t
	}
	return r
}
