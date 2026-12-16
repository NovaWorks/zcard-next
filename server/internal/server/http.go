package server

// HTTP Server：单进程承载 admin/storefront/supply 三面 API + 回调 + 健康检查。
// 中间件栈：recovery → logging → adminAuth → validate（后台按操作名和路径校验，
// 仅 /api/v1/admin/* 前缀；回调与供货路由绝不挂 JWT，架构测试规则 9）。

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/go-kratos/kratos/v3/log"
	"github.com/go-kratos/kratos/v3/middleware/recovery"
	"github.com/go-kratos/kratos/v3/middleware/selector"
	"github.com/go-kratos/kratos/v3/middleware/validate"
	khttp "github.com/go-kratos/kratos/v3/transport/http"
	"go.einride.tech/aip/fieldbehavior"
	"google.golang.org/protobuf/proto"

	storefrontv1 "github.com/NovaWorks/zcard-next/server/api/storefront/v1"
	supplyv1 "github.com/NovaWorks/zcard-next/server/api/supply/v1"
	"github.com/NovaWorks/zcard-next/server/internal/conf"
	"github.com/NovaWorks/zcard-next/server/internal/data"
	"github.com/NovaWorks/zcard-next/server/internal/mods/affiliate"
	"github.com/NovaWorks/zcard-next/server/internal/mods/audit"
	"github.com/NovaWorks/zcard-next/server/internal/mods/authz"
	"github.com/NovaWorks/zcard-next/server/internal/mods/authz/port"
	"github.com/NovaWorks/zcard-next/server/internal/mods/captcha"
	"github.com/NovaWorks/zcard-next/server/internal/mods/catalog"
	"github.com/NovaWorks/zcard-next/server/internal/mods/content"
	"github.com/NovaWorks/zcard-next/server/internal/mods/coupon"
	"github.com/NovaWorks/zcard-next/server/internal/mods/fulfillment"
	"github.com/NovaWorks/zcard-next/server/internal/mods/identity"
	identityport "github.com/NovaWorks/zcard-next/server/internal/mods/identity/port"
	"github.com/NovaWorks/zcard-next/server/internal/mods/license"
	"github.com/NovaWorks/zcard-next/server/internal/mods/lottery"
	"github.com/NovaWorks/zcard-next/server/internal/mods/media"
	"github.com/NovaWorks/zcard-next/server/internal/mods/memberlevel"
	"github.com/NovaWorks/zcard-next/server/internal/mods/notify"
	"github.com/NovaWorks/zcard-next/server/internal/mods/order"
	"github.com/NovaWorks/zcard-next/server/internal/mods/payment"
	"github.com/NovaWorks/zcard-next/server/internal/mods/plugin"
	"github.com/NovaWorks/zcard-next/server/internal/mods/procurement"
	"github.com/NovaWorks/zcard-next/server/internal/mods/reseller"
	"github.com/NovaWorks/zcard-next/server/internal/mods/seo"
	"github.com/NovaWorks/zcard-next/server/internal/mods/settings"
	"github.com/NovaWorks/zcard-next/server/internal/mods/supplier"
	"github.com/NovaWorks/zcard-next/server/internal/mods/supply"
	supplyport "github.com/NovaWorks/zcard-next/server/internal/mods/supply/port"
	"github.com/NovaWorks/zcard-next/server/internal/mods/ticket"
	"github.com/NovaWorks/zcard-next/server/internal/mods/wallet"
	"github.com/NovaWorks/zcard-next/server/internal/platform/authn"
	"github.com/NovaWorks/zcard-next/server/internal/platform/queue"
	"github.com/NovaWorks/zcard-next/server/internal/platform/tenancy"
	"github.com/NovaWorks/zcard-next/server/internal/web"
)

// Version 构建注入（-ldflags -X），health/ping 下发。
var Version = "dev"

// NewHTTPServer 构造 HTTP server（wire provider）。
func NewHTTPServer(
	mode RunMode,
	admin AdminHTTPServices,
	c *conf.Server,
	d *data.Data,
	signer *authn.Signer,
	az port.Authorizer,
	adminReader identityport.AdminReader,
	catalogSvc *catalog.StoreCatalogService,
	reviewSvc *catalog.StoreReviewService,
	smsSvc *procurement.StoreSMSService,
	smsChannelSvc *supply.StoreSMSChannelService,
	socialProductSvc *order.StoreSocialProductService,
	socialOrderSvc *procurement.StoreSocialOrderService,
	supplyAPISvc *supplier.SupplyAPIService,
	supplierStoreSvc *supplier.StoreSupplierService,
	supplierRepo *supplier.SupplierRepoImpl,
	contentStoreSvc *content.StoreContentService,
	notifyStoreSvc *notify.StoreNotificationService,
	couponStoreSvc *coupon.StoreCouponService,
	ticketStoreSvc *ticket.StoreTicketService,
	affiliateStoreSvc *affiliate.StoreAffiliateService,
	resellerRepo *reseller.ResellerRepo,
	userStoreSvc *identity.StoreUserService,
	auditRepo *audit.AuditRepo,
	confSvc *settings.StorefrontConfigService,
	captchaSvc *captcha.StoreCaptchaService,
	storeMediaSvc *media.StoreMediaService,
	memberLevelStoreSvc *memberlevel.StoreMemberLevelService,
	licenseStoreSvc *license.StoreLicenseService,
	lotteryStore *lottery.StoreService,
	procureSvc *procurement.ProcureService,
	upstreamGW supplyport.UpstreamGateway,
	orderStoreSvc *order.StoreOrderService,
	cartSvc *order.StoreCartService,
	payStoreSvc *payment.StorePaymentService,
	payRepo *payment.PaymentRepoImpl,
	walletStoreSvc *wallet.StoreWalletService,
	fulfillStoreSvc *fulfillment.StoreDeliveryService,
	enq queue.Enqueuer,
	dir *authz.Directory,
	tracker *audit.TrackRepo,
	seoSvc *seo.SeoService,
) *khttp.Server {
	// ⚠️ Kratos khttp.Filter 是整体替换（o.filters = filters）非追加——
	// 多次调用只有最后一次生效（曾致 supplier HMAC/CORS/租户被 audit 静默覆盖）。
	// 全部 Filter 必须合并为一次注册。
	requestTimeout := 30 * time.Second
	if c != nil && c.Http != nil && c.Http.Timeout != nil {
		requestTimeout = c.Http.Timeout.AsDuration()
	}
	var opts = []khttp.ServerOption{
		khttp.Filter(
			plugin.RequestBodyLimit,
			requestDeadlineFilter(requestTimeout),
			privateOrderResponseFilter,
			checkoutPeerFilter,
			corsFilter,
			// ：租户域名解析（Filter 层——中间件拿不到 Host；最外层确保全链路继承）
			tenantFilter(tenancyMainDomain(c), resellerRepo),
			settings.PreviewWriteGuard,
			// 未安装守门（在线安装 Web 向导；Filter 层直写 302）
			installGuard(admin.Install.WebInstalled),
			// ：对外供货 HMAC 四头鉴权（Filter 层能拿原始请求字节——签名不变式；
			// 仅 /api/supply/*，Ping 免签名；不挂 JWT，架构测试规则 9）
			supplier.SupplyAuthFilter(supplierRepo, 0),
			// ：变更类 admin 操作审计（Filter 层——中间件拿不到原始请求；
			// POST/PUT/DELETE 且 2xx；异步落库失败不阻断）
			audit.OpAuditFilter(auditRepo, signer,
				func(op string) (string, bool) {
					code, _, ok := dir.PermissionForOp(op)
					return code, ok
				},
				func(r *http.Request) string { return adminOpOfPath(r) },
			),
		),
		khttp.Middleware(
			recovery.Recovery(),
			requestLogging(log.Default()),
			adminAuthMiddleware(signer, az, dir, adminReader),
			validate.Validator(func(req any) error {
				if msg, ok := req.(proto.Message); ok {
					return fieldbehavior.ValidateRequiredFields(msg)
				}
				return nil
			}),
			// 语言中间件每个请求查两次设置表：插件前台高频接口与后台插件接口不用语言，跳过（终审 F2）
			selector.Server(i18nMiddleware(settings.NewRepoImpl(d))).
				Match(func(_ context.Context, operation string) bool { return !pluginHotOperation(operation) }).
				Build(),
			// ：storefront user realm JWT（解析失败放行——游客端点不受影响；
			// 需登录端点由业务侧 claims==nil 自行 401）
			userAuthMiddleware(signer),
			// ：storefront 访问埋点（PV/UV 明细 + 在线心跳；游客/登录均记，
			// 失败忽略）。仅挂 storefront operation，admin/supply/回调不埋。
			selector.Server(storefrontVisitMiddleware(tracker)).
				Match(func(_ context.Context, operation string) bool {
					return strings.HasPrefix(operation, "/zcard.api.storefront.v1.") ||
						strings.HasPrefix(operation, "/api/v1/storefront/")
				}).
				Build(),
		),
		khttp.Timeout(0),
	}
	if c != nil && c.Http != nil {
		if c.Http.Network != "" {
			opts = append(opts, khttp.Network(c.Http.Network))
		}
		if c.Http.Addr != "" {
			opts = append(opts, khttp.Address(c.Http.Addr))
		}
	}
	srv := khttp.NewServer(opts...)

	// 静态路由先于参数路由注册。首次安装完成后不注册安装 API。
	admin.register(srv, d, mode != ModeWorker && admin.Install.PrepareWebInstall(context.Background()), payStoreSvc.USDCheckoutBlocker)
	storefrontv1.RegisterStoreMemberLevelServiceHTTPServer(srv, memberLevelStoreSvc)
	storefrontv1.RegisterStoreLicenseServiceHTTPServer(srv, licenseStoreSvc)
	storefrontv1.RegisterStoreLotteryServiceHTTPServer(srv, lotteryStore)
	storefrontv1.RegisterStorefrontConfigServiceHTTPServer(srv, confSvc)
	storefrontv1.RegisterStoreCaptchaServiceHTTPServer(srv, captchaSvc)
	storefrontv1.RegisterStoreMediaServiceHTTPServer(srv, storeMediaSvc)
	storefrontv1.RegisterStoreOrderServiceHTTPServer(srv, orderStoreSvc)
	order.RegisterCardHTTPServer(srv, orderStoreSvc)
	storefrontv1.RegisterStoreCartServiceHTTPServer(srv, cartSvc)
	storefrontv1.RegisterStorePaymentServiceHTTPServer(srv, payStoreSvc)
	storefrontv1.RegisterStoreWalletServiceHTTPServer(srv, walletStoreSvc)
	storefrontv1.RegisterStoreDeliveryServiceHTTPServer(srv, fulfillStoreSvc)
	storefrontv1.RegisterStoreCatalogServiceHTTPServer(srv, catalogSvc)
	storefrontv1.RegisterStoreReviewServiceHTTPServer(srv, reviewSvc)
	supplyv1.RegisterSupplyServiceHTTPServer(srv, supplyAPISvc)
	storefrontv1.RegisterStoreSocialProductServiceHTTPServer(srv, socialProductSvc)
	storefrontv1.RegisterStoreSocialOrderServiceHTTPServer(srv, socialOrderSvc)
	storefrontv1.RegisterStoreSMSServiceHTTPServer(srv, smsSvc)
	storefrontv1.RegisterStoreSMSChannelServiceHTTPServer(srv, smsChannelSvc)
	storefrontv1.RegisterStoreContentServiceHTTPServer(srv, contentStoreSvc)
	storefrontv1.RegisterStoreNotificationServiceHTTPServer(srv, notifyStoreSvc)
	storefrontv1.RegisterStoreCouponServiceHTTPServer(srv, couponStoreSvc)
	storefrontv1.RegisterStoreTicketServiceHTTPServer(srv, ticketStoreSvc)
	storefrontv1.RegisterStoreAffiliateServiceHTTPServer(srv, affiliateStoreSvc)
	storefrontv1.RegisterStoreUserServiceHTTPServer(srv, userStoreSvc)
	storefrontv1.RegisterStoreSupplierServiceHTTPServer(srv, supplierStoreSvc)
	// ：素材静态服务（ETag + 白名单扩展；目录列表禁用）
	media.RegisterStatic(srv)
	// 主题模板静态服务（预览图；白名单图片扩展 + 防穿越）
	settings.RegisterTemplateStatic(srv)

	// B/C：协议兼容层（对外供货——让 dujiao-next / acg-faka 平台不改代码
	// 即可对接本站）。原生 handler 挂载（外部协议契约不进我们的 proto/OpenAPI）；
	// 不挂 JWT（架构测试规则 9）；须在 SPA 兜底前注册。
	supplier.RegisterDujiaoCompat(srv, supplyAPISvc)
	supplier.RegisterMCYCompat(srv, supplyAPISvc)
	supplier.RegisterAcgFakaCompat(srv, supplyAPISvc)

	// E：上游回调接收（采购三通道之回调；不挂 JWT，验签在 handler 内按驱动分支）
	procurement.RegisterUpstreamCallback(srv, procureSvc, upstreamGW)

	// 保留路径（规划 ：/api /uploads /health /payments /install 为保留前缀）
	registerHealth(srv, d, enq)

	// 启动对账（ fail-fast）：管理路由未声明权限点 → 拒绝启动
	if err := reconcileRoutes(srv, dir); err != nil {
		panic(err)
	}
	// ：审计过滤器路径 → operation 映射缓存（对账通过后必命中）
	buildAuditOpMap(dir)
	registerPaymentCallback(srv, payRepo, d)

	// SEO 基础（robots.txt / sitemap.xml）：动态生成，须在 SPA 兜底前注册
	registerSEO(srv, seoSvc)

	// fullstack SPA（）：storefront 兜底根 + admin 独立前缀；未匹配回落
	// index.html 由前端路由接管。保留前缀（/api /uploads /health /payments
	// /install）已注册的业务/静态路由优先命中，回落仅在未匹配时发生。
	adminBase := "/admin"
	if c != nil && c.AdminBasePath != "" {
		adminBase = c.AdminBasePath
	}
	if err := admin.Settings.SetAdminBasePath(adminBase); err != nil {
		panic(err)
	}
	if admin.SupplyAdmin != nil {
		admin.SupplyAdmin.SetSocialPageAdminPath(admin.Settings.AdminPath)
	}
	if web.Available() {
		adminUI := web.NewAdminHandler()
		srv.HandlePrefix("/", web.NewEntryHandler(admin.Settings.ThemeMiddleware(web.NewSocialPageHandler(web.NewStorefrontHandler(seoSvc, admin.Settings.ActiveTheme), func(ctx context.Context, slug string) (bool, error) {
			if tenancy.FromContext(ctx).SubsiteID != 0 {
				return false, nil
			}
			conn, _, err := data.FindSocialPage(ctx, data.Client(ctx, d), slug)
			return conn != nil, err
		})), adminUI.ServeAt, admin.Settings.AdminPath, "/"+strings.Trim(adminBase, "/")))
	}
	return srv
}

// registerSEO robots.txt + sitemap.xml（SPA 兜底前注册；均免鉴权）。
func registerSEO(srv *khttp.Server, seoSvc *seo.SeoService) {
	srv.HandleFunc("/robots.txt", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Cache-Control", "public, max-age=3600")
		_, _ = w.Write([]byte(seoSvc.RobotsTXT(r.Context(), r.Host)))
	})
	srv.HandleFunc("/sitemap.xml", func(w http.ResponseWriter, r *http.Request) {
		body, err := seoSvc.SitemapXML(r.Context(), r.Host)
		if err != nil {
			http.Error(w, "sitemap generate failed", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/xml; charset=utf-8")
		w.Header().Set("Cache-Control", "public, max-age=3600")
		_, _ = w.Write([]byte(body))
	})
}

// registerHealth 健康检查（DB 连通 + 队列模式 + 版本；/metrics Prometheus 接入内网口）。
func registerHealth(srv *khttp.Server, d *data.Data, enq queue.Enqueuer) {
	srv.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := contextWithTimeout(r)
		defer cancel()
		dbOK := d.Ping(ctx) == nil
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status":  map[string]bool{"server": true, "database": dbOK},
			"queue":   map[string]any{"enabled": enq.Enabled()},
			"version": Version,
			"dialect": string(d.Dialect),
		})
	})
}

// registerPaymentCallback 支付回调（ 统一入口——四重校验+幂等+markPaid）。
// 不挂 JWT（架构测试规则 9）；验签由渠道适配器完成（ 接真实渠道）。
func registerPaymentCallback(srv *khttp.Server, payRepo *payment.PaymentRepoImpl, d *data.Data) {
	payment.RegisterPaymentCallback(srv, payRepo, d)
}

// adminOpOfPath 请求路径 → Kratos operation（审计权限点查询用）。
// 生成路由的 operation = /<package>.<Service>/<Method>；对账目录已建立
// Method+Path → operation 映射，此处经 WalkRoute 反查（启动时缓存）。
func adminOpOfPath(r *http.Request) string {
	auditOpMu.Lock()
	defer auditOpMu.Unlock()
	if auditOpMap == nil {
		return ""
	}
	return auditOpMap[r.Method+" "+r.URL.Path]
}

// auditOpMap (Method Path) → operation 缓存（NewHTTPServer 装配时填充）。
var (
	auditOpMap map[string]string
	auditOpMu  sync.Mutex
)

// buildAuditOpMap 从对账目录构建路径映射。
func buildAuditOpMap(dir *authz.Directory) {
	m := map[string]string{}
	for _, p := range dir.All() {
		m[p.Method+" "+p.Path] = p.Op
	}
	auditOpMu.Lock()
	auditOpMap = m
	auditOpMu.Unlock()
}

func tenancyMainDomain(c *conf.Server) string { return "" } // 由 bootstrap 注入 Tenancy 配置后补齐

func contextWithTimeout(r *http.Request) (ctx context.Context, cancel context.CancelFunc) {
	return context.WithTimeout(r.Context(), 3*time.Second)
}

// Order data and bearer credentials must never be stored by shared caches.
func privateOrderResponseFilter(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		catalog := r.URL.Path == "/api/v1/storefront/products" || strings.HasPrefix(r.URL.Path, "/api/v1/storefront/products/")
		if catalog {
			w.Header().Add("Vary", "Authorization")
		}
		if strings.HasPrefix(r.URL.Path, "/api/v1/storefront/orders") ||
			(catalog && r.Header.Get("Authorization") != "") ||
			strings.HasPrefix(r.URL.Path, "/api/v1/storefront/cart") ||
			strings.HasPrefix(r.URL.Path, "/api/v1/storefront/payments") ||
			r.URL.Path == "/api/v1/storefront/payment/quote" ||
			(strings.HasPrefix(r.URL.Path, "/api/v1/admin/inventory/cards/") && strings.HasSuffix(r.URL.Path, "/content")) {
			w.Header().Set("Cache-Control", "no-store, private")
		}
		next.ServeHTTP(w, r)
	})
}

// corsFilter CORS 过滤器（开发阶段前后端联调）。
func corsFilter(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET,POST,PUT,DELETE,PATCH,OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Authorization,Content-Type,X-Requested-With,Accept-Language,Idempotency-Key,X-Order-Access-Token,X-Zcard-Visitor")
		w.Header().Set("Access-Control-Max-Age", "86400")
		if r.Method == "OPTIONS" {
			w.WriteHeader(http.StatusOK)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func requestDeadlineFilter(normal time.Duration) khttp.FilterFunc {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			timeout := normal
			if r.Method == http.MethodPost && r.URL.Path == "/api/v1/admin/media/video" {
				timeout = 10 * time.Minute
			}
			if timeout <= 0 {
				next.ServeHTTP(w, r)
				return
			}
			ctx, cancel := context.WithTimeout(r.Context(), timeout)
			defer cancel()
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}
