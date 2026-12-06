package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/NovaWorks/zcard-next/server/internal/data"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/pluginrecord"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/pluginrecordusage"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/predicate"
)

// 记录存储的取值上限（设计第 2 节）。
const (
	MaxRecordCollection = 32
	MaxRecordKey        = 64
	MaxRecordRef        = 64
	MaxRecordPayload    = 16 << 10
	MaxRecordList       = 100
	DefaultMaxRecords   = 100000
	DefaultMaxBytes     = 64 << 20
	// counterCollection 计数器保留的集合名；普通集合名不能以 "$" 开头，所以读写不到计数器行。
	counterCollection = "$counter"
	sweepBatch        = 500
)

var (
	// ErrRecordInvalid 参数不合法（插件 ID、集合名、键、ref 长度，载荷不是 JSON 或超过 16 KiB）。
	ErrRecordInvalid = errors.New("plugin record: invalid argument")
	// ErrRecordQuota 写入后会超过本插件的条数或容量上限；写入未生效，用量不变。
	ErrRecordQuota = errors.New("plugin record: quota exceeded")
)

var recordCollectionPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:-]*$`)

// Record 一条插件记录；只用普通 Go 类型，运行时层可以照着定义而不必引用本模块。
type Record struct {
	Collection string
	Key        string
	Ref        string
	Seq        int64
	Payload    json.RawMessage
	ExpiresAt  *time.Time
	CreatedAt  time.Time
	UpdatedAt  time.Time
}

// RecordStore 插件记录存储。每个方法都显式带插件 ID 与分站 ID，调用方无法跨插件访问；
// 用量单独存一行，写入时先锁定这一行，再在同一事务里比较并更新，三种数据库上都按插件+分站串行写入。
type RecordStore struct {
	data       *data.Data
	MaxRecords int64 // 每个插件（每个分站）的条数上限，计数器也算一条
	MaxBytes   int64 // 每个插件（每个分站）的载荷总字节上限
}

func NewRecordStore(d *data.Data) *RecordStore {
	return &RecordStore{data: d, MaxRecords: DefaultMaxRecords, MaxBytes: DefaultMaxBytes}
}

func invalidRecord(detail string) error { return fmt.Errorf("%w: %s", ErrRecordInvalid, detail) }

func checkRecordPlugin(pluginID string) error {
	if len(pluginID) > 64 || !pluginIDPattern.MatchString(pluginID) {
		return invalidRecord("plugin id")
	}
	return nil
}
func checkRecordScope(pluginID, collection string) error {
	if err := checkRecordPlugin(pluginID); err != nil {
		return err
	}
	if len(collection) > MaxRecordCollection || !recordCollectionPattern.MatchString(collection) {
		return invalidRecord("collection must be 1-32 characters of letters, digits and _.:-")
	}
	return nil
}
func checkRecordName(field, value string, max int, required bool) error {
	// NUL 一律拒绝：PostgreSQL 的文本列不接受，否则会返回原始驱动错误。
	if (required && value == "") || len(value) > max || !utf8.ValidString(value) || strings.ContainsRune(value, 0) {
		return invalidRecord(fmt.Sprintf("%s must be valid text of at most %d bytes", field, max))
	}
	return nil
}

// live 未过期：过期时间为空或晚于 now；过期但尚未清理的记录对读取不可见。
func live(now time.Time) predicate.PluginRecord {
	return pluginrecord.Or(pluginrecord.ExpiresAtIsNil(), pluginrecord.ExpiresAtGT(now))
}
func recordWhere(pluginID string, subsiteID uint64, collection string) predicate.PluginRecord {
	return pluginrecord.And(pluginrecord.PluginID(pluginID), pluginrecord.SubsiteID(subsiteID), pluginrecord.Collection(collection))
}

func recordFrom(r *ent.PluginRecord) Record {
	out := Record{Collection: r.Collection, Key: r.RecordKey, Ref: r.Ref, Seq: r.Seq, Payload: json.RawMessage(r.Payload), CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt}
	if r.ExpiresAt != nil {
		t := r.ExpiresAt.UTC()
		out.ExpiresAt = &t
	}
	return out
}

// write 在一个事务里锁定用量行、执行 fn，并把 fn 返回的条数、字节增量比较并写回用量行。
// fn 必须在真正写入前用 fits 检查上限；返回错误时整个事务回滚，用量不变。
func (s *RecordStore) write(ctx context.Context, pluginID string, subsiteID uint64, fn func(context.Context, *ent.Client, *ent.PluginRecordUsage) (int64, int64, error)) error {
	return data.RecordTx(ctx, s.data, func(ctx context.Context) error {
		c := data.Client(ctx, s.data)
		// 先写后读：upsert 拿到用量行的行锁（SQLite 为库级写锁），之后的读都看得到前一个写入者已提交的结果。
		err := c.PluginRecordUsage.Create().SetPluginID(pluginID).SetSubsiteID(subsiteID).SetUpdatedAt(time.Now().UTC()).
			OnConflictColumns(pluginrecordusage.FieldPluginID, pluginrecordusage.FieldSubsiteID).UpdateUpdatedAt().Exec(ctx)
		if err != nil {
			return err
		}
		u, err := c.PluginRecordUsage.Query().Where(pluginrecordusage.PluginID(pluginID), pluginrecordusage.SubsiteID(subsiteID)).Only(ctx)
		if err != nil {
			return err
		}
		dr, db, err := fn(ctx, c, u)
		if err != nil || (dr == 0 && db == 0) {
			return err
		}
		n, err := c.PluginRecordUsage.Update().
			Where(pluginrecordusage.ID(u.ID), pluginrecordusage.Records(u.Records), pluginrecordusage.Bytes(u.Bytes)).
			SetRecords(u.Records + dr).SetBytes(u.Bytes + db).Save(ctx)
		if err == nil && n != 1 {
			err = errors.New("plugin record: usage changed concurrently")
		}
		return err
	})
}

// fits 只拦增长：配额调低后，缩小或删除仍然允许。
func (s *RecordStore) fits(u *ent.PluginRecordUsage, dr, db int64) error {
	if (dr > 0 && u.Records+dr > s.MaxRecords) || (db > 0 && u.Bytes+db > s.MaxBytes) {
		return fmt.Errorf("%w: limit %d records / %d bytes, used %d / %d", ErrRecordQuota, s.MaxRecords, s.MaxBytes, u.Records, u.Bytes)
	}
	return nil
}

// Get 读取一条未过期记录；不存在或已过期时 ok 为 false。
func (s *RecordStore) Get(ctx context.Context, pluginID string, subsiteID uint64, collection, key string) (Record, bool, error) {
	if err := checkRecordScope(pluginID, collection); err != nil {
		return Record{}, false, err
	}
	if err := checkRecordName("key", key, MaxRecordKey, true); err != nil {
		return Record{}, false, err
	}
	row, err := data.Client(ctx, s.data).PluginRecord.Query().
		Where(recordWhere(pluginID, subsiteID, collection), pluginrecord.RecordKey(key), live(time.Now().UTC())).Only(ctx)
	if ent.IsNotFound(err) {
		return Record{}, false, nil
	}
	if err != nil {
		return Record{}, false, err
	}
	return recordFrom(row), true, nil
}

// Put 按 (Collection, Key) 新建或整条覆盖；CreatedAt、UpdatedAt 由宿主填写，传入值忽略。
func (s *RecordStore) Put(ctx context.Context, pluginID string, subsiteID uint64, r Record) error {
	if err := checkRecordScope(pluginID, r.Collection); err != nil {
		return err
	}
	if err := checkRecordName("key", r.Key, MaxRecordKey, true); err != nil {
		return err
	}
	if err := checkRecordName("ref", r.Ref, MaxRecordRef, false); err != nil {
		return err
	}
	if len(r.Payload) > MaxRecordPayload || !json.Valid(r.Payload) {
		return invalidRecord("payload must be JSON of at most 16 KiB")
	}
	var expires *time.Time
	if r.ExpiresAt != nil {
		t := r.ExpiresAt.UTC()
		expires = &t
	}
	payload := []byte(r.Payload)
	return s.write(ctx, pluginID, subsiteID, func(ctx context.Context, c *ent.Client, u *ent.PluginRecordUsage) (int64, int64, error) {
		old, err := c.PluginRecord.Query().Where(recordWhere(pluginID, subsiteID, r.Collection), pluginrecord.RecordKey(r.Key)).Only(ctx)
		if ent.IsNotFound(err) {
			if err = s.fits(u, 1, int64(len(payload))); err != nil {
				return 0, 0, err
			}
			err = c.PluginRecord.Create().SetPluginID(pluginID).SetSubsiteID(subsiteID).SetCollection(r.Collection).SetRecordKey(r.Key).
				SetRef(r.Ref).SetSeq(r.Seq).SetPayload(payload).SetNillableExpiresAt(expires).Exec(ctx)
			return 1, int64(len(payload)), err
		}
		if err != nil {
			return 0, 0, err
		}
		db := int64(len(payload) - len(old.Payload))
		if err = s.fits(u, 0, db); err != nil {
			return 0, 0, err
		}
		up := c.PluginRecord.UpdateOneID(old.ID).SetRef(r.Ref).SetSeq(r.Seq).SetPayload(payload)
		if expires == nil {
			up.ClearExpiresAt()
		} else {
			up.SetExpiresAt(*expires)
		}
		return 0, db, up.Exec(ctx)
	})
}

// Delete 删除一条记录；返回删除前它是否存在且未过期。
func (s *RecordStore) Delete(ctx context.Context, pluginID string, subsiteID uint64, collection, key string) (bool, error) {
	if err := checkRecordScope(pluginID, collection); err != nil {
		return false, err
	}
	if err := checkRecordName("key", key, MaxRecordKey, true); err != nil {
		return false, err
	}
	found := false
	err := s.write(ctx, pluginID, subsiteID, func(ctx context.Context, c *ent.Client, _ *ent.PluginRecordUsage) (int64, int64, error) {
		old, err := c.PluginRecord.Query().Where(recordWhere(pluginID, subsiteID, collection), pluginrecord.RecordKey(key)).Only(ctx)
		if ent.IsNotFound(err) {
			return 0, 0, nil
		}
		if err != nil {
			return 0, 0, err
		}
		found = old.ExpiresAt == nil || old.ExpiresAt.After(time.Now())
		return -1, -int64(len(old.Payload)), c.PluginRecord.DeleteOneID(old.ID).Exec(ctx)
	})
	return found && err == nil, err
}

// List 按 seq 升序列出 collection 中 ref 相同、seq 大于 afterSeq 的未过期记录。
// limit ≤ 0 或超过 100 时按 100 取；游标是 seq，同一 ref 下的 seq 应当唯一（可用 Incr 生成）。
func (s *RecordStore) List(ctx context.Context, pluginID string, subsiteID uint64, collection, ref string, afterSeq int64, limit int) ([]Record, error) {
	if err := checkRecordScope(pluginID, collection); err != nil {
		return nil, err
	}
	if err := checkRecordName("ref", ref, MaxRecordRef, false); err != nil {
		return nil, err
	}
	if limit <= 0 || limit > MaxRecordList {
		limit = MaxRecordList
	}
	rows, err := data.Client(ctx, s.data).PluginRecord.Query().
		Where(recordWhere(pluginID, subsiteID, collection), pluginrecord.Ref(ref), pluginrecord.SeqGT(afterSeq), live(time.Now().UTC())).
		Order(ent.Asc(pluginrecord.FieldSeq), ent.Asc(pluginrecord.FieldID)).Limit(limit).All(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]Record, len(rows))
	for i, row := range rows {
		out[i] = recordFrom(row)
	}
	return out, nil
}

// Count 统计 collection 中未过期的记录数。
func (s *RecordStore) Count(ctx context.Context, pluginID string, subsiteID uint64, collection string) (int64, error) {
	if err := checkRecordScope(pluginID, collection); err != nil {
		return 0, err
	}
	n, err := data.Client(ctx, s.data).PluginRecord.Query().Where(recordWhere(pluginID, subsiteID, collection), live(time.Now().UTC())).Count(ctx)
	return int64(n), err
}

// Incr 原子自增计数器并返回新值（从 1 开始）。计数器存在保留集合里，新建时占一条记录、0 字节。
func (s *RecordStore) Incr(ctx context.Context, pluginID string, subsiteID uint64, counter string) (int64, error) {
	if err := checkRecordPlugin(pluginID); err != nil {
		return 0, err
	}
	if err := checkRecordName("counter", counter, MaxRecordKey, true); err != nil {
		return 0, err
	}
	var value int64
	err := s.write(ctx, pluginID, subsiteID, func(ctx context.Context, c *ent.Client, u *ent.PluginRecordUsage) (int64, int64, error) {
		row, err := c.PluginRecord.Query().Where(recordWhere(pluginID, subsiteID, counterCollection), pluginrecord.RecordKey(counter)).Only(ctx)
		if ent.IsNotFound(err) {
			if err = s.fits(u, 1, 0); err != nil {
				return 0, 0, err
			}
			value = 1
			err = c.PluginRecord.Create().SetPluginID(pluginID).SetSubsiteID(subsiteID).SetCollection(counterCollection).
				SetRecordKey(counter).SetSeq(1).SetPayload([]byte{}).Exec(ctx)
			return 1, 0, err
		}
		if err != nil {
			return 0, 0, err
		}
		value = row.Seq + 1
		return 0, 0, c.PluginRecord.UpdateOneID(row.ID).SetSeq(value).Exec(ctx)
	})
	return value, err
}

// Purge 删除该插件在所有分站的记录、计数器与用量行（卸载时“同时删除插件数据”）。
// 调用方应保证插件此时不在运行，否则清除期间新建的分站数据可能残留。
func (s *RecordStore) Purge(ctx context.Context, pluginID string) error {
	if err := checkRecordPlugin(pluginID); err != nil {
		return err
	}
	return data.RecordTx(ctx, s.data, func(ctx context.Context) error {
		c := data.Client(ctx, s.data)
		// 先锁该插件已有的用量行，与正在进行的写入串行。
		if _, err := c.PluginRecordUsage.Update().Where(pluginrecordusage.PluginID(pluginID)).SetUpdatedAt(time.Now().UTC()).Save(ctx); err != nil {
			return err
		}
		if _, err := c.PluginRecord.Delete().Where(pluginrecord.PluginID(pluginID)).Exec(ctx); err != nil {
			return err
		}
		_, err := c.PluginRecordUsage.Delete().Where(pluginrecordusage.PluginID(pluginID)).Exec(ctx)
		return err
	})
}

// SweepExpired 删除 now 时已过期的记录并扣减用量，返回删除条数。
// 按插件+分站分批（每批一个事务、最多 500 条），由插件模块的后台循环定期调用。
// 某一组出错时记日志、继续清理其余组，最后把各组的错误汇总返回。
func (s *RecordStore) SweepExpired(ctx context.Context, now time.Time) (int, error) {
	now = now.UTC()
	var groups []struct {
		PluginID  string `json:"plugin_id"`
		SubsiteID uint64 `json:"subsite_id"`
	}
	err := data.Client(ctx, s.data).PluginRecord.Query().Where(pluginrecord.ExpiresAtLTE(now)).Unique(true).
		Order(ent.Asc(pluginrecord.FieldPluginID), ent.Asc(pluginrecord.FieldSubsiteID)).
		Select(pluginrecord.FieldPluginID, pluginrecord.FieldSubsiteID).Scan(ctx, &groups)
	if err != nil {
		return 0, err
	}
	total := 0
	var errs []error
	for _, g := range groups {
		n, err := s.sweepGroup(ctx, g.PluginID, g.SubsiteID, now)
		total += n
		if err != nil {
			if ctx.Err() != nil {
				return total, errors.Join(append(errs, err)...)
			}
			slog.Warn("plugin.record_sweep_group_failed", "plugin_id", g.PluginID, "subsite_id", g.SubsiteID, "err", err)
			errs = append(errs, fmt.Errorf("plugin %q subsite %d: %w", g.PluginID, g.SubsiteID, err))
		}
	}
	return total, errors.Join(errs...)
}

// sweepGroup 分批清理一组（插件+分站）的过期记录，返回删除条数。
func (s *RecordStore) sweepGroup(ctx context.Context, pluginID string, subsiteID uint64, now time.Time) (int, error) {
	total := 0
	for {
		batch := 0
		err := s.write(ctx, pluginID, subsiteID, func(ctx context.Context, c *ent.Client, _ *ent.PluginRecordUsage) (int64, int64, error) {
			rows, err := c.PluginRecord.Query().Where(pluginrecord.PluginID(pluginID), pluginrecord.SubsiteID(subsiteID), pluginrecord.ExpiresAtLTE(now)).
				Order(ent.Asc(pluginrecord.FieldID)).Limit(sweepBatch).All(ctx)
			if err != nil || len(rows) == 0 {
				return 0, 0, err
			}
			ids, size := make([]uint64, len(rows)), int64(0)
			for i, row := range rows {
				ids[i], size = row.ID, size+int64(len(row.Payload))
			}
			batch = len(rows)
			_, err = c.PluginRecord.Delete().Where(pluginrecord.IDIn(ids...)).Exec(ctx)
			return -int64(len(rows)), -size, err
		})
		if err != nil {
			return total, err
		}
		total += batch
		if batch < sweepBatch {
			return total, nil
		}
	}
}
