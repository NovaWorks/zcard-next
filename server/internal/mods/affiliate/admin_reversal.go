package affiliate

import (
	"context"
	"net/http"
	"strconv"

	"github.com/NovaWorks/zcard-next/server/internal/data"
	walletport "github.com/NovaWorks/zcard-next/server/internal/mods/wallet/port"
	"github.com/NovaWorks/zcard-next/server/internal/platform/authn"
	"github.com/NovaWorks/zcard-next/server/internal/platform/tenancy"
	kerrors "github.com/go-kratos/kratos/v3/errors"
	khttp "github.com/go-kratos/kratos/v3/transport/http"
)

type reversalSnapshot struct {
	Status   string `json:"status"`
	Amount   int64  `json:"amount_cents"`
	Currency string `json:"currency"`
}

type reversalRequest struct {
	reversalSnapshot
	Reason string `json:"reason"`
}

type reversalPlan struct {
	reversalSnapshot
	OrderID    uint64 `json:"order_id,string"`
	ReferrerID uint64 `json:"referrer_id,string"`
	Debit      int64  `json:"debit_cents"`
}

func RegisterAdminCommissionReversal(server *khttp.Server, d *data.Data, wallet walletport.Wallet) {
	path := "/api/v1/admin/affiliate/commissions"
	handler := func(c khttp.Context) error {
		preview := c.Request().Method == http.MethodGet
		op := "ReverseCommission"
		if preview {
			op = "PreviewCommissionReversal"
		}
		khttp.SetOperation(c, "/zcard.api.admin.v1.AdminDashboardService/"+op)
		run := c.Middleware(func(ctx context.Context, _ any) (any, error) {
			claims := authn.ClaimsFromContext(ctx)
			tenant, err := tenancy.Require(ctx)
			if claims == nil || claims.Subject == 0 || claims.Realm != authn.RealmAdmin || err != nil || tenant.SubsiteID != tenancy.MainSubsiteID {
				return nil, kerrors.Forbidden("affiliate.MAIN_ADMIN_REQUIRED", "仅主站有钱包调账权限的管理员可冲正佣金")
			}
			id, err := strconv.ParseUint(c.Vars().Get("id"), 10, 64)
			if err != nil || id == 0 {
				return nil, kerrors.BadRequest("affiliate.REVERSAL_INVALID", "佣金编号无效")
			}
			var input *reversalRequest
			if !preview {
				input = new(reversalRequest)
				if err = c.Bind(input); err != nil {
					return nil, kerrors.BadRequest("affiliate.REVERSAL_INVALID", "冲正参数无效")
				}
			}
			return reverseCommission(ctx, d, wallet, id, claims.Subject, input)
		})
		out, err := run(c, nil)
		if err != nil {
			return err
		}
		c.Response().Header().Set("Cache-Control", "no-store")
		return c.Result(http.StatusOK, out)
	}
	server.Route(path).GET("/{id}/reversal", handler)
	server.Route(path).POST("/{id}/reversal", handler)
}
