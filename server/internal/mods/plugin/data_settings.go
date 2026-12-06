package plugin

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/NovaWorks/zcard-next/server/internal/data"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/plugindata"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/setting"
	pc "github.com/NovaWorks/zcard-next/server/internal/platform/plugincontract"
)

// 插件设置存在 plugin_data 的一行里：subsite_id=0、entity_type="plugin"、entity_id=0、key="settings"，
// 全站一份（设计决定 2）；revision 是设置的代次，每次保存加一。
const (
	settingsEntity = "plugin"
	settingsKey    = "settings"
)

// settingsPayload 是落库的设置：普通字段存 JSON 值，敏感字段只存密文（AES-GCM，AAD 绑定插件 ID 与字段键）。
type settingsPayload struct {
	Values  map[string]json.RawMessage `json:"values"`
	Secrets map[string][]byte          `json:"secrets"`
}

// storedSettings 是读到的设置行；ID 为 0 表示还没有保存过。
type storedSettings struct {
	ID       uint64
	Revision int64
	settingsPayload
}

func (r *Repo) readSettings(ctx context.Context, pluginID string) (storedSettings, error) {
	out := storedSettings{settingsPayload: settingsPayload{Values: map[string]json.RawMessage{}, Secrets: map[string][]byte{}}}
	row, err := data.Client(ctx, r.data).PluginData.Query().Where(plugindata.PluginID(pluginID), plugindata.SubsiteID(0),
		plugindata.EntityType(settingsEntity), plugindata.EntityID(0), plugindata.Key(settingsKey)).Only(ctx)
	if ent.IsNotFound(err) {
		return out, nil
	}
	if err != nil {
		return out, err
	}
	if err = json.Unmarshal(row.Payload, &out.settingsPayload); err != nil || row.SchemaVersion != 1 {
		return out, contractError(pc.Unavailable, "invalid stored settings")
	}
	if out.Values == nil {
		out.Values = map[string]json.RawMessage{}
	}
	if out.Secrets == nil {
		out.Secrets = map[string][]byte{}
	}
	out.ID, out.Revision = row.ID, row.Revision
	return out, nil
}

// writeSettings 按代次比较并写入：expected 是读到的代次（0 表示还没有行），代次变了返回冲突。返回新代次。
func (r *Repo) writeSettings(ctx context.Context, pluginID string, expected int64, p settingsPayload) (int64, error) {
	raw, err := json.Marshal(p)
	if err != nil {
		return 0, err
	}
	c := data.Client(ctx, r.data)
	if expected == 0 {
		err = c.PluginData.Create().SetPluginID(pluginID).SetSubsiteID(0).SetEntityType(settingsEntity).SetEntityID(0).SetKey(settingsKey).
			SetPayload(raw).SetSchemaVersion(1).SetRevision(1).Exec(ctx)
		if ent.IsConstraintError(err) {
			return 0, contractError(pc.Conflict, "settings revision changed")
		}
		return 1, err
	}
	n, err := c.PluginData.Update().Where(plugindata.PluginID(pluginID), plugindata.SubsiteID(0), plugindata.EntityType(settingsEntity),
		plugindata.EntityID(0), plugindata.Key(settingsKey), plugindata.Revision(expected)).
		SetPayload(raw).SetRevision(expected + 1).Save(ctx)
	if err == nil && n != 1 {
		return 0, contractError(pc.Conflict, "settings revision changed")
	}
	return expected + 1, err
}

func (r *Repo) deleteSettings(ctx context.Context, pluginID string) error {
	_, err := data.Client(ctx, r.data).PluginData.Delete().Where(plugindata.PluginID(pluginID), plugindata.SubsiteID(0),
		plugindata.EntityType(settingsEntity), plugindata.EntityID(0), plugindata.Key(settingsKey)).Exec(ctx)
	return err
}

// siteURL 读系统设置里的站点地址（site.url），去掉首尾空白与末尾斜杠；没有设置时为空串。
func (r *Repo) siteURL(ctx context.Context) (string, error) {
	row, err := data.Client(ctx, r.data).Setting.Query().Where(setting.Group("site"), setting.Key("url")).Only(ctx)
	if ent.IsNotFound(err) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	var url string
	if json.Unmarshal(row.Value, &url) != nil {
		return "", nil
	}
	return strings.TrimRight(strings.TrimSpace(url), "/"), nil
}
