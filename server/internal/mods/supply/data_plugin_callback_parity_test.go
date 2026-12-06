package supply

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/NovaWorks/zcard-next/server/internal/mods/supply/adapter"
	supplyport "github.com/NovaWorks/zcard-next/server/internal/mods/supply/port"
	pc "github.com/NovaWorks/zcard-next/server/internal/platform/plugincontract"
	"github.com/NovaWorks/zcard-next/server/internal/platform/pluginruntime/drivertest"
)

// driverHosts 按插件 ID 把调用分给各自的夹具。
type driverHosts map[string]interface {
	Invoke(ctx context.Context, pluginID string, call pc.Call) (pc.Reply, error)
	DriverSpec(ctx context.Context, pluginID string) (pc.DriverSpec, error)
}

func (h driverHosts) Invoke(ctx context.Context, id string, call pc.Call) (pc.Reply, error) {
	return h[id].Invoke(ctx, id, call)
}

func (h driverHosts) DriverSpec(ctx context.Context, id string) (pc.DriverSpec, error) {
	return h[id].DriverSpec(ctx, id)
}

// 同一张表（adapter/testdata/plugin_callback_cases.json）同时调用内置验签与插件驱动验签，结果必须相同。
func TestPluginCallbackMatchesBuiltin(t *testing.T) {
	const examples = "../../../../examples/plugins/"
	const key, secret = "parity-key", "parity-secret"
	hosts := driverHosts{}
	for _, id := range []string{"dujiao-driver", "zcard-driver"} {
		hosts[id] = drivertest.New(t, examples+id+"/manifest.json", examples+id+"/main.js", http.NotFoundHandler()).Host()
	}
	adapter.RegisterPluginHost(hosts)
	t.Cleanup(func() { adapter.RegisterPluginHost(nil) })

	raw, err := os.ReadFile("adapter/testdata/plugin_callback_cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name, Driver, Path, RawQuery, Body, Signature string
		Skew                                          int64
		Tamper                                        bool
		Want                                          *struct {
			OrderNo, Status string
			Amount          int64
			Cards           []string
		}
	}
	if err = json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	creds := `{"api_key":"` + key + `","api_secret":"` + secret + `"}`
	for i, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			signing := secret
			if c.Signature == "wrong-secret" {
				signing = "not-the-secret"
			}
			body := []byte(c.Body)
			ts := strconv.FormatInt(time.Now().Unix()-c.Skew, 10)
			auth := &supplyport.UpstreamCallbackAuth{Method: "POST", Path: c.Path, RawQuery: c.RawQuery}
			if c.Driver == "dujiao" {
				auth.Headers = map[string]string{
					"Dujiao-Next-Api-Key": key, "Dujiao-Next-Timestamp": ts,
					"Dujiao-Next-Signature": adapter.DujiaoSign(signing, "POST", "/api/v1/upstream/callback", ts, body),
				}
			} else {
				nonce := "nonce-" + strconv.Itoa(i) + "-" + ts
				sig := adapter.ZCardSign(signing, "POST", c.Path, c.RawQuery, ts, nonce, body)
				if c.Signature == "legacy" {
					sig = adapter.HmacSHA256Hex(signing, strings.Join([]string{"POST", c.Path, ts, nonce, md5hex(body)}, "\n"))
				}
				auth.Headers = map[string]string{"X-Supply-Key": key, "X-Supply-Timestamp": ts, "X-Supply-Nonce": nonce, "X-Supply-Signature": sig}
			}
			if c.Tamper {
				body = slices.Clone(body)
				body[len(body)-2]++
			}
			auth.Body = body

			var builtin *supplyport.UpstreamCallbackResult
			var berr error
			if c.Driver == "dujiao" {
				builtin, berr = verifyDujiaoCallback(key, secret, auth)
			} else {
				builtin, berr = verifyZcardCallback(key, secret, auth)
			}
			plugin, perr := verifyPluginCallback(context.Background(), 1, "plugin:"+c.Driver+"-driver", "https://8.8.8.8", creds, auth)
			if c.Want == nil {
				if berr == nil || perr == nil {
					t.Fatalf("应验签失败：内置 %+v %v 插件 %+v %v", builtin, berr, plugin, perr)
				}
				return
			}
			want := &supplyport.UpstreamCallbackResult{DownstreamOrderNo: c.Want.OrderNo, Status: c.Want.Status, Cards: c.Want.Cards, Amount: c.Want.Amount}
			if berr != nil || perr != nil || !reflect.DeepEqual(builtin, want) || !reflect.DeepEqual(plugin, want) {
				t.Fatalf("内置 %+v %v\n插件 %+v %v\n期望 %+v", builtin, berr, plugin, perr, want)
			}
		})
	}
}
