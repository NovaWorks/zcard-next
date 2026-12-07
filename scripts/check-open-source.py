#!/usr/bin/env python3
"""开源红线检查：私有市场代码、商业版 schema、商业插件、私有脚本与私钥不得进入开源实例仓库。"""
import os
import re
import subprocess
import sys

PREFIX = "server/internal/data/ent/schema/"

# 商业版/市场私有表的 schema 名（单复数皆禁）。按文件名后缀匹配，沿用 v1.2.144 CI 正则
# `(tenants|escrow|subscription|license|api_key|api_scope|installed_plugin|plugin_manifest|market_supplier|supplier_rating)s?\.go$`
# 的语义：`x_escrow.go`、`user_api_keys.go` 这类带前缀的同名表也禁止。
# 例外：`license` 只禁复数（licenses.go 类），开源已有的 license.go 放行；installed_plugin 是宿主表，放行。
PRIVATE_SCHEMAS = (
    "tenant", "escrow", "subscription", "api_key", "api_scope",
    "plugin_manifest", "market_supplier", "supplier_rating", "market_plugin",
    "market_version", "market_artifact", "market_catalog", "market_audit",
    "market_entitlement", "market_license_issue", "market_pairing", "market_binding", "market_binding_audit", "market_safety", "market_price", "market_order",
    "market_customer", "market_customer_session", "market_customer_challenge",
    "market_customer_operation", "market_customer_audit", "market_account_view",
    "market_site", "market_site_challenge", "market_rate_limit",
)
PRIVATE_SCHEMA = re.compile(r"(?:%s)s?\.go$|licenses\.go$" % "|".join(PRIVATE_SCHEMAS))

# 私有目录（前缀匹配，目录本身也算）与私有文件（精确匹配）。
# 商业插件（负责人 2026-12-07 决定移出开源）：Telegram 客服插件及其端到端脚本、模拟服务器；仓库顶层 plugins/ 目录
# 留给商业插件仓库，开源仓库里不得出现。商城自带的 Telegram 通知功能（mods/notify、mods/settings 等）不受影响。
PRIVATE_DIRS = ("market/", "admin/src/views/market-admin/", "examples/plugins/telegram-support/", "plugins/")
PRIVATE_FILE_PATTERN = re.compile(r"^scripts/test_plugin_telegram_support\.[^/]+$")
PRIVATE_FILES = {
    "admin/src/service/api/market-admin.ts",
    "server/cmd/zcard/private_market.go",
    "server/internal/server/private_market.go",
    "scripts/test_plugin_driver_integration.py",  # 计划 P6：从私有仓库运行
    "scripts/bench_plugin_driver.py",  # 计划 P6：从私有仓库运行
    "scripts/fixtures/mock_telegram.py",  # 商业插件的模拟服务器
    # 商业插件的宿主侧单元测试（私有仓库保留）
    "server/internal/platform/pluginruntime/routetest/telegram_support_test.go",
    "server/internal/platform/pluginruntime/routetest/telegram_support_r27_test.go",
    "server/internal/platform/pluginruntime/routetest/telegram_support_manifest_test.go",
}
# 注意：scripts/load_plugin_ui_polling.py 两仓同名不同内容——开源版用最小插件 plugin-poll，私有版压测客服插件。
# 开源版合法，不能按路径禁止；该路径不得在两仓间按路径同步。

# 任何 PEM 私钥都不得入库。
PRIVATE_KEY = re.compile(rb"-----BEGIN [A-Z ]*PRIVATE KEY-----")
# 豁免（精确路径）：
# - server/internal/mods/payment/adapter/golden_test.go：v1.2.144 起就在开源仓库里的支付宝 RSA2
#   golden vector 测试密钥（公开的签名向量，不对应任何真实账户），与插件/市场无关。
# 运行时生成测试私钥的源码（如 scripts/fixtures/plugin-ui.go 用 pem.Block{Type: "PRIVATE KEY"}
# 现场生成）不含 PEM 头字面量，不会命中，无需豁免。
KEY_EXEMPT = {
    "server/internal/mods/payment/adapter/golden_test.go",
}


def forbidden(path):
    parts = path.split("/")
    return ("saas" in parts or "internal/commercial/" in path
            or path.startswith(PRIVATE_DIRS) or path + "/" in PRIVATE_DIRS
            or path in PRIVATE_FILES or PRIVATE_FILE_PATTERN.match(path) is not None
            or path.startswith(PREFIX) and PRIVATE_SCHEMA.search(path[len(PREFIX):]) is not None)


def has_private_key(path, content):
    return path not in KEY_EXEMPT and PRIVATE_KEY.search(content) is not None


def self_test():
    public = ["license", "installed_plugin", "plugin_data", "plugin_requirement",
              "plugin_operation", "plugin_rule_level_ref", "schema_test", "supplier", "order"]
    for name in public:
        assert not forbidden(PREFIX + name + ".go"), name
    for name in PRIVATE_SCHEMAS:
        for path in (name + ".go", name + "s.go", "x_" + name + ".go", "sub/" + name + ".go"):
            assert forbidden(PREFIX + path), path
    # v1.2.144 CI 正则逐项判例（tenants、license 复数、后缀匹配）。
    for path in ("tenants.go", "escrows.go", "subscriptions.go", "licenses.go", "plugin_licenses.go",
                 "api_keys.go", "user_api_key.go", "api_scopes.go", "plugin_manifests.go",
                 "market_suppliers.go", "supplier_ratings.go"):
        assert forbidden(PREFIX + path), path
    for path in ("license.go", "installed_plugin.go", "installed_plugins.go"):
        assert not forbidden(PREFIX + path), path
    for name in ("market/go.mod", "market/web/index.html", "server/internal/commercial/x.go", "saas/x.go", "server/saas/x.go",
                 "admin/src/views/market-admin/index.vue", "admin/src/views/market-admin/modules/x.vue",
                 "admin/src/service/api/market-admin.ts", "server/cmd/zcard/private_market.go",
                 "server/internal/server/private_market.go", "scripts/test_plugin_driver_integration.py",
                 "scripts/bench_plugin_driver.py"):
        assert forbidden(name), name
    for name in ("docs/licenses.go", "admin/src/views/market/index.vue", "admin/src/views/plugin/index.vue",
                 "server/cmd/zcard/main.go", "scripts/run_plugin_ui.py", "scripts/fixtures/plugin-ui.go",
                 "server/internal/platform/marketclient/client.go"):
        assert not forbidden(name), name
    # 商业插件：插件目录（含目录本身与任意深度的文件）、顶层 plugins/、端到端脚本与模拟服务器。
    for name in ("examples/plugins/telegram-support", "examples/plugins/telegram-support/manifest.json",
                 "examples/plugins/telegram-support/main.js", "examples/plugins/telegram-support/ui/chat.js",
                 "plugins", "plugins/README.md", "plugins/telegram-support/manifest.json", "plugins/x/ui/a/b.js",
                 "scripts/test_plugin_telegram_support.py", "scripts/test_plugin_telegram_support.cjs",
                 "scripts/test_plugin_telegram_support.js", "scripts/fixtures/mock_telegram.py",
                 "plugins/telegram-support/ui/chat.js", "plugins/x/main.js",
                 "server/internal/platform/pluginruntime/routetest/telegram_support_test.go",
                 "server/internal/platform/pluginruntime/routetest/telegram_support_r27_test.go",
                 "server/internal/platform/pluginruntime/routetest/telegram_support_manifest_test.go"):
        assert forbidden(name), name
    # 反例：开源示例与测试夹具、非顶层的 plugins 目录、商城自带的 Telegram 通知功能、名字相近的其他文件。
    for name in ("examples/plugins/sdk/ui-skeleton/manifest.json", "examples/plugins/inject-demo/main.js",
                 "examples/plugins/dujiao-driver/main.js", "examples/plugins/telegram-support-lite/main.js",
                 "examples/plugins/README.md", "admin/src/plugins/index.ts", "server/internal/mods/plugin/service.go",
                 "scripts/fixtures/plugin-poll/main.js", "scripts/fixtures/plugin-sandbox/sandbox/main.js",
                 "server/internal/platform/pluginruntime/routetest/testdata/host-probe/main.js",
                 "server/internal/mods/notify/channel_telegram.go", "server/internal/mods/settings/telegram.go",
                 "admin/src/views/settings/components/telegram-settings.vue", "scripts/test_telegram_settings.cjs",
                 "scripts/test_member_telegram_ui.cjs", "scripts/test_ticket_telegram_ui.cjs",
                 "server/migrations/sqlite/20260924090000_telegram_delivery.sql", "docs/releases/v1.2.110-telegram.txt",
                 "scripts/test_plugin_telegram_support/x.py", "scripts/fixtures/mock_telegram.pyc", "x/scripts/fixtures/mock_telegram.py",
                 "examples/plugins/sdk/zcard-bridge.js", "examples/plugins/inject-demo/manifest.json",
                 "docs/plugins/x.md", "server/plugins/x.go", "scripts/test_plugin_examples.cjs",
                 "scripts/load_plugin_ui_polling.py",
                 "server/internal/platform/pluginruntime/routetest/examples_test.go",
                 "server/internal/platform/pluginruntime/routetest/bridge_test.go"):
        assert not forbidden(name), name
    # 私钥内容扫描：样本拼接生成，避免本脚本自身命中。
    begin, end = b"-----BEGIN ", b" PRIVATE KEY-----"
    for kind in (b"", b"RSA", b"EC", b"OPENSSH", b"ENCRYPTED"):
        sample = begin + (kind + end if kind else end[1:]) + b"\nMII...\n"
        assert has_private_key("scripts/x.go", sample), kind
        assert not has_private_key("server/internal/mods/payment/adapter/golden_test.go", sample), kind
    assert not has_private_key("scripts/x.go", begin + b"PUBLIC KEY-----\n")
    assert not has_private_key("scripts/fixtures/plugin-ui.go", b'pem.Block{Type: "PRIVATE KEY", Bytes: der}')


def main():
    self_test()
    if "--self-test" in sys.argv:
        print("open-source guard self-test passed")
        return
    files = [p for p in subprocess.check_output(
        ["git", "ls-files", "--cached", "--others", "--exclude-standard", "-z"]).decode().split("\0") if p]
    bad = [p for p in files if forbidden(p)]
    keys = []
    for p in files:
        if not os.path.isfile(p) or os.path.islink(p):
            continue
        with open(p, "rb") as f:
            if has_private_key(p, f.read()):
                keys.append(p)
    if bad or keys:
        msg = []
        if bad:
            msg.append("Private marketplace/commercial plugin files in public tree:\n" + "\n".join(bad))
        if keys:
            msg.append("Private keys in public tree:\n" + "\n".join(keys))
        sys.exit("\n".join(msg))
    print("open-source guard passed")


if __name__ == "__main__":
    main()
