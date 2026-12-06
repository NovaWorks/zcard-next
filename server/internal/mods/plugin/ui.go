package plugin

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"sync"

	"github.com/NovaWorks/zcard-next/server/internal/mods/plugin/port"
	pc "github.com/NovaWorks/zcard-next/server/internal/platform/plugincontract"
	"github.com/NovaWorks/zcard-next/server/internal/platform/tenancy"
)

// packageCache 按安装包摘要缓存验签读包的结果（清单与 ui/ 文件），P14：界面清单、界面文件、注入资格与
// 接口声明不必每次请求都读包验签。每个插件只留当前用到的那一个摘要，换代后下次读取时替换，
// 内存上限是已装插件数 × 单包上限。只放内存（单进程部署），键用完整路径，区分大小写。
type packageCache struct {
	mu    sync.Mutex
	byID  map[string]*cachedPackage
	reads map[string]int // 每个插件实际读包的次数（测试据此证明没有重复读包）
}

type cachedPackage struct {
	digest   string
	artifact port.Artifact
	ui       map[string][]byte // ui/ 下的文件，键是 ZIP 里的完整路径（如 ui/chat/index.html）
}

// readCount 返回插件 id 实际读包的次数。
func (c *packageCache) readCount(id string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.reads[id]
}

func newPackageCache() *packageCache {
	return &packageCache{byID: map[string]*cachedPackage{}, reads: map[string]int{}}
}

// get 返回插件 id 在摘要 digest 下的安装包；没有缓存时读包验签并缓存。只缓存成功的结果。
// 并发首次读取同一个包时可能各读一次，结果相同，后写入的覆盖先写入的。
func (c *packageCache) get(ctx context.Context, store port.PackageStore, id, digest string) (*cachedPackage, error) {
	c.mu.Lock()
	hit := c.byID[id]
	if hit == nil || hit.digest != digest {
		c.reads[id]++
	}
	c.mu.Unlock()
	if hit != nil && hit.digest == digest {
		return hit, nil
	}
	a, reader, err := store.Open(ctx, digest)
	if err != nil {
		return nil, err
	}
	raw, err := io.ReadAll(io.LimitReader(reader, pc.MaxArchiveBytes+1))
	_ = reader.Close()
	if err != nil {
		return nil, err
	}
	z, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		return nil, contractError(pc.InvalidContract, "invalid ZIP")
	}
	entry := &cachedPackage{digest: digest, artifact: a, ui: map[string][]byte{}}
	for _, f := range z.File {
		if !strings.HasPrefix(f.Name, "ui/") {
			continue
		}
		r, err := f.Open()
		if err != nil {
			return nil, err
		}
		b, err := io.ReadAll(io.LimitReader(r, pc.MaxUIBytes+1))
		_ = r.Close()
		if err != nil {
			return nil, err
		}
		entry.ui[f.Name] = b
	}
	c.mu.Lock()
	c.byID[id] = entry
	c.mu.Unlock()
	return entry, nil
}

// UISurface 是界面清单的使用方：前台只要悬浮窗与前台注入，后台只要后台页面与后台注入。
type UISurface string

const (
	UIStorefront UISurface = "storefront"
	UIAdmin      UISurface = "admin"
)

// UIManifest 是“当前启用的插件界面清单”。
type UIManifest struct {
	Plugins []UIManifestPlugin `json:"plugins"`
}

// UIManifestPlugin 是一个插件在某一侧的界面：页面地址为 /plugin-ui/{pluginId}/{digest}/{entry 去掉 ui/ 前缀}。
type UIManifestPlugin struct {
	PluginID string           `json:"plugin_id"`
	Digest   string           `json:"digest"`
	Pages    []UIManifestPage `json:"pages"`  // 前台只有 storefront.floating，后台只有 admin.page
	Inject   []pc.UIInject    `json:"inject"` // 只在注入资格有效时列出，前台只有 storefront.*，后台只有 admin.*
}

// UIManifestPage 是清单里的一个沙箱页面，另带属于它的 bridge 接口 ID：宿主通道只代发这些接口（R8）。
type UIManifestPage struct {
	pc.UIPage
	Bridge []string `json:"bridge"`
}

// ErrUINotFound：插件不在正常状态、摘要不是当前生效的摘要，或文件不存在。HTTP 层映射为 404。
var ErrUINotFound = errors.New("plugin ui not found")

// UIManifest 列出当前处于正常状态（已安装、启用、授权有效、未被撤销）的插件在 surface 一侧的界面。
// 分站与拆分部署下为空（本切片插件界面只在主站生效）。没有该侧界面的插件不列出；
// 安装包暂时读不出来的插件跳过。读包结果按安装包摘要缓存，每次请求只查安装状态。
func (m *Manager) UIManifest(ctx context.Context, surface UISurface) (UIManifest, error) {
	out := UIManifest{Plugins: []UIManifestPlugin{}}
	if surface != UIStorefront && surface != UIAdmin {
		return out, errors.New("unknown ui surface")
	}
	tc, err := tenancy.Require(ctx)
	if err != nil || tc.SubsiteID != tenancy.MainSubsiteID || m.coordinator.readOnly {
		return out, nil
	}
	ids, err := m.repo.installedIDs(ctx)
	if err != nil {
		return out, err
	}
	mount, slotPrefix := pc.MountStorefrontFloating, "storefront."
	if surface == UIAdmin {
		mount, slotPrefix = pc.MountAdminPage, "admin."
	}
	for _, id := range ids {
		f, a, st, err := m.inspect(ctx, id, true)
		if errors.Is(err, errPackageUnreadable) {
			continue
		}
		if err != nil {
			return out, err
		}
		if state, _ := classifyPlugin(f); state != DriverActive {
			continue
		}
		v := UIManifestPlugin{PluginID: id, Digest: st.DesiredDigest, Pages: []UIManifestPage{}, Inject: []pc.UIInject{}}
		for _, p := range a.Manifest.UIPages {
			if p.Mount == mount {
				page := UIManifestPage{UIPage: p, Bridge: []string{}}
				for _, r := range a.Manifest.Routes {
					if r.Audience == pc.AudienceBridge && r.Page == p.ID {
						page.Bridge = append(page.Bridge, r.ID)
					}
				}
				v.Pages = append(v.Pages, page)
			}
		}
		if declaresInject(a.Manifest) && m.officialSigned(a) {
			for _, in := range a.Manifest.UIInject {
				if strings.HasPrefix(in.Target, slotPrefix) {
					v.Inject = append(v.Inject, in)
				}
			}
		}
		if len(v.Pages) > 0 || len(v.Inject) > 0 {
			out.Plugins = append(out.Plugins, v)
		}
	}
	return out, nil
}

// UIFile 返回插件安装包 ui/ 下的一个文件（name 是 ui/ 之后的路径，区分大小写），供 /plugin-ui/ 托管。
// digest 必须是该插件当前生效的摘要，插件必须处于正常状态；否则返回 ErrUINotFound。不看分站与注入资格。
// 返回的切片与缓存共用，调用方只读、不得修改。
func (m *Manager) UIFile(ctx context.Context, pluginID, digest, name string) ([]byte, error) {
	if len(pluginID) > 64 || !pluginIDPattern.MatchString(pluginID) || !digestPattern.MatchString(digest) {
		return nil, ErrUINotFound
	}
	f, _, st, err := m.inspect(ctx, pluginID, true)
	if err != nil {
		return nil, err
	}
	if state, _ := classifyPlugin(f); state != DriverActive || st.DesiredDigest != digest {
		return nil, ErrUINotFound
	}
	pkg, err := m.pkgCache.get(ctx, m.packages, pluginID, digest)
	if err != nil {
		return nil, err
	}
	b, ok := pkg.ui["ui/"+name]
	if !ok || !pc.UIFileAllowed("ui/"+name) {
		return nil, ErrUINotFound
	}
	return b, nil
}
