package server

import (
	"context"

	khttp "github.com/go-kratos/kratos/v3/transport/http"

	adminv1 "github.com/NovaWorks/zcard-next/server/api/admin/v1"
	"github.com/NovaWorks/zcard-next/server/internal/data"
	"github.com/NovaWorks/zcard-next/server/internal/mods/affiliate"
	"github.com/NovaWorks/zcard-next/server/internal/mods/audit"
	"github.com/NovaWorks/zcard-next/server/internal/mods/authz"
	"github.com/NovaWorks/zcard-next/server/internal/mods/catalog"
	"github.com/NovaWorks/zcard-next/server/internal/mods/content"
	"github.com/NovaWorks/zcard-next/server/internal/mods/coupon"
	"github.com/NovaWorks/zcard-next/server/internal/mods/dashboard"
	"github.com/NovaWorks/zcard-next/server/internal/mods/fulfillment"
	"github.com/NovaWorks/zcard-next/server/internal/mods/identity"
	"github.com/NovaWorks/zcard-next/server/internal/mods/inventory"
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
	"github.com/NovaWorks/zcard-next/server/internal/mods/settings"
	"github.com/NovaWorks/zcard-next/server/internal/mods/supplier"
	"github.com/NovaWorks/zcard-next/server/internal/mods/supply"
	"github.com/NovaWorks/zcard-next/server/internal/mods/ticket"
	"github.com/NovaWorks/zcard-next/server/internal/mods/update"
	"github.com/NovaWorks/zcard-next/server/internal/mods/wallet"
)

// AdminHTTPServices keeps production and the permission contract test on the
// same registration path, including handlers outside the protobuf API.
type AdminHTTPServices struct {
	Auth          *identity.AdminAuthService
	Install       *settings.AdminInstallService
	Settings      *settings.AdminSettingsService
	Role          *authz.RoleService
	Admin         *authz.AdminUserService
	Currency      *settings.AdminCurrencyService
	MemberLevel   *memberlevel.AdminMemberLevelService
	Coupon        *coupon.AdminCouponService
	LotteryAdmin  *lottery.AdminService
	Dashboard     *dashboard.AdminDashboardService
	CatalogAdmin  *catalog.AdminCatalogService
	Inv           *inventory.AdminInventoryService
	OrderAdmin    *order.AdminOrderService
	PayAdmin      *payment.AdminPaymentService
	WalletAdmin   *wallet.AdminWalletService
	FulfillAdmin  *fulfillment.AdminFulfillmentService
	SupplyAdmin   *supply.AdminSupplyService
	ProcureAdmin  *procurement.AdminProcurementService
	SupplierAdmin *supplier.AdminSupplierService
	ContentAdmin  *content.AdminContentService
	NotifyAdmin   *notify.AdminNotifyService
	AuditAdmin    *audit.AdminAuditService
	TicketAdmin   *ticket.AdminTicketService
	MediaAdmin    *media.AdminMediaService
	LicenseAdmin  *license.AdminLicenseService
	PluginAdmin   *plugin.AdminPluginService
	ResellerAdmin *reseller.AdminResellerService
	UserManage    *identity.AdminUserManageService
	Update        *update.AdminUpdateService
}

func (a AdminHTTPServices) register(srv *khttp.Server, d *data.Data, includeInstall bool, checkoutBlocker func(context.Context) (string, error)) {
	adminv1.RegisterAdminAuthServiceHTTPServer(srv, a.Auth)
	if includeInstall {
		adminv1.RegisterAdminInstallServiceHTTPServer(srv, a.Install)
	}
	adminv1.RegisterAdminSettingsServiceHTTPServer(srv, a.Settings)
	adminv1.RegisterRoleServiceHTTPServer(srv, a.Role)
	adminv1.RegisterAdminUserServiceHTTPServer(srv, a.Admin)
	adminv1.RegisterAdminCurrencyServiceHTTPServer(srv, a.Currency)
	settings.RegisterCurrencyReferenceRate(srv)
	a.Currency.RegisterUSDWalletMigration(srv)
	a.Currency.RegisterUSDCutover(srv, checkoutBlocker)
	adminv1.RegisterAdminMemberLevelServiceHTTPServer(srv, a.MemberLevel)
	adminv1.RegisterAdminCouponServiceHTTPServer(srv, a.Coupon)
	adminv1.RegisterAdminLotteryServiceHTTPServer(srv, a.LotteryAdmin)
	adminv1.RegisterAdminDashboardServiceHTTPServer(srv, a.Dashboard)
	affiliate.RegisterAdminCommissionReversal(srv, d, wallet.ProvidePortWallet(wallet.NewWalletRepoImpl(d)))
	adminv1.RegisterAdminCatalogServiceHTTPServer(srv, a.CatalogAdmin)
	adminv1.RegisterAdminInventoryServiceHTTPServer(srv, a.Inv)
	adminv1.RegisterAdminOrderServiceHTTPServer(srv, a.OrderAdmin)
	adminv1.RegisterAdminPaymentServiceHTTPServer(srv, a.PayAdmin)
	adminv1.RegisterAdminWalletServiceHTTPServer(srv, a.WalletAdmin)
	adminv1.RegisterAdminFulfillmentServiceHTTPServer(srv, a.FulfillAdmin)
	adminv1.RegisterAdminSupplyServiceHTTPServer(srv, a.SupplyAdmin)
	adminv1.RegisterAdminProcurementServiceHTTPServer(srv, a.ProcureAdmin)
	adminv1.RegisterAdminSupplierServiceHTTPServer(srv, a.SupplierAdmin)
	adminv1.RegisterAdminContentServiceHTTPServer(srv, a.ContentAdmin)
	adminv1.RegisterAdminNotifyServiceHTTPServer(srv, a.NotifyAdmin)
	adminv1.RegisterAdminAuditServiceHTTPServer(srv, a.AuditAdmin)
	adminv1.RegisterAdminTicketServiceHTTPServer(srv, a.TicketAdmin)
	a.MediaAdmin.RegisterVideoUpload(srv)
	adminv1.RegisterAdminMediaServiceHTTPServer(srv, a.MediaAdmin)
	adminv1.RegisterAdminLicenseServiceHTTPServer(srv, a.LicenseAdmin)
	a.PluginAdmin.RegisterMarket(srv)
	a.PluginAdmin.RegisterMarketAccount(srv)
	a.PluginAdmin.RegisterImport(srv)
	a.PluginAdmin.RegisterDrivers(srv)
	a.PluginAdmin.RegisterSettings(srv)
	// 插件接口、访客标识、界面清单与 /plugin-ui/ 托管：前台与回调路由不挂 JWT（webhook 由插件自己验签，
	// 前台接口凭访客标识）；/api/v1/admin/plugins/ui 须先于生成的 /plugins/{plugin_id}，/plugin-ui/ 须先于 SPA 兜底。
	a.PluginAdmin.RegisterRoutes(srv)
	a.PluginAdmin.RegisterUI(srv)
	adminv1.RegisterAdminPluginServiceHTTPServer(srv, a.PluginAdmin)
	adminv1.RegisterAdminResellerServiceHTTPServer(srv, a.ResellerAdmin)
	adminv1.RegisterAdminUserManageServiceHTTPServer(srv, a.UserManage)
	adminv1.RegisterAdminUpdateServiceHTTPServer(srv, a.Update)
}
