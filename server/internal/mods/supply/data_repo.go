package supply

// 货源连接仓储（）：连接 CRUD（凭据 AES-GCM 加解密）、映射规则 CRUD、
// 同步任务 CRUD（进度/心跳/取消）。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	entsql "entgo.io/ent/dialect/sql"
	"github.com/NovaWorks/zcard-next/server/internal/data"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/procurementorder"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/product"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/supplyconnection"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/supplymapping"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/supplysynctask"
	"github.com/NovaWorks/zcard-next/server/internal/mods/supply/adapter"
	"github.com/NovaWorks/zcard-next/server/internal/platform/crypto"
	kerrors "github.com/go-kratos/kratos/v3/errors"
)

// ErrNotFound 记录不存在（404 语义）。
var ErrNotFound = errors.New("supply: 记录不存在")

// ErrHasMappings 连接存在映射，禁止删除。
var ErrHasMappings = errors.New("supply: 连接存在映射，禁止删除")

// SupplyRepoImpl 货源仓储实现。
type SupplyRepoImpl struct {
	data *data.Data
	box  *crypto.Box // ZCARD_DATA_KEY（凭据加密）
}

// NewSupplyRepoImpl 构造。
func NewSupplyRepoImpl(d *data.Data, box *crypto.Box) *SupplyRepoImpl {
	return &SupplyRepoImpl{data: d, box: box}
}

// entClient 取 ent client（同步服务等非 data*.go 文件经此访问；事务上下文自动携带）。
func (r *SupplyRepoImpl) entClient(ctx context.Context) *ent.Client {
	return data.Client(ctx, r.data)
}

// credAAD 凭据加密 AAD（按连接稳定标识绑定，防密文换库）。
func credAAD(driver string, baseURL string) []byte {
	return []byte("supply_connection:" + driver + ":" + baseURL)
}

// SealCredentials 加密凭据 JSON。
func (r *SupplyRepoImpl) SealCredentials(driver, baseURL, credsJSON string) ([]byte, error) {
	enc, err := r.box.Seal([]byte(credsJSON), credAAD(driver, baseURL))
	if err != nil {
		return nil, fmt.Errorf("supply: 凭据加密失败: %w", err)
	}
	return enc, nil
}

// OpenCredentials 解密凭据 JSON（失败 → 提示重配，列表永不因此 500）。
func (r *SupplyRepoImpl) OpenCredentials(conn *ent.SupplyConnection) (string, error) {
	// Legacy direct-provider rows cannot bypass the open-source ZCard boundary.
	if !publicSupplyDriver(conn.Driver) {
		return "", kerrors.BadRequest("supply.DRIVER_UNAVAILABLE", "请通过 ZCard 供货版接入服务渠道")
	}
	plain, err := r.box.Open(conn.Credentials, credAAD(conn.Driver, conn.BaseURL))
	if err != nil {
		return "", fmt.Errorf("%w: %w", adapter.ErrCredentialsInvalid, err)
	}
	return string(plain), nil
}

// ── 连接 CRUD ──────────────────────────────────────────────

// CreateConnection 创建连接（base_url SSRF 校验在 service 层）。
func (r *SupplyRepoImpl) createConnection(ctx context.Context, conn *ent.SupplyConnection) (*ent.SupplyConnection, error) {
	return data.Client(ctx, r.data).SupplyConnection.Create().
		SetName(conn.Name).
		SetDriver(conn.Driver).
		SetBaseURL(conn.BaseURL).
		SetCredentials(conn.Credentials).
		SetStatus(supplyconnection.Status(conn.Status)).
		SetCallbackURL(conn.CallbackURL).
		SetRetryMax(conn.RetryMax).
		SetRetryIntervals(conn.RetryIntervals).
		SetExchangeRate(conn.ExchangeRate).
		SetPriceMarkupPercent(conn.PriceMarkupPercent).
		SetPriceMarkupAmount(conn.PriceMarkupAmount).
		SetPriceRoundingMode(supplyconnection.PriceRoundingMode(conn.PriceRoundingMode)).
		SetAutoSyncPrice(conn.AutoSyncPrice).
		SetStockMode(supplyconnection.StockMode(conn.StockMode)).
		SetSettings(conn.Settings).
		Save(ctx)
}

// ConnectionUpdate preserves omitted pricing fields, including explicit zero and false.
type ConnectionUpdate struct {
	*ent.SupplyConnection
	ExchangeRate       *float64
	PriceMarkupPercent *float64
	PriceMarkupAmount  *int64
	AutoSyncPrice      *bool
}

func (r *SupplyRepoImpl) UpdateConnection(ctx context.Context, id uint64, upd *ConnectionUpdate) (*ent.SupplyConnection, error) {
	var result *ent.SupplyConnection
	err := data.Tx(ctx, r.data, func(ctx context.Context) error {
		c := data.Client(ctx, r.data)
		if upd.BaseURL != "" {
			if err := c.SupplyConnection.UpdateOneID(id).AddRetryMax(0).Exec(ctx); err != nil {
				return err
			}
			current, err := c.SupplyConnection.Get(ctx, id)
			if err != nil {
				return err
			}
			if current.BaseURL != upd.BaseURL {
				if err := data.GuardSMSConnection(ctx, c, id); err != nil {
					return err
				}
			}
		}
		q := c.SupplyConnection.UpdateOneID(id)
		if upd.Name != "" {
			q.SetName(upd.Name)
		}
		if upd.BaseURL != "" {
			q.SetBaseURL(upd.BaseURL)
		}
		if upd.CallbackURL != "" {
			q.SetCallbackURL(upd.CallbackURL)
		}
		if upd.RetryMax != 0 {
			q.SetRetryMax(upd.RetryMax)
		}
		if upd.RetryIntervals != "" {
			q.SetRetryIntervals(upd.RetryIntervals)
		}
		if upd.ExchangeRate != nil {
			q.SetExchangeRate(*upd.ExchangeRate)
		}
		if upd.PriceMarkupPercent != nil {
			q.SetPriceMarkupPercent(*upd.PriceMarkupPercent)
		}
		if upd.PriceMarkupAmount != nil {
			q.SetPriceMarkupAmount(*upd.PriceMarkupAmount)
		}
		if upd.AutoSyncPrice != nil {
			q.SetAutoSyncPrice(*upd.AutoSyncPrice)
		}
		if upd.PriceRoundingMode != "" {
			q.SetPriceRoundingMode(upd.PriceRoundingMode)
		}
		if upd.StockMode != "" {
			q.SetStockMode(upd.StockMode)
		}
		if upd.Status != "" {
			q.SetStatus(upd.Status)
		}
		if upd.Settings != nil {
			q.SetSettings(upd.Settings)
		}
		var err error
		result, err = q.Save(ctx)
		return err
	})
	return result, err
}

// UpdateCredentials 更新凭据（单独入口，避免全量更新误写密文）。
func (r *SupplyRepoImpl) UpdateCredentials(ctx context.Context, id uint64, driver, baseURL, credsJSON string) error {
	enc, err := r.SealCredentials(driver, baseURL, credsJSON)
	if err != nil {
		return err
	}
	return data.Tx(ctx, r.data, func(ctx context.Context) error {
		c := data.Client(ctx, r.data)
		if err := c.SupplyConnection.UpdateOneID(id).AddRetryMax(0).Exec(ctx); err != nil {
			return err
		}
		if err := data.GuardSMSConnection(ctx, c, id); err != nil {
			return err
		}
		return c.SupplyConnection.UpdateOneID(id).SetCredentials(enc).Exec(ctx)
	})
}

// DeleteConnection 删除连接（存在映射时拒绝）。
func (r *SupplyRepoImpl) DeleteConnection(ctx context.Context, id uint64) error {
	return data.Tx(ctx, r.data, func(ctx context.Context) error {
		c := data.Client(ctx, r.data)
		if err := c.SupplyConnection.UpdateOneID(id).AddRetryMax(0).Exec(ctx); err != nil {
			if ent.IsNotFound(err) {
				return ErrNotFound
			}
			return err
		}
		if err := data.GuardSMSConnection(ctx, c, id); err != nil {
			return err
		}
		if running, err := r.HasRunningTask(ctx, id); err != nil {
			return err
		} else if running {
			return fmt.Errorf("货源仍有未完成任务，请先停止任务后再删除")
		}
		n, err := c.SupplyMapping.Query().Where(supplymapping.ConnectionID(id)).Count(ctx)
		if err != nil {
			return err
		}
		if n > 0 {
			return ErrHasMappings
		}
		if err := guardSupplyRemoval(ctx, c, c.Product.Query().Where(product.UpstreamSourceID(id)), id); err != nil {
			return err
		}
		return c.SupplyConnection.DeleteOneID(id).Exec(ctx)
	})
}

// GetConnection 连接详情（含凭据密文列，调用方注意脱敏）。
func (r *SupplyRepoImpl) GetConnection(ctx context.Context, id uint64) (*ent.SupplyConnection, error) {
	conn, err := data.Client(ctx, r.data).SupplyConnection.Get(ctx, id)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return conn, nil
}

// ListConnections 连接列表。
func (r *SupplyRepoImpl) ListConnections(ctx context.Context, page, pageSize int) ([]*ent.SupplyConnection, int, error) {
	q := data.Client(ctx, r.data).SupplyConnection.Query().Order(ent.Desc(supplyconnection.FieldID))
	total, err := q.Count(ctx)
	if err != nil {
		return nil, 0, err
	}
	conns, err := q.Offset((page - 1) * pageSize).Limit(pageSize).All(ctx)
	return conns, total, err
}

// ListActiveConnections 全部 active 连接（探活/巡检用）。
func (r *SupplyRepoImpl) ListActiveConnections(ctx context.Context) ([]*ent.SupplyConnection, error) {
	return data.Client(ctx, r.data).SupplyConnection.Query().
		Where(supplyconnection.StatusEQ(supplyconnection.StatusActive)).
		Order(ent.Asc(supplyconnection.FieldID)).
		All(ctx)
}

// UpdatePingResult 记录探活结果（含 settings 内累计统计：成功率/平均延迟）。
func (r *SupplyRepoImpl) UpdatePingResult(ctx context.Context, id uint64, ok bool, latencyMs int64, balance int64, errMsg string) error {
	conn, err := r.GetConnection(ctx, id)
	if err != nil {
		return err
	}
	settings := conn.Settings
	if settings == nil {
		settings = map[string]any{}
	}
	hist, _ := settings["ping_history"].(map[string]any)
	if hist == nil {
		hist = map[string]any{"ok": int64(0), "fail": int64(0), "total_latency_ms": int64(0)}
	}
	if ok {
		hist["ok"] = toInt64(hist["ok"]) + 1
	} else {
		hist["fail"] = toInt64(hist["fail"]) + 1
	}
	hist["total_latency_ms"] = toInt64(hist["total_latency_ms"]) + latencyMs
	settings["ping_history"] = hist

	now := time.Now().UTC()
	upd := data.Client(ctx, r.data).SupplyConnection.UpdateOneID(id).
		SetLastPingAt(now).
		SetLastPingOk(ok).
		SetSettings(settings)
	if ok {
		upd.SetBalanceCache(balance)
		upd.ClearLastError()
	} else if errMsg != "" {
		upd.SetLastError(errMsg)
	}
	_, err = upd.Save(ctx)
	return err
}

func toInt64(v any) int64 {
	switch x := v.(type) {
	case int64:
		return x
	case float64:
		return int64(x)
	case int:
		return int64(x)
	}
	return 0
}

// ── 映射 CRUD ──────────────────────────────────────────────

// UpsertMapping 用原生 upsert 更新映射元数据；库存观测按查询开始时间
// 单独写入，避免同步/调价覆盖并发查询得到的较新库存。
func (r *SupplyRepoImpl) UpsertMapping(ctx context.Context, m *ent.SupplyMapping) error {
	create := data.Client(ctx, r.data).SupplyMapping.Create().
		SetConnectionID(m.ConnectionID).SetUpstreamCategory(m.UpstreamCategory).
		SetLocalCategoryID(m.LocalCategoryID).SetUpstreamProduct(m.UpstreamProduct).
		SetLocalProductID(m.LocalProductID).SetUpstreamSku(m.UpstreamSku).
		SetLocalSkuID(m.LocalSkuID).SetUpStock(m.UpStock).SetPricingOverride(m.PricingOverride)
	// Conflict updates must not copy a stale in-memory stock snapshot back over a
	// concurrent lookup. Price/category-only writes never refresh stock age.
	err := create.OnConflict(entsql.ConflictColumns(supplymapping.FieldConnectionID, supplymapping.FieldUpstreamProduct, supplymapping.FieldUpstreamSku)).
		Update(func(u *ent.SupplyMappingUpsert) {
			u.UpdateUpstreamCategory().UpdateLocalCategoryID().UpdateLocalProductID().UpdateLocalSkuID().UpdatePricingOverride().UpdateUpdatedAt()
		}).Exec(ctx)
	if err != nil {
		return err
	}
	if !m.StockCheckedAt.IsZero() {
		return r.recordStock(ctx, m.ConnectionID, m.UpstreamProduct, m.UpstreamSku, m.UpStock, m.StockCheckedAt)
	}
	return nil
}

// ListMappings 映射列表（按连接过滤）。
func (r *SupplyRepoImpl) ListMappings(ctx context.Context, connectionID uint64, page, pageSize int) ([]*ent.SupplyMapping, int, error) {
	q := data.Client(ctx, r.data).SupplyMapping.Query().Order(ent.Desc(supplymapping.FieldID))
	if connectionID > 0 {
		q = q.Where(supplymapping.ConnectionID(connectionID))
	}
	total, err := q.Count(ctx)
	if err != nil {
		return nil, 0, err
	}
	ms, err := q.Offset((page - 1) * pageSize).Limit(pageSize).All(ctx)
	return ms, total, err
}

// DeleteMapping removes an unused mapping without changing products or order history.
func (r *SupplyRepoImpl) DeleteMapping(ctx context.Context, id uint64) error {
	err := data.Tx(ctx, r.data, func(ctx context.Context) error {
		c := data.Client(ctx, r.data)
		m, err := c.SupplyMapping.Get(ctx, id)
		if err != nil {
			return err
		}
		if err := c.SupplyConnection.UpdateOneID(m.ConnectionID).AddRetryMax(0).Exec(ctx); err != nil && !ent.IsNotFound(err) {
			return err
		}
		m, err = c.SupplyMapping.Get(ctx, id)
		if err != nil {
			return err
		}
		if running, err := r.HasRunningTask(ctx, m.ConnectionID); err != nil {
			return err
		} else if running {
			return kerrors.Conflict("supply.TASK_RUNNING", "货源仍有未完成任务，请先停止任务后再解绑")
		}
		products := c.Product.Query().Where(product.Or(
			product.ID(m.LocalProductID),
			product.And(product.UpstreamSourceID(m.ConnectionID), product.UpstreamProductCode(m.UpstreamProduct)),
		))
		if err := guardSupplyRemoval(ctx, c, products, m.ConnectionID); err != nil {
			return err
		}
		return c.SupplyMapping.DeleteOneID(id).Exec(ctx)
	})
	if err != nil && ent.IsNotFound(err) {
		return ErrNotFound
	}
	return err
}

func guardSupplyRemoval(ctx context.Context, c *ent.Client, products *ent.ProductQuery, connectionID uint64) error {
	active, err := products.Where(product.StatusGTE(0), product.Or(product.StatusGT(0), product.AutoListing(true))).Exist(ctx)
	if err != nil {
		return err
	}
	if active {
		return kerrors.Conflict("supply.PRODUCTS_ACTIVE", "仍有关联商品在售或启用自动上架，请先下架并关闭自动上架")
	}
	pending, err := c.ProcurementOrder.Query().Where(procurementorder.ConnectionID(connectionID),
		procurementorder.StatusIn(procurementorder.StatusPending, procurementorder.StatusSubmitted,
			procurementorder.StatusPolling, procurementorder.StatusRefunding, procurementorder.StatusManual)).Exist(ctx)
	if err != nil {
		return err
	}
	if pending {
		return kerrors.Conflict("supply.PROCUREMENT_PENDING", "货源仍有待处理采购，请先完成处理")
	}
	return nil
}

// GetMapping 按上游键查映射（同步 upsert 判据）。
func (r *SupplyRepoImpl) GetMapping(ctx context.Context, connectionID uint64, upstreamProduct, upstreamSku string) (*ent.SupplyMapping, error) {
	m, err := data.Client(ctx, r.data).SupplyMapping.Query().
		Where(
			supplymapping.ConnectionID(connectionID),
			supplymapping.UpstreamProductEQ(upstreamProduct),
			supplymapping.UpstreamSkuEQ(upstreamSku),
		).
		First(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return m, nil
}

// ── 节奏器状态（ S2）────────────────────────────────

// UpdateRateState 仅写节奏器持久状态（rate_state JSON）。
func (r *SupplyRepoImpl) UpdateRateState(ctx context.Context, id uint64, state map[string]any) error {
	_, err := data.Client(ctx, r.data).SupplyConnection.UpdateOneID(id).
		SetRateState(state).Save(ctx)
	return err
}

// TripRateLimit 熔断：冷却截止 + 状态 + last_error。
func (r *SupplyRepoImpl) TripRateLimit(ctx context.Context, id uint64, until time.Time, state map[string]any, lastErr string) error {
	upd := data.Client(ctx, r.data).SupplyConnection.UpdateOneID(id).
		SetRateLimitUntil(until).
		SetRateState(state)
	if lastErr != "" {
		upd.SetLastError(lastErr)
	}
	_, err := upd.Save(ctx)
	return err
}

// ClearRateLimit 解除熔断（半开探测成功后；同时清 last_error）。
func (r *SupplyRepoImpl) ClearRateLimit(ctx context.Context, id uint64) error {
	_, err := data.Client(ctx, r.data).SupplyConnection.UpdateOneID(id).
		ClearRateLimitUntil().
		ClearLastError().
		Save(ctx)
	return err
}

// ── 同步任务 ──────────────────────────────────────────────

// CreateSyncTask 创建同步任务（pending）。
func (r *SupplyRepoImpl) CreateSyncTask(ctx context.Context, connectionID uint64, mode, scope string, forceReprice bool) (*ent.SupplySyncTask, error) {
	return data.Client(ctx, r.data).SupplySyncTask.Create().
		SetConnectionID(connectionID).
		SetMode(mode).
		SetScope(scope).
		SetForceReprice(forceReprice).
		SetStatus(supplysynctask.StatusPending).
		Save(ctx)
}

// GetSyncTask 任务详情。
func (r *SupplyRepoImpl) GetSyncTask(ctx context.Context, id uint64) (*ent.SupplySyncTask, error) {
	t, err := data.Client(ctx, r.data).SupplySyncTask.Get(ctx, id)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return t, nil
}

// ListSyncTasks 任务列表。
func (r *SupplyRepoImpl) ListSyncTasks(ctx context.Context, connectionID uint64, page, pageSize int) ([]*ent.SupplySyncTask, int, error) {
	q := data.Client(ctx, r.data).SupplySyncTask.Query().Order(ent.Desc(supplysynctask.FieldID))
	if connectionID > 0 {
		q = q.Where(supplysynctask.ConnectionID(connectionID))
	}
	total, err := q.Count(ctx)
	if err != nil {
		return nil, 0, err
	}
	ts, err := q.Offset((page - 1) * pageSize).Limit(pageSize).All(ctx)
	return ts, total, err
}

// TaskProgress 同步进度快照（心跳/统计/取消检查的落库单元）。
type TaskProgress struct {
	Stage         string
	Page          int
	Processed     int32
	Created       int32
	Updated       int32
	PriceUpdated  int32
	ManualSkipped int32
	Hidden        int32
	Deleted       int32
}

// TouchTask 心跳 + 进度（cancel_requested_at 已置则返回 true 表示应停止）。
func (r *SupplyRepoImpl) TouchTask(ctx context.Context, id uint64, p TaskProgress) (cancelRequested bool, err error) {
	task, err := r.GetSyncTask(ctx, id)
	if err != nil {
		return false, err
	}
	now := time.Now().UTC()
	upd := data.Client(ctx, r.data).SupplySyncTask.UpdateOneID(id).
		SetHeartbeatAt(now).
		SetProcessedCount(task.ProcessedCount + p.Processed).
		SetCreatedCount(task.CreatedCount + p.Created).
		SetUpdatedCount(task.UpdatedCount + p.Updated).
		SetPriceUpdatedCount(task.PriceUpdatedCount + p.PriceUpdated).
		SetManualSkippedCount(task.ManualSkippedCount + p.ManualSkipped).
		SetHiddenCount(task.HiddenCount + p.Hidden).
		SetDeletedCount(task.DeletedCount + p.Deleted)
	if p.Stage != "" {
		upd.SetCurrentStage(p.Stage)
	}
	if p.Page > 0 {
		upd.SetCurrentPage(int32(p.Page))
	}
	if !task.CancelRequestedAt.IsZero() {
		return true, nil
	}
	_, err = upd.Save(ctx)
	return false, err
}

// SetTaskProcessing 任务开工（pending → processing，记 started_at）。
func (r *SupplyRepoImpl) SetTaskProcessing(ctx context.Context, id uint64, total int32) error {
	task, err := r.GetSyncTask(ctx, id)
	if err != nil {
		return err
	}
	update := data.Client(ctx, r.data).SupplySyncTask.UpdateOneID(id).
		SetStatus(supplysynctask.StatusProcessing).
		SetErrorCode("").SetErrorContext("").
		ClearFinishedAt().SetCurrentStage("").SetCurrentPage(0).
		SetStartedAt(time.Now().UTC()).
		SetTotalCount(total)
	if task.Scope != ScopeImport {
		update.SetProcessedCount(0).SetCreatedCount(0).SetUpdatedCount(0).
			SetPriceUpdatedCount(0).SetManualSkippedCount(0).SetHiddenCount(0).SetDeletedCount(0)
	}
	_, err = update.Save(ctx)
	return err
}

// FinishTask 任务终态（done/failed/canceled + 统计 + finished_at）。
func (r *SupplyRepoImpl) FinishTask(ctx context.Context, id uint64, status supplysynctask.Status, errorCode, errorContext string) error {
	upd := data.Client(ctx, r.data).SupplySyncTask.UpdateOneID(id).
		SetStatus(status).
		SetErrorCode(errorCode).
		SetErrorContext(errorContext).
		SetFinishedAt(time.Now().UTC())
	_, err := upd.Save(ctx)
	return err
}

// ResetTaskPending 重置任务为 pending（失败自动重试用；清心跳与取消标志）。
func (r *SupplyRepoImpl) ResetTaskPending(ctx context.Context, id uint64) error {
	_, err := data.Client(ctx, r.data).SupplySyncTask.UpdateOneID(id).
		SetStatus(supplysynctask.StatusPending).
		ClearHeartbeatAt().
		ClearCancelRequestedAt().
		Save(ctx)
	return err
}

// RequestCancel 请求取消（分批间检查标志）。
func (r *SupplyRepoImpl) RequestCancel(ctx context.Context, id uint64) (*ent.SupplySyncTask, error) {
	task, err := r.GetSyncTask(ctx, id)
	if err != nil {
		return nil, err
	}
	if !task.CancelRequestedAt.IsZero() {
		return task, nil
	}
	return data.Client(ctx, r.data).SupplySyncTask.UpdateOneID(id).
		SetCancelRequestedAt(time.Now().UTC()).
		Save(ctx)
}

// LoadTaskProgress 读取任务当前统计（取消检查 + 进度读取）。
func (r *SupplyRepoImpl) LoadTaskProgress(ctx context.Context, id uint64) (*ent.SupplySyncTask, error) {
	return r.GetSyncTask(ctx, id)
}

// ── 调度（ S3）───────────────────────────────────────

// HasRunningTask 连接是否存在未完结同步任务（pending/processing；调度防重入）。
func (r *SupplyRepoImpl) HasRunningTask(ctx context.Context, connectionID uint64) (bool, error) {
	n, err := data.Client(ctx, r.data).SupplySyncTask.Query().
		Where(
			supplysynctask.ConnectionID(connectionID),
			supplysynctask.StatusIn(supplysynctask.StatusPending, supplysynctask.StatusProcessing),
		).
		Count(ctx)
	return n > 0, err
}

// TouchScopeAnchor 写 scope 调度锚点列（派发定时任务时回写）。
func (r *SupplyRepoImpl) TouchScopeAnchor(ctx context.Context, id uint64, scope string) error {
	now := time.Now().UTC()
	upd := data.Client(ctx, r.data).SupplyConnection.UpdateOneID(id)
	switch scope {
	case ScopeCollect:
		upd.SetLastCollectAt(now)
	case ScopePrice:
		upd.SetLastPriceSyncAt(now)
	case ScopeStatus, ScopeListing:
		upd.SetLastStatusSyncAt(now)
	default:
		return nil
	}
	_, err := upd.Save(ctx)
	return err
}

// ListStaleProcessing 心跳超时的 processing 任务（看门狗 reapStale；
// 心跳为零的用 started_at 判定——刚开工尚未打第一次心跳的任务不会误伤）。
func (r *SupplyRepoImpl) ListStaleProcessing(ctx context.Context, staleBefore time.Time) ([]*ent.SupplySyncTask, error) {
	rows, err := data.Client(ctx, r.data).SupplySyncTask.Query().
		Where(supplysynctask.StatusEQ(supplysynctask.StatusProcessing)).
		All(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]*ent.SupplySyncTask, 0, 4)
	for _, t := range rows {
		anchor := t.HeartbeatAt
		if anchor.IsZero() {
			anchor = t.StartedAt
		}
		if !anchor.IsZero() && anchor.Before(staleBefore) {
			out = append(out, t)
		}
	}
	return out, nil
}

// parseRetryIntervals 解析 retry_intervals JSON 数组（秒）。
func parseRetryIntervals(s string) []int {
	if s == "" {
		return nil
	}
	var out []int
	if err := json.Unmarshal([]byte(s), &out); err != nil {
		return nil
	}
	return out
}

func (r *SupplyRepoImpl) CreateConnection(ctx context.Context, conn *ent.SupplyConnection) (out *ent.SupplyConnection, err error) {
	err = data.CurrencyTx(ctx, r.data, func(ctx context.Context) error { var e error; out, e = r.createConnection(ctx, conn); return e })
	return out, err
}
