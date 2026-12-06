package main

import (
	"archive/zip"
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	pc "github.com/NovaWorks/zcard-next/server/internal/platform/plugincontract"
)

// packFixture 在临时目录里准备私钥（测试运行时生成，不入库）与脚本，返回公共参数。
func packFixture(t *testing.T) (dir string, pub ed25519.PublicKey, args []string) {
	t.Helper()
	dir = t.TempDir()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	key := filepath.Join(dir, "key.pem")
	if err = os.WriteFile(key, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), 0600); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(dir, "main.js")
	if err = os.WriteFile(script, []byte("var routes = {};"), 0600); err != nil {
		t.Fatal(err)
	}
	return dir, pub, []string{"--script", script, "--key", key, "--key-id", "test"}
}

func writeTree(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		p := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
}

func zipNames(t *testing.T, out string) []string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(out, "plugin.zplug"))
	if err != nil {
		t.Fatal(err)
	}
	z, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, f := range z.File {
		names = append(names, f.Name)
	}
	return names
}

func TestPackUI(t *testing.T) {
	dir, pub, args := packFixture(t)
	ui := filepath.Join(dir, "ui")
	writeTree(t, ui, map[string]string{
		"chat/index.html": "<!doctype html>", "chat/icon.svg": "<svg/>", "chat/app.js": "1",
		"records/index.html": "<!doctype html>", "inject/storefront.mjs": "export function mount(){}", "inject/admin.js": "export function mount(){}",
	})
	out := filepath.Join(dir, "out")
	manifest := "../../internal/platform/plugincontract/testdata/manifest-v3-full.json"
	if err := run(append(args, "--manifest", manifest, "--ui", ui, "--out", out)); err != nil {
		t.Fatal(err)
	}
	want := []string{"manifest.json", "main.js", "ui/chat/app.js", "ui/chat/icon.svg", "ui/chat/index.html", "ui/inject/admin.js", "ui/inject/storefront.mjs", "ui/records/index.html"}
	if got := zipNames(t, out); !reflect.DeepEqual(got, want) {
		t.Fatalf("ZIP 条目 = %v", got)
	}
	// 签名覆盖整个归档（含 ui/）。
	desc, _ := os.ReadFile(filepath.Join(out, "descriptor.json"))
	sig, _ := os.ReadFile(filepath.Join(out, "signature.ed25519"))
	var d pc.ArtifactDescriptor
	if err := json.Unmarshal(desc, &d); err != nil {
		t.Fatal(err)
	}
	msg, err := pc.SigningMessage(d)
	if err != nil || !ed25519.Verify(pub, msg, sig) {
		t.Fatal("签名不能验证")
	}
	archive, _ := os.ReadFile(filepath.Join(out, "plugin.zplug"))
	if sum(archive) != d.ArchiveSHA256 {
		t.Fatal("描述里的归档摘要不对")
	}

	// 不带 --ui 时仍只有两项（第一、二代的打包方式不变）。
	out2 := filepath.Join(dir, "out2")
	if err := run(append(args, "--manifest", "../../internal/platform/plugincontract/testdata/manifest-v2-driver.json", "--out", out2)); err != nil {
		t.Fatal(err)
	}
	if got := zipNames(t, out2); !reflect.DeepEqual(got, []string{"manifest.json", "main.js"}) {
		t.Fatalf("ZIP 条目 = %v", got)
	}
}

func TestPackUIRejects(t *testing.T) {
	v3 := "../../internal/platform/plugincontract/testdata/manifest-v3-full.json"
	for name, tc := range map[string]struct {
		manifest string
		files    map[string]string
	}{
		"第二代清单带 ui": {"../../internal/platform/plugincontract/testdata/manifest-v2-driver.json", map[string]string{"a.js": "1"}},
		"扩展名不在白名单":  {v3, map[string]string{"a.gif": "1"}},
		"隐藏文件":      {v3, map[string]string{".DS_Store": "1"}},
		"文件名含空格":    {v3, map[string]string{"a b.js": "1"}},
		"ui 合计超过上限": {v3, map[string]string{"a.js": strings.Repeat("x", pc.MaxUIBytes), "b.js": "1"}},
	} {
		t.Run(name, func(t *testing.T) {
			dir, _, args := packFixture(t)
			ui := filepath.Join(dir, "ui")
			writeTree(t, ui, tc.files)
			out := filepath.Join(dir, "out")
			if err := run(append(args, "--manifest", tc.manifest, "--ui", ui, "--out", out)); err == nil {
				t.Fatal("应当拒绝")
			}
			if _, err := os.Stat(out); !os.IsNotExist(err) {
				t.Fatal("失败时不应产生输出目录")
			}
		})
	}
	t.Run("文件数超过上限", func(t *testing.T) {
		dir, _, args := packFixture(t)
		ui := filepath.Join(dir, "ui")
		files := map[string]string{}
		for i := 0; i <= pc.MaxUIFiles; i++ {
			files["f"+strings.Repeat("x", i)+".js"] = "1"
		}
		writeTree(t, ui, files)
		if err := run(append(args, "--manifest", v3, "--ui", ui, "--out", filepath.Join(dir, "out"))); err == nil {
			t.Fatal("应当拒绝")
		}
	})
	t.Run("符号链接", func(t *testing.T) {
		dir, _, args := packFixture(t)
		ui := filepath.Join(dir, "ui")
		writeTree(t, ui, map[string]string{"a.js": "1"})
		if err := os.Symlink(filepath.Join(dir, "main.js"), filepath.Join(ui, "b.js")); err != nil {
			t.Fatal(err)
		}
		if err := run(append(args, "--manifest", v3, "--ui", ui, "--out", filepath.Join(dir, "out"))); err == nil {
			t.Fatal("应当拒绝")
		}
	})
}
