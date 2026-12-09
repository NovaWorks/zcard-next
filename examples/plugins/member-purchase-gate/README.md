# 商品会员购买资格插件

这是商品购买资格的签名样例。[清单](manifest.json) 声明宿主 API 1，核心版本范围为 `[1.2.89, 2.0.0)`。使用包含插件宿主的发行版或源码构建测试。`evaluate(input)` 同步返回 `{allow:boolean, reason:string}`，ID 和版本计数用字符串传递。会员资格按所选有效等级 ID 匹配。

脚本直接为兼容 goja 的 JavaScript，无 Node.js、模块导入或异步依赖。若采用 TypeScript，先构建为无 import/export 的单文件脚本并保留全局 `evaluate`；发布物仍只有 `manifest.json` 和 `main.js`。升级同时修改 manifest 的三段版本号；配置 schema v1 保持兼容。

## 本地开发签名

从仓库根运行。仅用于开发的密钥放在临时目录，禁止将生产私钥提交到源码或放入插件包：

```sh
plugin_demo=$(mktemp -d)
openssl genpkey -algorithm ED25519 -out "$plugin_demo/key.pem"
chmod 600 "$plugin_demo/key.pem"
openssl pkey -in "$plugin_demo/key.pem" -pubout -outform DER \
  | tail -c 32 | openssl base64 -A > "$plugin_demo/public-key.base64"
go -C server run ./tools/plugin-pack \
  --manifest ../examples/plugins/member-purchase-gate/manifest.json \
  --script ../examples/plugins/member-purchase-gate/main.js \
  --key "$plugin_demo/key.pem" --key-id dev-local \
  --out "$plugin_demo/package"
```

将 `public-key.base64` 的公钥加入**隔离测试实例**的 `data.plugin_trusted_keys.dev-local`。该启动配置变更需要重新启动实例；配置完成后的包导入/启用/升级不需要重启。`--out` 必须是尚不存在的目录；工具生成 descriptor、原始签名和 `.zplug`，标准输出是 archive digest。生产应使用自己的签名与信任管理流程。

在后台「插件 → 已安装」上传工具生成的描述文件、签名和插件包，预览权限，再安装并激活。CLI 可运行 `zcard plugin` 查看命令，插件生命周期和影响检查见[插件市场使用指南](../../../docs/features/plugin-market.md)及[插件管理 API](../../../server/api/admin/v1/plugin.proto)。
