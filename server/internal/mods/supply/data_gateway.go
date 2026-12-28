package supply

// 采购网关实现（ 消费方端口）：连接凭据解密 → 适配器装配 → 提交/查询/退款。
// 库存查询失败保留错误，避免付款前将未知库存当作充足。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/NovaWorks/zcard-next/server/internal/data"
	"log/slog"
	"strings"
	"time"

	catalogport "github.com/NovaWorks/zcard-next/server/internal/mods/catalog/port"
	dashboardport "github.com/NovaWorks/zcard-next/server/internal/mods/dashboard/port"
	orderport "github.com/NovaWorks/zcard-next/server/internal/mods/order/port"

	"github.com/NovaWorks/zcard-next/server/internal/data/ent"
	"github.com/NovaWorks/zcard-next/server/internal/mods/supply/adapter"
	supplyport "github.com/NovaWorks/zcard-next/server/internal/mods/supply/port"
)

// ErrCooldownActive 渠道熔断冷却中（可重试口径：procurement 退避轮询自然吸收）。
var ErrCooldownActive = errors.New("supply: rate limit cooldown active")

// Gateway supply 采购网关（实现 supplyport.UpstreamGateway 与 orderport.UpstreamStockGate）。
// S2：出站共享自适应节奏器——熔断冷却中直接拒绝（可重试口径），
// 限流信号反馈降速、成功反馈回升（采购请求量小，主要防持续撞墙）。
type Gateway struct {
	repo   *SupplyRepoImpl
	pacer  *Pacer                    // nil = 不节流（测试）
	reader catalogport.ProductReader // 商品/SKU 上游映射（CheckOrderItems 预检用）
}

// NewGateway 构造。
func NewGateway(repo *SupplyRepoImpl, pacer *Pacer, reader catalogport.ProductReader) *Gateway {
	return &Gateway{repo: repo, pacer: pacer, reader: reader}
}

// FailStrategyOf 渠道级失败策略（port 实现；读连接 settings.failure_action）。
func (g *Gateway) FailStrategyOf(ctx context.Context, connectionID uint64) string {
	conn, err := g.repo.GetConnection(ctx, connectionID)
	if err != nil {
		return "auto_refund"
	}
	if v, _ := conn.Settings["failure_action"].(string); v == "manual" {
		return "manual"
	}
	return "auto_refund"
}

// gate 出站前置：熔断冷却判定（冷却中返回可重试错误——procurement 侧退避轮询）。
func (g *Gateway) gate(ctx context.Context, connectionID uint64) (*ent.SupplyConnection, error) {
	conn, err := g.repo.GetConnection(ctx, connectionID)
	if err != nil {
		return nil, err
	}
	if g.pacer != nil && g.pacer.CooldownActive(conn) {
		return nil, fmt.Errorf("supply: 渠道熔断冷却中（上游限流），采购稍后自动重试: %w", ErrCooldownActive)
	}
	return conn, nil
}

// feedback 出站结果反馈节奏器（err 分类：限流降速 / 成功回升）。
func (g *Gateway) feedback(ctx context.Context, conn *ent.SupplyConnection, err error) {
	if g.pacer == nil {
		return
	}
	if err != nil && errors.Is(err, adapter.ErrRateLimited) {
		g.pacer.OnRateLimited(ctx, conn, err.Error())
		return
	}
	if err == nil {
		g.pacer.OnSuccess(ctx, conn)
	}
}

// adapterFor 按连接构造适配器（凭据解密失败 → 明确错误）。
func (g *Gateway) adapterFor(ctx context.Context, connectionID uint64) (adapter.Adapter, error) {
	conn, err := g.repo.GetConnection(ctx, connectionID)
	if err != nil {
		return nil, err
	}
	credsJSON, err := g.repo.OpenCredentials(conn)
	if err != nil {
		return nil, err
	}
	var creds adapter.Credentials
	if err := json.Unmarshal([]byte(credsJSON), &creds); err != nil {
		return nil, errors.New("supply: 凭据结构不合法（请重新配置连接）")
	}
	return adapter.New(conn.Driver, conn.BaseURL, creds, parseRetryIntervals(conn.RetryIntervals))
}

// ListOrders 上游订单列表（ 对账数据源；dashboard port 消费——类型转换收口在此）。
// 协议不支持 → ErrUpstreamListUnsupported（对账 job failed 可查）。
func (g *Gateway) ListOrders(ctx context.Context, connectionID uint64, start, end time.Time) ([]dashboardport.UpstreamOrder, error) {
	a, err := g.adapterFor(ctx, connectionID)
	if err != nil {
		return nil, err
	}
	lister, ok := a.(adapter.OrderLister)
	if !ok {
		return nil, dashboardport.ErrUpstreamListUnsupported
	}
	rows, err := lister.ListOrders(ctx, start, end)
	if errors.Is(err, adapter.ErrNotSupported) {
		return nil, dashboardport.ErrUpstreamListUnsupported
	}
	if err != nil {
		return nil, err
	}
	out := make([]dashboardport.UpstreamOrder, 0, len(rows))
	for _, r := range rows {
		out = append(out, dashboardport.UpstreamOrder{
			UpstreamOrderID: r.UpstreamOrderID, Amount: r.Amount, Status: r.Status,
		})
	}
	return out, nil
}

// Submit 提交采购。永久错误归一化（哨兵 → procurement 状态机判 rejected）。
func (g *Gateway) Submit(ctx context.Context, req supplyport.PurchaseRequest) (*supplyport.PurchaseResult, error) {
	conn, err := g.gate(ctx, req.ConnectionID)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", supplyport.ErrUpstreamRetryable, err)
	}
	a, err := g.adapterFor(ctx, req.ConnectionID)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", supplyport.ErrUpstreamRetryable, err)
	}
	if len(req.ManualFormData) > 0 && conn.Driver != "dujiao_next" && conn.Driver != "mcy_shop" && conn.Driver != "zcard" && conn.Driver != "acg_faka" {
		return nil, supplyport.ErrUpstreamFormInvalid
	}
	if err := g.verifyFrozenCardPurchase(ctx, req, a, conn); err != nil {
		return nil, fmt.Errorf("%w: %w", supplyport.ErrUpstreamRetryable, err)
	}
	res, err := a.CreateOrder(ctx, adapter.CreateOrderReq{
		ManualFormData: req.ManualFormData,
		CardID:         req.CardID, CardQuoteID: req.CardQuoteID,
		CardMaxAmountCents: req.CardMaxAmountCents, CardCurrency: req.CardCurrency,
		ProductCode:       req.ProductCode,
		UpstreamSKU:       req.UpstreamSKU,
		Quantity:          req.Quantity,
		DownstreamOrderNo: req.DownstreamOrderNo,
		TraceID:           req.TraceID,
		CallbackURL:       g.submitCallbackURL(ctx, req.ConnectionID, req.CallbackURL),
	})
	g.feedback(ctx, conn, err)
	if err != nil {
		var rejection *supplyport.CardPurchaseRejection
		if errors.As(err, &rejection) {
			return nil, rejection
		}

		switch {
		case errors.Is(err, supplyport.ErrCardPurchaseNotAccepted):
			return nil, supplyport.ErrCardPurchaseNotAccepted
		case errors.Is(err, adapter.ErrPurchaseFormInvalid):
			return nil, supplyport.ErrUpstreamFormInvalid
		case errors.Is(err, adapter.ErrProductDeleted):
			return nil, supplyport.ErrUpstreamDeleted
		case errors.Is(err, adapter.ErrProductUnavailable):
			return nil, supplyport.ErrUpstreamUnavailable
		case errors.Is(err, adapter.ErrInsufficientBalance):
			return nil, supplyport.ErrUpstreamBalance
		case errors.Is(err, adapter.ErrNoStock):
			return nil, supplyport.ErrUpstreamNoStock
		case errors.Is(err, adapter.ErrDuplicateSubmit):
			return nil, supplyport.ErrUpstreamDuplicate
		case errors.Is(err, adapter.ErrPurchaseRetryable):
			return nil, fmt.Errorf("%w: %w", supplyport.ErrUpstreamRetryable, err)
		case errors.Is(err, adapter.ErrPurchaseUncertain):
			reason, out := uncertainSubmitError(conn.Driver, err)
			if reason != "" {
				slog.Warn("supply.plugin_purchase_uncertain", "connection_id", conn.ID, "downstream_order_no", req.DownstreamOrderNo, "reason", reason)
			}
			return nil, out
		}
		return nil, err
	}
	return &supplyport.PurchaseResult{
		BundleQuantity:  res.BundleQuantity,
		ACG:             res.ACG,
		UpstreamOrderID: res.UpstreamOrderID,
		Status:          res.Status,
		Amount:          res.Amount,
		Cards:           res.Cards,
	}, nil
}

// maxUncertainReasonRunes 是带出网关的未确认原因的字符数上限（Warn 日志与错误文本共用）。
const maxUncertainReasonRunes = 256

// uncertainSubmitError 把适配器的“结果未确认”转成端口哨兵。只有插件驱动把原因带出网关：这段文本是宿主固定串，
// 或运行时已遮蔽凭据并截断的驱动消息；内置适配器的错误文本没有经过遮蔽审查，只给裸哨兵。
// 契约解码失败的说明会带上驱动输出里的内容，所以原因在这里再按字符截断一次。
func uncertainSubmitError(driver string, err error) (reason string, out error) {
	if _, plugin := adapter.PluginDriverID(driver); plugin {
		if reason, ok := strings.CutPrefix(err.Error(), adapter.ErrPurchaseUncertain.Error()+": "); ok && reason != "" {
			if r := []rune(reason); len(r) > maxUncertainReasonRunes {
				reason = string(r[:maxUncertainReasonRunes])
			}
			return reason, fmt.Errorf("%w: %s", supplyport.ErrUpstreamUncertain, reason)
		}
	}
	return "", supplyport.ErrUpstreamUncertain
}

// Query 查询上游订单。
func (g *Gateway) Query(ctx context.Context, connectionID uint64, upstreamOrderID string) (*supplyport.PurchaseOrderInfo, error) {
	conn, err := g.gate(ctx, connectionID)
	if err != nil {
		return nil, err
	}
	a, err := g.adapterFor(ctx, connectionID)
	if err != nil {
		return nil, queryError(err)
	}
	detail, err := a.GetOrder(ctx, upstreamOrderID)
	g.feedback(ctx, conn, err)
	if err != nil {
		return nil, queryError(err)
	}
	return &supplyport.PurchaseOrderInfo{
		BundleQuantity: detail.BundleQuantity,
		ACG:            detail.ACG,
		Status:         detail.Status,
		Amount:         detail.Amount,
		Cards:          detail.Cards,
	}, nil
}

// queryError 渠道驱动插件被停止执行时，查单无法再推进，标记为需人工处理。
func queryError(err error) error {
	if errors.Is(err, adapter.ErrDriverBlocked) {
		return fmt.Errorf("%w: %w", supplyport.ErrUpstreamDriverBlocked, err)
	}
	return err
}

// CheckStock 实时库存：-1 仅表示上游明确不限；错误不可伪装成不限。
// skuCode 为上游规格标识（acg=race|k=v 编码 / dujiao=sku_id），可空走商品级口径。
func (g *Gateway) CheckStock(ctx context.Context, connectionID uint64, productCode, skuCode string) (int32, error) {
	started := time.Now().UTC()
	a, err := g.adapterFor(ctx, connectionID)
	if err != nil {
		return 0, err
	}
	stock, err := a.GetStock(ctx, productCode, skuCode)
	if skuCode == "" {
		g.cacheStockAt(ctx, connectionID, productCode, stock, err, started)
	} else {
		observed := stock
		if err != nil {
			observed = -2
		}
		cacheCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		_ = g.repo.recordSKUStock(cacheCtx, connectionID, productCode, skuCode, observed, started)
		cancel()
	}
	if err != nil {
		return 0, err
	}
	return stock, nil
}

// CheckOrderItems 下单前上游代发项实时库存预检（实现 orderport.UpstreamStockGate 接口，
// order 创建订单消费）：把上游缺货或查询失败的单挡在付款前。
// 本地商品由本地锁卡校验；对接商品查库存失败拒单，明确不限(-1)可下单。
func (g *Gateway) CheckItems(ctx context.Context, subsiteID uint64, items []orderport.UpstreamStockItem) error {
	filtered := make([]orderport.UpstreamStockItem, 0, len(items))
	for _, it := range items {
		p, e := data.ProductForDelivery(ctx, data.Client(ctx, g.repo.data), subsiteID, it.ProductID)
		if e != nil {
			return e
		}
		if p.ProductKind == "sms_channel" {
			continue
		}
		sku, e := data.DeliverySKU(ctx, data.Client(ctx, g.repo.data), p, it.SkuID)
		if e != nil {
			return e
		}
		switch data.StockSource(p, sku) {
		case "local", "manual":
			continue
		case "reuse":
			src, e := data.CurrentDeliverySource(ctx, data.Client(ctx, g.repo.data), p, it.SkuID)
			if e != nil || !data.SourceAdmissible(src) {
				return fmt.Errorf("该规格复用内容暂不可售")
			}
			if src.Status == "ready" || src.Status == "submitting" || src.Status == "polling" {
				continue
			}
		}
		filtered = append(filtered, it)
	}
	return checkOrderItems(ctx, g.reader, func(connection uint64, code, sku string, quantity int) (bool, error) {
		return g.CheckQuantity(ctx, connection, code, sku, quantity)
	}, subsiteID, filtered)
}

// checkOrderItems 预检纯逻辑（reader/stock 可注入——单测覆盖决策矩阵）。
func checkOrderItems(ctx context.Context, reader catalogport.ProductReader,
	stock func(connectionID uint64, productCode, skuCode string, quantity int) (bool, error),
	subsiteID uint64, items []orderport.UpstreamStockItem) error {
	if reader == nil {
		return nil
	}
	for _, it := range items {
		p, err := reader.Get(ctx, subsiteID, it.ProductID)
		if err != nil {
			continue // 商品不可读：交由订单主流程判定（PRODUCT_NOT_FOUND）
		}
		if p.UpstreamSourceID == 0 {
			continue // 非上游项：本地卡密走事务内锁卡，直发无库存概念
		}
		if p.UpstreamProductCode == "" {
			return fmt.Errorf("supply.STOCK_UNAVAILABLE: 商品「%s」缺少上游商品标识", p.Name)
		}
		skuCode := ""
		if it.SkuID > 0 {
			skuCode = reader.SkuUpstreamCode(ctx, subsiteID, it.SkuID)
			if skuCode == "" {
				return fmt.Errorf("supply.STOCK_UNAVAILABLE: 商品「%s」缺少上游规格标识", p.Name)
			}
		}
		available, err := stock(p.UpstreamSourceID, p.UpstreamProductCode, skuCode, int(it.Quantity))
		if err != nil {
			if errors.Is(err, supplyport.ErrUpstreamCurrency) {
				return err
			}
			return fmt.Errorf("supply.STOCK_UNAVAILABLE: 商品「%s」暂时无法确认库存，请稍后重试", p.Name)
		}
		if !available {
			return fmt.Errorf("商品「%s」上游库存不足: %w", p.Name, supplyport.ErrUpstreamNoStock)
		}
	}
	return nil
}

// Refund 向上游传导退款（acg_faka 等不支持 → ErrRefundNotSupported）。
func (g *Gateway) Refund(ctx context.Context, connectionID uint64, upstreamOrderID string) error {
	a, err := g.adapterFor(ctx, connectionID)
	if err != nil {
		return err
	}
	err = a.RefundOrder(ctx, upstreamOrderID)
	if errors.Is(err, adapter.ErrNotSupported) {
		return supplyport.ErrRefundNotSupported
	}
	return err
}

// submitCallbackURL 回调地址决策：请求显式指定 > 连接配置 callback_url（运营在
// 渠道管理里登记的本站公网回调地址； E 提交时自动携带给上游）。
func (g *Gateway) submitCallbackURL(ctx context.Context, connectionID uint64, explicit string) string {
	if explicit != "" {
		return explicit
	}
	conn, err := g.repo.GetConnection(ctx, connectionID)
	if err != nil {
		return ""
	}
	return conn.CallbackURL
}
