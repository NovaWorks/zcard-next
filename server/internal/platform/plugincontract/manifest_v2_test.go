package plugincontract

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"testing"
)

func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func mustUnmarshal(t *testing.T, raw []byte, v any) {
	t.Helper()
	if err := json.Unmarshal(raw, v); err != nil {
		t.Fatal(err)
	}
}

func mustManifest(t *testing.T, path string) Manifest {
	t.Helper()
	var m Manifest
	mustUnmarshal(t, mustRead(t, path), &m)
	return m
}

// 与冻结时刻的 v1 Manifest 字段完全相同的副本，用来证明字节不变。
type manifestV1Frozen struct {
	SchemaVersion        int              `json:"schemaVersion"`
	ID                   string           `json:"id"`
	Version              string           `json:"version"`
	Runtime              string           `json:"runtime"`
	Entry                string           `json:"entry"`
	HostAPIVersion       string           `json:"hostApiVersion"`
	Core                 CoreRange        `json:"core"`
	RequiredCapabilities []string         `json:"requiredCapabilities"`
	Scopes               []string         `json:"scopes"`
	ConfigSchemaVersion  int              `json:"configSchemaVersion"`
	UIContributions      []UIContribution `json:"uiContributions"`
	Entitlement          Entitlement      `json:"entitlement"`
}

func TestV1ManifestBytesStable(t *testing.T) {
	for _, path := range []string{"testdata/manifest-valid.json", "../../../../examples/plugins/member-purchase-gate/manifest.json"} {
		raw := mustRead(t, path)
		var now Manifest
		var frozen manifestV1Frozen
		mustUnmarshal(t, raw, &now)
		mustUnmarshal(t, raw, &frozen)
		a, _ := json.Marshal(now)
		b, _ := json.Marshal(frozen)
		if !bytes.Equal(a, b) {
			t.Fatalf("%s: v1 清单再序列化后字节变了\n新: %s\n旧: %s", path, a, b)
		}
		if err := Validate(ManifestKind, a); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
	}
}

func TestManifestV2Accepts(t *testing.T) {
	for _, name := range []string{"manifest-v2-driver.json", "manifest-v2-hybrid.json"} {
		if err := Validate(ManifestKind, mustRead(t, "testdata/"+name)); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	m := mustManifest(t, "testdata/manifest-v2-hybrid.json")
	if got := m.AllowedHosts(); len(got) != 1 || got[0] != "api.example.com" {
		t.Fatalf("AllowedHosts = %v", got)
	}
	if !m.HasCapability(CapabilitySupplyAdapter) || m.Driver == nil {
		t.Fatal("驱动声明丢失")
	}
}

func TestManifestV2Rejects(t *testing.T) {
	base := mustRead(t, "testdata/manifest-v2-driver.json")
	for name, mutate := range map[string]func(map[string]any){
		"驱动 ID 超过 23 字符":   func(m map[string]any) { m["id"] = "abcdefghijklmnopqrstuvwx" }, // 24
		"声明驱动能力却没有 driver": func(m map[string]any) { delete(m, "driver") },
		"缺少 net:outbound":  func(m map[string]any) { m["scopes"] = []any{"supply:adapter"} },
		"有 driver 却没声明能力": func(m map[string]any) {
			m["requiredCapabilities"] = []any{"order.pre_create.v1"}
			m["scopes"] = []any{"order:validate", "plugin:config:read"}
		},
		"固定域名带端口": func(m map[string]any) {
			m["scopes"] = []any{"supply:adapter", "net:outbound", "net:host:a.example.com:8443"}
		},
		"固定域名是 IP": func(m map[string]any) { m["scopes"] = []any{"supply:adapter", "net:outbound", "net:host:10.0.0.1"} },
		"凭据键重复": func(m map[string]any) {
			d := m["driver"].(map[string]any)
			c := d["credentials"].([]any)
			d["credentials"] = append(c, c[0])
		},
		"未知的可选操作": func(m map[string]any) { m["driver"].(map[string]any)["optional"] = []any{"quote"} },
		"纯驱动却带界面扩展": func(m map[string]any) {
			m["uiContributions"] = []any{map[string]any{"extensionPoint": "admin.product.edit.extra.v1", "required": false, "fields": []any{}}}
		},
		"纯驱动多带孤立的 order:validate": func(m map[string]any) {
			m["scopes"] = []any{"supply:adapter", "net:outbound", "order:validate"}
		},
		"只声明下单钩子却多带 net:outbound": func(m map[string]any) {
			m["requiredCapabilities"] = []any{"order.pre_create.v1"}
			m["scopes"] = []any{"order:validate", "plugin:config:read", "net:outbound"}
			delete(m, "driver")
		},
		"v2 写成接口版本 1":   func(m map[string]any) { m["hostApiVersion"] = "1" },
		"v1 清单带 driver": func(m map[string]any) { m["schemaVersion"] = 1; m["hostApiVersion"] = "1" },
	} {
		t.Run(name, func(t *testing.T) {
			var doc map[string]any
			mustUnmarshal(t, base, &doc)
			mutate(doc)
			raw, err := json.Marshal(doc)
			if err != nil {
				t.Fatal(err)
			}
			var ce *Error
			if err := Validate(ManifestKind, raw); !errors.As(err, &ce) || ce.Code != InvalidContract {
				t.Fatalf("期望 InvalidContract，实际 %v", err)
			}
		})
	}
}

func TestHostAcceptsBothGenerations(t *testing.T) {
	v1 := mustManifest(t, "testdata/manifest-valid.json")
	v2 := mustManifest(t, "testdata/manifest-v2-driver.json")
	now := CurrentHost("1.2.144", true)
	if _, err := CheckCompatibility(v1, now); err != nil {
		t.Fatal(err)
	}
	if _, err := CheckCompatibility(v2, now); err != nil {
		t.Fatal(err)
	}
	old := Host{CoreVersion: "1.2.144", APIVersion: "1", Capabilities: map[string]bool{HookOrderPreCreate: true}, UIExtensions: map[string]bool{ProductEditor: true}}
	if _, err := CheckCompatibility(v2, old); err == nil {
		t.Fatal("只支持接口版本 1 的宿主必须拒绝 v2 清单")
	}
	noLegacy := Host{CoreVersion: "1.2.144", APIVersion: "2", Capabilities: map[string]bool{HookOrderPreCreate: true}, UIExtensions: map[string]bool{ProductEditor: true}}
	if _, err := CheckCompatibility(v1, noLegacy); err == nil {
		t.Fatal("未显式列出旧接口版本时必须拒绝 v1 清单")
	}
	noSupply := Host{CoreVersion: "1.2.144", APIVersion: "2", Capabilities: map[string]bool{HookOrderPreCreate: true}}
	if _, err := CheckCompatibility(v2, noSupply); err == nil {
		t.Fatal("缺少 supply.adapter.v1 能力必须拒绝")
	}
}
