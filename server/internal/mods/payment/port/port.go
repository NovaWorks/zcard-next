// Package port 为 payment 模块对外契约（零依赖包）。
//
// 渠道能力接口拆分（，采纳友商形态，替代 1.x 大 PaymentDriver）：
// 按 (provider, channel) 注册表路由；新渠道 = 新增 adapter 文件 + 注册，不改核心代码。
package port

import (
	"context"
	"encoding/json"
	"time"

	"github.com/NovaWorks/zcard-next/server/internal/platform/money"
)

// CreatePaymentRequest 创建支付请求。
type CreatePaymentRequest struct {
	OrderNo         string
	GatewayOrderRef string // Stable reference persisted before the gateway request.
	Deadline        time.Time
	Channel         string      // 渠道码
	Amount          money.Cents // 应收（基础货币分；记账与核对权威值）
	Subject         string
	ClientIP        string // Transport peer after trusted proxy resolution.
	MPayDevice      string // MPAY includes the original device in its creation fingerprint.
	ReturnURL       string
	NotifyBaseURL   string
	IdempotencyKey  string          // 写接口幂等（）
	Config          json.RawMessage // 解密后的渠道凭据 JSON（每渠道独立，adapter 无状态）
	// ── 币种快照（：服务端按 currency 表换算后的渠道金额）──
	// ChargedUnits==0 即同币直收（CNY）——适配器用 Amount（向后兼容 alipay/wechat/epay）；
	// 非 0 时适配器以 ChargedUnits/ChargedCurrency 构造协议金额，回调亦以此口径核对。
	ChargedUnits    int64
	ChargedCurrency string // ISO 码（USD/EUR…；空=CNY）
	// ── 方式级参数（收银台顾客选择的支付方式；空 = 渠道默认/旧单方式语义）──
	// MethodCode 方式标识（alipay/wxpay/usdt-trc20…，透传网关时按 params 展开）；
	// MethodParams 网关参数：易支付 {"type":"wxpay"}、USDT {"network":"tron","token":"USDT"}。
	MethodCode   string
	MethodParams map[string]string
}

// RedirectInfo 支付发起结果（收银台/二维码/参数包）。
type RedirectInfo struct {
	ChannelOrderNo string
	Deadline       time.Time
	Type           string // redirect / qrcode / params
	Payload        json.RawMessage
	CryptoPayment  *CryptoPayment
}

// CryptoPayment is the transfer amount returned by the gateway for a specific network.
type CryptoPayment struct {
	Amount  string `json:"amount"`
	Asset   string `json:"asset"`
	Network string `json:"network"`
}

// RechargePaymentInfo 充值支付单发起结果（wallet 模块消费）。
type RechargePaymentInfo struct {
	ExpiresAt        time.Time
	ChargedCurrency  string
	ChargedUnits     int64
	ChargedPrecision int32
	BaseCents        int64
	FeeCents         int64
	TotalCents       int64
	PaymentID        uint64
	Type             string // redirect / qrcode / params
	Payload          string
	CryptoPayment    *CryptoPayment
}

// RechargePayer 充值支付单创建端口（wallet 模块消费，通道 A）：
// 充值单落 pending 后创建支付单（关联 recharge_order_id）+ 渠道发起，
// 余额入账只发生在回调成功后（铁律 16）。
type RechargePayer interface {
	CreateRechargePayment(ctx context.Context, rechargeOrderID uint64, channel, method string, amount money.Cents) (*RechargePaymentInfo, error)
}

// SupplierRecharger 供货账户余额入账端口（payment 回调消费；wire 绑定 supplier repo）：
// target=supply 的充值单支付成功后，将本金入账到对接账户供货余额（幂等键由调用方保证）。
type SupplierRecharger interface {
	Recharge(ctx context.Context, accountID uint64, amount int64, reference, remark string) error
}

// SupplierRechargeHoldRecorder records principal in the original currency
// without affecting either spendable balance.
type SupplierRechargeHoldRecorder interface {
	RecordRechargeHold(ctx context.Context, accountID uint64, amount int64, currency, reference string) error
}

const RechargeCurrencyHoldReason = "充值实收币种待核对，请按原支付记录处理，未入可用余额"

// CallbackFact 回调事实（VerifyCallback/ParseWebhook 的统一产出，四重校验的输入）。
type CallbackFact struct {
	Method          string
	GatewayOrderRef string
	Provider        string
	ChannelOrderNo  string // 网关单号（独立字段隔离下游回传格式）
	OrderNo         string // 业务单号
	Amount          money.Cents
	Currency        string
	Success         bool
	Raw             json.RawMessage // 回调原文（审计）
}

// Provider 渠道基础能力（所有渠道必须实现）。
type Provider interface {
	Type() string
	ValidateConfig(cfg json.RawMessage) error
	CreatePayment(ctx context.Context, req CreatePaymentRequest) (*RedirectInfo, error)
}

// Webhooker JSON webhook 解析（stripe/paypal 类；签名验证需渠道凭据——cfg 随调用传入）。
type Webhooker interface {
	ParseWebhook(headers map[string]string, body []byte, cfg json.RawMessage) (*CallbackFact, error)
}

// CallbackVerifier 表单同步回调验签（epay/alipay 类）。
type CallbackVerifier interface {
	VerifyCallback(form map[string]string, cfg json.RawMessage) (*CallbackFact, error)
}

// Capturer 主动查单补单（1.x「手动补单」的规范化）。
type Capturer interface {
	QueryPayment(ctx context.Context, gatewayOrderNo string, cfg json.RawMessage) (*CallbackFact, error)
}

// OrderCapturer 在未收到回调、尚无网关交易号时按商户订单号查单。
type OrderCapturer interface {
	QueryPaymentByOrderNo(ctx context.Context, orderNo string, cfg json.RawMessage) (*CallbackFact, error)
}

// Acker 回调成功应答体（渠道感知，可选能力位）：
// 未实现则回调管线默认 JSON {"status":"ok"}；epusdt 类网关要求纯文本 "ok"。
type Acker interface {
	SuccessAck() string
}

// ConfigField 渠道配置字段 schema（：admin 配置面动态表单渲染）。
type ConfigField struct {
	Key         string
	Label       string
	Type        string // text | password | textarea | select | number | switch
	Required    bool
	Placeholder string
	Help        string
	Sensitive   bool // 敏感字段：编辑时留空=保持原值，不回显
	Dynamic     bool // 选项动态加载（OptionProvider；加载失败回落 Options）
	Multiple    bool // 多选（保存为数组；epusdt token/network——占位订单模式）
	Options     []ConfigOption
	Default     string
}

// FieldOptionsResult 动态选项结果。
type FieldOptionsResult struct {
	Options  []ConfigOption
	Fallback bool // 上游不可达回落静态矩阵（前端提示「无法连接网关」）
}

// ConfigOption 下拉选项。
type ConfigOption struct {
	Label string
	Value string
}

// FieldProvider 配置字段 schema 声明（可选能力位；未实现则默认单 JSON 文本框——
// 向后兼容，保证自定义驱动可用）。
type FieldProvider interface {
	ConfigFields() []ConfigField
}

// DriverMeta 驱动元数据（admin 配置面展示）。
type DriverMeta struct {
	Name        string
	Icon        string // 品牌图标标识（前端图标库映射）
	Description string
}

// MetaProvider 驱动元数据声明（可选能力位；未实现则回落 Type() 名）。
type MetaProvider interface {
	Meta() DriverMeta
}

// OptionProvider 字段选项动态加载（ 修复）：epusdt network/token 的
// 可选值以网关 GET /payments/gmpay/v1/config 的 supported_assets 为准（官方文档
// 明示——每个商户实例启用的链/代币不同）；实现方负责上游不可达回落静态矩阵。
type OptionProvider interface {
	FieldOptions(ctx context.Context, field string, partial json.RawMessage) (FieldOptionsResult, error)
}

// Refunder 原路退款（2.0 新增能力位，退款编排三通道之一）。
type Refunder interface {
	Refund(ctx context.Context, gatewayOrderNo string, amount money.Cents, reason string, cfg json.RawMessage) error
}

// OrderRefunder 订单退款入口（ procurement 失败策略消费，通道 A）：
// 按订单创建退款单（channel=upstream：货源采购失败自动退款），
// 由 payment 模块驱动订单 refund 流转。
type OrderRefunder interface {
	RefundOrder(ctx context.Context, orderID uint64, amount money.Cents, reason string) error
}

// RejectedCardRefunder settles a specific, proven unaccepted card purchase.
// Implementations independently validate the procurement and paid-wallet proof.
type RejectedCardRefunder interface {
	RefundRejectedCard(ctx context.Context, procurementID uint64) error
}

// SlowPaymentGracePeriod caps confirmation waiting after the original order deadline.
const SlowPaymentGracePeriod = 15 * time.Minute

// SlowPaymentChecker reports unconfirmed slow payments still within that grace period.
// A local pending attempt alone is not evidence of an on-chain transfer.
type SlowPaymentChecker interface {
	HasPendingSlowPayment(ctx context.Context, orderID uint64) (bool, error)
}

// Registry 渠道注册表（按 (provider, channel) 路由；支付渠道配置存 payment_channels）。
type Registry interface {
	Register(p Provider)
	Provider(provider string) (Provider, error)
}
