package plugin

import (
	"context"

	"entgo.io/ent/dialect/sql"

	"github.com/NovaWorks/zcard-next/server/internal/data"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/orderitem"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/predicate"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/procurementorder"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/supplyconnection"
)

// driverPrefix 是渠道 driver 字段里插件驱动的前缀，后接插件 ID。
const driverPrefix = "plugin:"

// DriverConnection 是使用某个插件驱动的货源渠道。
type DriverConnection struct {
	ID   uint64 `json:"id,string"`
	Name string `json:"name"`
}

// openProcurementStatuses 是无条件算作未完结的采购单状态；manual 另看订单项，见 openProcurement。
var openProcurementStatuses = []procurementorder.Status{
	procurementorder.StatusPending, procurementorder.StatusSubmitted, procurementorder.StatusPolling,
	procurementorder.StatusRefunding,
}

// openProcurement 是未完结采购单的条件。manual 只有“人工补发”一个出口，订单以退款了结后采购单仍停在 manual，
// 所以只有对应订单项尚未交付也尚未退款时才算未完结（口径同 fulfillment 的 ListPending）；找不到订单项的按未完结处理。
// 用按主键关联的 NOT EXISTS 逐单查订单项，不去物化全部已了结的订单项（订单量大时 NOT IN 子查询在 PostgreSQL 上会退化）。
func openProcurement() predicate.ProcurementOrder {
	itemUnsettled := func(s *sql.Selector) {
		t := sql.Table(orderitem.Table)
		s.Where(sql.NotExists(sql.Select(t.C(orderitem.FieldID)).From(t).Where(sql.And(
			sql.ColumnsEQ(t.C(orderitem.FieldID), s.C(procurementorder.FieldOrderItemID)),
			sql.In(t.C(orderitem.FieldFulfillmentStatus), "delivered", "refunded")))))
	}
	return procurementorder.Or(procurementorder.StatusIn(openProcurementStatuses...),
		procurementorder.And(procurementorder.StatusEQ(procurementorder.StatusManual), itemUnsettled))
}

func (r *Repo) hasPluginDriverConnections(ctx context.Context) (bool, error) {
	return data.Client(ctx, r.data).SupplyConnection.Query().Where(supplyconnection.DriverHasPrefix(driverPrefix)).Exist(ctx)
}

func (r *Repo) hasDriverConnections(ctx context.Context, pluginID string) (bool, error) {
	return data.Client(ctx, r.data).SupplyConnection.Query().Where(supplyconnection.Driver(driverPrefix + pluginID)).Exist(ctx)
}

func (r *Repo) driverConnections(ctx context.Context, pluginID string) ([]DriverConnection, error) {
	rows, err := data.Client(ctx, r.data).SupplyConnection.Query().Where(supplyconnection.Driver(driverPrefix+pluginID)).Order(ent.Asc(supplyconnection.FieldID)).Select(supplyconnection.FieldID, supplyconnection.FieldName).All(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]DriverConnection, 0, len(rows))
	for _, v := range rows {
		out = append(out, DriverConnection{ID: v.ID, Name: v.Name})
	}
	return out, nil
}

// openDriverOrders 返回该插件驱动的渠道下未完结采购单的总数，以及按 ID 升序的前 limit 个 ID。
func (r *Repo) openDriverOrders(ctx context.Context, pluginID string, limit int) (total int, ids []uint64, err error) {
	c := data.Client(ctx, r.data)
	conns, err := c.SupplyConnection.Query().Where(supplyconnection.Driver(driverPrefix + pluginID)).IDs(ctx)
	if err != nil || len(conns) == 0 {
		return 0, nil, err
	}
	q := c.ProcurementOrder.Query().Where(procurementorder.ConnectionIDIn(conns...), openProcurement())
	if total, err = q.Clone().Count(ctx); err != nil || total == 0 || limit <= 0 {
		return total, nil, err
	}
	ids, err = q.Order(ent.Asc(procurementorder.FieldID)).Limit(limit).IDs(ctx)
	return total, ids, err
}
