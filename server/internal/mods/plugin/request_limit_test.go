package plugin

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

// P8：后台插件接口按 256 KiB 硬上限放行（具体按接口声明由 Task 5 处理器再收紧），其余插件管理路径仍是 64 KiB。
func TestRequestBodyLimitForAdminPluginRoutes(t *testing.T) {
	read := func(path string, n int) error {
		var err error
		h := RequestBodyLimit(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, err = io.ReadAll(r.Body)
		}))
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, path, bytes.NewReader(make([]byte, n))))
		return err
	}
	for _, tc := range []struct {
		path string
		n    int
		ok   bool
	}{
		{"/api/v1/admin/plugins/demo/routes/records", 256 << 10, true},
		{"/api/v1/admin/plugins/demo/routes/records", 256<<10 + 1, false},
		{"/api/v1/admin/plugins/demo/settings", 64 << 10, true},
		{"/api/v1/admin/plugins/demo/settings", 64<<10 + 1, false},
		{"/api/v1/admin/plugins/demo/data/purge", 64<<10 + 1, false},
		{"/api/v1/admin/plugins/demo/routes/a/b", 64<<10 + 1, false},
		{"/api/v1/admin/plugins/demo/routes/", 64<<10 + 1, false},
		{"/api/v1/admin/plugins/ui", 64<<10 + 1, false},
	} {
		if err := read(tc.path, tc.n); (err == nil) != tc.ok {
			t.Errorf("%s %d 字节: err=%v, 期望放行=%v", tc.path, tc.n, err, tc.ok)
		}
	}
}
