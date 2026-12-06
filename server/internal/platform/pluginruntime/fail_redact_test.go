package pluginruntime

import (
	"encoding/json"
	"strings"
	"testing"

	pc "github.com/NovaWorks/zcard-next/server/internal/platform/plugincontract"
)

// host.fail 的消息与 host.log 一样先遮蔽 Call.Secrets 里的值，再截断。
func TestHostFailMessageRedactsSecrets(t *testing.T) {
	r := mustPrepare(t, strings.Replace(okDriver,
		`getStock:function(c,i){return {stock:1}}`,
		`getStock:function(c,i){host.fail("CREDENTIALS_INVALID","upstream said: key s3cr3t-value rejected")}`, 1))
	reply, err := r.Invoke(ctx, pc.Call{
		Capability: pc.CapabilitySupplyAdapter, Operation: pc.OpGetStock, Context: emptyConn,
		Input: json.RawMessage(`{"productId":"1"}`), Secrets: []string{"s3cr3t-value"},
	})
	if err != nil || reply.Error == nil {
		t.Fatalf("%+v %v", reply, err)
	}
	if m := reply.Error.Message; strings.Contains(m, "s3cr3t-value") || m != "upstream said: key *** rejected" {
		t.Fatalf("消息没有遮蔽凭据: %q", m)
	}
}
