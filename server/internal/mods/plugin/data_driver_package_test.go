package plugin

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"syscall"
	"testing"

	"github.com/NovaWorks/zcard-next/server/internal/data"
	"github.com/NovaWorks/zcard-next/server/internal/mods/plugin/port"
	pc "github.com/NovaWorks/zcard-next/server/internal/platform/plugincontract"
)

// openFailPackages 让 Open 固定返回给定错误，其余照常。
type openFailPackages struct {
	*FilePackages
	err error
}

func (p *openFailPackages) Open(context.Context, string) (port.Artifact, io.ReadCloser, error) {
	return port.Artifact{}, nil, p.err
}

// 读安装包的瞬时失败按暂时不可用处理；只有确定性的失败（契约错误、文件不存在）才判为包缺失。
func TestUnreadablePackageIsTemporarilyUnavailable(t *testing.T) {
	eachDriverDatabase(t, func(t *testing.T, d *data.Data, ctx context.Context, _ string) {
		p, key := testDriverPackages(t)
		m := newDriverManager(d, p)
		id := uniqueDriverID("pk")
		f := signedDriverPackage(t, key, id, "0.1.0", okDriverScript)
		installDriver(t, ctx, m, f)
		// 停用后没有常驻运行时，Invoke 与 DriverSpec 都要读安装包。
		if err := lifecycle(t, ctx, m, f, "disable", 2); err != nil {
			t.Fatal(err)
		}
		for _, tc := range []struct {
			name   string
			err    error
			code   pc.ErrorCode
			detail string
		}{
			{"文件句柄耗尽", fmt.Errorf("open plugin root: %w", syscall.EMFILE), pc.Unavailable, "package unreadable"},
			{"契约错误", contractError(pc.Unavailable, "artifact missing"), pc.Incompatible, "package_missing"},
			{"文件不存在", fmt.Errorf("read archive: %w", fs.ErrNotExist), pc.Incompatible, "package_missing"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				m.packages = &openFailPackages{FilePackages: p, err: tc.err}
				defer func() { m.packages = p }()
				_, err := m.Invoke(ctx, id, supplyCall(pc.OpGetOrder))
				wantContractError(t, err, tc.code, tc.detail)
				_, err = m.DriverSpec(ctx, id)
				wantContractError(t, err, tc.code, tc.detail)
				// 驱动列表不因某个插件的包读不出来而整体失败，只是不列出它。
				views, err := m.Drivers(ctx)
				if err != nil {
					t.Fatal(err)
				}
				for _, v := range views {
					if v.PluginID == id {
						t.Fatalf("读不出安装包的驱动不应列出: %+v", v)
					}
				}
			})
		}
		// 恢复后照常可用。
		if _, err := m.DriverSpec(ctx, id); err != nil {
			t.Fatal(err)
		}
		mustInvoke(t, ctx, m, id, pc.OpGetOrder)
	})
}

// I3：有渠道在用的驱动安装包缺失时，驱动列表照样列出它（阻断、原因 package_missing、无凭据声明），
// 渠道页才能显示“安装包缺失”而不是“未安装”；暂时读不出来的仍不列出，没有渠道引用的也不列出。
func TestDriversListsPackageMissingDriverInUse(t *testing.T) {
	eachDriverDatabase(t, func(t *testing.T, d *data.Data, ctx context.Context, _ string) {
		p, key := testDriverPackages(t)
		m := newDriverManager(d, p)
		id := uniqueDriverID("pm")
		f := signedDriverPackage(t, key, id, "0.1.0", okDriverScript)
		installDriver(t, ctx, m, f)
		listed := func() (DriverView, bool) {
			views, err := m.Drivers(ctx)
			if err != nil {
				t.Fatal(err)
			}
			for _, v := range views {
				if v.PluginID == id {
					return v, true
				}
			}
			return DriverView{}, false
		}
		m.packages = &openFailPackages{FilePackages: p, err: fmt.Errorf("read archive: %w", fs.ErrNotExist)}
		defer func() { m.packages = p }()
		if v, ok := listed(); ok {
			t.Fatalf("没有渠道引用时不应列出: %+v", v)
		}
		d.Client.SupplyConnection.Create().SetName("插件渠道").SetDriver("plugin:" + id).SetBaseURL("https://upstream.example").SetCredentials([]byte("{}")).SaveX(ctx)
		v, ok := listed()
		if !ok || v.State != DriverBlocked || v.Reason != "package_missing" || len(v.Spec.Credentials) != 0 {
			t.Fatalf("包缺失且有渠道时应列出为阻断: %+v %v", v, ok)
		}
		m.packages = &openFailPackages{FilePackages: p, err: fmt.Errorf("open plugin root: %w", syscall.EMFILE)}
		if v, ok := listed(); ok {
			t.Fatalf("暂时读不出来的不应列出: %+v", v)
		}
	})
}
