package plugin

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"errors"
	"os"
	"testing"

	pc "github.com/NovaWorks/zcard-next/server/internal/platform/plugincontract"
)

// 确认示例插件 member-purchase-gate 0.1.0 在两条发布线上的兼容判定：
// 1.2.x 宿主可装，2.0.x 宿主判为不兼容。清单与脚本取示例目录的原始字节。
func TestSample010OnBothReleaseLines(t *testing.T) {
	manifest, err := os.ReadFile("../../../../examples/plugins/member-purchase-gate/manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	script, err := os.ReadFile("../../../../examples/plugins/member-purchase-gate/main.js")
	if err != nil {
		t.Fatal(err)
	}
	_, key := testPackages(t)
	f := signedPackage(t, key, "0.1.0", func(files map[string][]byte) {
		files["manifest.json"] = manifest
		files["main.js"] = script
	})
	for _, tc := range []struct {
		core string
		want pc.ErrorCode // 空表示应当通过
	}{
		{"1.2.144", ""},
		{"2.0.19", pc.Incompatible},
	} {
		t.Run(tc.core, func(t *testing.T) {
			packages, err := NewFilePackages(t.TempDir(), map[string]ed25519.PublicKey{"test-artifact": key.Public().(ed25519.PublicKey)}, pc.Host{
				CoreVersion:  tc.core,
				APIVersion:   "1",
				Capabilities: map[string]bool{pc.HookOrderPreCreate: true},
				UIExtensions: map[string]bool{pc.ProductEditor: true},
			})
			if err != nil {
				t.Fatal(err)
			}
			_, err = packages.Stage(context.Background(), f.descriptor, f.signature, bytes.NewReader(f.archive))
			if tc.want == "" {
				if err != nil {
					t.Fatalf("宿主 %s 应当接受 0.1.0，实际: %v", tc.core, err)
				}
				return
			}
			var pe *pc.Error
			if !errors.As(err, &pe) || pe.Code != tc.want {
				t.Fatalf("宿主 %s 应返回 %s，实际: %v", tc.core, tc.want, err)
			}
		})
	}
}
