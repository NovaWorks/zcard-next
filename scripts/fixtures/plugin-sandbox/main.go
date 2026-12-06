// 为沙箱与注入浏览器用例（scripts/run_plugin_sandbox.py）生成隔离夹具：只写到参数给出的新临时目录。
// 用法（仓库根目录）：go run scripts/fixtures/plugin-sandbox/main.go <目录> <HTTP 端口> <gRPC 端口>
//
// 生成：
//   - key.pem：本地信任钥匙（ID ui-test，写进 plugin_trusted_keys），签沙箱插件；
//   - official.pem：测试“官方”分发钥匙（ID t6-official），只出现在 ldflags.txt 的内嵌档案里（R6）；
//   - ldflags.txt：-X 注入内嵌官方档案，测试构建专用，私钥与档案都不入库；
//   - conf/config.yaml、login.json。
package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"os"
	"path/filepath"
)

func main() {
	if len(os.Args) != 4 {
		panic("用法: main.go <目录> <HTTP 端口> <gRPC 端口>")
	}
	root, httpPort, grpcPort := os.Args[1], os.Args[2], os.Args[3]
	write := func(name string, b []byte) {
		if err := os.WriteFile(filepath.Join(root, name), b, 0600); err != nil {
			panic(err)
		}
	}
	key := func(name string) ed25519.PublicKey {
		pub, priv, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			panic(err)
		}
		der, err := x509.MarshalPKCS8PrivateKey(priv)
		if err != nil {
			panic(err)
		}
		write(name, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
		return pub
	}
	random := func() string {
		b := make([]byte, 32)
		if _, err := rand.Read(b); err != nil {
			panic(err)
		}
		return hex.EncodeToString(b)
	}
	local := key("key.pem")
	official := key("official.pem")
	licensePub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		panic(err)
	}
	// 官方档案要求非测试域名；本夹具实例不绑定市场账号，不会访问该地址。
	origin := "https://unused-t6-fixture.zcard.dev"
	profile, _ := json.Marshal(map[string]any{
		"profileId": "t6-fixture", "origin": origin, "licenseIssuer": origin,
		"distributionRoots": map[string]string{"t6-official": base64.StdEncoding.EncodeToString(official)},
		"licenseRoots":      map[string]string{"t6-license": base64.StdEncoding.EncodeToString(licensePub)},
	})
	const prefix = "github.com/NovaWorks/zcard-next/server/internal/platform/marketprofile."
	write("ldflags.txt", []byte("-X "+prefix+"EmbeddedBase64="+base64.StdEncoding.EncodeToString(profile)))
	for _, dir := range []string{"conf", "data"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0700); err != nil {
			panic(err)
		}
	}
	config := fmt.Sprintf("server:\n  http:\n    addr: 127.0.0.1:%s\n    timeout: 30s\n  grpc:\n    addr: 127.0.0.1:%s\n  migrate_on_start: true\n  admin_base_path: /t6-admin\ndata:\n  database:\n    driver: sqlite\n    source: %s/data/zcard.db\n  plugin_data_dir: %s/data\n  plugin_trusted_keys:\n    ui-test: %s\nsecurity:\n  jwt_admin_key: %s\n  jwt_user_key: %s\n  card_key: %s\n  data_key: %s\ntenancy:\n  mode: row\nlog:\n  level: warn\n",
		httpPort, grpcPort, root, root, base64.StdEncoding.EncodeToString(local), random(), random(), random(), random())
	write("conf/config.yaml", []byte(config))
	login, _ := json.Marshal(map[string]string{"username": "t6-admin", "password": random()})
	write("login.json", login)
}
