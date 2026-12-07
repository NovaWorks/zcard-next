package plugin

import (
	"context"
	"maps"
	"slices"
	"time"

	"github.com/NovaWorks/zcard-next/server/internal/data/ent"
	auditport "github.com/NovaWorks/zcard-next/server/internal/mods/audit/port"
	"github.com/NovaWorks/zcard-next/server/internal/mods/plugin/port"
	"github.com/go-kratos/kratos/v3/errors"
)

// 获取意向的存储：plugin_market 分组的 acquisitions 设置键，与绑定状态同用 repo.marketMu。

func (r *Repo) readAcquisitions(ctx context.Context) ([]acquisition, error) {
	var out []acquisition
	if e := r.marketSetting(ctx, acquisitionKey, &out); e != nil {
		if ent.IsNotFound(e) {
			return nil, nil
		}
		return nil, e
	}
	return out, nil
}

// putAcquisition 写入一条意向（同编号替换），顺带清理过期超过保留期的记录。
func (r *Repo) putAcquisition(ctx context.Context, a acquisition, now time.Time) error {
	r.marketMu.Lock()
	defer r.marketMu.Unlock()
	items, e := r.readAcquisitions(ctx)
	if e != nil {
		return e
	}
	kept := items[:0]
	replaced := false
	for _, it := range items {
		if it.ID == a.ID {
			kept = append(kept, a)
			replaced = true
		} else if now.Unix() < it.ExpiresAt+int64(acquisitionRetention/time.Second) {
			kept = append(kept, it)
		}
	}
	if !replaced {
		if len(kept) >= maxAcquisitions {
			// 先腾出最早的已结束记录；全是进行中的就拒绝。
			i := slices.IndexFunc(kept, func(it acquisition) bool { return acquisitionTerminal(it.Phase) })
			if i < 0 {
				return errors.Conflict("plugin.ACQUISITION_LIMIT", "进行中的获取意向过多，请先完成或等待过期")
			}
			kept = slices.Delete(kept, i, i+1)
		}
		kept = append(kept, a)
	}
	return r.putMarketSetting(ctx, acquisitionKey, kept)
}

func (r *Repo) getAcquisition(ctx context.Context, id string) (acquisition, error) {
	r.marketMu.Lock()
	defer r.marketMu.Unlock()
	items, e := r.readAcquisitions(ctx)
	if e != nil {
		return acquisition{}, e
	}
	for _, it := range items {
		if it.ID == id {
			return it, nil
		}
	}
	return acquisition{}, errors.NotFound("plugin.ACQUISITION_NOT_FOUND", "获取意向不存在或已清理")
}

func acquisitionTerminal(phase string) bool {
	return phase == acqEnabled || phase == acqExpired || phase == acqFailed || phase == acqNeedsConfirmation
}

// auditAcquisition 写意向审计；extra 是个别动作的附加元数据（如自动确认绑定到的账户），不得含配对码与随机数。
func (r *Repo) auditAcquisition(ctx context.Context, actor port.Actor, action string, a acquisition, extra ...map[string]any) {
	if r.audit == nil {
		return
	}
	md := map[string]any{"intent_id": a.ID, "plugin_id": a.PluginID, "version": a.Version, "kind": a.Kind, "initiator_id": a.InitiatorID, "phase": a.Phase}
	if a.Reason != "" {
		md["reason"] = a.Reason
	}
	for _, x := range extra {
		maps.Copy(md, x)
	}
	r.audit.Security(ctx, auditport.SecurityEntry{ActorType: actorType(actor), ActorID: actor.AdminID, Action: action, Metadata: md})
}
