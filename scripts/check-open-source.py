#!/usr/bin/env python3
"""Keep marketplace server schemas out of the public instance repository."""
import subprocess
import sys

PREFIX = "server/internal/data/ent/schema/"
PRIVATE = {name + suffix + ".go" for name in (
    "tenant", "escrow", "subscription", "api_key", "api_scope",
    "plugin_manifest", "market_supplier", "supplier_rating", "market_plugin",
    "market_version", "market_artifact", "market_catalog", "market_audit",
    "market_entitlement", "market_license_issue", "market_pairing", "market_binding", "market_binding_audit", "market_safety", "market_price", "market_order",
    "market_customer", "market_customer_session", "market_customer_challenge",
    "market_customer_operation", "market_customer_audit", "market_account_view",
    "market_site", "market_site_challenge", "market_rate_limit",
) for suffix in ("", "s")} | {"licenses.go"}


def forbidden(path):
    parts = path.split("/")
    return (path.startswith("market/") or "saas" in parts or "internal/commercial/" in path
            or path.startswith(PREFIX) and path[len(PREFIX):] in PRIVATE)


def self_test():
    public = ["license", "installed_plugin", "plugin_data", "plugin_requirement",
              "plugin_operation", "plugin_rule_level_ref"]
    for name in public:
        assert not forbidden(PREFIX + name + ".go"), name
    for name in PRIVATE:
        assert forbidden(PREFIX + name), name
    for name in ("market/go.mod", "market/web/index.html", "server/internal/commercial/x.go", "saas/x.go", "server/saas/x.go"):
        assert forbidden(name), name
    assert not forbidden("docs/licenses.go")
    # 开源侧验收判例：私有市场目录与市场插件表判禁，宿主插件表与开源已有的 license 表放行。
    for name in ("market/x.go", PREFIX + "market_plugin.go"):
        assert forbidden(name), name
    for name in (PREFIX + "installed_plugin.go", PREFIX + "license.go"):
        assert not forbidden(name), name


if __name__ == "__main__":
    self_test()
    if "--self-test" not in sys.argv:
        files = subprocess.check_output(["git", "ls-files", "--cached", "--others", "--exclude-standard", "-z"]).decode().split("\0")
        bad = [p for p in files if forbidden(p)]
        if bad:
            sys.exit("Private marketplace files in public tree:\n" + "\n".join(bad))
    print("open-source guard passed")
