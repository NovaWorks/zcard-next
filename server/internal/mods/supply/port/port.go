// Package port 为 supply 模块对外契约（零依赖包）。
package port

import "context"

// PurchaseRequest 采购提交请求（ procurement 消费；DownstreamOrderNo 幂等键）。
type PurchaseRequest struct {
	CardProductID, CardSKUID uint64
	CardID                   string
	CardQuoteID              string
	CardMaxAmountCents       int64
	CardCurrency             string
	CardConfigurationHash    string
	MaxCostCents             int64
	ManualFormData           map[string]any // validated immutable order-item answers, keyed by supplier field key
	ConnectionID             uint64
	ProductCode              string // 上游商品标识（映射后的上游键）
	UpstreamSKU              string // 规格 SKU 上游标识（本地 product_skus.upstream_sku_id：acg=规格选择编码、dujiao=sku_id；空=无规格）
	Quantity                 int
	DownstreamOrderNo        string // 幂等键（防重复下单）
	TraceID                  string
	CallbackURL              string // 空 = 轮询/巡检兜底
}

// ACGReceipt retains the original text because a newline can belong to a single
// credential. Only the built-in ACG adapter supplies this in-memory receipt.
type ACGReceipt struct {
	Secret    string `json:"-"`
	Confirmed bool   // delivery_status=1, distinct from payment status
	RequestNo string
}

// PurchaseResult 采购提交结果。
type PurchaseResult struct {
	BundleQuantity  int32 // ZCard explicit count covered by a single delivered payload
	ACG             *ACGReceipt
	UpstreamOrderID string   // 查单依据
	Status          string   // delivered | pending
	Amount          int64    // 分
	Cards           []string // delivered 时上游卡密（内存明文，调用方必须立即加密）
}

// PurchaseOrderInfo 上游订单查询结果。
type PurchaseOrderInfo struct {
	BundleQuantity int32 // ZCard explicit count covered by a single delivered payload
	ACG            *ACGReceipt
	Status         string
	Amount         int64
	Cards          []string // delivered 时卡密（内存明文）
}

// UpstreamCallbackAuth 上游回调验签入参（HTTP 原语；port 零依赖故用 map 传头）。
type UpstreamCallbackAuth struct {
	Method   string
	Path     string // 实际接收路径（zcard 验签用）
	RawQuery string
	Headers  map[string]string
	Body     []byte
}

// UpstreamCallbackResult 回调载荷解析结果。
type UpstreamCallbackResult struct {
	DownstreamOrderNo string
	Status            string // delivered | canceled | ...
	Cards             []string
	Amount            int64 // 分（0 = 载荷未携带）
}

// UpstreamGateway 上游采购网关（procurement 模块消费，通道 A）。
// 实现位于 supply 模块（连接凭据解密 + 适配器装配 + 实时库存校验）。
type UpstreamGateway interface {
	// Submit 提交采购（幂等键随请求；永久错误归一化为哨兵错误语义，见实现）。
	Submit(ctx context.Context, req PurchaseRequest) (*PurchaseResult, error)
	// Query 查询上游订单（三通道结果汇聚共用）。
	Query(ctx context.Context, connectionID uint64, upstreamOrderID string) (*PurchaseOrderInfo, error)
	// CheckStock 实时库存校验（-1=上游明确不限；查询失败保留 error；
	// skuCode 为上游规格标识，可空——商品级口径）。
	CheckStock(ctx context.Context, connectionID uint64, productCode, skuCode string) (int32, error)
	// Refund 向上游传导退款（可选能力；不支持返回 ErrRefundNotSupported）。
	Refund(ctx context.Context, connectionID uint64, upstreamOrderID string) error
	// FailStrategyOf 渠道级失败策略（settings.failure_action：auto_refund 默认 |
	// manual 转人工；采购建单时读取， 对齐 1.x failure_action）。
	FailStrategyOf(ctx context.Context, connectionID uint64) string
	// VerifyUpstreamCallback 校验并解析上游回调（ E：按连接驱动验签——
	// zcard 四头双口径 / dujiao 三头固定 path；acg 无回调返回 ErrCallbackNotSupported）。
	// 幂等由采购状态机 CAS 兜底（ts+签名摘要 防重放语义见实现）。
	VerifyUpstreamCallback(ctx context.Context, connectionID uint64, auth *UpstreamCallbackAuth) (*UpstreamCallbackResult, error)
}

// 哨兵错误（适配器层归一化，procurement 状态机判据）。
var (
	ErrUpstreamFormInvalid = errorsNew("上游填写资料校验未通过，请人工核对商品规则及客户资料")
	// ErrUpstreamDeleted 上游商品已删除（永久错误 → rejected）。
	ErrUpstreamDeleted = errorsNew("supply: upstream product deleted")
	// ErrUpstreamUnavailable 上游商品下架（永久错误 → rejected）。
	ErrUpstreamUnavailable = errorsNew("supply: upstream product unavailable")
	// ErrUpstreamBalance 上游余额不足（永久错误 → rejected）。
	ErrUpstreamBalance  = errorsNew("supply: upstream balance insufficient")
	ErrUpstreamCurrency = errorsNew("supply: upstream settlement currency cannot be confirmed")
	// ErrUpstreamDuplicate 防重键冲突（acg-faka request_no 重复即报错：上游可能
	// 已受理首请求——禁止重试与自动退款，转人工核对）。
	ErrUpstreamDuplicate = errorsNew("supply: upstream duplicate submit")
	// ErrUpstreamUncertain 无法确认采购是否扣款/发货，禁止自动重试与退款。
	// ErrUpstreamRetryable proves no purchase was accepted; replay may use the original request key.
	ErrUpstreamRetryable = errorsNew("supply: purchase not accepted, retry allowed")
	ErrUpstreamUncertain = errorsNew("supply: upstream purchase outcome uncertain")
	// ErrUpstreamNoStock 上游无库存（快速拒绝）。
	ErrUpstreamNoStock = errorsNew("supply: upstream no stock")
	// ErrRefundNotSupported 上游不支持退款。
	ErrRefundNotSupported = errorsNew("supply: refund not supported by upstream")
	// ErrCallbackNotSupported 上游协议无回调（acg-faka；走轮询/巡检兜底）。
	ErrCallbackNotSupported = errorsNew("supply: callback not supported by upstream")
	// ErrCallbackVerifyFailed 回调验签失败（统一 401 防枚举口径）。
	ErrCallbackVerifyFailed = errorsNew("supply: callback verify failed")
	// ErrUpstreamDriverBlocked 渠道驱动插件已被停止执行（安全撤销、不兼容、包缺失、未安装）：
	// 查单无法继续，在途采购单转人工核对。
	ErrUpstreamDriverBlocked = errorsNew("supply: channel driver plugin blocked, manual review required")
)

func errorsNew(s string) error { return &sentinelError{s} }

type sentinelError struct{ s string }

func (e *sentinelError) Error() string { return e.s }
