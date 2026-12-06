package pluginruntime

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/dop251/goja"
)

// MaxStoreOps 是每次插件接口调用（或 onConfigure）的存储操作次数上限，超出后的操作抛 HOST_REQUEST_LIMIT。
const MaxStoreOps = 50

// host.store 专用的宿主错误码（参数不合法沿用 HOST_REQUEST_INVALID）。
const (
	hostStoreUnavailable = "HOST_STORE_UNAVAILABLE"
	hostStoreQuota       = "HOST_STORE_QUOTA"
	hostStoreFailed      = "HOST_STORE_FAILED"
)

const maxStoreTTLSeconds = 10 * 365 * 24 * 3600

// 存储实现以 %w 包装这两个哨兵，运行时据此给脚本抛对应的错误码；其余错误一律按 HOST_STORE_FAILED。
// （pluginruntime 不能依赖插件模块，由插件模块的适配层把自己的错误映射过来。）
var (
	ErrStoreInvalid = errors.New("plugin store: invalid argument") // → HOST_REQUEST_INVALID
	ErrStoreQuota   = errors.New("plugin store: quota exceeded")   // → HOST_STORE_QUOTA
)

// Record 是一条插件记录，字段同插件模块的记录存储。
type Record struct {
	Collection string
	Key        string
	Ref        string
	Seq        int64
	Payload    json.RawMessage
	ExpiresAt  *time.Time // nil 表示永不过期
	CreatedAt  time.Time  // 宿主填写，Put 时忽略
	UpdatedAt  time.Time  // 宿主填写，Put 时忽略
}

// RecordStore 是 host.store 的后端，方法集与插件模块的记录存储一致（记录类型换成本包的 Record）。
// 运行时总是传入清单里的插件 ID 与 HostServices.SubsiteID。
type RecordStore interface {
	Get(ctx context.Context, pluginID string, subsiteID uint64, collection, key string) (Record, bool, error)
	Put(ctx context.Context, pluginID string, subsiteID uint64, r Record) error
	Delete(ctx context.Context, pluginID string, subsiteID uint64, collection, key string) (bool, error)
	List(ctx context.Context, pluginID string, subsiteID uint64, collection, ref string, afterSeq int64, limit int) ([]Record, error)
	Count(ctx context.Context, pluginID string, subsiteID uint64, collection string) (int64, error)
	Incr(ctx context.Context, pluginID string, subsiteID uint64, counter string) (int64, error)
}

// putShim 在脚本时间里把记录对象拆成原始值（读属性可能触发 getter，payload 用事先捕获的 JSON.stringify 转成文本）。
const putShim = `(function(native,stringify){return function(rec){
 if(rec===null||typeof rec!=='object')return native();
 return native(rec.collection,rec.key,rec.ref,rec.seq,stringify(rec.payload),rec.ttl);
};})`

// installStore 装配 host.store：get、put、delete、list、count、incr。
func (s *hostState) installStore(o *goja.Object, stringify goja.Value) error {
	id, sub := s.rt.id, s.svc.SubsiteID
	s.define(o, "get", func(call goja.FunctionCall) goja.Value {
		collection, key := argText(call.Argument(0)), argText(call.Argument(1))
		var rec Record
		var found bool
		s.storeCall(func(ctx context.Context, st RecordStore) (err error) {
			rec, found, err = st.Get(ctx, id, sub, collection, key)
			return err
		})
		if !found {
			return goja.Null()
		}
		return s.recordValue(rec)
	})
	factory, err := s.vm.RunString(putShim)
	if err != nil {
		return err
	}
	build, ok := goja.AssertFunction(factory)
	if !ok {
		return errors.New("store shim missing")
	}
	put, err := build(goja.Undefined(), s.vm.ToValue(s.wrap(func(call goja.FunctionCall) goja.Value {
		rec := Record{Collection: argText(call.Argument(0)), Key: argText(call.Argument(1)), Ref: optText(call.Argument(2), "")}
		if v := call.Argument(3); !goja.IsUndefined(v) {
			rec.Seq = argInt(v, -(1 << 53), 1<<53)
		}
		rec.Payload = json.RawMessage(argText(call.Argument(4)))
		if v := call.Argument(5); !goja.IsUndefined(v) {
			at := time.Now().Add(time.Duration(argInt(v, 1, maxStoreTTLSeconds)) * time.Second)
			rec.ExpiresAt = &at
		}
		s.storeCall(func(ctx context.Context, st RecordStore) error { return st.Put(ctx, id, sub, rec) })
		return goja.Undefined()
	})), stringify)
	if err != nil {
		return err
	}
	if err = o.Set("put", put); err != nil {
		return err
	}
	s.define(o, "delete", func(call goja.FunctionCall) goja.Value {
		collection, key := argText(call.Argument(0)), argText(call.Argument(1))
		var existed bool
		s.storeCall(func(ctx context.Context, st RecordStore) (err error) {
			existed, err = st.Delete(ctx, id, sub, collection, key)
			return err
		})
		return s.vm.ToValue(existed)
	})
	s.define(o, "list", func(call goja.FunctionCall) goja.Value {
		collection, ref := argText(call.Argument(0)), optText(call.Argument(1), "")
		var after, limit int64 = 0, 100
		if v := call.Argument(2); !goja.IsUndefined(v) {
			after = argInt(v, -(1 << 53), 1<<53)
		}
		if v := call.Argument(3); !goja.IsUndefined(v) {
			limit = argInt(v, 1, 100)
		}
		var recs []Record
		s.storeCall(func(ctx context.Context, st RecordStore) (err error) {
			recs, err = st.List(ctx, id, sub, collection, ref, after, int(limit))
			return err
		})
		items := make([]any, len(recs))
		for i, rec := range recs {
			items[i] = s.recordValue(rec)
		}
		return s.vm.NewArray(items...)
	})
	s.define(o, "count", func(call goja.FunctionCall) goja.Value {
		collection := argText(call.Argument(0))
		var n int64
		s.storeCall(func(ctx context.Context, st RecordStore) (err error) {
			n, err = st.Count(ctx, id, sub, collection)
			return err
		})
		return s.vm.ToValue(n)
	})
	s.define(o, "incr", func(call goja.FunctionCall) goja.Value {
		counter := argText(call.Argument(0))
		var n int64
		s.storeCall(func(ctx context.Context, st RecordStore) (err error) {
			n, err = st.Incr(ctx, id, sub, counter)
			return err
		})
		return s.vm.ToValue(n)
	})
	return nil
}

// storeCall 计数并执行一次存储操作：等待数据库期间暂停脚本预算、让出执行名额，仍计入总时限。
func (s *hostState) storeCall(op func(ctx context.Context, st RecordStore) error) {
	st := s.svc.Store
	if st == nil {
		throwHost(hostStoreUnavailable, "record store unavailable")
	}
	if s.storeOps >= MaxStoreOps {
		throwHost(hostRequestLimit, "store operation limit reached")
	}
	s.storeOps++
	err := s.awaitHost(func() error { return op(s.ctx, st) })
	switch {
	case err == nil:
	case errors.Is(err, ErrStoreInvalid):
		throwHost(hostRequestInvalid, "invalid record argument")
	case errors.Is(err, ErrStoreQuota):
		throwHost(hostStoreQuota, "record quota exceeded")
	case s.ctx.Err() != nil:
		throwHost(hostTimeout, "store operation timed out")
	default:
		throwHost(hostStoreFailed, "store operation failed")
	}
}

// recordValue 把记录转成脚本对象；时间为毫秒时间戳，未设过期为 null。
func (s *hostState) recordValue(rec Record) goja.Value {
	payload, err := s.jsonParse(goja.Undefined(), s.vm.ToValue(string(rec.Payload)))
	if err != nil {
		var ie *goja.InterruptedError
		if errors.As(err, &ie) {
			panic(ie)
		}
		throwHost(hostStoreFailed, "stored payload is not JSON")
	}
	o := s.vm.NewObject()
	_ = o.Set("collection", rec.Collection)
	_ = o.Set("key", rec.Key)
	_ = o.Set("ref", rec.Ref)
	_ = o.Set("seq", rec.Seq)
	_ = o.Set("payload", payload)
	if rec.ExpiresAt != nil {
		_ = o.Set("expiresAt", rec.ExpiresAt.UnixMilli())
	} else {
		_ = o.Set("expiresAt", goja.Null())
	}
	_ = o.Set("createdAt", rec.CreatedAt.UnixMilli())
	_ = o.Set("updatedAt", rec.UpdatedAt.UnixMilli())
	return o
}
