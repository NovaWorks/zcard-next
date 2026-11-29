package data

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/NovaWorks/zcard-next/server/internal/data/ent"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/setting"
)

var ErrSocialPageRouteInUse = errors.New("该路由已被占用，请更换路由后缀")

const SocialPageRouteGroup = "social_page_routes"

type SocialPageConfig struct {
	Kind    string `json:"kind,omitempty"`
	Enabled bool   `json:"enabled"`
	Slug    string `json:"slug"`
	Title   string `json:"title"`
}

var socialPageSlug = regexp.MustCompile(`^[a-z][a-z0-9-]{0,47}$`)
var socialPageReserved = strings.Fields("supplier supplier-apply recharge category categories checkout reset-password admin api assets uploads templates service-page health metrics install login register forgot-password product products order orders payment payments fetch member user account tickets affiliate withdraw points cart lottery coupons posts robots sitemap favicon manifest well-known index")

func ParseSocialPage(settings map[string]any) (SocialPageConfig, error) {
	var cfg SocialPageConfig
	if settings["social_page"] == nil {
		return cfg, nil
	}
	raw, err := json.Marshal(settings["social_page"])
	if err != nil || json.Unmarshal(raw, &cfg) != nil {
		return cfg, fmt.Errorf("独立服务页面配置无效")
	}
	if cfg.Kind == "" {
		cfg.Kind = "social"
	}
	if cfg.Kind != "social" && cfg.Kind != "sms" {
		return cfg, fmt.Errorf("独立页面类型无效")
	}
	cfg.Slug = strings.TrimSpace(cfg.Slug)
	cfg.Title = strings.TrimSpace(cfg.Title)
	if !cfg.Enabled {
		return cfg, nil
	}
	if !socialPageSlug.MatchString(cfg.Slug) {
		return cfg, fmt.Errorf("页面路由须以小写字母开头，仅含小写字母、数字或短横线，最长 48 位")
	}
	for _, reserved := range socialPageReserved {
		if cfg.Slug == reserved {
			return cfg, fmt.Errorf("页面路由与系统路径冲突")
		}
	}
	if len([]rune(cfg.Title)) > 80 {
		return cfg, fmt.Errorf("页面标题最长 80 字")
	}
	if cfg.Title == "" {
		cfg.Title = "在线服务"
	}
	return cfg, nil
}

// The unique setting key arbitrates route claims across server instances. Call
// inside the connection transaction so a failed rename preserves the old route.
func BindSocialPageRoute(ctx context.Context, c *ent.Client, previous, current *ent.SupplyConnection) error {
	var before, after SocialPageConfig
	var err error
	if previous != nil {
		before, _ = ParseSocialPage(previous.Settings)
	}
	if current != nil {
		after, err = ParseSocialPage(current.Settings)
		if err != nil {
			return err
		}
		if after.Enabled {
			// Private admin entries may also be customized; do not shadow their root.
			admin, readErr := c.Setting.Query().Where(setting.Group("site"), setting.Key("admin_path")).Only(ctx)
			if readErr != nil && !ent.IsNotFound(readErr) {
				return readErr
			}
			if readErr == nil {
				var root string
				if json.Unmarshal(admin.Value, &root) == nil && strings.Split(strings.Trim(root, "/"), "/")[0] == after.Slug {
					return ErrSocialPageRouteInUse
				}
			}

			raw, _ := json.Marshal(current.ID)
			claim, e := c.Setting.Query().Where(setting.Group(SocialPageRouteGroup), setting.Key(after.Slug)).Only(ctx)
			if ent.IsNotFound(e) {
				_, e = c.Setting.Create().SetGroup(SocialPageRouteGroup).SetKey(after.Slug).SetValue(raw).Save(ctx)
				if ent.IsConstraintError(e) {
					return ErrSocialPageRouteInUse
				}
				if e != nil {
					return e
				}
			} else if e != nil {
				return e
			} else {
				var owner uint64
				if json.Unmarshal(claim.Value, &owner) != nil || owner != current.ID {
					return ErrSocialPageRouteInUse
				}
			}
		}
	}
	if previous != nil && before.Enabled && (!after.Enabled || before.Slug != after.Slug) {
		claim, e := c.Setting.Query().Where(setting.Group(SocialPageRouteGroup), setting.Key(before.Slug)).Only(ctx)
		if e != nil && !ent.IsNotFound(e) {
			return e
		}
		if e == nil {
			var owner uint64
			if json.Unmarshal(claim.Value, &owner) == nil && owner == previous.ID {
				return c.Setting.DeleteOneID(claim.ID).Exec(ctx)
			}
		}
	}
	return nil
}

func FindSocialPage(ctx context.Context, c *ent.Client, slug string) (*ent.SupplyConnection, SocialPageConfig, error) {
	var empty SocialPageConfig
	for _, reserved := range socialPageReserved {
		if slug == reserved {
			return nil, empty, nil
		}
	}
	if !socialPageSlug.MatchString(slug) {
		return nil, empty, nil
	}
	claim, err := c.Setting.Query().Where(setting.Group(SocialPageRouteGroup), setting.Key(slug)).Only(ctx)
	if ent.IsNotFound(err) {
		return nil, empty, nil
	}
	if err != nil {
		return nil, empty, err
	}
	var id uint64
	if json.Unmarshal(claim.Value, &id) != nil {
		return nil, empty, nil
	}
	conn, err := c.SupplyConnection.Get(ctx, id)
	if ent.IsNotFound(err) {
		return nil, empty, nil
	}
	if err != nil {
		return nil, empty, err
	}
	cfg, err := ParseSocialPage(conn.Settings)
	if err != nil || !cfg.Enabled || cfg.Slug != slug || string(conn.Status) != "active" {
		return nil, empty, nil
	}
	return conn, cfg, nil
}
