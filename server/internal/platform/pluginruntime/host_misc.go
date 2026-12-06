package pluginruntime

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/dop251/goja"
)

// ---- host.json ----

func (s *hostState) installJSON(o *goja.Object) error {
	s.define(o, "parse", func(call goja.FunctionCall) goja.Value {
		text := quoteBigIntegers(argText(call.Argument(0)))
		v, err := s.jsonParse(goja.Undefined(), s.vm.ToValue(text))
		if err != nil {
			var ie *goja.InterruptedError
			if errors.As(err, &ie) {
				panic(ie)
			}
			throwHost(hostBadEncoding, "invalid JSON")
		}
		return v
	})
	return nil
}

// quoteBigIntegers 把字符串之外、绝对值超过 9007199254740991 的整数字面量加上引号，其余字节原样保留。
// 带小数点或指数的数字、以 0 开头的多位数（本就不是合法 JSON）都不动。
func quoteBigIntegers(src string) string {
	var b strings.Builder
	b.Grow(len(src) + 16)
	for i := 0; i < len(src); {
		c := src[i]
		switch {
		case c == '"':
			j := i + 1
			for j < len(src) && src[j] != '"' {
				if src[j] == '\\' {
					j++
				}
				j++
			}
			j = min(j+1, len(src)) // 含结尾引号；字符串没闭合时复制到末尾
			b.WriteString(src[i:j])
			i = j
		case c == '-' || '0' <= c && c <= '9':
			j := i + 1
			for j < len(src) && strings.IndexByte("0123456789.eE+-", src[j]) >= 0 {
				j++
			}
			if tok := src[i:j]; unsafeInteger(tok) {
				b.WriteByte('"')
				b.WriteString(tok)
				b.WriteByte('"')
			} else {
				b.WriteString(tok)
			}
			i = j
		default:
			b.WriteByte(c)
			i++
		}
	}
	return b.String()
}

func unsafeInteger(tok string) bool {
	d := strings.TrimPrefix(tok, "-")
	if d == "" || (len(d) > 1 && d[0] == '0') {
		return false
	}
	for i := 0; i < len(d); i++ {
		if d[i] < '0' || d[i] > '9' {
			return false
		}
	}
	return len(d) > 16 || len(d) == 16 && d > "9007199254740991"
}

// ---- host.cache ----

const (
	cacheSpaces     = 256
	cacheKeys       = 32
	cacheKeyRunes   = 64
	cacheValueBytes = 4 << 10
	cacheMaxTTL     = 3600
)

// hostCache 是整个 Engine 共用的内存缓存，按命名空间隔离；命名空间超过上限时淘汰最久未使用的。
type hostCache struct {
	mu     sync.Mutex
	now    func() time.Time
	seq    uint64
	spaces map[string]*cacheSpace
}

type cacheSpace struct {
	used  uint64
	items map[string]cacheItem
}

type cacheItem struct {
	value   string
	expires time.Time
}

func newHostCache() *hostCache {
	return &hostCache{now: time.Now, spaces: map[string]*cacheSpace{}}
}

// space 取命名空间并记为最近使用；create 为 true 时不存在就新建（必要时淘汰最久未使用的）。调用方持锁。
func (c *hostCache) space(ns string, create bool) *cacheSpace {
	sp := c.spaces[ns]
	if sp == nil {
		if !create {
			return nil
		}
		if len(c.spaces) >= cacheSpaces {
			oldest := ""
			for k, v := range c.spaces {
				if oldest == "" || v.used < c.spaces[oldest].used {
					oldest = k
				}
			}
			delete(c.spaces, oldest)
		}
		sp = &cacheSpace{items: map[string]cacheItem{}}
		c.spaces[ns] = sp
	}
	c.seq++
	sp.used = c.seq
	return sp
}

func (c *hostCache) get(ns, key string) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	sp := c.space(ns, false)
	if sp == nil {
		return "", false
	}
	it, ok := sp.items[key]
	if !ok || !c.now().Before(it.expires) {
		delete(sp.items, key)
		return "", false
	}
	return it.value, true
}

// set 写入一个键；命名空间里已有 cacheKeys 个未过期的键且 key 是新键时返回 false。
func (c *hostCache) set(ns, key, value string, ttl time.Duration) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	sp := c.space(ns, true)
	now := c.now()
	if _, exists := sp.items[key]; !exists && len(sp.items) >= cacheKeys {
		for k, it := range sp.items {
			if !now.Before(it.expires) {
				delete(sp.items, k)
			}
		}
		if len(sp.items) >= cacheKeys {
			return false
		}
	}
	sp.items[key] = cacheItem{value: value, expires: now.Add(ttl)}
	return true
}

func (c *hostCache) delete(ns, key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if sp := c.space(ns, false); sp != nil {
		delete(sp.items, key)
	}
}

// cacheNamespace = sha256(插件ID + "\n" + 渠道地址 + "\n" + 连接上下文) 的十六进制：换插件、换渠道、换凭据都互不可见。
func (s *hostState) cacheNamespace() string {
	sum := sha256.Sum256([]byte(s.rt.id + "\n" + s.call.BaseURL + "\n" + string(s.call.Context)))
	return hex.EncodeToString(sum[:])
}

func cacheKey(v goja.Value) string {
	key := argText(v)
	if n := utf8.RuneCountInString(key); n < 1 || n > cacheKeyRunes {
		throwHost(hostRequestInvalid, "invalid cache key")
	}
	return key
}

func (s *hostState) installCache(o *goja.Object) error {
	c := s.rt.engine.cache
	s.define(o, "get", func(call goja.FunctionCall) goja.Value {
		if v, ok := c.get(s.cacheNamespace(), cacheKey(call.Argument(0))); ok {
			return s.vm.ToValue(v)
		}
		return goja.Null()
	})
	s.define(o, "set", func(call goja.FunctionCall) goja.Value {
		key, value := cacheKey(call.Argument(0)), argText(call.Argument(1))
		if len(value) > cacheValueBytes {
			throwHost(hostRequestInvalid, "cache value too large")
		}
		ttl := argInt(call.Argument(2), 1, cacheMaxTTL)
		if !c.set(s.cacheNamespace(), key, value, time.Duration(ttl)*time.Second) {
			throwHost(hostRequestLimit, "too many cache keys")
		}
		return goja.Undefined()
	})
	s.define(o, "delete", func(call goja.FunctionCall) goja.Value {
		c.delete(s.cacheNamespace(), cacheKey(call.Argument(0)))
		return goja.Undefined()
	})
	return nil
}

// ---- host.log ----

const minSecretRunes = 4

// redact 把消息里出现的凭据值替换成 ***；先替换长的，避免短值先命中后留下长值的残片。
func redact(msg string, secrets []string) string {
	sorted := slices.SortedFunc(slices.Values(secrets), func(a, b string) int { return cmp.Compare(len(b), len(a)) })
	for _, v := range sorted {
		if utf8.RuneCountInString(v) >= minSecretRunes {
			msg = strings.ReplaceAll(msg, v, "***")
		}
	}
	return msg
}

func (s *hostState) installLog(o *goja.Object) error {
	for name, level := range map[string]slog.Level{"info": slog.LevelInfo, "warn": slog.LevelWarn} {
		s.define(o, name, func(call goja.FunctionCall) goja.Value {
			msg := redact(argText(call.Argument(0)), s.call.Secrets)
			l := s.pool.limits
			if s.logs >= l.LogEntries || s.logBytes+len(msg) > l.LogBytes {
				return goja.Undefined() // 超出上限的丢弃
			}
			s.logs++
			s.logBytes += len(msg)
			label := "plugin driver log"
			if s.pool.name == "route" {
				label = "plugin log"
			}
			slog.Log(s.ctx, level, label, "plugin_id", s.rt.id, "digest", s.rt.digest, "capability", s.call.Capability, "operation", s.call.Operation, "message", msg)
			return goja.Undefined()
		})
	}
	return nil
}
