package adapter

import (
	"context"
	"errors"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/NovaWorks/zcard-next/server/internal/mods/payment/port"
	khttp "github.com/go-kratos/kratos/v3/transport/http"
)

func MPayDevice(ctx context.Context) string {
	if r, ok := khttp.RequestFromServerContext(ctx); ok {
		ua := strings.ToLower(r.UserAgent())
		for _, d := range [][2]string{{"micromessenger", "wechat"}, {"alipayclient", "alipay"}, {"qq/", "qq"}, {"mobile", "mobile"}, {"android", "mobile"}, {"iphone", "mobile"}, {"ipad", "mobile"}} {
			if strings.Contains(ua, d[0]) {
				return d[1]
			}
		}
	}
	return "pc"
}

var mpayPayPath = regexp.MustCompile(`^/cashier/pay/[A-Za-z0-9_-]+/[A-Za-z0-9_-]+$`)

func (a *MPayAdapter) createAPI(ctx context.Context, c MPayConfig, params map[string]string) (*port.RedirectInfo, error) {
	form := url.Values{}
	for k, v := range params {
		form.Set(k, v)
	}
	var res struct {
		Code   int
		Trade  string `json:"trade_no"`
		PayURL string `json:"payurl"`
	}
	if err := a.post(ctx, c.Origin+"/mapi.php", form, &res); err != nil {
		return nil, err
	}
	if res.Code != 1 || !mpayTrade.MatchString(res.Trade) {
		return nil, errors.New("mpay: 下单未确认，请核对原订单后再试")
	}
	u, err := mpayURL(res.PayURL)
	if err != nil || "https://"+strings.ToLower(u.Host) != c.Origin || u.RawPath != "" || u.RawQuery != "" || u.ForceQuery || !mpayPayPath.MatchString(u.Path) {
		return nil, errors.New("mpay: 收银台链接无效，请核对原订单")
	}
	return &port.RedirectInfo{ChannelOrderNo: res.Trade, Type: "redirect", Payload: jsonMust(map[string]string{"url": res.PayURL})}, nil
}

type MPayOrder struct {
	Code   int
	Status *int
	PID    string
	Ref    string `json:"out_trade_no"`
	Trade  string `json:"trade_no"`
	Type   string
	Money  string
}

func (a *MPayAdapter) TestApplication(ctx context.Context, c MPayConfig) error {
	var r struct {
		Code, Active int
		PID          string
	}
	err := a.post(ctx, c.Origin+"/api.php", url.Values{"pid": {c.PID}, "key": {c.Key}, "act": {"query"}}, &r)
	if err != nil {
		return err
	}
	if r.Code != 1 || r.Active != 1 || r.PID != c.PID {
		return errors.New("mpay: 请检查应用 PID、KEY 和启用状态")
	}
	return nil
}

const (
	MPayPageSize = 20
	MPayMaxPage  = 1_000_000
)

func (a *MPayAdapter) Orders(ctx context.Context, c MPayConfig, page int) ([]MPayOrder, error) {
	if page < 1 || page > MPayMaxPage {
		return nil, errors.New("mpay: 无效页码")
	}
	var r struct {
		Code int
		Data []MPayOrder
	}
	err := a.post(ctx, c.Origin+"/api.php", url.Values{"pid": {c.PID}, "key": {c.Key}, "act": {"orders"}, "page": {strconv.Itoa(page)}, "limit": {strconv.Itoa(MPayPageSize)}}, &r)
	if err != nil {
		return nil, err
	}
	if r.Code != 1 || r.Data == nil || len(r.Data) > MPayPageSize {
		return nil, errors.New("mpay: 无法获取订单列表")
	}
	for _, v := range r.Data {
		if v.PID != c.PID || v.Status == nil || (*v.Status != 0 && *v.Status != 1) ||
			v.Ref == "" || utf8.RuneCountInString(v.Ref) > 64 ||
			!mpayAmount.MatchString(v.Money) || v.Money == "0.00" ||
			(v.Trade != "" && !mpayTrade.MatchString(v.Trade)) || (v.Type != "" && !mpayType.MatchString(v.Type)) ||
			(*v.Status == 1 && (v.Trade == "" || v.Type == "")) {
			return nil, errors.New("mpay: 列表应用或订单字段不匹配")
		}
	}
	return r.Data, nil
}
