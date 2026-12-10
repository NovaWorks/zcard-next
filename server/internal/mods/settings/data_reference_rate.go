package settings

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/NovaWorks/zcard-next/server/internal/mods/wallet"
	"github.com/NovaWorks/zcard-next/server/internal/platform/authn"
	"github.com/NovaWorks/zcard-next/server/internal/platform/tenancy"
	kerrors "github.com/go-kratos/kratos/v3/errors"
	khttp "github.com/go-kratos/kratos/v3/transport/http"
	"github.com/shopspring/decimal"
)

var fiatCode = regexp.MustCompile(`^[A-Z]{3}$`)

type referenceRate struct {
	Base   string          `json:"base"`
	Quote  string          `json:"quote"`
	Rate   decimal.Decimal `json:"rate"`
	Date   string          `json:"date"`
	Source string          `json:"source"`
}

type rateCacheEntry struct {
	value   referenceRate
	expires time.Time
}

type referenceRates struct {
	client  *http.Client
	baseURL string
	mu      sync.Mutex
	cache   map[string]rateCacheEntry
}

func (f *referenceRates) get(ctx context.Context, base, quote string) (referenceRate, error) {
	var result referenceRate
	if !fiatCode.MatchString(base) || !fiatCode.MatchString(quote) {
		return result, kerrors.BadRequest("settings.FX_INVALID_CURRENCY", "币种须为三位 ISO 代码")
	}
	now := time.Now().UTC()
	if base == quote {
		return referenceRate{Base: base, Quote: quote, Rate: decimal.NewFromInt(1), Date: now.Format(time.DateOnly), Source: "identity"}, nil
	}
	key := base + "/" + quote
	f.mu.Lock()
	cached := f.cache[key]
	f.mu.Unlock()
	if cached.expires.After(now) {
		return cached.value, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, f.baseURL+"/v2/rate/"+key, nil)
	if err != nil {
		return result, err
	}
	req.Header.Set("Accept", "application/json")
	res, err := f.client.Do(req)
	if err != nil {
		return result, kerrors.ServiceUnavailable("settings.FX_UNAVAILABLE", "参考汇率服务暂不可用")
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return result, kerrors.ServiceUnavailable("settings.FX_UNAVAILABLE", fmt.Sprintf("参考汇率服务返回 HTTP %d", res.StatusCode))
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 4096)).Decode(&result); err != nil {
		return result, kerrors.ServiceUnavailable("settings.FX_INVALID", "参考汇率响应无效")
	}
	date, err := time.Parse(time.DateOnly, result.Date)
	if err != nil || date.After(now) || now.Sub(date) > 7*24*time.Hour || result.Base != base || result.Quote != quote || !result.Rate.IsPositive() || result.Rate.Exponent() < -30 || result.Rate.GreaterThan(decimal.NewFromInt(1_000_000_000)) {
		return referenceRate{}, kerrors.ServiceUnavailable("settings.FX_INVALID", "参考汇率币种、有效日期或数值无效")
	}
	result.Source = "frankfurter"
	f.mu.Lock()
	if len(f.cache) >= 256 {
		clear(f.cache)
	}
	f.cache[key] = rateCacheEntry{value: result, expires: now.Add(time.Hour)}
	f.mu.Unlock()
	return result, nil
}

// RegisterCurrencyReferenceRate exposes a read-only reference quote. A returned
// rate never changes configured settlement rates or a previously booked amount.
func RegisterCurrencyReferenceRate(srv *khttp.Server) {
	rates := &referenceRates{
		client:  &http.Client{Timeout: 5 * time.Second, CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }},
		baseURL: "https://api.frankfurter.dev",
		cache:   make(map[string]rateCacheEntry),
	}
	srv.Route("/api/v1/admin/currencies").GET("/reference-rate", func(c khttp.Context) error {
		khttp.SetOperation(c, "/zcard.api.admin.v1.AdminCurrencyService/GetReferenceRate")
		return currencyAdminResponse(c, func(ctx context.Context) (any, error) {
			base := strings.ToUpper(strings.TrimSpace(c.Query().Get("base")))
			quote := strings.ToUpper(strings.TrimSpace(c.Query().Get("quote")))
			return rates.get(ctx, base, quote)
		})
	})
}

func currencyAdminResponse(c khttp.Context, fn func(context.Context) (any, error)) error {
	handler := c.Middleware(func(ctx context.Context, _ any) (any, error) { return fn(ctx) })
	out, err := handler(c, nil)
	if err != nil {
		return err
	}
	return c.Result(http.StatusOK, out)
}

// RegisterUSDWalletMigration keeps migration independent of the regular base
// currency setting. Each approved account is moved in one ledger transaction.
func (s *AdminCurrencyService) RegisterUSDWalletMigration(srv *khttp.Server) {
	repo := wallet.NewWalletRepoImpl(s.data)
	srv.Route("/api/v1/admin/currencies").POST("/usd-wallet-migration", func(c khttp.Context) error {
		khttp.SetOperation(c, "/zcard.api.admin.v1.AdminCurrencyService/MigrateUSDWallet")
		return currencyAdminResponse(c, func(ctx context.Context) (any, error) {
			claims := authn.ClaimsFromContext(ctx)
			tenant, err := tenancy.Require(ctx)
			if claims == nil || claims.Realm != authn.RealmAdmin || err != nil || tenant.SubsiteID != tenancy.MainSubsiteID {
				return nil, kerrors.Forbidden("settings.MAIN_ADMIN_REQUIRED", "仅主站管理员可迁移余额")
			}
			var input wallet.USDMigration
			if err := c.Bind(&input); err != nil {
				return nil, kerrors.BadRequest("settings.USD_MIGRATION_INVALID", "请求参数无效")
			}
			return repo.MigrateUSD(ctx, input, claims.Subject)
		})
	})
}
