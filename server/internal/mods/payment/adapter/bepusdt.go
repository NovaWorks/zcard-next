package adapter

// Native BEpusdt protocol, verified against v1.24.2 (4d88040fd4096e77e8fb9ad2650e775753a977b6).
// This is independent of the GMPay adapter registered as epusdt.
import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/NovaWorks/zcard-next/server/internal/mods/payment/port"
	"github.com/NovaWorks/zcard-next/server/internal/platform/money"
	"github.com/shopspring/decimal"
)

type BepusdtConfig struct {
	APIURL          string   `json:"api_url"`
	APIToken        string   `json:"api_token"`
	TradeType       string   `json:"trade_type"`
	Timeout         int64    `json:"timeout"`
	CheckoutMode    string   `json:"checkout_mode"`
	Currencies      []string `json:"currencies"`
	SwapHelpEnabled bool     `json:"swap_help_enabled"`
	SwapHelpURL     string   `json:"swap_help_url"`
	SwapHelpText    string   `json:"swap_help_text"`
}

// Official v1.24.2 trade types. Availability still depends on gateway wallets and rates.
type bepusdtTrade struct{ code, asset, network string }

var bepusdtTrades = []bepusdtTrade{
	{"usdt.trc20", "USDT", "TRC20"},
	{"usdc.trc20", "USDC", "TRC20"},
	{"tron.trx", "TRX", "Tron"},
	{"usdt.erc20", "USDT", "ERC20"},
	{"usdc.erc20", "USDC", "ERC20"},
	{"ethereum.eth", "ETH", "Ethereum"},
	{"usdt.polygon", "USDT", "Polygon"},
	{"usdc.polygon", "USDC", "Polygon"},
	{"usdt.bep20", "USDT", "BEP20"},
	{"usdc.bep20", "USDC", "BEP20"},
	{"bsc.bnb", "BNB", "BSC"},
	{"usdt.aptos", "USDT", "Aptos"},
	{"usdc.aptos", "USDC", "Aptos"},
	{"usdt.solana", "USDT", "Solana"},
	{"usdc.solana", "USDC", "Solana"},
	{"usdt.xlayer", "USDT", "X-Layer"},
	{"usdc.xlayer", "USDC", "X-Layer"},
	{"usdt.arbitrum", "USDT", "Arbitrum-One"},
	{"usdc.arbitrum", "USDC", "Arbitrum-One"},
	{"usdc.base", "USDC", "Base"},
	{"usdt.plasma", "USDT", "Plasma"},
	{"usdt.ton", "USDT", "Ton"},
	{"ton.gram", "TON", "Ton"},
}

// Only gateway settings must stay frozen while a payment is pending.
func (c BepusdtConfig) Equal(other BepusdtConfig) bool {
	return c.APIURL == other.APIURL && c.APIToken == other.APIToken && c.TradeType == other.TradeType && c.Timeout == other.Timeout && c.CheckoutMode == other.CheckoutMode && slices.Equal(c.Currencies, other.Currencies)
}

// Use the gateway's fixed trade catalogue. Native assets like tron.trx do
// not follow the asset.network ordering of stablecoins.
func (c BepusdtConfig) FixedAsset() (string, string) {
	if c.CheckoutMode == "fixed" {
		for _, trade := range bepusdtTrades {
			if trade.code == c.TradeType {
				return trade.asset, trade.network
			}
		}
	}
	return "", ""
}

func ParseBepusdtConfig(raw json.RawMessage) (BepusdtConfig, error) {
	var c BepusdtConfig
	if err := json.Unmarshal(raw, &c); err != nil {
		return c, fmt.Errorf("BEpusdt 配置格式错误")
	}
	c.APIURL = strings.TrimRight(strings.TrimSpace(c.APIURL), "/")
	if c.TradeType == "" {
		c.TradeType = "usdt.trc20"
	}
	if c.Timeout == 0 {
		c.Timeout = 1200
	}
	u, err := url.Parse(c.APIURL)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return c, fmt.Errorf("BEpusdt 网关地址必须是完整 HTTP(S) 地址")
	}
	if strings.TrimSpace(c.APIToken) == "" {
		return c, fmt.Errorf("BEpusdt API Token 必填")
	}
	if c.CheckoutMode == "" {
		c.CheckoutMode = "fixed"
	}
	if c.CheckoutMode != "fixed" && c.CheckoutMode != "cashier" {
		return c, fmt.Errorf("BEpusdt 收款模式无效")
	}
	c.SwapHelpURL = strings.TrimSpace(c.SwapHelpURL)
	c.SwapHelpText = strings.TrimSpace(c.SwapHelpText)
	if utf8.RuneCountInString(c.SwapHelpText) > 300 {
		return c, fmt.Errorf("换币说明最多 300 字")
	}
	if c.SwapHelpURL != "" || (c.SwapHelpEnabled && c.CheckoutMode == "fixed") {
		link, err := url.Parse(c.SwapHelpURL)
		if err != nil || link.Scheme != "https" || link.Hostname() == "" || link.User != nil ||
			len(c.SwapHelpURL) > 2048 || strings.ContainsAny(c.SwapHelpURL, "\\ \r\n\t") {
			return c, fmt.Errorf("请填写有效的 HTTPS 换币帮助链接，不能包含登录信息")
		}
	}
	if !slices.ContainsFunc(bepusdtTrades, func(o bepusdtTrade) bool { return o.code == c.TradeType }) {
		return c, fmt.Errorf("BEpusdt 不支持该币种与网络组合")
	}
	for i, currency := range c.Currencies {
		currency = strings.ToUpper(strings.TrimSpace(currency))
		switch currency {
		case "USDT", "USDC", "TRX", "ETH", "BNB", "GRAM":
		default:
			return c, fmt.Errorf("BEpusdt 收银台币种无效")
		}
		c.Currencies[i] = currency
	}
	slices.Sort(c.Currencies)
	c.Currencies = slices.Compact(c.Currencies)
	if c.Timeout < 180 || c.Timeout > 3600 {
		return c, fmt.Errorf("BEpusdt 支付期限应为 180–3600 秒")
	}
	var extra map[string]json.RawMessage
	_ = json.Unmarshal(raw, &extra)
	for _, key := range []string{"fiat", "currency", "target_currency"} {
		if v, ok := extra[key]; ok {
			var s string
			if json.Unmarshal(v, &s) != nil || (s != "" && s != "CNY") {
				return c, fmt.Errorf("BEpusdt 当前仅支持 CNY 计价")
			}
		}
	}
	return c, nil
}

type Bepusdt struct{ client *http.Client }

func NewBepusdt() *Bepusdt {
	return &Bepusdt{client: &http.Client{Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}
func (*Bepusdt) Type() string       { return "bepusdt" }
func (*Bepusdt) SuccessAck() string { return "success" }
func (*Bepusdt) ValidateConfig(raw json.RawMessage) error {
	_, err := ParseBepusdtConfig(raw)
	return err
}
func (*Bepusdt) Meta() port.DriverMeta {
	return port.DriverMeta{Name: "BEpusdt", Icon: "usdt", Description: "BEpusdt 原生接口 · CNY 计价，支持固定链与多链多币种收银台"}
}
func (*Bepusdt) ConfigFields() []port.ConfigField {
	trades := make([]port.ConfigOption, 0, len(bepusdtTrades))
	for _, t := range bepusdtTrades {
		trades = append(trades, port.ConfigOption{Value: t.code, Label: t.asset + " · " + t.network})
	}
	return []port.ConfigField{
		{Key: "api_url", Label: "网关地址", Type: "text", Required: true, Placeholder: "https://pay.example.com", Help: "BEpusdt 服务根地址，不含 /api/v1/order/create-transaction"},
		{Key: "api_token", Label: "API Token", Type: "password", Required: true, Sensitive: true, Help: "BEpusdt 后台 API 认证令牌"},
		{Key: "checkout_mode", Label: "收款模式", Type: "select", Required: true, Default: "fixed", Options: []port.ConfigOption{{Label: "固定币种与网络（兼容原配置）", Value: "fixed"}, {Label: "多链收银台（用户选择币种与网络）", Value: "cashier"}}, Help: "多链模式在 BEpusdt 收银台选择实际可用的币种与网络；存在未完成或待核对支付时不能切换配置。"},
		{Key: "trade_type", Label: "收款网络", Type: "select", Required: true, Default: "usdt.trc20", Options: trades, Help: "固定模式使用；网关需已配置该币种、网络的钱包和汇率。"},
		{Key: "currencies", Label: "收银台币种", Type: "select", Multiple: true, Options: []port.ConfigOption{{Label: "USDT", Value: "USDT"}, {Label: "USDC", Value: "USDC"}, {Label: "TRX", Value: "TRX"}, {Label: "ETH", Value: "ETH"}, {Label: "BNB", Value: "BNB"}, {Label: "TON（GRAM）", Value: "GRAM"}}, Help: "多链模式使用；不选表示允许网关全部可用币种，网络由 BEpusdt 已启用的钱包和汇率决定。"},
		{Key: "timeout", Label: "支付期限（秒）", Type: "number", Default: "1200", Help: "180–3600 秒；同时受商品订单剩余期限限制。重试不会延长期限"},
		{Key: "swap_help_enabled", Label: "换币帮助", Type: "switch", Help: "默认关闭。仅在固定网络的商品订单首次支付前展示，切换网络后请重新确认。"},
		{Key: "swap_help_url", Label: "换币帮助链接", Type: "text", Placeholder: "https://", Help: "填写与当前币种和网络匹配的 HTTPS 地址。商城不会附加订单信息。"},
		{Key: "swap_help_text", Label: "换币说明", Type: "textarea", Placeholder: "可选，说明适用网络、费用及注意事项（最多 300 字）"},
	}
}

// Sign the JSON-decoded values exactly as upstream SignVerify does: numeric
// fields become float64 before fmt.Sprint, including exponent formatting. Only
// this protocol representation uses floats; settlement always uses exact cents.
func bepusdtSign(body []byte, token string) (string, error) {
	var fields map[string]any
	if err := json.Unmarshal(body, &fields); err != nil {
		return "", err
	}
	keys := make([]string, 0, len(fields))
	for k := range fields {
		if k != "signature" {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	pairs := make([]string, 0, len(keys))
	for _, k := range keys {
		v := fields[k]
		if v == nil || v == "" {
			continue
		}
		switch v.(type) {
		case string, float64, bool:
		default:
			return "", fmt.Errorf("unsupported signature value")
		}
		pairs = append(pairs, k+"="+fmt.Sprint(v))
	}
	return md5Hex(strings.Join(pairs, "&") + token), nil
}

func bepusdtAmount(raw json.RawMessage) (money.Cents, error) {
	var n json.Number
	if err := json.Unmarshal(raw, &n); err != nil {
		return 0, fmt.Errorf("invalid amount")
	}
	f, err := n.Float64()
	if err != nil || f <= 0 || f > float64(1<<53)/100 || len(n.String()) > 64 {
		return 0, fmt.Errorf("invalid amount range")
	}
	d, err := decimal.NewFromString(n.String())
	if err != nil || !d.IsPositive() {
		return 0, fmt.Errorf("invalid amount")
	}
	cents := d.Shift(2)
	if !cents.Equal(cents.Truncate(0)) || cents.GreaterThan(decimal.NewFromInt(1<<53)) {
		return 0, fmt.Errorf("invalid amount precision or range")
	}
	return money.Cents(cents.IntPart()), nil
}

func (b *Bepusdt) CreatePayment(ctx context.Context, req port.CreatePaymentRequest) (*port.RedirectInfo, error) {
	c, err := ParseBepusdtConfig(req.Config)
	if err != nil {
		return nil, err
	}
	timeout := int64(math.Ceil(time.Until(req.Deadline).Seconds()))
	if timeout < 180 || timeout > 3600 {
		return nil, fmt.Errorf("payment.ORDER_EXPIRED: 剩余支付时间不足 180 秒，请重新下单")
	}
	if req.GatewayOrderRef == "" || req.Amount <= 0 || (req.ChargedCurrency != "" && req.ChargedCurrency != "CNY") {
		return nil, fmt.Errorf("invalid BEpusdt payment")
	}
	amount := json.Number(centsToYuan(int64(req.Amount)))
	// The upstream binder uses float64. Refuse values it cannot preserve.
	f, _ := amount.Float64()
	if !decimal.NewFromFloat(f).Equal(decimal.NewFromInt(int64(req.Amount)).Shift(-2)) {
		return nil, fmt.Errorf("BEpusdt amount exceeds exact protocol range")
	}
	fields := map[string]any{"order_id": req.GatewayOrderRef, "amount": amount, "fiat": "CNY", "timeout": timeout, "notify_url": req.NotifyBaseURL, "redirect_url": req.ReturnURL, "name": req.Subject}
	endpoint := "/api/v1/order/create-transaction"
	if c.CheckoutMode == "cashier" {
		endpoint = "/api/v1/order/create-order"
		fields["currencies"] = strings.Join(c.Currencies, ",")
	} else {
		fields["trade_type"] = c.TradeType
	}
	body, _ := json.Marshal(fields)
	sig, err := bepusdtSign(body, c.APIToken)
	if err != nil {
		return nil, err
	}
	fields["signature"] = sig
	body, _ = json.Marshal(fields)
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.APIURL+endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	resp, err := b.client.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("BEpusdt 网关请求失败，请稍后重试")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("BEpusdt 网关 HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	var result struct {
		StatusCode int `json:"status_code"`
		Data       struct {
			OrderID    string          `json:"order_id"`
			TradeID    string          `json:"trade_id"`
			Fiat       string          `json:"fiat"`
			TradeType  string          `json:"trade_type"`
			Amount     json.RawMessage `json:"amount"`
			Status     int             `json:"status"`
			PaymentURL string          `json:"payment_url"`
			Expiration int64           `json:"expiration_time"`
		} `json:"data"`
	}
	if json.Unmarshal(raw, &result) != nil {
		slog.WarnContext(ctx, "payment.bepusdt.invalid_response", "mode", c.CheckoutMode, "http_status", resp.StatusCode)
		return nil, fmt.Errorf("BEpusdt 网关响应格式异常，请联系管理员检查网关版本与接口地址")
	}
	if result.StatusCode != 200 {
		// Never log payloads, signatures or arbitrary upstream error bodies.
		slog.WarnContext(ctx, "payment.bepusdt.order_rejected", "mode", c.CheckoutMode, "trade_type", c.TradeType, "gateway_status", result.StatusCode)
		return nil, fmt.Errorf("BEpusdt 网关拒绝下单（错误码 %d），请联系管理员检查钱包、限额与回调配置", result.StatusCode)
	}
	d := result.Data
	got, err := bepusdtAmount(d.Amount)
	if err != nil || got != req.Amount || d.OrderID != req.GatewayOrderRef || d.Fiat != "CNY" || (c.CheckoutMode == "fixed" && d.TradeType != c.TradeType) || d.TradeID == "" || len(d.TradeID) > 80 {
		return nil, fmt.Errorf("BEpusdt 返回订单信息不一致")
	}
	if d.Status != 1 && d.Status != 2 && d.Status != 5 {
		return nil, fmt.Errorf("BEpusdt 订单不可支付")
	}
	u, err := url.Parse(d.PaymentURL)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil {
		return nil, fmt.Errorf("BEpusdt 收银台地址无效")
	}
	deadline := req.Deadline
	if d.Status == 1 {
		if d.Expiration <= 0 || d.Expiration > 3600 {
			return nil, fmt.Errorf("BEpusdt 订单已过期")
		}
		if upstream := time.Now().Add(time.Duration(d.Expiration) * time.Second); upstream.Before(deadline) {
			deadline = upstream
		}
	}
	return &port.RedirectInfo{Type: "redirect", Payload: json.RawMessage(d.PaymentURL), ChannelOrderNo: d.TradeID, Deadline: deadline}, nil
}

func (*Bepusdt) ParseWebhook(_ map[string]string, body []byte, cfg json.RawMessage) (*port.CallbackFact, error) {
	c, err := ParseBepusdtConfig(cfg)
	if err != nil {
		return nil, err
	}
	var n struct {
		Signature string          `json:"signature"`
		OrderID   string          `json:"order_id"`
		TradeID   string          `json:"trade_id"`
		Amount    json.RawMessage `json:"amount"`
		Status    int             `json:"status"`
	}
	if json.Unmarshal(body, &n) != nil || n.Signature == "" || n.OrderID == "" || n.TradeID == "" || len(n.OrderID) > 64 || len(n.TradeID) > 80 || n.Status < 1 || n.Status > 6 {
		return nil, fmt.Errorf("invalid BEpusdt callback")
	}
	sig, err := bepusdtSign(body, c.APIToken)
	if err != nil || !constantTimeEq(sig, n.Signature) {
		return nil, fmt.Errorf("invalid BEpusdt signature")
	}
	amount, err := bepusdtAmount(n.Amount)
	if err != nil {
		return nil, err
	}
	// amount is original CNY. actual_amount is crypto and MUST NOT credit CNY wallets.
	return &port.CallbackFact{Provider: "bepusdt", GatewayOrderRef: n.OrderID, ChannelOrderNo: n.TradeID, Amount: amount, Currency: "CNY", Success: n.Status == 2, Raw: body}, nil
}
