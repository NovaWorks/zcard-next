package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/NovaWorks/zcard-next/server/internal/mods/authz"
	"github.com/NovaWorks/zcard-next/server/internal/mods/identity"
	identityport "github.com/NovaWorks/zcard-next/server/internal/mods/identity/port"
	"github.com/NovaWorks/zcard-next/server/internal/mods/settings"
	"github.com/NovaWorks/zcard-next/server/internal/platform/authn"

	"github.com/go-kratos/kratos/v3/errors"
	"github.com/go-kratos/kratos/v3/middleware"
	"github.com/go-kratos/kratos/v3/transport"
	khttp "github.com/go-kratos/kratos/v3/transport/http"
)

// Exercise the production registrations in memory. End dispatch at middleware
// before any business logic. An endpoint that skips middleware fails the test.
func TestAdminPolicyRoutes(t *testing.T) {
	dir := authz.BuildDirectory()
	var matched authz.RouteInfo
	var public bool
	capture := func(_ middleware.Handler) middleware.Handler {
		return func(ctx context.Context, _ any) (any, error) {
			tr, _ := transport.FromServerContext(ctx)
			ht := tr.(khttp.Transporter)
			matched = authz.RouteInfo{Method: ht.Request().Method, Path: ht.PathTemplate()}
			_, protected, err := adminPermission(tr, dir)
			if err != nil {
				t.Errorf("%v: %s: %v", matched, tr.Operation(), err)
			}
			public = !protected
			return nil, errors.Forbidden("TEST_STOP", "end of permission check")
		}
	}
	skipDecode := func(*http.Request, any) error { return nil }
	srv := khttp.NewServer(khttp.Middleware(capture), khttp.RequestDecoder(skipDecode), khttp.RequestVarsDecoder(skipDecode), khttp.RequestQueryDecoder(skipDecode))
	(AdminHTTPServices{Currency: &settings.AdminCurrencyService{}}).register(srv, nil, true, nil)
	var routes []authz.RouteInfo
	if err := srv.WalkRoute(func(r khttp.RouteInfo) error {
		if strings.HasPrefix(r.Path, adminPathPrefix) {
			routes = append(routes, authz.RouteInfo{Method: r.Method, Path: r.Path})
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := dir.ReconcileAll(routes, adminPathPrefix); err != nil {
		t.Fatal(err)
	}
	param := regexp.MustCompile(`\{[^}]+\}`)
	var publicCount int
	for _, route := range routes {
		matched = authz.RouteInfo{}
		public = false
		req := httptest.NewRequest(route.Method, param.ReplaceAllString(route.Path, "1"), nil)
		srv.ServeHTTP(httptest.NewRecorder(), req)
		if matched != route {
			t.Errorf("%v: expected admin middleware, matched %v", route, matched)
		}
		if public {
			publicCount++
		}
	}
	if publicCount != 7 {
		t.Errorf("expected 4 login and 3 initial setup operations, got %d", publicCount)
	}
	t.Logf("checked %d admin routes, %d pre-authentication operations", len(routes), publicCount)
}

type policyRoles struct{ authz.RoleRepo }

func (policyRoles) RoleByID(_ context.Context, id uint64) (*authz.RoleDetail, error) {
	switch id {
	case 2:
		return &authz.RoleDetail{ID: id, Code: "super_admin", IsBuiltin: true, Permissions: []string{"supplier:write"}}, nil
	case 4:
		return &authz.RoleDetail{ID: id, Code: "operator", IsBuiltin: true, Permissions: []string{"supplier:write", "*"}}, nil
	default:
		return nil, authz.ErrRoleNotFound
	}
}

type policyAccount struct{ role uint64 }

func (a policyAccount) Admin(context.Context, uint64) (*identityport.AdminAccount, error) {
	return &identityport.AdminAccount{Enabled: true, RoleID: a.role}, nil
}

func TestAdminPolicyEnforcement(t *testing.T) {
	signer, err := authn.NewSigner([]byte(strings.Repeat("a", 32)), []byte(strings.Repeat("b", 32)), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	token, _, err := signer.Issue(authn.RealmAdmin, 1, "test", 2)
	if err != nil {
		t.Fatal(err)
	}
	const path = "/api/v1/admin/supplier/accounts/{id}/ip-whitelist"
	const op = adminOpPrefix + "AdminSupplierService/SetSupplierIPWhitelist"
	for _, tc := range []struct {
		name, operation, token string
		role                   uint64
		want                   int
	}{
		{"missing login", op, "", 2, 401},
		{"revoked role", op, token, 3, 403},
		{"ordinary with legacy grants", op, token, 4, 403},
		{"matching role", op, token, 2, 204},
		{"undeclared operation", adminOpPrefix + "Test/Unknown", token, 2, 403},
		{"missing operation", "", token, 2, 403},
		{"wrong namespace", "/other.Test/Method", token, 2, 403},
		{"public operation on protected route", adminOpPrefix + "AdminAuthService/Login", "", 2, 403},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := khttp.NewServer(khttp.Middleware(adminAuthMiddleware(signer, authz.NewRbacUsecase(policyRoles{}, authz.BuildDirectory()), authz.BuildDirectory(), policyAccount{tc.role})))
			srv.Route("/").PUT(path, func(c khttp.Context) error {
				khttp.SetOperation(c, tc.operation)
				_, err := c.Middleware(func(ctx context.Context, _ any) (any, error) {
					if identity.ClaimsFromContext(ctx) == nil {
						t.Fatal("missing admin identity")
					}
					c.Response().WriteHeader(http.StatusNoContent)
					return nil, nil
				})(c, nil)
				return err
			})
			req := httptest.NewRequest(http.MethodPut, strings.Replace(path, "{id}", "1", 1), nil)
			if tc.token != "" {
				req.Header.Set("Authorization", "Bearer "+tc.token)
			}
			w := httptest.NewRecorder()
			srv.ServeHTTP(w, req)
			if w.Code != tc.want {
				t.Fatalf("got %d, want %d", w.Code, tc.want)
			}
		})
	}
}

type policyGRPC struct {
	transport.Transporter
	operation string
	header    policyHeader
}
type policyHeader struct {
	transport.Header
	bearer string
}

func (h policyHeader) Get(name string) string {
	if strings.EqualFold(name, "Authorization") {
		return h.bearer
	}
	return ""
}
func (tr policyGRPC) Kind() transport.Kind            { return transport.KindGRPC }
func (tr policyGRPC) Operation() string               { return tr.operation }
func (tr policyGRPC) RequestHeader() transport.Header { return tr.header }

func TestAdminPolicyGRPC(t *testing.T) {
	signer, err := authn.NewSigner([]byte(strings.Repeat("a", 32)), []byte(strings.Repeat("b", 32)), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	token, _, err := signer.Issue(authn.RealmAdmin, 1, "test", 2)
	if err != nil {
		t.Fatal(err)
	}
	dir := authz.BuildDirectory()
	handler := adminAuthMiddleware(signer, authz.NewRbacUsecase(policyRoles{}, dir), dir, policyAccount{2})(func(context.Context, any) (any, error) { return nil, nil })
	for _, tc := range []struct {
		op, bearer string
		want       int
	}{
		{adminOpPrefix + "AdminAuthService/Login", "", 200},
		{adminOpPrefix + "AdminAuthService/GetProfile", "", 401},
		{adminOpPrefix + "AdminAuthService/GetProfile", "Bearer " + token, 403},
		{adminOpPrefix + "Test/Unknown", "Bearer " + token, 403},
		{adminOpPrefix + "AdminInstallService/PerformInstall", "", 403},
		{"/zcard.api.storefront.v1.Test/Method", "", 200},
	} {
		ctx := transport.NewServerContext(context.Background(), policyGRPC{operation: tc.op, header: policyHeader{bearer: tc.bearer}})
		_, err := handler(ctx, nil)
		if errors.Code(err) != tc.want {
			t.Errorf("%s got %d, want %d", tc.op, errors.Code(err), tc.want)
		}
	}
}
