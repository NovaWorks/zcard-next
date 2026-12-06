// Package drivertest 用模拟上游跑驱动脚本，给驱动作者和契约比对测试用。不依赖数据库和插件模块。
//
// 用法：New 读取并校验清单、起一个模拟上游、用只放行该上游的引擎准备脚本；
// Call 以 {baseUrl, credentials} 为上下文执行一次操作；Host 返回可交给 adapter.RegisterPluginHost 的对象。
package drivertest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"testing"

	pc "github.com/NovaWorks/zcard-next/server/internal/platform/plugincontract"
	"github.com/NovaWorks/zcard-next/server/internal/platform/pluginruntime"
)

// Harness 持有准备好的驱动运行时、清单和模拟上游的地址。
type Harness struct {
	engine   *pluginruntime.Engine
	runtime  *pluginruntime.Runtime
	manifest pc.Manifest
	baseURL  string
}

// New 读取并校验清单，用 TestOrigin 指向 upstream 的引擎准备脚本。任何一步失败都直接结束测试。
func New(t testing.TB, manifestPath, scriptPath string, upstream http.Handler) *Harness {
	t.Helper()
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	if err = pc.Validate(pc.ManifestKind, raw); err != nil {
		t.Fatalf("清单校验失败: %v", err)
	}
	var m pc.Manifest
	if err = json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	if m.Driver == nil || !m.HasCapability(pc.CapabilitySupplyAdapter) {
		t.Fatal("清单没有声明渠道驱动能力")
	}
	source, err := os.ReadFile(scriptPath)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(upstream)
	t.Cleanup(srv.Close)
	limits := pluginruntime.DefaultDriverLimits()
	limits.TestOrigin = srv.URL
	engine := pluginruntime.NewEngineWithLimits(limits)
	sum := sha256.Sum256(source)
	r, err := engine.PrepareManifest(context.Background(), hex.EncodeToString(sum[:]), string(source), m)
	if err != nil {
		t.Fatalf("脚本准备失败: %v", err)
	}
	return &Harness{engine: engine, runtime: r, manifest: m, baseURL: srv.URL}
}

// BaseURL 返回模拟上游的地址（即渠道地址）。
func (h *Harness) BaseURL() string { return h.baseURL }

// Manifest 返回已校验的清单。
func (h *Harness) Manifest() pc.Manifest { return h.manifest }

// Call 以 {baseUrl, credentials} 为上下文执行一次操作；input 为 nil 时传 JSON null。
// 未声明的可选操作返回 NOT_SUPPORTED，与插件宿主一致。
func (h *Harness) Call(operation string, credentials map[string]string, input any) (pc.Reply, error) {
	if credentials == nil {
		credentials = map[string]string{}
	}
	conn, err := json.Marshal(pc.SupplyConnection{BaseURL: h.baseURL, Credentials: credentials})
	if err != nil {
		return pc.Reply{}, err
	}
	in := json.RawMessage("null")
	if input != nil {
		if in, err = json.Marshal(input); err != nil {
			return pc.Reply{}, err
		}
	}
	secrets := make([]string, 0, len(credentials))
	for _, v := range credentials {
		if v != "" {
			secrets = append(secrets, v)
		}
	}
	slices.Sort(secrets)
	return h.invoke(context.Background(), pc.Call{
		Capability: pc.CapabilitySupplyAdapter, Operation: operation, BaseURL: h.baseURL,
		Context: conn, Input: in, Secrets: secrets,
	})
}

// invoke 只做“未声明的可选操作返回 NOT_SUPPORTED”这一条判定，不模拟插件状态。
func (h *Harness) invoke(ctx context.Context, call pc.Call) (pc.Reply, error) {
	optional := []string{pc.OpListCategories, pc.OpRefundOrder, pc.OpVerifyCallback}
	if call.Capability == pc.CapabilitySupplyAdapter && slices.Contains(optional, call.Operation) &&
		!slices.Contains(pc.DriverOperations(*h.manifest.Driver), call.Operation) {
		return pc.Reply{Error: &pc.CallError{Code: pc.CodeNotSupported}}, nil
	}
	return h.runtime.Invoke(ctx, call)
}

// host 满足 adapter.PluginHost 的方法集（platform 不得引用 mods，所以这里不写出接口名）。
type host struct{ h *Harness }

func (x host) Invoke(ctx context.Context, pluginID string, call pc.Call) (pc.Reply, error) {
	if pluginID != x.h.manifest.ID {
		return pc.Reply{}, &pc.Error{Code: pc.Unavailable, Detail: "plugin not installed"}
	}
	return x.h.invoke(ctx, call)
}

func (x host) DriverSpec(_ context.Context, pluginID string) (pc.DriverSpec, error) {
	if pluginID != x.h.manifest.ID {
		return pc.DriverSpec{}, &pc.Error{Code: pc.Unavailable, Detail: "plugin not installed"}
	}
	return *x.h.manifest.Driver, nil
}

// Host 返回一个可交给 adapter.RegisterPluginHost 的对象（方法集与 adapter.PluginHost 相同），pluginID 取清单的 ID。
func (h *Harness) Host() interface {
	Invoke(ctx context.Context, pluginID string, call pc.Call) (pc.Reply, error)
	DriverSpec(ctx context.Context, pluginID string) (pc.DriverSpec, error)
} {
	return host{h: h}
}
