"""插件沙箱页面、注入与前台加载脚本的浏览器验收（真实进程 + 全新临时 SQLite + 运行时生成的签名钥匙）。

先构建前台产物（server/web/storefront，需含 storefront.product.after-buy 挂载点），例如：
  (cd storefront && pnpm build) && rm -rf server/web/storefront && cp -R storefront/dist server/web/storefront
本脚本自己构建 fullstack 测试二进制：用 -ldflags -X 内嵌运行时生成的测试官方档案（R6，私钥与档案不入库）。
需要本机 Playwright/Chrome：PLAYWRIGHT_MODULE、CHROME_PATH。只连本机，不联网；临时目录 /tmp/zcard-ui3-t6-*，
保留夹具与截图便于排查，进程总会停止。可用 ZCARD_T6_PORT（默认 18096）与 ZCARD_T6_GRPC_PORT（默认 19096）换端口。
后台插件界面用例（Task 7）也用本运行器：ZCARD_PLUGIN_TEST_SCRIPT=scripts/test_plugin_admin.cjs ZCARD_TEST_TMP_PREFIX=zcard-ui3-t7-，
需先构建后台产物（(cd admin && pnpm build) 后复制到 server/web/admin）。该脚本另核对敏感设置值不进审计表与服务日志（本运行器用 debug 级别）。
SDK 示例（Task 8，界面骨架与注入示例）：ZCARD_PLUGIN_TEST_SCRIPT=scripts/test_plugin_examples.cjs ZCARD_TEST_TMP_PREFIX=zcard-ui3-t8-，前后台产物都要。
"""
import base64
import datetime
import json
import os
from pathlib import Path
import socket
import sqlite3
import subprocess
import tempfile
import time
import urllib.request

REPO = Path(__file__).resolve().parents[1]
SERVER = REPO / "server"
FIXTURES = REPO / "scripts/fixtures/plugin-sandbox"
PORT = int(os.environ.get("ZCARD_T6_PORT", "18096"))
GRPC_PORT = int(os.environ.get("ZCARD_T6_GRPC_PORT", "19096"))
for port in (PORT, GRPC_PORT):
    with socket.socket() as probe:
        probe.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
        probe.bind(("127.0.0.1", port))
assets = SERVER / "web/storefront/assets"
if not any("data-zcard-slot" in p.read_text(errors="ignore") for p in assets.glob("ProductDetail-*.js")):
    raise SystemExit("server/web/storefront 是旧产物（没有 storefront.product.after-buy 挂载点），请先构建前台")

root = Path(tempfile.mkdtemp(prefix=os.environ.get("ZCARD_TEST_TMP_PREFIX", "zcard-ui3-t6-"), dir="/tmp"))
print("隔离夹具:", root, flush=True)
subprocess.run(["go", "run", "scripts/fixtures/plugin-sandbox/main.go", str(root), str(PORT), str(GRPC_PORT)], cwd=REPO, check=True)
# 服务日志用 debug 级别：用例核对敏感设置值不进日志时，日志越全越有意义。
conf = root / "conf/config.yaml"
conf.write_text(conf.read_text().replace("  level: warn\n", "  level: debug\n"))
binary = root / "zcard"
ldflags = "-X main.Version=1.2.144 " + (root / "ldflags.txt").read_text().strip()
subprocess.run(["go", "build", "-tags", "fullstack", "-ldflags", ldflags, "-o", str(binary), "./cmd/zcard"], cwd=SERVER, check=True)


def pack(name, key, key_id, out):
    src = FIXTURES / name
    subprocess.run(["go", "run", "./tools/plugin-pack", "--manifest", str(src / "manifest.json"), "--script", str(src / "main.js"),
                    "--ui", str(src / "ui"), "--key", str(root / key), "--key-id", key_id, "--out", str(root / out)],
                   cwd=SERVER, check=True, stdout=subprocess.DEVNULL)


pack("sandbox", "key.pem", "ui-test", "pkg-sandbox")
pack("inject", "official.pem", "t6-official", "pkg-inject")
pack("inject-bad", "official.pem", "t6-official", "pkg-inject-bad")
pack("inject", "key.pem", "ui-test", "pkg-inject-local")  # 本地钥匙签的注入包：应被拒绝安装

# 没有设置结构的最小第三方主题（运行时为空），按 scripts/package-theme.py 打包。
theme_dist = root / "theme-dist"
theme_dist.mkdir()
(theme_dist / "index.html").write_text('<!DOCTYPE html><html><head><meta charset="utf-8"><title>Plain</title>'
                                       '<script src="./main.js" defer></script></head><body><div id="plain">T6_PLAIN_THEME</div></body></html>')
(theme_dist / "main.js").write_text("document.getElementById('plain').setAttribute('data-ready', '1');\n")
subprocess.run(["python3", str(REPO / "scripts/package-theme.py"), "--dist", str(theme_dist), "--key", "t6plain", "--name", "T6 Plain",
                "--version", "1.0.0", "--output", str(root / "t6plain.zip")], check=True, stdout=subprocess.DEVNULL)

base = f"http://127.0.0.1:{PORT}"
with (root / "server.log").open("w") as log:
    process = subprocess.Popen([str(binary), "serve", "-conf", str(root / "conf")], cwd=root, stdout=log, stderr=log)
    try:
        for _ in range(150):
            if process.poll() is not None:
                raise RuntimeError(f"服务启动失败，见 {root / 'server.log'}")
            try:
                with urllib.request.urlopen(base + "/health", timeout=1) as response:
                    if response.status == 200:
                        break
            except OSError:
                time.sleep(.1)
        else:
            raise RuntimeError("等待服务健康检查超时")
        login = json.loads((root / "login.json").read_text())
        subprocess.run([str(binary), "admin", "create", "--conf", str(root / "conf"), "--username", login["username"],
                        "--password", login["password"]], cwd=root, check=True, stdout=subprocess.DEVNULL)
        # 只跳过本临时库的安装向导；被测的插件、主题、设置变更都走真实接口或命令行。
        with sqlite3.connect(root / "data/zcard.db") as db:
            now = datetime.datetime.now(datetime.timezone.utc).isoformat()
            db.execute('INSERT INTO settings (created_at,updated_at,"group","key",value) VALUES (?,?,?,?,?)',
                       (now, now, "ops", "installed_at", json.dumps(now)))
        (root / "t6plain.b64").write_text(base64.b64encode((root / "t6plain.zip").read_bytes()).decode())
        env = dict(os.environ, ZCARD_TEST_BINARY=str(binary), ZCARD_TEST_BASE_URL=base, ZCARD_TEST_FIXTURE=str(root),
                   ZCARD_TEST_STOREFRONT=str(SERVER / "web/storefront"))
        subprocess.run(["node", os.environ.get("ZCARD_PLUGIN_TEST_SCRIPT", "scripts/test_plugin_sandbox.cjs")], cwd=REPO, env=env, check=True)
        assert process.poll() is None, "服务在用例中退出"
        print("PASS 全部用例；服务进程", process.pid, "全程未退出", flush=True)
    finally:
        process.terminate()
        try:
            process.wait(timeout=10)
        except subprocess.TimeoutExpired:
            process.kill()
            process.wait()
