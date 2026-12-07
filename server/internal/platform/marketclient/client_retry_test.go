package marketclient

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	mc "github.com/NovaWorks/zcard-next/server/internal/platform/marketcontract"
	mx "github.com/NovaWorks/zcard-next/server/internal/platform/marketextended"
	pc "github.com/NovaWorks/zcard-next/server/internal/platform/plugincontract"
)

// 下载失败的分类：只有网络错误、读响应中断、5xx、408、429 可以重试；
// 摘要或大小不符、路径非法、其他状态码（401/403/404 等）都是永久失败，重试只会重复整包下载。
func TestDownloadFailureClassification(t *testing.T) {
	raw := []byte("artifact")
	digest := "f4c3a1d3a0f6d0b0c1f0e3d6d9c6b8a2b1a0f9e8d7c6b5a4938271605f4e3d2c"
	var mode atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch m := int(mode.Load()); m {
		case 0:
			w.Write(raw) // 摘要不符
		case -1:
			// 声明的长度比实际写出的长，然后中断连接：读响应时出错。
			w.Header().Set("Content-Length", "100")
			w.Write(raw)
			panic(http.ErrAbortHandler)
		default:
			w.WriteHeader(m)
		}
	}))
	entry := mc.Entry{ArtifactPath: mx.FreePrefix + "/artifacts/" + digest, Descriptor: pc.ArtifactDescriptor{ArchiveSHA256: digest, ArchiveBytes: "8"}}
	c, err := New(server.URL, server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	for _, tc := range []struct {
		mode      int
		transient bool
	}{{0, false}, {-1, true}, {500, true}, {502, true}, {503, true}, {408, true}, {429, true}, {401, false}, {403, false}, {404, false}, {410, false}} {
		mode.Store(int32(tc.mode))
		_, err := c.Download(context.Background(), entry)
		if err == nil || Transient(err) != tc.transient {
			t.Fatalf("mode %d: err=%v transient=%v", tc.mode, err, Transient(err))
		}
	}
	bad := entry
	bad.ArtifactPath = "/elsewhere/" + digest
	if _, err = c.Download(context.Background(), bad); err == nil || Transient(err) {
		t.Fatalf("invalid path: %v", err)
	}
	server.Close()
	if _, err = c.Download(context.Background(), entry); err == nil || !Transient(err) {
		t.Fatalf("network failure: %v", err)
	}
	if Transient(nil) {
		t.Fatal("nil error is not transient")
	}
}
