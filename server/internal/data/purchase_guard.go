package data

import (
	"context"
	"errors"
	"sort"
	"time"

	"github.com/NovaWorks/zcard-next/server/internal/data/ent"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/pluginrequirement"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/product"
	"github.com/NovaWorks/zcard-next/server/internal/platform/db"
	kerrors "github.com/go-kratos/kratos/v3/errors"
	"github.com/go-sql-driver/mysql"
	"github.com/jackc/pgx/v5/pgconn"
)

// LockPurchaseProducts serializes first-rule insertion with purchase admission.
// A maintenance-locked product remains purchasable. Do not use GuardProductWrite.
func LockPurchaseProducts(ctx context.Context, d *Data, subsite uint64, ids []uint64) error {
	sorted := append([]uint64(nil), ids...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	c := Client(ctx, d)
	for i, id := range sorted {
		if i > 0 && sorted[i-1] == id {
			continue
		}
		if d.Dialect == db.SQLite {
			if _, err := c.Product.Update().Where(product.ID(id), product.SubsiteID(subsite)).AddPluginRuleRevision(0).Save(ctx); err != nil {
				return err
			}
		}
		q := c.Product.Query().Where(product.ID(id), product.SubsiteID(subsite))
		if d.Dialect != db.SQLite {
			q.ForUpdate()
		}
		if _, err := q.Only(ctx); err != nil {
			return err
		}
	}
	return nil
}

// HasPurchaseRequirementsLocked 在已持有商品行锁后以锁定读读取必需要求，
// 可重复读事务中也能看到等锁期间已提交的规则。
func HasPurchaseRequirementsLocked(ctx context.Context, d *Data, subsite uint64, ids []uint64) (bool, error) {
	q := Client(ctx, d).PluginRequirement.Query().Where(pluginrequirement.SubsiteID(subsite), pluginrequirement.ProductIDIn(ids...), pluginrequirement.Required(true)).Limit(1)
	if d.Dialect != db.SQLite {
		q.ForShare()
	}
	rows, err := q.All(ctx)
	return len(rows) > 0, err
}

// HasPurchaseRequirements 判断商品是否存在必需的插件门禁；缺失注入时只有可靠读到“无要求”才允许走旧路径。
func HasPurchaseRequirements(ctx context.Context, d *Data, subsite uint64, ids []uint64) (bool, error) {
	return Client(ctx, d).PluginRequirement.Query().Where(pluginrequirement.SubsiteID(subsite), pluginrequirement.ProductIDIn(ids...), pluginrequirement.Required(true)).Exist(ctx)
}

func PurchaseRetry(ctx context.Context, d *Data, fn func(context.Context) error) error {
	if _, nested := ctx.Value(txKey{}).(*ent.Tx); nested {
		return PurchaseTx(ctx, d, fn)
	}
	var err error
	for attempt := 0; attempt < 3; attempt++ {
		if err = PurchaseTx(ctx, d, fn); err == nil || !purchaseRetryable(err) {
			return err
		}
		if attempt < 2 {
			timer := time.NewTimer(time.Duration(attempt+1) * 10 * time.Millisecond)
			select {
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			case <-timer.C:
			}
		}
	}
	return kerrors.Conflict("order.CONCURRENT_UPDATE", "交易状态已变化，请重试")
}
func purchaseRetryable(err error) bool {
	var pg *pgconn.PgError
	if errors.As(err, &pg) {
		return pg.Code == "40001" || pg.Code == "40P01"
	}
	var my *mysql.MySQLError
	if errors.As(err, &my) {
		return my.Number == 1213 || my.Number == 1205
	}
	var sq interface{ Code() int }
	if errors.As(err, &sq) {
		return sq.Code()&255 == 5 || sq.Code()&255 == 6
	}
	return false
}
