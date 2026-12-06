package plugin

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strconv"
	"testing"

	"github.com/NovaWorks/zcard-next/server/internal/mods/plugin/port"
	pc "github.com/NovaWorks/zcard-next/server/internal/platform/plugincontract"
)

type zipEntry struct {
	name string
	raw  []byte // nil 表示目录项
}

// signedEntries 按给定顺序（可重复、可含目录项）打包并签名。
func signedEntries(t *testing.T, key ed25519.PrivateKey, manifest []byte, entries []zipEntry) packageFixture {
	t.Helper()
	var m pc.Manifest
	if err := json.Unmarshal(manifest, &m); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for _, e := range entries {
		f, err := w.Create(e.name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = f.Write(e.raw); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	d := pc.ArtifactDescriptor{SchemaVersion: 1, PluginID: m.ID, Version: m.Version, ManifestSHA256: digest(manifest), ArchiveSHA256: digest(buf.Bytes()), ArchiveBytes: pc.Decimal(strconv.Itoa(buf.Len())), KeyID: "test-artifact"}
	desc, _ := json.Marshal(d)
	msg, err := pc.SigningMessage(d)
	if err != nil {
		t.Fatal(err)
	}
	return packageFixture{desc, ed25519.Sign(key, msg), buf.Bytes(), port.Artifact{Descriptor: d, Manifest: m}}
}

func readTestdata(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("../../platform/plugincontract/testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// v3UIFiles 是 manifest-v3-full.json 声明的全部入口与图标。
func v3UIFiles() []zipEntry {
	return []zipEntry{
		{"ui/chat/index.html", []byte("<!doctype html>")},
		{"ui/chat/icon.svg", []byte("<svg/>")},
		{"ui/chat/app.js", []byte("1")},
		{"ui/records/index.html", []byte("<!doctype html>")},
		{"ui/inject/storefront.mjs", []byte("export function mount(){}")},
		{"ui/inject/admin.js", []byte("export function mount(){}")},
	}
}

func basicEntries(manifest []byte, extra ...zipEntry) []zipEntry {
	return append([]zipEntry{{"manifest.json", manifest}, {"main.js", []byte("var routes = {};")}}, extra...)
}

func TestPackageUIFiles(t *testing.T) {
	_, key := testPackages(t)
	p, err := NewFilePackages(t.TempDir(), map[string]ed25519.PublicKey{"test-artifact": key.Public().(ed25519.PublicKey)}, pc.CurrentHost("1.2.144", false))
	if err != nil {
		t.Fatal(err)
	}
	// manifest-v3-full.json 声明了注入权限，安装要求官方签名：这里把测试钥匙当作官方钥匙。
	p.setOfficial(map[string]ed25519.PublicKey{"test-artifact": key.Public().(ed25519.PublicKey)})
	ctx := context.Background()
	v3 := readTestdata(t, "manifest-v3-full.json")
	var doc map[string]any
	if err = json.Unmarshal(v3, &doc); err != nil {
		t.Fatal(err)
	}
	// 只有接口、没有界面的第三代清单。
	doc["id"], doc["scopes"], doc["routes"] = "route-only", []any{}, []any{map[string]any{"id": "ping", "audience": "storefront"}}
	delete(doc, "uiPages")
	delete(doc, "uiInject")
	delete(doc, "settings")
	routeOnly, _ := json.Marshal(doc)
	v1 := readTestdata(t, "manifest-valid.json")
	v2 := readTestdata(t, "manifest-v2-driver.json")

	full := signedEntries(t, key, v3, basicEntries(v3, v3UIFiles()...))
	t.Run("接受", func(t *testing.T) {
		for name, f := range map[string]packageFixture{
			"第三代带 ui":       full,
			"第三代无 ui":       signedEntries(t, key, routeOnly, basicEntries(routeOnly)),
			"第二代无 ui":       signedEntries(t, key, v2, basicEntries(v2)),
			"第一代无 ui":       signedEntries(t, key, v1, basicEntries(v1)),
			"ui 文件恰好 64 个":  signedEntries(t, key, routeOnly, basicEntries(routeOnly, manyUIFiles(pc.MaxUIFiles, 1)...)),
			"ui 合计恰好 2 MiB": signedEntries(t, key, routeOnly, basicEntries(routeOnly, manyUIFiles(2, pc.MaxUIBytes/2)...)),
		} {
			t.Run(name, func(t *testing.T) {
				a, err := p.Stage(ctx, f.descriptor, f.signature, bytes.NewReader(f.archive))
				if err != nil {
					t.Fatal(err)
				}
				got, r, err := p.Open(ctx, a.Descriptor.ArchiveSHA256)
				if err != nil {
					t.Fatal(err)
				}
				raw, _ := io.ReadAll(r)
				_ = r.Close()
				if !bytes.Equal(raw, f.archive) || got.Manifest.ID != a.Manifest.ID {
					t.Fatal("读回的安装包与上传的不一致")
				}
			})
		}
		// 第三代字段经验包后仍在 Manifest 上。
		a, _, err := p.Open(ctx, full.artifact.Descriptor.ArchiveSHA256)
		if err != nil || len(a.Manifest.UIPages) != 2 || len(a.Manifest.Routes) != 5 {
			t.Fatalf("第三代字段丢失: %+v %v", a.Manifest, err)
		}
	})

	without := func(name string) []zipEntry {
		var out []zipEntry
		for _, e := range v3UIFiles() {
			if e.name != name {
				out = append(out, e)
			}
		}
		return out
	}
	for name, f := range map[string]packageFixture{
		"第一代带 ui":       signedEntries(t, key, v1, basicEntries(v1, zipEntry{"ui/a.js", []byte("1")})),
		"第二代带 ui":       signedEntries(t, key, v2, basicEntries(v2, zipEntry{"ui/a.js", []byte("1")})),
		"扩展名不在白名单":      signedEntries(t, key, routeOnly, basicEntries(routeOnly, zipEntry{"ui/a.gif", []byte("1")})),
		"路径含 ..":        signedEntries(t, key, routeOnly, basicEntries(routeOnly, zipEntry{"ui/../a.js", []byte("1")})),
		"绝对路径":          signedEntries(t, key, routeOnly, basicEntries(routeOnly, zipEntry{"/ui/a.js", []byte("1")})),
		"反斜杠":           signedEntries(t, key, routeOnly, basicEntries(routeOnly, zipEntry{`ui\a.js`, []byte("1")})),
		"目录项":           signedEntries(t, key, routeOnly, basicEntries(routeOnly, zipEntry{"ui/", nil})),
		"ui 之外的文件":      signedEntries(t, key, routeOnly, basicEntries(routeOnly, zipEntry{"other.js", []byte("1")})),
		"重名":            signedEntries(t, key, routeOnly, basicEntries(routeOnly, zipEntry{"ui/a.js", []byte("1")}, zipEntry{"ui/a.js", []byte("2")})),
		"重复 main.js":    signedEntries(t, key, routeOnly, basicEntries(routeOnly, zipEntry{"main.js", []byte("2")})),
		"缺 main.js":     signedEntries(t, key, routeOnly, []zipEntry{{"manifest.json", routeOnly}, {"ui/a.js", []byte("1")}}),
		"ui 文件超过 64 个":  signedEntries(t, key, routeOnly, basicEntries(routeOnly, manyUIFiles(pc.MaxUIFiles+1, 1)...)),
		"ui 合计超过 2 MiB": signedEntries(t, key, routeOnly, basicEntries(routeOnly, append(manyUIFiles(2, pc.MaxUIBytes/2), zipEntry{"ui/x.js", []byte("1")})...)),
		"页面入口缺失":        signedEntries(t, key, v3, basicEntries(v3, without("ui/records/index.html")...)),
		"图标缺失":          signedEntries(t, key, v3, basicEntries(v3, without("ui/chat/icon.svg")...)),
		"注入入口缺失":        signedEntries(t, key, v3, basicEntries(v3, without("ui/inject/admin.js")...)),
	} {
		t.Run("拒绝/"+name, func(t *testing.T) {
			_, err := p.Stage(ctx, f.descriptor, f.signature, bytes.NewReader(f.archive))
			wantContractError(t, err, pc.InvalidContract, "")
		})
	}
}

// manyUIFiles 生成 n 个各 size 字节的 ui/ 文件。
func manyUIFiles(n, size int) []zipEntry {
	out := make([]zipEntry, n)
	for i := range out {
		out[i] = zipEntry{fmt.Sprintf("ui/f%02d.js", i), bytes.Repeat([]byte("x"), size)}
	}
	return out
}
