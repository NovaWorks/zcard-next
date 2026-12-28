package adapter

// acgfaka.go — acg-faka（异次元发卡）协议（1.x CLAUDE.md 协议知识迁移）。
//
// 已知上游限制（适配器侧规避，1.x 教训）：
//   - 路由按 / 拆段：路径参数只能用 body（如 query 的 tradeNo），绝不能拼路径；
//   - cards 用 PHP_EOL 拼成一个 secret 串 → 保留原文，另给出标准模式的逐行候选；
//   - request_no 是「重复即报错」的防重键而非可恢复幂等键 → 重试窗口见 doc.go；
//   - verifyCallback 恒 null → 只能同步拿货（trade 后直接取 secret）；
//   - sign 在 body 内（app_id + app_key + sign 全放表单）；
//   - 不跟随重定向（allow_redirects=false 语义：app_key 在 body 里，307 会转发凭据）。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	supplyport "github.com/NovaWorks/zcard-next/server/internal/mods/supply/port"
)

// acgFakaAdapter acg-faka 协议适配器。
type acgFakaAdapter struct {
	protocol    string
	creds       Credentials
	t           *transport
	stockProbe  sync.Mutex
	stockMode   atomic.Int32
	legacyQuote atomic.Bool // Only set after an explicit missing valuation route.
}

func newAcgFaka(baseURL string, creds Credentials, retryIntervals []int) (Adapter, error) {
	t, err := newTransport(baseURL, retryIntervals, slog.Default())
	if err != nil {
		return nil, err
	}
	return &acgFakaAdapter{protocol: "acg_faka", creds: creds, t: t}, nil
}

func (a *acgFakaAdapter) Protocol() string { return a.protocol }

// signedParams 构造带签名的表单参数（app_id + app_key + sign 都放 body）。
func (a *acgFakaAdapter) signedParams(params map[string]string) map[string]string {
	out := make(map[string]string, len(params)+3)
	for k, v := range params {
		out[k] = v
	}
	out["app_id"] = a.creds.AppID
	out["app_key"] = a.creds.AppKey
	out["sign"] = AcgFakaSign(out, a.creds.AppKey)
	return out
}

// signedPost 表单 POST（application/x-www-form-urlencoded）。
func (a *acgFakaAdapter) signedPost(ctx context.Context, path string, params map[string]string) ([]byte, error) {
	form := a.signedParams(params)
	encoded := url.Values{}
	for k, v := range form {
		encoded.Set(k, v)
	}
	body := []byte(encoded.Encode())
	headers := map[string]string{"Content-Type": "application/x-www-form-urlencoded"}
	return a.t.do(ctx, http.MethodPost, path, nil, headers, body)
}

// acgResp 上游统一响应 {code, msg, data}；code=200 成功。
type acgResp struct {
	Code int             `json:"code"`
	Msg  string          `json:"msg"`
	Data json.RawMessage `json:"data"`
}

// parseResp 校验 code=200 并返回 data。
func parseResp(raw []byte) (json.RawMessage, error) {
	var resp acgResp
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, fmt.Errorf("adapter.acgfaka: 解析响应失败: %w", err)
	}
	if resp.Code != 200 {
		// 业务错误归一化：余额不足/无库存等明确语义
		switch resp.Code {
		case 401, 403:
			return nil, &httpError{Status: resp.Code, Message: resp.Msg}
		default:
			return nil, fmt.Errorf("adapter.acgfaka: 上游拒绝(%d): %s", resp.Code, resp.Msg)
		}
	}
	return resp.Data, nil
}

func (a *acgFakaAdapter) Ping(ctx context.Context) (*PingResult, error) {
	// connect 端点：acg-faka 返回 {shopName, balance}（商户余额，浮点元）——
	// 参考实现 app/Controller/Shared/Authentication.php@connect。
	data, err := a.signedPost(ctx, "/shared/authentication/connect", nil)
	if err != nil {
		return nil, err
	}
	raw, err := parseResp(data)
	if err != nil {
		return nil, err
	}
	var d struct {
		SiteName string `json:"shopName"`
		Balance  any    `json:"balance"` // 数字或字符串（浮点元）；缺省=未知
	}
	_ = json.Unmarshal(raw, &d)
	balance := int64(-1) // 无字段=未知哨兵
	switch v := d.Balance.(type) {
	case float64:
		balance = int64(v*100 + 0.5) // 元→分，四舍五入（dujiao 同款 round 语义）
	case string:
		var f float64
		if _, err := fmt.Sscanf(v, "%f", &f); err == nil {
			balance = int64(f*100 + 0.5)
		}
	}
	return &PingResult{SiteName: d.SiteName, Balance: balance}, nil
}

func (a *acgFakaAdapter) ListCategories(ctx context.Context) ([]Category, error) {
	// 协议无独立分类端点：items 树的顶层节点即分类（id+name 直出）。
	// 一次全量 items 只抽树干（不触发 config 的 inventory 兜底）。
	data, err := a.signedPost(ctx, "/shared/commodity/items", nil)
	if err != nil {
		return nil, err
	}
	raw, err := parseResp(data)
	if err != nil {
		return nil, err
	}
	var cats []struct {
		ID   any    `json:"id"`
		Name string `json:"name"`
	}
	if err := json.Unmarshal(raw, &cats); err != nil {
		return nil, fmt.Errorf("adapter.acgfaka: 解析分类树失败: %w", err)
	}
	out := make([]Category, 0, len(cats))
	for _, c := range cats {
		out = append(out, Category{ID: idString(c.ID), Name: c.Name})
	}
	return out, nil
}

func (a *acgFakaAdapter) ListProducts(ctx context.Context, page, _ int, includeInactive bool) (*ProductList, error) {
	return a.listProducts(ctx, nil, false)
}

func (a *acgFakaAdapter) PreviewProducts(ctx context.Context) (*ProductList, error) {
	return a.listProducts(ctx, nil, true)
}

func (a *acgFakaAdapter) ResolveImportProducts(ctx context.Context, codes []string) (*ProductList, error) {
	selected := make(map[string]bool, len(codes))
	for _, code := range codes {
		selected[code] = true
	}
	return a.listProducts(ctx, selected, false)
}

func (a *acgFakaAdapter) listProducts(ctx context.Context, selected map[string]bool, preview bool) (*ProductList, error) {
	// items 一次全量（无分页）；includeInactive 恒返回全部商品，由 is_active 过滤语义下放
	data, err := a.signedPost(ctx, "/shared/commodity/items", nil)
	if err != nil {
		return nil, err
	}
	raw, err := parseAcgReadResp(data)
	if err != nil {
		return nil, err
	}
	var cats []struct {
		ID       any    `json:"id"`
		Name     string `json:"name"`
		Children []struct {
			PageID       json.RawMessage `json:"id"`
			Code         string          `json:"code"`
			Name         string          `json:"name"`
			Price        FlexNum         `json:"price"`
			FactoryPrice FlexNum         `json:"factory_price"`
			Description  *string         `json:"description"`
			Introduce    *string         `json:"introduce"`
			Cover        string          `json:"cover"`
			Status       *int            `json:"status"` // 1=上架 0=下架；皮肤站可能缺省（接口语义为可对接商品）→ 指针区分缺失与显式 0
			Stock        json.RawMessage `json:"stock"`  // 缺失/无效为未知；兼容 PHP 整数和数字字符串
			CategoryID   any             `json:"category_id"`
			DeliveryWay  int             `json:"delivery_way"`
			DraftStatus  int             `json:"draft_status"`
			OnlyUser     int             `json:"only_user"` // 1=货主专属（Order.php:878 非货主下单报「请先登录后再购买哦」）
			Config       acgConfig       `json:"config"`    // INI、空 PHP 数组或解析后的配置对象
		} `json:"children"`
	}
	if err := json.Unmarshal(raw, &cats); err != nil {
		return nil, fmt.Errorf("adapter.acgfaka: 解析商品列表失败: %w", err)
	}
	if cats == nil {
		return nil, fmt.Errorf("adapter.acgfaka: missing catalog array")
	}
	// 站点级探测：items 只要有任一商品带 config，即说明该站 items 直出规格 INI
	// （空 config = 真无规格，不兜底）；全部为空才视为皮肤站（如 tghao）缺省该字段，
	// 逐品走 inventory 兜底——避免标准站为无规格品白白多打 N 次接口
	siteHasConfig := false
	for _, cat := range cats {
		for _, p := range cat.Children {
			if p.Config != "" {
				siteHasConfig = true
				break
			}
		}
	}
	// items 一次全量（无分页）：快照天然含下架商品（is_active 过滤语义下放）→ 对账权威
	out := &ProductList{IncludesInactive: true, Categories: make([]Category, 0, len(cats))}
	consecutiveItemThrottle := 0
	for _, cat := range cats {
		catID := idString(cat.ID)
		out.Categories = append(out.Categories, Category{ID: catID, Name: cat.Name})
		for _, p := range cat.Children {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if selected != nil && !selected[p.Code] {
				continue
			}
			stock, _ := parseStock(p.Stock)
			useCatalogStock := preferACGCatalogStock(ctx) && stock >= 0
			desc := ""
			if p.Description != nil {
				desc = *p.Description
			}
			if desc == "" {
				if p.Introduce != nil {
					desc = *p.Introduce
				}
			}
			// 目录缺 config 时补查规格。账号售价由 QuoteProduct 再次确认；
			// 目录和 inventory 的 factory_price 均不能代替最终估价。
			cfg := string(p.Config)
			draftStatus := p.DraftStatus
			unavailable := false
			if !preview && !useCatalogStock && cfg == "" && p.DeliveryWay == 0 && !siteHasConfig {
				inv, err := a.fetchInventory(ctx, p.Code)
				// 正式导入不能把规格查询失败的商品当作无规格品写入。
				if err != nil && (selected != nil || errors.Is(err, ErrRateLimited) || ClassifyImportError(err).Pause || ctx.Err() != nil) {
					return nil, fmt.Errorf("adapter.acgfaka: 商品 %s 规格加载失败: %w", p.Code, err)
				}
				unavailable = errors.Is(err, ErrProductDeleted) || errors.Is(err, ErrProductUnavailable)
				if err != nil && !unavailable {
					if errors.Is(err, errACGItemRead) {
						consecutiveItemThrottle++
						if consecutiveItemThrottle >= 3 {
							return nil, fmt.Errorf("%w: 连续多个 ACG 商品读取过于频繁，暂停本次读取", ErrRateLimited)
						}
					} else {
						consecutiveItemThrottle = 0
					}
					out.SkippedIDs = append(out.SkippedIDs, p.Code)
					continue // Unknown specs must not overwrite an existing product or stop healthy items.
				}
				if err == nil {
					consecutiveItemThrottle = 0
					if inv.Config != "" {
						cfg = string(inv.Config)
					}
					draftStatus = inv.DraftStatus
				}
			}
			// 手动发货商品（delivery_way=1）不随 API 上架：其订单查询恒返回
			// 占位文案（Bind/Order.php:1231 delivery_message/「正在发货中…」），
			// API 通道永远拿不到真实卡密——同步为下架，需售卖请本地建品人工发货。
			// draft_status=1 预选商品必须走 draftCard 选卡流程，API 直下单不可靠 → 同下架。
			// only_user=1 货主专属：共享 API 以下游身份购买（owner=0）必被拒 → 同下架。
			// status 缺省（nil）视为在售：items 语义为「当前分类下可对接商品」；
			// 显式 0 = 下架（标准 acg-faka 返回显式 status）。
			statusOK := p.Status == nil || *p.Status == 1
			active := statusOK && !unavailable && p.DeliveryWay == 0 && draftStatus == 0 && p.OnlyUser == 0

			// 多规格（[category] race + [sku] 加价规格）→ 笛卡尔积组合 SKU
			// （组合超护栏/含编码保留字符 → 整品隐藏防误售，价格语义不完整）
			var skus []SKU
			ini, _ := parseAcgINI(cfg)
			combos, comboErr := buildAcgCombos(ini, p.Price.Cents())
			if comboErr != nil {
				active = false
			} else {
				for _, c := range combos {
					skus = append(skus, SKU{
						ID:         c.Code,
						Code:       c.Code,
						Name:       c.Name,
						Price:      c.BaseCents + c.AddCents,
						Stock:      -1,
						IsActive:   true,
						SpecValues: specValuesOf(c),
					})
				}
			}
			out.Items = append(out.Items, Product{
				ID:             p.Code,
				PageID:         acgPageID(p.PageID),
				Name:           p.Name,
				CategoryID:     catID,
				Price:          p.Price.Cents(),
				FactoryPrice:   -1, // account cost is resolved by QuoteProduct, never catalog factory_price
				Description:    desc,
				DescriptionSet: p.Description != nil || p.Introduce != nil,
				Cover:          p.Cover,
				IsActive:       active,
				Stock:          stock,
				SKUs:           skus,

				StockFromCatalog: useCatalogStock,
			})
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	out.Total = len(out.Items) + len(out.SkippedIDs)
	return out, nil
}

// acgInventory /shared/commodity/inventory 响应（参数 sharedCode 驼峰）：
// 单品库存/发货方式/预选状态/价格 + 规格 INI 原文（标准站 items 已直出 config，
// 导入/报价也用它确认完整规格，再逐规格调用 valuation）。
// is_category 站点间类型不定（int/bool 混用）；旧版报价使用 raw 严格校验。
type acgInventory struct {
	raw          json.RawMessage // Preserve field presence for strict legacy account quotes.
	Count        FlexNum         `json:"count"`
	DeliveryWay  int             `json:"delivery_way"`
	DraftStatus  int             `json:"draft_status"`
	Price        FlexNum         `json:"price"`
	FactoryPrice FlexNum         `json:"factory_price"` // Only the strict legacy path may use this as an account quote.
	Config       acgConfig       `json:"config"`        // 统一归一化为 INI
	IsCategory   any             `json:"is_category"`
}

// fetchInventory 拉单品库存与规格配置；正式报价时失败必须保留旧价。
func (a *acgFakaAdapter) fetchInventory(ctx context.Context, code string) (*acgInventory, error) {
	data, err := a.signedPost(ctx, "/shared/commodity/inventory", map[string]string{"sharedCode": code})
	if err != nil {
		return nil, err
	}
	var notice acgResp
	if json.Unmarshal(data, &notice) == nil && notice.Code == 0 && strings.TrimSpace(notice.Msg) == "服务器频繁请联系客服支持" {
		return nil, errACGItemRead
	}
	raw, err := parseAcgReadResp(data)
	if err != nil {
		return nil, err
	}
	var inv acgInventory
	if err := json.Unmarshal(raw, &inv); err != nil {
		return nil, fmt.Errorf("adapter.acgfaka: 解析单品库存失败: %w", err)
	}
	inv.raw = raw
	return &inv, nil
}

// acgPlaceholderTexts 上游「非真实卡密」文案（手动发货占位 / 付款后库存被抢）。
// 出现在 secret 里时绝不能当卡密交付（Bind/Order.php:1231/1278 原文）。
var acgPlaceholderTexts = []string{
	"订单正在人工审核中，通过后会立即发货，请耐心等待。",
	"上游发货遇到问题，商家正在处理，请稍后刷新查看或联系客服",
	"正在发货中，请耐心等待，如有疑问，请联系客服。",
	"很抱歉，有人在你付款之前抢走了商品，请联系客服。",
}

// dropPlaceholderCards 过滤占位文案行（全等匹配；自定义 delivery_message 无法枚举，
// 由同步侧 delivery_way 过滤兜底）。
func dropPlaceholderCards(cards []string) []string {
	out := make([]string, 0, len(cards))
	for _, c := range cards {
		placeholder := false
		for _, t := range acgPlaceholderTexts {
			if strings.TrimSpace(c) == t {
				placeholder = true
				break
			}
		}
		if !placeholder {
			out = append(out, c)
		}
	}
	return out
}

// Some legacy servers omit delivery_status. An explicit non-success must
// always win over non-empty text (review messages can be customized).
func acgDelivery(secret string, delivery json.RawMessage, requestNo string) ([]string, *supplyport.ACGReceipt) {
	confirmed := string(delivery) == "1" || string(delivery) == `"1"`
	if len(delivery) > 0 && !confirmed {
		return nil, nil
	}
	lines := splitCards(secret)
	cards := dropPlaceholderCards(lines)
	if len(cards) == 0 {
		return nil, nil
	}
	if len(cards) != len(lines) {
		// Legacy mixed replies: never include the filtered notices in a delivery.
		secret = strings.Join(cards, "\n")
		confirmed = false
	}
	return cards, &supplyport.ACGReceipt{Secret: secret, Confirmed: confirmed, RequestNo: requestNo}
}

func (a *acgFakaAdapter) CreateOrder(ctx context.Context, req CreateOrderReq) (*CreateOrderResult, error) {
	params := map[string]string{
		"shared_code": req.ProductCode,
		"num":         strconv.Itoa(req.Quantity),
		"contact":     req.TraceID,
		"request_no":  req.DownstreamOrderNo, // 防重键（上游重复即报错，窗口见 doc.go）
		"card_id":     "0",
	}
	// 多规格：本地 SKU 携带的选择编码 → race + sku[规格名] 表单字段
	// （PHP 侧把 sku[名] 解析回嵌套数组；我方按字母序发送 == 签名 ksort 序，
	//  与服务端 http_build_query 输出字节一致——黄金向量锁死）
	if req.UpstreamSKU != "" {
		fields, err := AcgSpecFormFields(req.UpstreamSKU)
		if err != nil {
			return nil, fmt.Errorf("adapter.acgfaka: 规格编码非法: %w", err)
		}
		for k, v := range fields {
			params[k] = v
		}
	}
	// A duplicate request_no returns an error, not the original receipt. Never
	// repeat a purchase on timeout/5xx; an uncertain result needs reconciliation.
	data, err := a.signedPost(withoutRetries(ctx), "/shared/commodity/trade", params)
	if err != nil {
		return nil, fmt.Errorf("%w: ACG 采购响应未确认", ErrPurchaseUncertain)
	}
	raw, err := parseResp(data)
	if err != nil {
		// request_no 是「重复即报错」的防重键（非幂等回显）：报此错说明同键请求
		// 已被上游受理过——可能首响应在网络层丢失且上游已扣款发货，绝不能
		// 重试（会永远撞墙）也不能自动退款（上游可能已成交）→ 哨兵转人工核对
		if strings.Contains(err.Error(), "request ID already exists") {
			return nil, ErrDuplicateSubmit
		}
		// 起购/单次限量（Order.php:882/885「本商品最少购买X个」「单次最多购买X个」）：
		// 数量不满足再试多少次都一样 → 永久错误哨兵（rejected + 按失败策略退款），
		// 避免占满重试档位后转人工
		if strings.Contains(err.Error(), "最少购买") || strings.Contains(err.Error(), "最多购买") {
			return nil, fmt.Errorf("%w: %v", ErrProductUnavailable, err)
		}
		var rejection acgResp
		if json.Unmarshal(data, &rejection) == nil && rejection.Code == 0 && strings.TrimSpace(rejection.Msg) == "订单未完成，请检查库存、规格或余额后再试" {
			return nil, fmt.Errorf("%w: %s", ErrPurchaseRetryable, rejection.Msg)
		}
		return nil, fmt.Errorf("%w: ACG 采购结果无法确认", ErrPurchaseUncertain)
	}
	var d struct {
		TradeNo   string          `json:"tradeNo"`
		RequestNo string          `json:"request_no"`
		Amount    FlexNum         `json:"amount"` // 元（数字或字符串——MySQL DECIMAL 直出实况）
		Secret    string          `json:"secret"`
		Delivery  json.RawMessage `json:"delivery_status"`
	}
	if err := json.Unmarshal(raw, &d); err != nil {
		return nil, fmt.Errorf("%w: ACG 采购响应格式无效", ErrPurchaseUncertain)
	}
	if d.TradeNo == "" || d.Amount.Cents() <= 0 {
		return nil, fmt.Errorf("%w: ACG 采购收据不完整", ErrPurchaseUncertain)
	}
	if d.RequestNo != "" && d.RequestNo != req.DownstreamOrderNo {
		return nil, fmt.Errorf("%w: ACG 采购回执请求号不一致", ErrPurchaseUncertain)
	}
	cards, receipt := acgDelivery(d.Secret, d.Delivery, d.RequestNo)
	if receipt != nil && req.Quantity == 1 {
		cards = []string{receipt.Secret}
	}
	status := "pending"
	if len(cards) > 0 {
		status = "delivered"
	}
	return &CreateOrderResult{
		// 必须存上游 tradeNo：query 接口按 trade_no 匹配（1.x 教训 #2）
		UpstreamOrderID: d.TradeNo,
		Status:          status,
		Amount:          d.Amount.Cents(),
		Cards:           cards,
		ACG:             receipt,
	}, nil
}

func (a *acgFakaAdapter) GetOrder(ctx context.Context, upstreamOrderID string) (*OrderDetail, error) {
	// 路径参数只能走 body（Kernel 按 / 拆段，/query/{no} 恒 404，1.x 教训 #1）
	data, err := a.signedPost(ctx, "/shared/commodity/query", map[string]string{"tradeNo": upstreamOrderID})
	if err != nil {
		return nil, err
	}
	raw, err := parseResp(data)
	if err != nil {
		return nil, err
	}
	var d struct {
		TradeNo   string          `json:"tradeNo"`
		Status    FlexNum         `json:"status"` // 0=未完成 1=已支付
		Delivery  json.RawMessage `json:"delivery_status"`
		RequestNo string          `json:"request_no"`
		Secret    string          `json:"secret"`
	}
	if err := json.Unmarshal(raw, &d); err != nil {
		return nil, errors.New("adapter.acgfaka: 解析订单详情失败")
	}
	cards, receipt := acgDelivery(d.Secret, d.Delivery, d.RequestNo)
	if d.Status == 1 && d.TradeNo != "" && d.TradeNo != upstreamOrderID {
		return nil, errors.New("adapter.acgfaka: 返回的上游单号不一致")
	}
	if d.Status != 1 {
		cards, receipt = nil, nil
	}
	// 必须 status=1 才认发货（1.x 教训：否则凭 fulfillment 就写卡）
	status := "pending"
	if d.Status == 1 && len(cards) > 0 {
		status = "delivered"
	}
	return &OrderDetail{
		UpstreamOrderID: upstreamOrderID,
		Status:          status,
		Cards:           cards,
		ACG:             receipt,
	}, nil
}

func (a *acgFakaAdapter) RefundOrder(ctx context.Context, _ string) error {
	// 上游无退款端点（1.x 同款：cancelOrder 返回 false）
	return ErrNotSupported
}

// ListOrders 对账列表能力：协议未开放订单列表端点。
func (a *acgFakaAdapter) ListOrders(ctx context.Context, start, end time.Time) ([]OrderDetail, error) {
	return nil, ErrNotSupported
}

// specValuesOf 组合 → 结构化规格值（种类 + 各规格名=选项）。
func specValuesOf(c acgCombo) map[string]string {
	out := make(map[string]string, len(c.Choices)+1)
	if c.Race != "" {
		out["种类"] = c.Race
	}
	for k, v := range c.Choices {
		out[k] = v
	}
	return out
}
