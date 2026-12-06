package data

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/NovaWorks/zcard-next/server/internal/data/ent"
	"github.com/NovaWorks/zcard-next/server/internal/platform/db"
)

type transactionMode struct {
	owner     *Data
	isolation sql.IsolationLevel
}
type transactionModeKey struct{}

// PurchaseTx gives all membership reads one snapshot. Callers acquire product
// locks before consistent reads; SQLite callers acquire a write lock first.
func PurchaseTx(ctx context.Context, d *Data, fn func(context.Context) error) error {
	return isolatedTx(ctx, d, sql.LevelRepeatableRead, fn)
}

// RuleWriteTx reads references after waiting for their level/product locks.
func RuleWriteTx(ctx context.Context, d *Data, fn func(context.Context) error) error {
	return isolatedTx(ctx, d, sql.LevelReadCommitted, fn)
}
func isolatedTx(ctx context.Context, d *Data, level sql.IsolationLevel, fn func(context.Context) error) error {
	if _, ok := ctx.Value(txKey{}).(*ent.Tx); ok {
		mode, ok := ctx.Value(transactionModeKey{}).(transactionMode)
		if !ok || mode.owner != d || mode.isolation != level {
			return fmt.Errorf("incompatible nested plugin transaction")
		}
		return fn(ctx)
	}
	opts := &sql.TxOptions{Isolation: level}
	if d.Dialect == db.SQLite {
		opts.Isolation = sql.LevelDefault
	}
	tx, err := d.Client.BeginTx(ctx, opts)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	ctx = context.WithValue(ctx, txKey{}, tx)
	ctx = context.WithValue(ctx, transactionModeKey{}, transactionMode{d, level})
	if err := fn(ctx); err != nil {
		return err
	}
	return tx.Commit()
}

// RecordTx 插件记录写事务（读已提交）。调用方先锁用量行再写记录；
// 遇到死锁、锁等待超时或 SQLite 忙时整体重试，最多 3 次。
func RecordTx(ctx context.Context, d *Data, fn func(context.Context) error) error {
	if _, nested := ctx.Value(txKey{}).(*ent.Tx); nested {
		return RuleWriteTx(ctx, d, fn)
	}
	var err error
	for attempt := 0; attempt < 3; attempt++ {
		if err = RuleWriteTx(ctx, d, fn); err == nil || !purchaseRetryable(err) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Duration(attempt+1) * 10 * time.Millisecond):
		}
	}
	return err
}
