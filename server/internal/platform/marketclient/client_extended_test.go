package marketclient

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	mc "github.com/NovaWorks/zcard-next/server/internal/platform/marketcontract"
	mx "github.com/NovaWorks/zcard-next/server/internal/platform/marketextended"
	ml "github.com/NovaWorks/zcard-next/server/internal/platform/marketlicensed"
	pc "github.com/NovaWorks/zcard-next/server/internal/platform/plugincontract"
)

func TestExtendedCatalogEndpoints(t *testing.T) {
	for _, paid := range []bool{false, true} {
		name := "free"
		newPrefix, oldPrefix, newVersion, oldVersion := mx.FreePrefix, mc.Prefix, mx.FreeAPIVersion, mc.APIVersion
		if paid {
			name = "paid"
			newPrefix, oldPrefix, newVersion, oldVersion = mx.PaidPrefix, ml.Prefix, mx.PaidAPIVersion, ml.APIVersion
		}
		t.Run(name, func(t *testing.T) {
			pub, key, _ := ed25519.GenerateKey(rand.Reader)
			keys := map[string]ed25519.PublicKey{"key": pub}
			var (
				mu       sync.Mutex
				origin   string
				newMode  = "ok"
				requests []string
			)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				mode := newMode
				requests = append(requests, r.URL.Path)
				mu.Unlock()
				catalog := func(version string) mc.Catalog {
					return mc.Catalog{APIVersion: version, Origin: origin, Revision: "1", IssuedAt: time.Now().Unix(), ExpiresAt: time.Now().Add(time.Minute).Unix(), Entries: []mc.Entry{}}
				}
				switch r.URL.Path {
				case newPrefix + "/plugins":
					switch mode {
					case "404":
						w.WriteHeader(http.StatusNotFound)
					case "500":
						w.WriteHeader(http.StatusInternalServerError)
					case "badsig":
						e, _ := mx.Sign(catalog(newVersion), "key", key)
						e.Signature = make([]byte, ed25519.SignatureSize)
						json.NewEncoder(w).Encode(e)
					default:
						e, _ := mx.Sign(catalog(newVersion), "key", key)
						json.NewEncoder(w).Encode(e)
					}
				case mc.Prefix + "/capabilities":
					json.NewEncoder(w).Encode(mc.Capabilities{APIVersion: "1", FreeDistribution: true, MaxEntries: mc.MaxEntries})
				case oldPrefix + "/plugins":
					if paid {
						e, _ := ml.Sign(catalog(oldVersion), "key", key)
						json.NewEncoder(w).Encode(e)
					} else {
						e, _ := mc.Sign(catalog(oldVersion), "key", key)
						json.NewEncoder(w).Encode(e)
					}
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer server.Close()
			origin = server.URL
			c, err := New(origin, origin, keys)
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			if paid {
				c.WithCredential("token")
			}
			fetch := func() (mc.Envelope, error) {
				if paid {
					return c.LicensedCatalog(context.Background())
				}
				return c.Catalog(context.Background())
			}
			setMode := func(m string) {
				mu.Lock()
				newMode = m
				requests = nil
				mu.Unlock()
			}
			seen := func() []string {
				mu.Lock()
				defer mu.Unlock()
				return append([]string(nil), requests...)
			}

			// 1. 新路径可用：直接使用，且不请求 /capabilities。
			setMode("ok")
			env, err := fetch()
			if err != nil || env.Catalog.APIVersion != newVersion {
				t.Fatalf("新目录未被使用: %v %q", err, env.Catalog.APIVersion)
			}
			if got := seen(); len(got) != 1 || got[0] != newPrefix+"/plugins" {
				t.Fatalf("请求路径异常: %v", got)
			}

			// 2. 新路径 404：退回旧目录。
			setMode("404")
			env, err = fetch()
			if err != nil || env.Catalog.APIVersion != oldVersion {
				t.Fatalf("未退回旧目录: %v %q", err, env.Catalog.APIVersion)
			}

			// 3/4. 新路径 500 或验签失败：报错，且没有请求任何旧路径。
			for _, m := range []string{"500", "badsig"} {
				setMode(m)
				if _, err = fetch(); err == nil {
					t.Fatalf("%s 被接受", m)
				}
				for _, p := range seen() {
					if p != newPrefix+"/plugins" {
						t.Fatalf("%s 之后仍请求了旧路径 %s", m, p)
					}
				}
			}
		})
	}
}

func TestExtendedDownloadPaths(t *testing.T) {
	raw := []byte("artifact")
	digest := "f4c3a1d3a0f6d0b0c1f0e3d6d9c6b8a2b1a0f9e8d7c6b5a4938271605f4e3d2c"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write(raw)
	}))
	defer server.Close()
	entry := func(prefix string) mc.Entry {
		return mc.Entry{ArtifactPath: prefix + "/artifacts/" + digest, Descriptor: pc.ArtifactDescriptor{ArchiveSHA256: digest, ArchiveBytes: "8"}}
	}
	c, err := New(server.URL, server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	// 路径检查先于请求与摘要校验：被接受的路径只会在摘要处失败，不会报 invalid artifact path。
	rejected := func(e error) bool { return e != nil && strings.Contains(e.Error(), "invalid artifact path") }
	for _, p := range []string{mc.Prefix, mx.FreePrefix} {
		if _, err = c.Download(context.Background(), entry(p)); rejected(err) {
			t.Fatalf("不带凭据应接受 %s", p)
		}
	}
	for _, p := range []string{ml.Prefix, mx.PaidPrefix} {
		if _, err = c.Download(context.Background(), entry(p)); !rejected(err) {
			t.Fatalf("不带凭据应拒绝 %s", p)
		}
	}
	c.WithCredential("token")
	for _, p := range []string{ml.Prefix, mx.PaidPrefix} {
		if _, err = c.Download(context.Background(), entry(p)); rejected(err) {
			t.Fatalf("带凭据应接受 %s", p)
		}
	}
	for _, p := range []string{mc.Prefix, mx.FreePrefix} {
		if _, err = c.Download(context.Background(), entry(p)); !rejected(err) {
			t.Fatalf("带凭据应拒绝 %s", p)
		}
	}
}
