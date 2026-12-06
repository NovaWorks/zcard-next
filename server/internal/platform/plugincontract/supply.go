package plugincontract

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strconv"
	"unicode/utf8"
)

// 驱动脚本的操作名。
const (
	OpPing           = "ping"
	OpListCategories = "listCategories"
	OpListProducts   = "listProducts"
	OpGetStock       = "getStock"
	OpCreateOrder    = "createOrder"
	OpGetOrder       = "getOrder"
	OpRefundOrder    = "refundOrder"
	OpVerifyCallback = "verifyCallback"
)

// 驱动通过 host.fail 返回的错误码。
const (
	CodeProductDeleted      = "PRODUCT_DELETED"
	CodeProductUnavailable  = "PRODUCT_UNAVAILABLE"
	CodeInsufficientBalance = "INSUFFICIENT_BALANCE"
	CodeNoStock             = "NO_STOCK"
	CodeDuplicateSubmit     = "DUPLICATE_SUBMIT"
	CodeRateLimited         = "RATE_LIMITED"
	CodeNotSupported        = "NOT_SUPPORTED"
	CodeCredentialsInvalid  = "CREDENTIALS_INVALID"
	CodePurchaseNotAccepted = "PURCHASE_NOT_ACCEPTED"
	CodePurchaseUncertain   = "PURCHASE_UNCERTAIN"
)

// 驱动输出的上限。标识长度上限按现有数据库列宽收紧。
const (
	MaxDriverOutputBytes = 4 << 20
	MaxDriverPageSize    = 200
	MaxDriverCategories  = 2000
	MaxDriverSKUs        = 200
	MaxDriverCards       = 1000
	MaxDriverCardBytes   = 8 << 10
	MaxDriverAmountCents = 1_000_000_000_000

	MaxDriverOrderIDLen = 80  // upstreamOrderId
	MaxDriverSKUIDLen   = 64  // SKU 的 id
	MaxDriverIDLen      = 128 // 商品 id、分类 id 及其余标识字段

	maxDriverNameLen        = 255
	maxDriverDescriptionLen = 64 << 10
	maxDriverCoverLen       = 2048
	maxDriverStock          = 1<<31 - 1
	driverNodeBudget        = 400000 // 驱动输出的 JSON 节点预算（默认的 16384 对商品列表太小）
)

// ValidDriverCode 报告 code 是否是约定的驱动错误码。
func ValidDriverCode(code string) bool {
	switch code {
	case CodeProductDeleted, CodeProductUnavailable, CodeInsufficientBalance, CodeNoStock, CodeDuplicateSubmit,
		CodeRateLimited, CodeNotSupported, CodeCredentialsInvalid, CodePurchaseNotAccepted, CodePurchaseUncertain:
		return true
	}
	return false
}

// DriverOperations 返回脚本里必须存在的全部操作：五个必选项加上清单声明的可选项对应的操作。
func DriverOperations(spec DriverSpec) []string {
	ops := []string{OpPing, OpListProducts, OpGetStock, OpCreateOrder, OpGetOrder}
	for _, p := range []struct{ optional, op string }{
		{OptionalCategories, OpListCategories},
		{OptionalRefund, OpRefundOrder},
		{OptionalCallback, OpVerifyCallback},
	} {
		if slices.Contains(spec.Optional, p.optional) {
			ops = append(ops, p.op)
		}
	}
	return ops
}

// SupplyConnection 是宿主传给驱动的渠道连接信息。
type SupplyConnection struct {
	BaseURL     string            `json:"baseUrl"`
	Credentials map[string]string `json:"credentials"`
}

type SupplyPing struct {
	SiteName        string `json:"siteName,omitempty"`
	ProtocolVersion string `json:"protocolVersion,omitempty"`
	BalanceCents    int64  `json:"balanceCents"` // -1 表示未知
	Currency        string `json:"currency,omitempty"`
}

type SupplyCategory struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	ParentID string `json:"parentId,omitempty"`
}

type SupplyCategories struct {
	Items []SupplyCategory `json:"items"`
}

type SupplySKU struct {
	ID         string            `json:"id"`
	Code       string            `json:"code,omitempty"`
	Name       string            `json:"name,omitempty"`
	PriceCents int64             `json:"priceCents"`
	Stock      int32             `json:"stock"` // -1 无限，-2 未知
	Active     bool              `json:"active"`
	SpecValues map[string]string `json:"specValues,omitempty"`
}

type SupplyProduct struct {
	ID          string      `json:"id"`
	Name        string      `json:"name"`
	CategoryID  string      `json:"categoryId,omitempty"`
	PriceCents  int64       `json:"priceCents"`
	Description string      `json:"description,omitempty"`
	Cover       string      `json:"cover,omitempty"`
	Active      bool        `json:"active"`
	Stock       int32       `json:"stock"`
	SKUs        []SupplySKU `json:"skus,omitempty"`
}

type SupplyListInput struct {
	Page            int  `json:"page"`
	PageSize        int  `json:"pageSize"`
	IncludeInactive bool `json:"includeInactive"`
}

type SupplyProducts struct {
	Total            int             `json:"total"`
	HasMore          bool            `json:"hasMore,omitempty"`
	IncludesInactive bool            `json:"includesInactive,omitempty"`
	Items            []SupplyProduct `json:"items"`
}

type SupplyStockInput struct {
	ProductID string `json:"productId"`
	SKUID     string `json:"skuId,omitempty"`
}

type SupplyStock struct {
	Stock int32 `json:"stock"`
}

type SupplyOrderInput struct {
	ProductID   string `json:"productId"`
	SKUID       string `json:"skuId,omitempty"`
	Quantity    int    `json:"quantity"`
	OrderNo     string `json:"orderNo"` // 幂等键
	TraceID     string `json:"traceId,omitempty"`
	CallbackURL string `json:"callbackUrl,omitempty"`
}

type SupplyOrder struct {
	UpstreamOrderID string   `json:"upstreamOrderId"`
	Status          string   `json:"status"`
	AmountCents     int64    `json:"amountCents"`
	Cards           []string `json:"cards,omitempty"`
}

type SupplyOrderQuery struct {
	UpstreamOrderID string `json:"upstreamOrderId"`
}

type SupplyCallbackInput struct {
	Method   string            `json:"method"`
	Path     string            `json:"path"`
	RawQuery string            `json:"rawQuery"`
	Headers  map[string]string `json:"headers"`
	Body     string            `json:"body"` // 原始请求体的文本
}

type SupplyCallback struct {
	OrderNo     string   `json:"orderNo"`
	Status      string   `json:"status"`
	AmountCents int64    `json:"amountCents,omitempty"`
	Cards       []string `json:"cards,omitempty"`
	ReplayKey   string   `json:"replayKey,omitempty"` // 给出时宿主做短窗去重
}

var (
	createOrderStatuses = []string{"delivered", "pending"}
	queryOrderStatuses  = []string{"pending", "delivered", "rejected", "failed", "refunded", "partially_refunded", "refunding", "canceled", "expired"}
)

// DecodeSupplyOutput 严格解码并校验一次操作的输出。out 必须是对应操作输出类型的指针：
// ping→*SupplyPing，listCategories→*SupplyCategories，listProducts→*SupplyProducts，getStock→*SupplyStock，
// createOrder/getOrder→*SupplyOrder，refundOrder→nil（只要求输出是对象或 null），verifyCallback→*SupplyCallback。
// 出错返回 *Error{Code: InvalidContract}，Detail 里带出错字段的路径。
func DecodeSupplyOutput(operation string, raw []byte, out any) error {
	switch operation {
	case OpPing, OpListCategories, OpListProducts, OpGetStock, OpCreateOrder, OpGetOrder, OpRefundOrder, OpVerifyCallback:
	default:
		return invalid("operation: unknown " + strconv.Quote(operation))
	}
	if len(raw) > MaxDriverOutputBytes {
		return invalid("output: exceeds size limit")
	}
	if !utf8.Valid(raw) {
		return invalid("output: not UTF-8")
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	budget := driverNodeBudget
	v, err := readValue(d, 0, &budget)
	if err != nil {
		return invalid("output: " + err.Error())
	}
	if _, err = d.Token(); err != io.EOF {
		return invalid("output: trailing JSON or malformed document")
	}

	c := &supplyChecker{}
	var target any
	switch operation {
	case OpPing:
		target = new(SupplyPing)
		c.ping(v)
	case OpListCategories:
		target = new(SupplyCategories)
		c.categories(v)
	case OpListProducts:
		target = new(SupplyProducts)
		c.products(v)
	case OpGetStock:
		target = new(SupplyStock)
		c.stock(v)
	case OpCreateOrder:
		target = new(SupplyOrder)
		c.order(v, createOrderStatuses)
	case OpGetOrder:
		target = new(SupplyOrder)
		c.order(v, queryOrderStatuses)
	case OpVerifyCallback:
		target = new(SupplyCallback)
		c.callback(v)
	case OpRefundOrder:
		if _, isObj := v.(map[string]any); v != nil && !isObj {
			c.fail("", "must be an object or null")
		}
	}
	if c.err != "" {
		return invalid(c.err)
	}
	if operation == OpRefundOrder {
		return nil
	}
	if fmt.Sprintf("%T", out) != fmt.Sprintf("%T", target) {
		return invalid(fmt.Sprintf("operation %s: output type must be %T", operation, target))
	}
	if err = json.Unmarshal(raw, out); err != nil {
		return invalid("output: " + err.Error())
	}
	return nil
}

// supplyChecker 逐字段校验已解析的通用值，只记录遇到的第一个错误。
type supplyChecker struct{ err string }

func (c *supplyChecker) fail(path, msg string) {
	if c.err == "" {
		if path == "" {
			path = "$"
		}
		c.err = path + ": " + msg
	}
}

func joinPath(path, key string) string {
	if path == "" {
		return key
	}
	return path + "." + key
}

// object 要求 v 是对象，键只能来自 required 与 optional，required 中的键必须出现。
func (c *supplyChecker) object(v any, path string, required, optional []string) map[string]any {
	if c.err != "" {
		return nil
	}
	m, ok := v.(map[string]any)
	if !ok {
		c.fail(path, "must be an object")
		return nil
	}
	for k := range m {
		if !slices.Contains(required, k) && !slices.Contains(optional, k) {
			c.fail(joinPath(path, k), "unknown field")
			return nil
		}
	}
	for _, k := range required {
		if _, ok := m[k]; !ok {
			c.fail(joinPath(path, k), "is required")
			return nil
		}
	}
	return m
}

// text 校验字符串字段的类型与字符数；字段缺失时跳过（必填由 object 保证）。
func (c *supplyChecker) text(m map[string]any, key, path string, minLen, maxLen int) {
	v, ok := m[key]
	if !ok || c.err != "" {
		return
	}
	p := joinPath(path, key)
	s, ok := v.(string)
	if !ok {
		c.fail(p, "must be a string")
		return
	}
	if n := utf8.RuneCountInString(s); n < minLen || n > maxLen {
		c.fail(p, fmt.Sprintf("length must be %d to %d characters", minLen, maxLen))
	}
}

// integer 校验整数字面量（含 . e E 的一律拒绝，不经过浮点）及范围。
func (c *supplyChecker) integer(m map[string]any, key, path string, lo, hi int64) {
	v, ok := m[key]
	if !ok || c.err != "" {
		return
	}
	p := joinPath(path, key)
	num, ok := v.(json.Number)
	if !ok {
		c.fail(p, "must be an integer")
		return
	}
	n, err := strconv.ParseInt(num.String(), 10, 64)
	if err != nil {
		c.fail(p, "must be an integer literal")
		return
	}
	if n < lo || n > hi {
		c.fail(p, fmt.Sprintf("must be between %d and %d", lo, hi))
	}
}

func (c *supplyChecker) amount(m map[string]any, key, path string) {
	c.integer(m, key, path, 0, MaxDriverAmountCents)
}

func (c *supplyChecker) boolean(m map[string]any, key, path string) {
	if v, ok := m[key]; ok && c.err == "" {
		if _, ok := v.(bool); !ok {
			c.fail(joinPath(path, key), "must be a boolean")
		}
	}
}

// array 校验数组字段与元素个数上限，返回元素。
func (c *supplyChecker) array(m map[string]any, key, path string, maxItems int) []any {
	v, ok := m[key]
	if !ok || c.err != "" {
		return nil
	}
	p := joinPath(path, key)
	a, ok := v.([]any)
	if !ok {
		c.fail(p, "must be an array")
		return nil
	}
	if len(a) > maxItems {
		c.fail(p, fmt.Sprintf("at most %d items", maxItems))
		return nil
	}
	return a
}

func (c *supplyChecker) stringMap(m map[string]any, key, path string) {
	v, ok := m[key]
	if !ok || c.err != "" {
		return
	}
	p := joinPath(path, key)
	o, ok := v.(map[string]any)
	if !ok {
		c.fail(p, "must be an object")
		return
	}
	for k, val := range o {
		if _, ok := val.(string); !ok {
			c.fail(p+"."+k, "must be a string")
			return
		}
	}
}

func (c *supplyChecker) status(m map[string]any, path string, allowed []string) {
	v, ok := m["status"]
	if !ok || c.err != "" {
		return
	}
	p := joinPath(path, "status")
	s, ok := v.(string)
	if !ok {
		c.fail(p, "must be a string")
		return
	}
	if !slices.Contains(allowed, s) {
		// 状态原文来自驱动，会进 last_error 和日志：只保留前 maxStatusDetailRunes 个字符。
		if r := []rune(s); len(r) > maxStatusDetailRunes {
			s = string(r[:maxStatusDetailRunes])
		}
		c.fail(p, "unknown status "+strconv.Quote(s))
	}
}

// maxStatusDetailRunes 是错误详情里驱动状态原文的字符上限。
const maxStatusDetailRunes = 64

func (c *supplyChecker) cards(m map[string]any, path string) {
	for i, it := range c.array(m, "cards", path, MaxDriverCards) {
		p := fmt.Sprintf("%s[%d]", joinPath(path, "cards"), i)
		s, ok := it.(string)
		switch {
		case c.err != "":
			return
		case !ok:
			c.fail(p, "must be a string")
		case len(s) < 1 || len(s) > MaxDriverCardBytes:
			c.fail(p, fmt.Sprintf("size must be 1 to %d bytes", MaxDriverCardBytes))
		}
	}
}

func (c *supplyChecker) ping(v any) {
	m := c.object(v, "", []string{"balanceCents"}, []string{"siteName", "protocolVersion", "currency"})
	if m == nil {
		return
	}
	c.integer(m, "balanceCents", "", -1, MaxDriverAmountCents)
	for _, k := range []string{"siteName", "protocolVersion", "currency"} {
		c.text(m, k, "", 0, maxDriverNameLen)
	}
}

func (c *supplyChecker) categories(v any) {
	m := c.object(v, "", []string{"items"}, nil)
	for i, it := range c.array(m, "items", "", MaxDriverCategories) {
		p := fmt.Sprintf("items[%d]", i)
		cm := c.object(it, p, []string{"id", "name"}, []string{"parentId"})
		if cm == nil {
			return
		}
		c.text(cm, "id", p, 1, MaxDriverIDLen)
		c.text(cm, "name", p, 1, maxDriverNameLen)
		c.text(cm, "parentId", p, 0, MaxDriverIDLen)
	}
}

func (c *supplyChecker) products(v any) {
	m := c.object(v, "", []string{"total", "items"}, []string{"hasMore", "includesInactive"})
	if m == nil {
		return
	}
	c.integer(m, "total", "", 0, maxDriverStock)
	c.boolean(m, "hasMore", "")
	c.boolean(m, "includesInactive", "")
	for i, it := range c.array(m, "items", "", MaxDriverPageSize) {
		p := fmt.Sprintf("items[%d]", i)
		pm := c.object(it, p, []string{"id", "name", "priceCents", "active", "stock"},
			[]string{"categoryId", "description", "cover", "skus"})
		if pm == nil {
			return
		}
		c.text(pm, "id", p, 1, MaxDriverIDLen)
		c.text(pm, "name", p, 1, maxDriverNameLen)
		c.text(pm, "categoryId", p, 0, MaxDriverIDLen)
		c.amount(pm, "priceCents", p)
		c.text(pm, "description", p, 0, maxDriverDescriptionLen)
		c.text(pm, "cover", p, 0, maxDriverCoverLen)
		c.boolean(pm, "active", p)
		c.integer(pm, "stock", p, -2, maxDriverStock)
		for j, sk := range c.array(pm, "skus", p, MaxDriverSKUs) {
			sp := fmt.Sprintf("%s.skus[%d]", p, j)
			sm := c.object(sk, sp, []string{"id", "priceCents", "stock", "active"}, []string{"code", "name", "specValues"})
			if sm == nil {
				return
			}
			c.text(sm, "id", sp, 1, MaxDriverSKUIDLen)
			c.text(sm, "code", sp, 0, maxDriverNameLen)
			c.text(sm, "name", sp, 1, maxDriverNameLen)
			c.amount(sm, "priceCents", sp)
			c.integer(sm, "stock", sp, -2, maxDriverStock)
			c.boolean(sm, "active", sp)
			c.stringMap(sm, "specValues", sp)
		}
	}
}

func (c *supplyChecker) stock(v any) {
	if m := c.object(v, "", []string{"stock"}, nil); m != nil {
		c.integer(m, "stock", "", -2, maxDriverStock)
	}
}

func (c *supplyChecker) order(v any, statuses []string) {
	m := c.object(v, "", []string{"upstreamOrderId", "status", "amountCents"}, []string{"cards"})
	if m == nil {
		return
	}
	c.text(m, "upstreamOrderId", "", 1, MaxDriverOrderIDLen)
	c.status(m, "", statuses)
	c.amount(m, "amountCents", "")
	c.cards(m, "")
}

func (c *supplyChecker) callback(v any) {
	m := c.object(v, "", []string{"orderNo", "status"}, []string{"amountCents", "cards", "replayKey"})
	if m == nil {
		return
	}
	c.text(m, "orderNo", "", 1, MaxDriverIDLen)
	c.status(m, "", queryOrderStatuses)
	c.amount(m, "amountCents", "")
	c.cards(m, "")
	c.text(m, "replayKey", "", 0, MaxDriverIDLen)
}
