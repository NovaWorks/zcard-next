package adapter

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/NovaWorks/zcard-next/server/internal/mods/payment/port"
	"github.com/NovaWorks/zcard-next/server/internal/platform/httpx"
	"github.com/NovaWorks/zcard-next/server/internal/platform/money"
)

// MPAY V1 (techhaha/mpay). The merchant notify URL's query is signed too.
type MPayAdapter struct{ client *http.Client }

func NewMPay() *MPayAdapter {
	c, err := httpx.NewClient(httpx.Options{Timeout: 8 * time.Second, MaxResponseBytes: 64 << 10, RequireHTTPS: true})
	if err != nil {
		panic(err)
	}
	// 307/308 would forward the form containing the application's KEY.
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &MPayAdapter{client: c}
}

func (*MPayAdapter) Type() string { return "mpay" }

func (*MPayAdapter) SuccessAck() string { return "success" }

func (*MPayAdapter) Meta() port.DriverMeta {
	return port.DriverMeta{Name: "MPAY 码支付", Icon: "mpay", Description: "MPAY V1 人民币收款，可将外币订单按汇率换算为人民币"}
}

func (*MPayAdapter) ConfigFields() []port.ConfigField {
	return []port.ConfigField{
		{Key: "mode", Label: "下单方式", Type: "select", Default: "submit", Options: []port.ConfigOption{{Label: "页面跳转", Value: "submit"}, {Label: "API 下单", Value: "mapi"}}, Help: "API 模式由服务器获取收银台链接，需正确配置可信代理和买家 IP。"},
		{Key: "fx", Label: "外币订单", Type: "select", Default: "cny", Options: []port.ConfigOption{{Label: "仅限人民币订单", Value: "cny"}, {Label: "按汇率换算成人民币", Value: "convert"}}, Help: "外币结算时须启用 CNY 并设置汇率。按含手续费总额换算，锁定下单汇率，按原币入账。"},
		{Key: "api_url", Label: "网关地址", Type: "text", Required: true, Placeholder: "https://pay.example.com", Help: "填写 MPAY 站点根地址。应用允许域名需包含商城通知和返回域名。"},
		{Key: "pid", Label: "应用 PID", Type: "text", Required: true},
		{Key: "key", Label: "应用 KEY", Type: "password", Required: true, Sensitive: true, Help: "首次发起支付后凭据锁定。如需更换应用，请新建渠道。"},
	}
}

const MPayMaxCents = 999999999

var (
	mpayPID       = regexp.MustCompile(`^[1-9][0-9]{0,31}$`)
	mpayCallback  = regexp.MustCompile(`^/payments/callback/[A-Za-z0-9_-]{1,30}$`)
	mpayChannelID = regexp.MustCompile(`^channel_id=[1-9][0-9]{0,19}$`)
	mpayRef       = regexp.MustCompile(`^ZP[0-9a-f]{30}$`)
	mpayTrade     = regexp.MustCompile(`^P[0-9]{19}$`)
	mpayAmount    = regexp.MustCompile(`^(0|[1-9][0-9]{0,6})\.[0-9]{2}$`)
	mpayDigest    = regexp.MustCompile(`^[0-9a-f]{32}$`)
	mpayDomain    = regexp.MustCompile(`^([a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?\.)+[a-zA-Z][a-zA-Z0-9-]{0,62}$`)
)

type MPayConfig struct{ Origin, PID, Key, Mode, FX string }

// Reserved local choice for submit.php without a type.
const MPayCashier = "mpay_cashier"

var mpayType = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)

func MPayMethod(method string) bool {
	return method != MPayCashier && mpayType.MatchString(method)
}

func mpayURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	invalid := errors.New("mpay: 请填写公网 HTTPS 地址")
	if err != nil || u.Scheme != "https" || u.User != nil || u.Hostname() == "" || strings.Contains(raw, "#") || strings.HasSuffix(u.Host, ":") || len(raw) > 2048 {
		return nil, invalid
	}
	if port := u.Port(); port != "" {
		if n, e := strconv.ParseUint(port, 10, 16); e != nil || n == 0 {
			return nil, invalid
		}
	}
	host := strings.ToLower(u.Hostname())
	if ip := net.ParseIP(host); ip != nil {
		if httpx.IsPrivateIP(ip) {
			return nil, invalid
		}
	} else if !mpayDomain.MatchString(host) || strings.HasSuffix(host, ".localhost") || strings.HasSuffix(host, ".local") {
		return nil, invalid
	}
	return u, nil
}

func ParseMPayConfig(raw json.RawMessage) (MPayConfig, error) {
	var m map[string]string
	if json.Unmarshal(raw, &m) != nil || !mpayPID.MatchString(m["pid"]) {
		return MPayConfig{}, errors.New("mpay: 请填写网关、1 至 32 位正整数 PID 和应用 KEY")
	}
	for field := range m {
		switch field {
		case "api_url", "pid", "key", "mode", "fx":
		default:
			return MPayConfig{}, errors.New("mpay: 不支持的配置字段")
		}
	}
	if m["mode"] == "" {
		m["mode"] = "submit"
	}
	if m["fx"] == "" {
		m["fx"] = "cny"
	}
	if (m["mode"] != "submit" && m["mode"] != "mapi") || (m["fx"] != "cny" && m["fx"] != "convert") {
		return MPayConfig{}, errors.New("mpay: 下单方式或币种配置错误")
	}
	k := m["key"]
	if k == "" || k == "****" || len(k) > 512 || strings.TrimSpace(k) != k || strings.ContainsAny(k, "\r\n\x00") {
		return MPayConfig{}, errors.New("mpay: 应用 KEY 无效")
	}
	u, e := mpayURL(m["api_url"])
	if e != nil || u.RawQuery != "" || u.ForceQuery || u.RawPath != "" || (u.Path != "" && u.Path != "/" && u.Path != "/submit.php") {
		return MPayConfig{}, errors.New("mpay: 请输入公网 HTTPS 网关根地址")
	}
	return MPayConfig{Origin: "https://" + strings.ToLower(u.Host), PID: m["pid"], Key: k, Mode: m["mode"], FX: m["fx"]}, nil
}

func (*MPayAdapter) ValidateConfig(raw json.RawMessage) error {
	_, err := ParseMPayConfig(raw)
	return err
}

// ValidateMPayNotifyURL also runs at quote time so a missing site URL
// cannot create a payment that the cashier cannot notify.
func ValidateMPayNotifyURL(raw string) error {
	u, err := mpayURL(raw)
	if err != nil || u.RawPath != "" || !mpayCallback.MatchString(u.Path) || !mpayChannelID.MatchString(u.RawQuery) {
		return errors.New("mpay: 请配置公网 HTTPS 站点地址")
	}
	return nil
}

func (a *MPayAdapter) CreatePayment(ctx context.Context, req port.CreatePaymentRequest) (*port.RedirectInfo, error) {
	c, e := ParseMPayConfig(req.Config)
	if e != nil {
		return nil, e
	}
	cents := int64(req.Amount)
	if req.ChargedUnits != 0 {
		if c.FX != "convert" || req.ChargedCurrency != "CNY" {
			return nil, errors.New("mpay: 订单换算币种不匹配")
		}
		cents = req.ChargedUnits
	}
	if req.Amount < 1 || cents < 1 || cents > MPayMaxCents || (req.ChargedCurrency != "" && req.ChargedCurrency != "CNY") {
		return nil, errors.New("mpay: 人民币金额超限")
	}
	if !mpayRef.MatchString(req.GatewayOrderRef) || req.OrderNo != req.GatewayOrderRef || !(MPayMethod(req.MethodCode) || req.MethodCode == MPayCashier && c.Mode == "submit") || req.MethodParams["type"] != req.MethodCode || req.Subject == "" || len(req.Subject) > 127 {
		return nil, errors.New("mpay: 订单或支付方式无效")
	}
	if e := ValidateMPayNotifyURL(req.NotifyBaseURL); e != nil {
		return nil, e
	}
	if _, e := mpayURL(req.ReturnURL); e != nil {
		return nil, errors.New("mpay: 返回地址无效")
	}
	params := map[string]string{
		"pid": c.PID, "type": req.MethodCode, "out_trade_no": req.GatewayOrderRef,
		"notify_url": req.NotifyBaseURL, "return_url": req.ReturnURL,
		"name": req.Subject, "money": centsToYuan(cents), "sign_type": "MD5",
	}
	if req.MethodCode == MPayCashier {
		delete(params, "type")
	}
	if c.Mode == "mapi" {
		if net.ParseIP(req.ClientIP) == nil {
			return nil, errors.New("mpay: 缺少有效的买家 IP")
		}
		params["clientip"] = req.ClientIP
		params["device"] = req.MPayDevice
		if params["device"] == "" {
			params["device"] = MPayDevice(ctx)
		}
	}
	params["sign"] = md5Hex(sortParams(params, "sign", "sign_type") + c.Key)
	if c.Mode == "mapi" {
		return a.createAPI(ctx, c, params)
	}
	return &port.RedirectInfo{Type: "params", Payload: jsonMust(map[string]any{"url": c.Origin + "/submit.php", "method": "POST", "params": params})}, nil
}

func (*MPayAdapter) VerifyCallback(form map[string]string, raw json.RawMessage) (*port.CallbackFact, error) {
	c, e := ParseMPayConfig(raw)
	if e != nil {
		return nil, e
	}
	if form["sign_type"] != "MD5" || !mpayDigest.MatchString(form["sign"]) || !constantTimeEq(form["sign"], md5Hex(sortParams(form, "sign", "sign_type")+c.Key)) {
		return nil, errors.New("mpay: 验签失败")
	}
	if form["pid"] != c.PID || form["trade_status"] != "TRADE_SUCCESS" || form["name"] == "" || !mpayPID.MatchString(form["channel_id"]) {
		return nil, errors.New("mpay: 付款通知无效")
	}
	return mpayPaid("notify", form["out_trade_no"], form["trade_no"], form["type"], form["money"])
}

func mpayPaid(source, ref, trade, method, amount string) (*port.CallbackFact, error) {
	if !mpayRef.MatchString(ref) || !mpayTrade.MatchString(trade) || !MPayMethod(method) || !mpayAmount.MatchString(amount) {
		return nil, errors.New("mpay: 付款凭证格式错误")
	}
	cents, err := strconv.ParseInt(strings.Replace(amount, ".", "", 1), 10, 64)
	if err != nil || cents < 1 || cents > MPayMaxCents {
		return nil, errors.New("mpay: 金额无效")
	}
	return &port.CallbackFact{Provider: "mpay", GatewayOrderRef: ref, OrderNo: ref, ChannelOrderNo: trade, Method: method, Amount: money.Cents(cents), Currency: "CNY", Success: true,
		Raw: jsonMust(map[string]string{"source": source, "out_trade_no": ref, "trade_no": trade, "type": method, "money": amount})}, nil
}

func (a *MPayAdapter) QueryPayment(ctx context.Context, trade string, cfg json.RawMessage) (*port.CallbackFact, error) {
	return a.query(ctx, "trade_no", trade, cfg)
}

func (a *MPayAdapter) QueryPaymentByOrderNo(ctx context.Context, ref string, cfg json.RawMessage) (*port.CallbackFact, error) {
	return a.query(ctx, "out_trade_no", ref, cfg)
}

func (a *MPayAdapter) query(ctx context.Context, field, id string, cfg json.RawMessage) (*port.CallbackFact, error) {
	c, e := ParseMPayConfig(cfg)
	if e != nil {
		return nil, e
	}
	if field == "trade_no" && !mpayTrade.MatchString(id) || field == "out_trade_no" && !mpayRef.MatchString(id) {
		return nil, errors.New("mpay: 查单单号错误")
	}
	form := url.Values{"act": {"order"}, "pid": {c.PID}, "key": {c.Key}, field: {id}}
	var r MPayOrder
	if e = a.post(ctx, c.Origin+"/api.php", form, &r); e != nil {
		return nil, e
	}
	if r.Code != 1 || r.Status == nil {
		return nil, errors.New("mpay: 查单失败，请核对应用和原订单")
	}
	if r.PID != c.PID || field == "trade_no" && id != r.Trade || field == "out_trade_no" && id != r.Ref {
		return nil, errors.New("mpay: 查单身份不符")
	}
	switch *r.Status {
	case 0:
		return &port.CallbackFact{Provider: "mpay", Success: false}, nil
	case 1:
		return mpayPaid("query", r.Ref, r.Trade, r.Type, r.Money)
	default:
		return nil, errors.New("mpay: 未知支付状态")
	}
}

func (a *MPayAdapter) post(ctx context.Context, target string, form url.Values, result any) error {
	req, e := http.NewRequestWithContext(ctx, http.MethodPost, target, strings.NewReader(form.Encode()))
	if e != nil {
		return errors.New("mpay: 请求无效")
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, e := a.client.Do(req)
	if e != nil {
		return errors.New("mpay: 无法连接网关，请稍后核对")
	}
	defer resp.Body.Close()
	if resp.StatusCode == 429 {
		if n, err := strconv.ParseUint(resp.Header.Get("Retry-After"), 10, 32); err == nil {
			return fmt.Errorf("mpay: 查询受限，请在 %d 秒后重试", n)
		}
		return errors.New("mpay: 查询受限，请稍后重试")
	}
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("mpay: 请求 HTTP %d", resp.StatusCode)
	}

	body, e := io.ReadAll(resp.Body)
	if e != nil || json.Unmarshal(body, result) != nil {
		return errors.New("mpay: 网关响应无效")
	}
	return nil
}
