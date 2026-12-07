// Package marketclient consumes the signed public distribution contract.
package marketclient

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/NovaWorks/zcard-next/server/internal/platform/httpx"
	mc "github.com/NovaWorks/zcard-next/server/internal/platform/marketcontract"
	mx "github.com/NovaWorks/zcard-next/server/internal/platform/marketextended"
	ml "github.com/NovaWorks/zcard-next/server/internal/platform/marketlicensed"
	pc "github.com/NovaWorks/zcard-next/server/internal/platform/plugincontract"
)

type Client struct {
	origin string
	keys   map[string]ed25519.PublicKey
	http   *http.Client
	token  string
}

func New(origin, testOrigin string, keys map[string]ed25519.PublicKey) (*Client, error) {
	normalized, e := mc.Origin(origin)
	if e != nil || normalized != origin {
		return nil, fmt.Errorf("invalid market origin")
	}
	h, e := httpx.NewClient(httpx.Options{RequireHTTPS: true, TestOrigin: testOrigin, Timeout: 20 * time.Second, MaxResponseBytes: pc.MaxArchiveBytes})
	if e != nil {
		return nil, e
	}
	// Reject insecure configuration before performing any request.
	if len(origin) < 8 || origin[:8] != "https://" {
		if origin != testOrigin {
			return nil, fmt.Errorf("market requires HTTPS")
		}
	}
	copied := map[string]ed25519.PublicKey{}
	for k, v := range keys {
		copied[k] = append(ed25519.PublicKey(nil), v...)
	}
	return &Client{origin: origin, keys: copied, http: h}, nil
}
func (c *Client) WithCredential(token string) {
	c.token = token
	c.http.CheckRedirect = func(*http.Request, []*http.Request) error {
		return fmt.Errorf("authenticated market redirects forbidden")
	}
}

// statusError 保留 HTTP 状态码，让调用方区分“新路径不存在”与其他失败。
type statusError struct{ code int }

func (e statusError) Error() string { return fmt.Sprintf("market returned HTTP %d", e.code) }

// transientError 标记网络层失败（请求未完成、读响应中断），可以稍后重试。
type transientError string

func (e transientError) Error() string { return string(e) }

// Transient 判断失败是否值得稍后重试：只有网络错误、读响应中断与 5xx、408、429。
// 摘要或大小不符、工件路径非法、超过大小上限与其他状态码（401/403/404 等）都是永久失败。
func Transient(e error) bool {
	var s statusError
	if errors.As(e, &s) {
		return s.code >= 500 || s.code == http.StatusRequestTimeout || s.code == http.StatusTooManyRequests
	}
	var t transientError
	return errors.As(e, &t)
}

func isNotFound(e error) bool {
	var s statusError
	return errors.As(e, &s) && s.code == http.StatusNotFound
}

// LicensedCatalog 先取付费目录 v4；只有 404（市场尚未升级）才退回 v2，其他失败一律报错。
func (c *Client) LicensedCatalog(ctx context.Context) (mc.Envelope, error) {
	raw, e := c.get(ctx, mx.PaidPrefix+"/plugins", mc.MaxCatalogBytes)
	if e == nil {
		env, e := mc.Decode(raw)
		if e == nil {
			e = mx.Verify(env, c.origin, c.keys, time.Now(), true)
		}
		return env, e
	}
	if !isNotFound(e) {
		return mc.Envelope{}, e
	}
	raw, e = c.get(ctx, ml.Prefix+"/plugins", mc.MaxCatalogBytes)
	if e != nil {
		return mc.Envelope{}, e
	}
	env, e := mc.Decode(raw)
	if e == nil {
		e = ml.Verify(env, c.origin, c.keys, time.Now())
	}
	return env, e
}
func (c *Client) Close() { c.http.CloseIdleConnections() }
func (c *Client) get(ctx context.Context, path string, limit int64) ([]byte, error) {
	req, e := http.NewRequestWithContext(ctx, http.MethodGet, c.origin+path, nil)
	if e != nil {
		return nil, e
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, e := c.http.Do(req)
	if e != nil {
		return nil, transientError("market request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, statusError{resp.StatusCode}
	}
	raw, e := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if e != nil {
		return nil, transientError("market download interrupted")
	}
	if int64(len(raw)) > limit {
		return nil, fmt.Errorf("market response size limit")
	}
	return raw, nil
}

// Catalog 先取免费目录 v3，不再预检 /capabilities；只有 404（市场尚未升级）才退回 v1 流程，
// 网络错误、5xx、验签失败都直接报错，不退回。
func (c *Client) Catalog(ctx context.Context) (mc.Envelope, error) {
	raw, e := c.get(ctx, mx.FreePrefix+"/plugins", mc.MaxCatalogBytes)
	if e == nil {
		v, e := mc.Decode(raw)
		if e == nil {
			e = mx.Verify(v, c.origin, c.keys, time.Now(), false)
		}
		return v, e
	}
	if !isNotFound(e) {
		return mc.Envelope{}, e
	}
	capabilities, e := c.get(ctx, mc.Prefix+"/capabilities", 4096)
	if e != nil {
		return mc.Envelope{}, e
	}
	var cap mc.Capabilities
	if json.Unmarshal(capabilities, &cap) != nil || cap.APIVersion != mc.APIVersion || !cap.FreeDistribution || cap.MaxEntries != mc.MaxEntries {
		return mc.Envelope{}, fmt.Errorf("unsupported market capabilities")
	}
	raw, e = c.get(ctx, mc.Prefix+"/plugins", mc.MaxCatalogBytes)
	if e != nil {
		return mc.Envelope{}, e
	}
	v, e := mc.Decode(raw)
	if e == nil {
		e = mc.Verify(v, c.origin, c.keys, time.Now())
	}
	return v, e
}
func (c *Client) Download(ctx context.Context, v mc.Entry) ([]byte, error) {
	prefixes := [2]string{mc.Prefix, mx.FreePrefix}
	if c.token != "" {
		prefixes = [2]string{ml.Prefix, mx.PaidPrefix}
	}
	suffix := "/artifacts/" + v.Descriptor.ArchiveSHA256
	if v.ArtifactPath != prefixes[0]+suffix && v.ArtifactPath != prefixes[1]+suffix {
		return nil, fmt.Errorf("invalid artifact path")
	}
	raw, e := c.get(ctx, v.ArtifactPath, pc.MaxArchiveBytes)
	if e != nil {
		return nil, e
	}
	sum := sha256.Sum256(raw)
	if hex.EncodeToString(sum[:]) != v.Descriptor.ArchiveSHA256 || fmt.Sprint(len(raw)) != string(v.Descriptor.ArchiveBytes) {
		return nil, fmt.Errorf("artifact digest or size mismatch")
	}
	return raw, nil
}
