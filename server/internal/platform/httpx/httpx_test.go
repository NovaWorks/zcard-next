package httpx

import (
	"bytes"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestValidateURLBlocksPrivate(t *testing.T) {
	blocked := []string{
		"http://127.0.0.1/api",
		"http://10.0.0.5/api",
		"http://192.168.1.1/api",
		"http://172.16.0.9/api",
		"http://169.254.169.254/latest/meta-data", // 云元数据端点（SSRF 重灾区）
		"http://[::1]:9000/api",
		"file:///etc/passwd",
		"gopher://127.0.0.1",
	}
	for _, u := range blocked {
		if err := ValidateURL(u); err == nil {
			t.Errorf("应拦截: %s", u)
		}
	}
	if err := ValidateURL("https://example.com/api"); err != nil {
		t.Errorf("公网地址不应拦截: %v", err)
	}
}

func TestRedirectRevalidation(t *testing.T) {
	client := NewSafeClient(5e9)
	// 构造指向内网的重定向请求，CheckRedirect 必须拦截
	req, _ := http.NewRequest(http.MethodGet, "http://192.168.0.10/inner", nil)
	err := client.CheckRedirect(req, nil)
	if err == nil {
		t.Fatal("重定向到内网必须被逐跳校验拦截")
	}
}

func TestRedactURL(t *testing.T) {
	got := RedactURL("https://user:secret@upstream.example.com/api?x=1")
	if got != "https://upstream.example.com/api?x=1" {
		t.Fatalf("脱敏失败: %s", got)
	}
}

func TestIsPrivateIP(t *testing.T) {
	for _, ip := range []string{"127.0.0.1", "10.1.2.3", "172.31.255.1", "192.168.0.1", "169.254.1.1", "::1", "fd00::1"} {
		if !IsPrivateIP(net.ParseIP(ip)) {
			t.Errorf("%s 应判定为私有段", ip)
		}
	}
	for _, ip := range []string{"8.8.8.8", "1.1.1.1", "2606:4700::1111"} {
		if IsPrivateIP(net.ParseIP(ip)) {
			t.Errorf("%s 不应判定为私有段", ip)
		}
	}
}

// NewSafeClient 保持 v1.2.144 行为：跟随至多 9 跳重定向（第 10 跳拒绝）、不限响应体大小；
// 5 跳重定向与响应体上限只属于 NewClient/NewSafeClientWith。
func TestNewSafeClientKeepsLegacyRedirectAndBodyLimits(t *testing.T) {
	old := allowPrivate
	allowPrivate = true // 测试服务器在回环地址
	t.Cleanup(func() { allowPrivate = old })
	const big = 33 << 20 // 超过严格客户端的 32MiB
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/big" {
			chunk := bytes.Repeat([]byte("x"), 1<<20)
			for i := 0; i < big>>20; i++ {
				_, _ = w.Write(chunk)
			}
			return
		}
		n, _ := strconv.Atoi(strings.TrimPrefix(r.URL.Path, "/r/"))
		if n > 0 {
			http.Redirect(w, r, "/r/"+strconv.Itoa(n-1), http.StatusFound)
			return
		}
		_, _ = io.WriteString(w, "ok")
	}))
	defer srv.Close()

	get := func(c *http.Client, path string) (int64, error) {
		resp, err := c.Get(srv.URL + path)
		if err != nil {
			return 0, err
		}
		defer resp.Body.Close()
		return io.Copy(io.Discard, resp.Body)
	}
	legacy := NewSafeClient(30 * time.Second)
	if _, err := get(legacy, "/r/9"); err != nil {
		t.Fatalf("NewSafeClient 应跟随 9 跳重定向: %v", err)
	}
	if _, err := get(legacy, "/r/10"); err == nil {
		t.Fatal("NewSafeClient 第 10 跳重定向应拒绝")
	}
	if n, err := get(legacy, "/big"); err != nil || n != big {
		t.Fatalf("NewSafeClient 不应限制响应体大小: n=%d err=%v", n, err)
	}

	strict, err := NewSafeClientWith(Options{Timeout: 30 * time.Second, MaxResponseBytes: 32 << 20})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := get(strict, "/r/6"); err == nil {
		t.Fatal("严格客户端应在 5 跳后拒绝重定向")
	}
	if _, err := get(strict, "/big"); !errors.Is(err, ErrResponseTooLarge) {
		t.Fatalf("严格客户端应拒绝超过 32MiB 的响应体: %v", err)
	}
}
