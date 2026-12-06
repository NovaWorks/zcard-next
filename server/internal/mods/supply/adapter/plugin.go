package adapter

// 插件驱动：驱动字段为 "plugin:<插件ID>" 的渠道，把 Adapter 的每个方法转成一次插件调用。
//
// 纪律：
// - 供货模块不引用插件模块，插件宿主经 PluginHost 结构化匹配，在 cmd/zcard 里登记；
// - 每次操作前先取 DriverSpec 检查必填凭据，缺失时不执行脚本；
// - 提交采购失败按 classifyPurchaseFailure 三步判定，只有能证明没有发出请求时才判可重试；
// - 凭据、卡密与调用的 Context/Input/Output 原文不进日志和错误信息。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	pc "github.com/NovaWorks/zcard-next/server/internal/platform/plugincontract"
)

// PluginDriverPrefix 插件驱动的驱动字段前缀。
const PluginDriverPrefix = "plugin:"

// PluginHost 由插件模块的 *plugin.Manager 满足；在 cmd/zcard 里登记。
type PluginHost interface {
	Invoke(ctx context.Context, pluginID string, call pc.Call) (pc.Reply, error)
	DriverSpec(ctx context.Context, pluginID string) (pc.DriverSpec, error)
}

var (
	// ErrDriverUnavailable 停用、授权到期、普通撤销、未登记宿主及运行期失败（超时、脚本异常等）。
	ErrDriverUnavailable = errors.New("adapter: 渠道驱动插件暂不可用")
	// ErrDriverBlocked 安全撤销、不兼容、包缺失、未安装：在途订单需人工处理。
	ErrDriverBlocked = errors.New("adapter: 渠道驱动插件已被停止执行，需人工处理")
)

var pluginHost struct {
	sync.RWMutex
	h PluginHost
}

// RegisterPluginHost 登记插件宿主；传 nil 表示清除（测试用）。
func RegisterPluginHost(h PluginHost) {
	pluginHost.Lock()
	defer pluginHost.Unlock()
	pluginHost.h = h
}

func currentPluginHost() PluginHost {
	pluginHost.RLock()
	defer pluginHost.RUnlock()
	return pluginHost.h
}

// IsPluginDriver 报告驱动字段是否指向插件驱动。
func IsPluginDriver(driver string) bool { return strings.HasPrefix(driver, PluginDriverPrefix) }

// PluginDriverID 取出驱动字段里的插件 ID；不是插件驱动或 ID 为空时返回 false。
func PluginDriverID(driver string) (string, bool) {
	id, ok := strings.CutPrefix(driver, PluginDriverPrefix)
	return id, ok && id != ""
}

// pluginAdapter 把 Adapter 的方法转成插件调用。
type pluginAdapter struct {
	driver   string
	pluginID string
	baseURL  string
	rawCreds string
	host     PluginHost
}

// newPluginAdapter 只校验地址与宿主已登记，不查插件状态（每次操作各自经宿主判定）。
func newPluginAdapter(driver, baseURL, rawCreds string) (*pluginAdapter, error) {
	id, ok := PluginDriverID(driver)
	if !ok {
		return nil, fmt.Errorf("adapter: 不支持的驱动 %q", driver)
	}
	if err := validateURL(baseURL); err != nil {
		return nil, err
	}
	h := currentPluginHost()
	if h == nil {
		return nil, fmt.Errorf("%w: 当前部署未启用插件宿主", ErrDriverUnavailable)
	}
	return &pluginAdapter{driver: driver, pluginID: id, baseURL: baseURL, rawCreds: rawCreds, host: h}, nil
}

func (a *pluginAdapter) Protocol() string { return a.driver }

// prepare 取驱动声明、检查必填凭据并组装调用；任何一步失败都不执行脚本。
func (a *pluginAdapter) prepare(ctx context.Context, op string, input any) (pc.Call, error) {
	spec, err := a.host.DriverSpec(ctx, a.pluginID)
	if err != nil {
		return pc.Call{}, hostError(err)
	}
	creds, err := parsePluginCredentials(a.rawCreds)
	if err != nil {
		return pc.Call{}, err
	}
	for _, f := range spec.Credentials {
		if f.Required && creds[f.Key] == "" {
			return pc.Call{}, fmt.Errorf("%w: 缺少必填项 %s", ErrCredentialsInvalid, f.Key)
		}
	}
	connection, err := json.Marshal(pc.SupplyConnection{BaseURL: a.baseURL, Credentials: creds})
	if err != nil {
		return pc.Call{}, err
	}
	in := json.RawMessage("null")
	if input != nil {
		if in, err = json.Marshal(input); err != nil {
			return pc.Call{}, err
		}
	}
	secrets := make([]string, 0, len(creds))
	for _, v := range creds {
		if v != "" {
			secrets = append(secrets, v)
		}
	}
	slices.Sort(secrets)
	return pc.Call{
		Capability: pc.CapabilitySupplyAdapter, Operation: op, BaseURL: a.baseURL,
		Context: connection, Input: in, Secrets: secrets,
	}, nil
}

// call 执行一次非采购操作并把输出解到 out（refundOrder 传 nil）。
func (a *pluginAdapter) call(ctx context.Context, op string, input, out any) error {
	call, err := a.prepare(ctx, op, input)
	if err != nil {
		return err
	}
	reply, err := a.host.Invoke(ctx, a.pluginID, call)
	if err != nil {
		return hostError(err)
	}
	if reply.Error != nil {
		return driverError(reply.Error)
	}
	if err := pc.DecodeSupplyOutput(op, reply.Output, out); err != nil {
		return hostError(err) // 输出不合法视同脚本失败
	}
	return nil
}

func (a *pluginAdapter) Ping(ctx context.Context) (*PingResult, error) {
	out := new(pc.SupplyPing)
	if err := a.call(ctx, pc.OpPing, nil, out); err != nil {
		return nil, err
	}
	return &PingResult{SiteName: out.SiteName, ProtocolVersion: out.ProtocolVersion, Balance: out.BalanceCents, Currency: out.Currency}, nil
}

func (a *pluginAdapter) ListCategories(ctx context.Context) ([]Category, error) {
	out := new(pc.SupplyCategories)
	err := a.call(ctx, pc.OpListCategories, nil, out)
	if errors.Is(err, ErrNotSupported) {
		return []Category{}, nil
	}
	if err != nil {
		return nil, err
	}
	cats := make([]Category, 0, len(out.Items))
	for _, c := range out.Items {
		cats = append(cats, Category{ID: c.ID, Name: c.Name, ParentID: c.ParentID})
	}
	return cats, nil
}

func (a *pluginAdapter) ListProducts(ctx context.Context, page, pageSize int, includeInactive bool) (*ProductList, error) {
	out := new(pc.SupplyProducts)
	if err := a.call(ctx, pc.OpListProducts, pc.SupplyListInput{Page: page, PageSize: pageSize, IncludeInactive: includeInactive}, out); err != nil {
		return nil, err
	}
	list := &ProductList{PageSize: pageSize, Total: out.Total, HasMore: out.HasMore, IncludesInactive: out.IncludesInactive, Items: make([]Product, 0, len(out.Items))}
	for _, p := range out.Items {
		item := Product{
			ID: p.ID, Name: p.Name, CategoryID: p.CategoryID,
			// 驱动给的 priceCents 即本账号的拿货价（同 dujiao 口径）。
			Price: p.PriceCents, FactoryPrice: p.PriceCents,
			Description: p.Description, DescriptionSet: p.Description != "",
			Cover: p.Cover, IsActive: p.Active, Stock: p.Stock,
		}
		if p.SKUs != nil {
			// 驱动给出了规格列表（哪怕为空）即表示规格目录完整，与内置 dujiao/zcard 的口径一致。
			item.UpstreamExtra = map[string]any{"sku_catalog_complete": true}
		}
		for _, s := range p.SKUs {
			code := s.Code
			if code == "" {
				code = s.ID
			}
			name := s.Name
			if name == "" {
				name = code
			}
			item.SKUs = append(item.SKUs, SKU{ID: s.ID, Code: code, Name: name, Price: s.PriceCents, Stock: s.Stock, IsActive: s.Active, SpecValues: s.SpecValues})
		}
		list.Items = append(list.Items, item)
	}
	return list, nil
}

func (a *pluginAdapter) GetStock(ctx context.Context, productCode, skuCode string) (int32, error) {
	out := new(pc.SupplyStock)
	if err := a.call(ctx, pc.OpGetStock, pc.SupplyStockInput{ProductID: productCode, SKUID: skuCode}, out); err != nil {
		return 0, err
	}
	return out.Stock, nil
}

// CreateOrder 提交采购；失败一律经 classifyPurchaseFailure 判定。
func (a *pluginAdapter) CreateOrder(ctx context.Context, req CreateOrderReq) (*CreateOrderResult, error) {
	call, err := a.prepare(ctx, pc.OpCreateOrder, pc.SupplyOrderInput{
		ProductID: req.ProductCode, SKUID: req.UpstreamSKU, Quantity: req.Quantity,
		OrderNo: req.DownstreamOrderNo, TraceID: req.TraceID, CallbackURL: req.CallbackURL,
	})
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrPurchaseRetryable, err) // 脚本未执行，未提交
	}
	reply, err := a.host.Invoke(ctx, a.pluginID, call)
	if err != nil || reply.Error != nil {
		return nil, classifyPurchaseFailure(reply, err)
	}
	out := new(pc.SupplyOrder)
	if err := pc.DecodeSupplyOutput(pc.OpCreateOrder, reply.Output, out); err != nil {
		return nil, classifyPurchaseFailure(reply, err)
	}
	return &CreateOrderResult{UpstreamOrderID: out.UpstreamOrderID, Status: out.Status, Amount: out.AmountCents, Cards: out.Cards}, nil
}

func (a *pluginAdapter) GetOrder(ctx context.Context, upstreamOrderID string) (*OrderDetail, error) {
	out := new(pc.SupplyOrder)
	if err := a.call(ctx, pc.OpGetOrder, pc.SupplyOrderQuery{UpstreamOrderID: upstreamOrderID}, out); err != nil {
		return nil, err
	}
	return &OrderDetail{UpstreamOrderID: out.UpstreamOrderID, Status: out.Status, Amount: out.AmountCents, Cards: out.Cards}, nil
}

func (a *pluginAdapter) RefundOrder(ctx context.Context, upstreamOrderID string) error {
	return a.call(ctx, pc.OpRefundOrder, pc.SupplyOrderQuery{UpstreamOrderID: upstreamOrderID}, nil)
}

// classifyPurchaseFailure 提交采购失败的三步判定：
//  1. 驱动明确给出采购相关错误码时按其语义；
//  2. 否则一个出站请求都没发出 → 未提交，可重试（宿主拒绝执行时附带原因）；
//  3. 其余（超时、脚本异常、被中断、输出不合法、其他错误码）→ 结果不确定。
func classifyPurchaseFailure(reply pc.Reply, err error) error {
	if e := reply.Error; e != nil {
		switch e.Code {
		case pc.CodePurchaseNotAccepted:
			return withMessage(ErrPurchaseRetryable, e.Message)
		case pc.CodeRateLimited:
			return withMessage(fmt.Errorf("%w: %w", ErrPurchaseRetryable, ErrRateLimited), e.Message)
		case pc.CodeCredentialsInvalid:
			return withMessage(fmt.Errorf("%w: %w", ErrPurchaseRetryable, ErrCredentialsInvalid), e.Message)
		case pc.CodeProductDeleted, pc.CodeProductUnavailable, pc.CodeInsufficientBalance, pc.CodeNoStock, pc.CodeDuplicateSubmit, pc.CodePurchaseUncertain:
			return driverError(e)
		}
	}
	var cause error
	switch {
	case err != nil:
		cause = hostError(err)
	case reply.Error != nil:
		cause = fmt.Errorf("驱动返回 %s", reply.Error.Code)
	default:
		cause = errors.New("驱动未返回结果")
	}
	if reply.RequestsSent == 0 {
		return fmt.Errorf("%w: 未发出请求: %w", ErrPurchaseRetryable, cause)
	}
	// 只带原因文本、不包住其他哨兵，避免被调用方误判为可重试或驱动封禁。
	return fmt.Errorf("%w: 已发出 %d 个请求后失败: %s", ErrPurchaseUncertain, reply.RequestsSent, cause.Error())
}

// driverSentinels 驱动错误码到哨兵错误。
var driverSentinels = map[string]error{
	pc.CodeProductDeleted:      ErrProductDeleted,
	pc.CodeProductUnavailable:  ErrProductUnavailable,
	pc.CodeInsufficientBalance: ErrInsufficientBalance,
	pc.CodeNoStock:             ErrNoStock,
	pc.CodeDuplicateSubmit:     ErrDuplicateSubmit,
	pc.CodeRateLimited:         ErrRateLimited,
	pc.CodeNotSupported:        ErrNotSupported,
	pc.CodeCredentialsInvalid:  ErrCredentialsInvalid,
	pc.CodePurchaseNotAccepted: ErrPurchaseRetryable,
	pc.CodePurchaseUncertain:   ErrPurchaseUncertain,
}

// driverError 把驱动用 host.fail 返回的错误转成哨兵错误；未知错误码按脚本失败处理。
func driverError(e *pc.CallError) error {
	if s, ok := driverSentinels[e.Code]; ok {
		return withMessage(s, e.Message)
	}
	return fmt.Errorf("%w: 未知错误码 %q", ErrDriverUnavailable, e.Code)
}

// hostError 把宿主拒绝或执行失败转成 ErrDriverBlocked / ErrDriverUnavailable。
func hostError(err error) error {
	var pe *pc.Error
	if errors.As(err, &pe) {
		if pe.Code == pc.Forbidden || pe.Code == pc.Incompatible {
			return fmt.Errorf("%w: %s", ErrDriverBlocked, pe.Detail)
		}
		return fmt.Errorf("%w: %s", ErrDriverUnavailable, pe.Detail)
	}
	return fmt.Errorf("%w: %w", ErrDriverUnavailable, err)
}

func withMessage(sentinel error, msg string) error {
	if msg == "" {
		return sentinel
	}
	return fmt.Errorf("%w: %s", sentinel, msg)
}

// parsePluginCredentials 凭据必须是 JSON 对象，值全是字符串。
func parsePluginCredentials(raw string) (map[string]string, error) {
	var m map[string]string
	if err := json.Unmarshal([]byte(raw), &m); err != nil || m == nil {
		return nil, fmt.Errorf("%w: 凭据必须是值全为字符串的 JSON 对象", ErrCredentialsInvalid)
	}
	return m, nil
}

// ValidatePluginConnection 在新建或修改渠道时调用：插件必须是已安装的驱动；
// credentials 必须是 JSON 对象，值全是字符串，键都在驱动声明里，必填项非空。
func ValidatePluginConnection(ctx context.Context, driver, credentials string) error {
	id, ok := PluginDriverID(driver)
	if !ok {
		return fmt.Errorf("adapter: %q 不是插件驱动", driver)
	}
	h := currentPluginHost()
	if h == nil {
		return fmt.Errorf("%w: 当前部署未启用插件宿主", ErrDriverUnavailable)
	}
	spec, err := h.DriverSpec(ctx, id)
	if err != nil {
		return hostError(err)
	}
	creds, err := parsePluginCredentials(credentials)
	if err != nil {
		return err
	}
	declared := make(map[string]bool, len(spec.Credentials))
	for _, f := range spec.Credentials {
		declared[f.Key] = true
		if f.Required && creds[f.Key] == "" {
			return fmt.Errorf("%w: 缺少必填项 %s", ErrCredentialsInvalid, f.Key)
		}
	}
	keys := make([]string, 0, len(creds))
	for k := range creds {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		if !declared[k] {
			return fmt.Errorf("%w: 驱动未声明凭据项 %q", ErrCredentialsInvalid, k)
		}
	}
	return nil
}

// CallbackInput 上游回调的 HTTP 原语。
type CallbackInput struct {
	Method, Path, RawQuery string
	Headers                map[string]string
	Body                   []byte
}

// CallbackResult 驱动验签并解析后的回调结果。
type CallbackResult struct {
	DownstreamOrderNo, Status string
	Cards                     []string
	Amount                    int64
	ReplayKey                 string
}

// VerifyPluginCallback 交给驱动的 verifyCallback 验签并解析回调；驱动未声明回调时返回 ErrNotSupported。
func VerifyPluginCallback(ctx context.Context, driver, baseURL, credentials string, in CallbackInput) (*CallbackResult, error) {
	a, err := newPluginAdapter(driver, baseURL, credentials)
	if err != nil {
		return nil, err
	}
	headers := in.Headers
	if headers == nil {
		headers = map[string]string{}
	}
	out := new(pc.SupplyCallback)
	input := pc.SupplyCallbackInput{Method: in.Method, Path: in.Path, RawQuery: in.RawQuery, Headers: headers, Body: string(in.Body)}
	if err := a.call(ctx, pc.OpVerifyCallback, input, out); err != nil {
		return nil, err
	}
	return &CallbackResult{DownstreamOrderNo: out.OrderNo, Status: out.Status, Cards: out.Cards, Amount: out.AmountCents, ReplayKey: out.ReplayKey}, nil
}
