//go:build fullstack

package web

import (
	"context"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

func TestStandaloneSocialPageOverridesThemeAndKeepsDynamicAlias(t *testing.T) {
	previous := storefrontFS
	defer func() { storefrontFS = previous }()
	storefrontFS = fstest.MapFS{"service-page/service.html": {Data: []byte(`<html>standalone-service</html>`)}, "service-page/assets/service-fixture.js": {Data: []byte(`console.log('service')`)}, "service-page/icons/user.svg": {Data: []byte(`<svg xmlns="http://www.w3.org/2000/svg"></svg>`)}}
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("shop-theme")) })
	active := "custom-service"
	handler := NewSocialPageHandler(next, func(_ context.Context, slug string) (bool, error) { return slug == active, nil })
	check := func(method, path string, status int, body string) *httptest.ResponseRecorder {
		t.Helper()
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(method, path, nil))
		if w.Code != status || (body != "" && !strings.Contains(w.Body.String(), body)) {
			t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body.String())
		}
		return w
	}
	index := check("GET", "/custom-service", 200, "standalone-service")
	for _, auth := range []string{"login", "register", "forgot-password"} {
		query := "?redirect=%2Fcustom-service%3Ftab%3Dhistory&ref=fixture"
		for _, method := range []string{"GET", "HEAD"} {
			redirect := check(method, "/service-page/"+auth+query, http.StatusFound, "")
			if redirect.Header().Get("Location") != "/"+auth+query || redirect.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("legacy auth lost main-store destination: %v", redirect.Header())
			}
		}
		check("GET", "/"+auth+query, 200, "shop-theme")
	}
	if index.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("dynamic entry cached")
	}
	check("GET", "/haoma", 200, "shop-theme")
	active = "another-custom-name"
	check("GET", "/custom-service", 200, "shop-theme")
	check("GET", "/another-custom-name", 200, "standalone-service")
	if result := check("HEAD", "/another-custom-name", 200, ""); result.Body.Len() != 0 {
		t.Fatal("HEAD wrote a body")
	}
	asset := check("GET", "/service-page/assets/service-fixture.js", 200, "console.log")
	if !strings.Contains(asset.Header().Get("Cache-Control"), "immutable") || !strings.Contains(asset.Header().Get("Content-Type"), "javascript") {
		t.Fatal("standalone asset headers", asset.Header())
	}
	check("GET", "/service-page/assets/missing.js", 404, "")
	check("GET", "/service-page/icons/../service.html", 404, "")
	check("POST", "/another-custom-name", 200, "shop-theme")
}

func TestBundledSocialPageHasIndependentEntryAndAssets(t *testing.T) {
	raw, err := fs.ReadFile(storefrontFS, "service-page/service.html")
	if err != nil {
		t.Fatal("release is missing standalone service page; run storefront build", err)
	}
	if !strings.Contains(string(raw), `id="service-app"`) || !strings.Contains(string(raw), `/service-page/assets/`) {
		t.Fatal("wrong standalone entry")
	}
	icons, err := fs.ReadDir(storefrontFS, "service-page/icons")
	if err != nil || len(icons) < 20 {
		t.Fatal("missing service page icon assets", err)
	}
}
