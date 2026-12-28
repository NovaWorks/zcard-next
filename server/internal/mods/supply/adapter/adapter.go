// Package adapter 货源协议适配器（）。
//
// 协议：zcard（自家 Supply v2，4 头 HMAC）/ dujiao_next（3 头 HMAC）/
// acg_faka（body 内 MD5 签名）/ mcy_shop（Api-Id/Api-Signature）。协议知识迁移自 1.x app/Supply/Drivers/CLAUDE.md
// 与 dujiao-next internal/upstream（signer 签名串、IncludesInactive 回声字段）。
//
// 纪律：
// - DTO 统一输出**分**（金额一律 int64，铁律 1）；
// - 出站 100% 经 platform/httpx（SSRF 防护），架构测试断言本包不得直接
// import net/http 构造客户端；
// - 凭据与签名串永不进日志（httpx.RedactURL + 本包日志纪律）。
package adapter

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	supplyport "github.com/NovaWorks/zcard-next/server/internal/mods/supply/port"
	"github.com/NovaWorks/zcard-next/server/internal/platform/cardpurchase"
	"github.com/NovaWorks/zcard-next/server/internal/platform/purchaseform"
	"time"
)

// 哨兵错误：适配器层把上游协议差异归一化为统一语义（ 同步/ 库存判据）。
var (
	errACGItemRead         = errors.New("ACG 单品读取失败，请检查该商品的上级货源")
	ErrPurchaseFormInvalid = errors.New("上游拒绝购买参数或填写资料，请核对后重试")
	// ErrCredentialsInvalid identifies a local credential failure, before any
	// upstream request, so catalog jobs can ask for reconfiguration accurately.
	ErrCredentialsInvalid = errors.New("货源凭据无法读取，请编辑货源并重新填写完整的账号密钥")
	// ErrProductDeleted 上游商品已删除（不存在）。同步时本地应下架。
	ErrProductDeleted = errors.New("adapter: upstream product deleted")
	// ErrProductUnavailable 上游商品已下架（存在但不可购）。同步时本地应隐藏。
	ErrProductUnavailable = errors.New("adapter: upstream product unavailable")
	// ErrInsufficientBalance 上游余额不足（采购提交时判为永久错误 → rejected）。
	ErrInsufficientBalance = errors.New("adapter: upstream balance insufficient")
	// ErrNoStock 上游明确无库存（fail-open 语义下快速拒绝）。
	ErrNoStock = errors.New("adapter: upstream no stock")
	// ErrDuplicateSubmit 防重键冲突（acg-faka request_no 重复即报错——上游可能
	// 已受理首请求，禁止重试/自动退款，必须人工核对）。
	ErrDuplicateSubmit = errors.New("adapter: duplicate submit (request_no already exists)")
	// ErrPurchaseUncertain means the purchase may have charged the account, but
	// its receipt cannot be recovered safely. Never retry or auto-refund it.
	ErrPurchaseRetryable = errors.New("上游明确未受理采购，可重试")
	ErrPurchaseUncertain = errors.New("adapter: upstream purchase outcome uncertain")
	// ErrRateLimited 上游限流或疑似 WAF 拦截（429 / 200 但非 JSON）——
	// 自适应节奏器的降速信号（ S2；AIMD 判据）。
	ErrRateLimited = errors.New("adapter: upstream rate limited")
	// ErrNotSupported 上游协议不支持该能力（如 acg-faka 无退款）。
	ErrNotSupported = errors.New("adapter: capability not supported by upstream")
)

// Credentials 解密后的上游凭据（内存明文态；落库前必须经 crypto.Box.Seal）。
type Credentials struct {
	APIKey    string `json:"api_key"`
	APISecret string `json:"api_secret"`
	AppID     string `json:"app_id"`
	AppKey    string `json:"app_key"`

	raw string // 解出时的原始 JSON（插件驱动按清单声明的键取值）；不参与序列化
}

// UnmarshalJSON 照常解出各字段，同时保留原始 JSON。
func (c *Credentials) UnmarshalJSON(b []byte) error {
	type plain Credentials
	var p plain
	if err := json.Unmarshal(b, &p); err != nil {
		return err
	}
	*c = Credentials(p)
	c.raw = string(b)
	return nil
}

// Raw 返回解出时的原始 JSON；不是经 JSON 解出的值返回空串。
func (c Credentials) Raw() string { return c.raw }

// PingResult 连通性探测结果。
type PingResult struct {
	Capabilities    []string
	SiteName        string // 上游站点名
	ProtocolVersion string // 上游协议版本
	Balance         int64  // 上游余额（分，-1=未知）
	Currency        string
}

// Category 上游分类。
type Category struct {
	ID       string
	Name     string
	ParentID string // 空 = 顶层
}

// SKU 上游 SKU。
type SKU struct {
	ID         string
	Code       string // 上游 SKU 标识（acg=规格选择编码；dujiao=sku_id；zcard=sku code）
	Name       string // 展示名（acg 组合名；缺省回退 Code）
	Price      int64  // 分
	Stock      int32  // -1 = 无限
	IsActive   bool
	SpecValues map[string]string // 结构化规格（acg race+sku / dujiao spec_values）
}

// Product 上游商品（统一输出分）。
type Product struct {
	CardRules      *cardpurchase.Rules
	FormFields     []purchaseform.Field
	ProductKind    string
	DeliveryKind   string
	SMSProduct     map[string]string
	SocialSchema   map[string]any
	ID             string
	PageID         string // 网页商品 ID，仅管理员导航；下单仍使用 ID 对接码
	Name           string
	CategoryID     string
	Price          int64 // 分
	FactoryPrice   int64 // 上游币种分：账号单件报价，-1=未询价；本地成本另做汇率换算
	Description    string
	DescriptionSet bool
	Cover          string
	IsActive       bool
	Stock          int32 // -1 = 明确无限，-2 = 未知
	StockCheckedAt time.Time
	StockError     string // 脱敏库存失败说明（仅供后台同步结果）
	SKUs           []SKU
	UpstreamExtra  map[string]any // 协议私有字段（同步时原样入 settings/审计）

	StockFromCatalog bool `json:"-"` // Maintenance-only aggregate, never a per-SKU or purchase observation.
}

// ProductList 商品列表（分页）。
type ProductList struct {
	PageSize int
	Total    int
	Items    []Product
	// SkippedIDs were present but could not be read; preserve their existing bindings and listing state.
	SkippedIDs []string
	HasMore    bool
	// Categories 非 nil 表示商品目录已携带分类，无须再次请求全量目录取分类名。
	Categories []Category
	// IncludesInactive 上游是否真的在本次响应里包含了下架商品（dujiao 回声字段）。
	// 采集删除对账要求全量且回声为 true；自动上下架则可根据完整的在售目录
	// 将未见商品标记为上游不可售，不推断删除，也不删除本地商品。
	IncludesInactive bool
}

// CreateOrderReq 采购提交请求（DownstreamOrderNo 即幂等键，随请求发送）。
type CreateOrderReq struct {
	CardID             string
	CardQuoteID        string
	CardMaxAmountCents int64
	CardCurrency       string
	ManualFormData     map[string]any
	ProductCode        string // 上游商品标识（acg-faka: shared_code；dujiao: sku_id；zcard: product_id）
	UpstreamSKU        string // 规格 SKU 标识（本地 product_skus.upstream_sku_id；acg=race|k=v 编码、dujiao=sku_id 覆盖 ProductCode；空=无规格）
	Quantity           int
	DownstreamOrderNo  string // 幂等键（防重复下单；acg-faka 作 request_no 防重）
	TraceID            string
	CallbackURL        string // 空 = 不用回调（轮询/巡检兜底）
}

// CreateOrderResult 采购提交结果。
type CreateOrderResult struct {
	BundleQuantity  int32 // ZCard explicit count covered by a single delivered payload
	ACG             *supplyport.ACGReceipt
	UpstreamOrderID string   // 上游订单号（查单依据；acg-faka 必须存 tradeNo）
	Status          string   // delivered | pending | ...
	Amount          int64    // 分
	Cards           []string // delivered 时上游卡密（内存态，调用方必须立即加密）
}

// OrderDetail 上游订单详情。
type OrderDetail struct {
	BundleQuantity  int32 // ZCard explicit count covered by a single delivered payload
	ACG             *supplyport.ACGReceipt
	UpstreamOrderID string
	Status          string   // delivered | pending | ...
	Amount          int64    // 分
	Cards           []string // delivered 时上游卡密（内存态）
}

// OrderLister 上游订单列表能力（ 对账数据源；可选——协议不开放列表的
// 适配器返回 ErrNotSupported，对账任务置 failed「上游不支持列表对账」）。
type OrderLister interface {
	ListOrders(ctx context.Context, start, end time.Time) ([]OrderDetail, error)
}

// IncrementalLister 增量商品列表能力（可选——协议支持 updated_after 过滤的
// 适配器实现；不支持增量的驱动不实现本接口，同步引擎自动回落全量分页）。
// 注意：增量快照不具删除对账权威性（未见 ≠ 已删除），引擎仅在全量模式对账。
type IncrementalLister interface {
	ListProductsAfter(ctx context.Context, page, pageSize int, updatedAfter time.Time) (*ProductList, error)
}

// ImportPreviewer 避免预览目录时逐品查询规格；正式导入必须重新解析所选商品，
// 保留其完整规格、拿货价及可售状态。未实现的协议继续使用 ListProducts。
type ImportPreviewer interface {
	PreviewProducts(ctx context.Context) (*ProductList, error)
	ResolveImportProducts(ctx context.Context, codes []string) (*ProductList, error)
}

// Adapter 货源适配器接口（port 契约， / 消费方）。
type Adapter interface {
	// Protocol 返回协议名（zcard | dujiao_next | acg_faka | mcy_shop）。
	Protocol() string

	// Ping 连通性探测。
	Ping(ctx context.Context) (*PingResult, error)

	// ListCategories 拉取分类（不支持时返回空切片，不报错）。
	ListCategories(ctx context.Context) ([]Category, error)

	// ListProducts 分页拉取商品。includeInactive=true 时上游应返回下架商品
	// （dujiao 的 includes_inactive 回声字段由本包转写为 ProductList 的
	// 语义：上游不支持该参数时，missing=已删除 的推断必须禁用，见 sync.go）。
	ListProducts(ctx context.Context, page, pageSize int, includeInactive bool) (*ProductList, error)

	// GetStock 实时查库存（-1 = 无限； fail-open 判据）。
	GetStock(ctx context.Context, productCode, skuCode string) (int32, error)

	// CreateOrder 提交采购（DownstreamOrderNo 幂等）。
	CreateOrder(ctx context.Context, req CreateOrderReq) (*CreateOrderResult, error)

	// GetOrder 查询上游订单（三通道结果获取共用）。
	GetOrder(ctx context.Context, upstreamOrderID string) (*OrderDetail, error)

	// RefundOrder 向上游传导退款（可选能力；acg-faka 返回 ErrNotSupported）。
	RefundOrder(ctx context.Context, upstreamOrderID string) error
}

// New 构造适配器。baseURL 经 httpx.ValidateURL 校验（SSRF），凭据为解密后的
// 明文 JSON（调用方从 supply_connections.credentials 解密后传入）。
func New(driver, baseURL string, creds Credentials, retryIntervals []int) (Adapter, error) {
	if baseURL == "" {
		return nil, errors.New("adapter: base_url 不能为空")
	}
	if IsPluginDriver(driver) {
		return newPluginAdapter(driver, baseURL, creds.Raw())
	}
	switch driver {
	case "zcard":
		return newZCard(baseURL, creds, retryIntervals)
	case "dujiao_next":
		return newDujiaoNext(baseURL, creds, retryIntervals)
	case "acg_faka":
		return newAcgFaka(baseURL, creds, retryIntervals)
	case "mcy_shop":
		return newMCY(baseURL, creds, retryIntervals)
	case "csn19":
		return newCSN19(baseURL, creds, retryIntervals)
	default:
		return nil, fmt.Errorf("adapter: 不支持的驱动 %q", driver)
	}
}
