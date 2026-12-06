"""前台聊天窗轮询压测（Review Focus 2）：大量访客每 3 秒轮询客服插件时，下单钩子与渠道驱动的延迟、成功率是否受影响。

真实进程（`-tags fullstack,plugintest` 构建，出站改写把 api.telegram.org 指向本机模拟服务器）+ 全新临时 SQLite
（或用 --mysql-dsn 指向一个空的 MySQL 库）+ 运行时生成的本地签名钥匙。只连本机：模拟 Telegram（scripts/fixtures/mock_telegram.py）与脚本内置的模拟独角数卡上游。

三组，每组同样的下单与驱动负载（各自固定并发、固定间隔的闭环请求）：
  baseline   没有轮询；
  polling    N 个访客（默认 200）各自签发访客标识，每 3 秒 GET 一次 poll（错开起点）；
  saturate   同样 N 个访客不间断地轮询（接口池满载：观察排队已满/限流，以及驱动是否仍取得执行名额）。
下单：会员购买带“会员购买限制”规则的商品（member-purchase-gate，下单前钩子放行）。
驱动：dujiao-driver 渠道的连通测试（每次都在驱动池里执行脚本并向模拟上游发签名请求）。

记录每组下单、驱动、轮询的次数、成功率、P50/P95/P99/最大延迟（失败时留前几条响应摘要）；服务日志里驱动失败、
堆看门狗中断、接口失败的计数。轮询在单独的子进程里发（本脚本 --poll-worker），免得与下单、驱动的计时线程争 Python 全局锁。
结果写到 --output（默认新建 /tmp/zcard-ui3-load-*）：results.json、server.log、mock 日志。不做通过与否的判定，只给数字。

用法（仓库根目录）：
  python3 scripts/load_plugin_ui_polling.py [--binary <plugintest 构建>] [--seconds 120] [--visitors 200] [--output 目录]
  判定插件接口打满时下单与驱动不受影响（不写连接池上限，MySQL）：
  python3 scripts/load_plugin_ui_polling.py --mysql-dsn '<空库 DSN>' --max-open-conns 0 --assert-isolation
不给 --binary 时自己构建（`go build -tags fullstack,plugintest`）。需要 go、openssl 不需要；不联网，不联系真实 Telegram。
"""
import argparse
import hashlib
import hmac
import http.client
import json
import os
from pathlib import Path
import random
import secrets
import socket
import subprocess
import tempfile
import threading
import time
import urllib.error
import urllib.request
import uuid
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

REPO = Path(__file__).resolve().parents[1]
SERVER = REPO / "server"
EXAMPLES = REPO / "examples/plugins"

parser = argparse.ArgumentParser()
parser.add_argument("--binary", help="已构建的 fullstack,plugintest 二进制；不给则自己构建")
parser.add_argument("--seconds", type=int, default=120, help="每组时长（秒）")
parser.add_argument("--visitors", type=int, default=200)
parser.add_argument("--interval", type=float, default=3.0, help="轮询间隔（秒）")
parser.add_argument("--order-workers", type=int, default=4)
parser.add_argument("--order-pause", type=float, default=0.3, help="每个下单线程两次下单之间的间隔（秒）")
parser.add_argument("--driver-workers", type=int, default=2)
parser.add_argument("--driver-pause", type=float, default=0.5)
parser.add_argument("--phases", default="baseline,polling,saturate")
parser.add_argument("--output", type=Path)
parser.add_argument("--mysql-dsn", help="可选：用这个空 MySQL 库代替临时 SQLite（Go DSN 写法）")
parser.add_argument("--max-open-conns", type=int, default=20, help="数据库连接池上限（默认同 config.example.yaml）；0 表示配置里不写（用宿主缺省值）")
parser.add_argument("--max-idle-conns", type=int, default=5)
parser.add_argument("--assert-isolation", action="store_true",
                    help="判定模式：每组下单与驱动成功率都必须是 100%%、服务进程存活，否则退出码 1（插件接口流量不得挤占下单）")
# 内部：轮询子进程
parser.add_argument("--poll-worker", action="store_true", help=argparse.SUPPRESS)
parser.add_argument("--port", type=int, help=argparse.SUPPRESS)
parser.add_argument("--visitors-file", type=Path, help=argparse.SUPPRESS)
parser.add_argument("--continuous", action="store_true", help=argparse.SUPPRESS)
parser.add_argument("--samples-file", type=Path, help=argparse.SUPPRESS)
args = parser.parse_args()


def free_port():
    with socket.socket() as s:
        s.bind(("127.0.0.1", 0))
        return s.getsockname()[1]


def wait_http(url, process, what):
    for _ in range(300):
        if process.poll() is not None:
            raise RuntimeError(f"{what} 启动失败")
        try:
            with urllib.request.urlopen(url, timeout=1):
                return
        except urllib.error.HTTPError:
            return
        except OSError:
            time.sleep(.1)
    raise RuntimeError(f"等待 {what} 超时")


def stop(process):
    process.terminate()
    try:
        process.wait(timeout=15)
    except subprocess.TimeoutExpired:
        process.kill()
        process.wait()


# ---------- 模拟独角数卡上游：只实现驱动 ping 用到的签名接口 ----------
DJ_KEY = "dj-load-" + secrets.token_hex(8)
DJ_SECRET = "dj-secret-" + secrets.token_hex(16)


def dujiao_sign(method, path, ts, body):
    return hmac.new(DJ_SECRET.encode(), "\n".join([method, path, ts, hashlib.md5(body).hexdigest()]).encode(), hashlib.sha256).hexdigest()


class Upstream:
    def __init__(self):
        self.lock = threading.Lock()
        self.calls = {"ok": 0, "bad_signature": 0}
        up = self

        class Handler(BaseHTTPRequestHandler):
            protocol_version = "HTTP/1.1"

            def log_message(self, *a):
                pass

            def do_POST(self):
                body = self.rfile.read(int(self.headers.get("Content-Length") or 0))
                path = self.path.split("?", 1)[0]
                ok = (self.headers.get("Dujiao-Next-Api-Key") == DJ_KEY and hmac.compare_digest(
                    self.headers.get("Dujiao-Next-Signature", ""), dujiao_sign("POST", path, self.headers.get("Dujiao-Next-Timestamp", ""), body)))
                with up.lock:
                    up.calls["ok" if ok else "bad_signature"] += 1
                data = {"ok": True, "site_name": "load-mock", "protocol_version": "1", "balance": "100.00", "currency": "CNY"} if ok and path == "/api/v1/upstream/ping" \
                    else {"ok": False, "error_code": "unauthorized"}
                raw = json.dumps(data).encode()
                self.send_response(200 if ok else 401)
                self.send_header("Content-Type", "application/json")
                self.send_header("Content-Length", str(len(raw)))
                self.end_headers()
                self.wfile.write(raw)

        self.server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        self.server.daemon_threads = True
        self.base = f"http://127.0.0.1:{self.server.server_address[1]}"
        threading.Thread(target=self.server.serve_forever, daemon=True).start()


# ---------- HTTP：每个线程一条长连接，避免大量短连接耗尽本机端口 ----------
class Client:
    def __init__(self, port):
        self.port = port
        self.conn = None

    def call(self, method, path, body=None, headers=None, timeout=60):
        raw = None if body is None else json.dumps(body).encode()
        h = {"Content-Type": "application/json"} if raw is not None else {}
        h.update(headers or {})
        for attempt in range(2):
            if self.conn is None:
                self.conn = http.client.HTTPConnection("127.0.0.1", self.port, timeout=timeout)
            try:
                self.conn.request(method, path, body=raw, headers=h)
                r = self.conn.getresponse()
                data = r.read()
                if r.getheader("Connection", "").lower() == "close":
                    self.conn.close()
                    self.conn = None
                try:
                    parsed = json.loads(data or b"null")
                except ValueError:
                    parsed = None
                return r.status, parsed
            except (http.client.HTTPException, ConnectionError, OSError):
                self.conn.close()
                self.conn = None
                if attempt:
                    raise


def pack(name, src, root, ui=False):
    cmd = ["go", "run", "./tools/plugin-pack", "--manifest", str(src / "manifest.json"), "--script", str(src / "main.js"),
           "--key", str(root / "key.pem"), "--key-id", "ui-test", "--out", str(root / ("pkg-" + name))]
    if ui:
        cmd += ["--ui", str(src / "ui")]
    subprocess.run(cmd, cwd=SERVER, check=True, stdout=subprocess.DEVNULL)
    return root / ("pkg-" + name)


def upload(port, token, pkg, plugin_id, scopes):
    d = json.loads((pkg / "descriptor.json").read_text())
    boundary = "----zcardload" + secrets.token_hex(8)
    command = {"plugin_id": plugin_id, "operation_id": str(uuid.uuid4()), "action": "import", "target_digest": d["archiveSHA256"],
               "expected_generation": "0", "approved_scopes": scopes}
    body = b""
    for field, filename, content in [("command", "command.json", json.dumps(command).encode()), ("descriptor", "descriptor.json", (pkg / "descriptor.json").read_bytes()),
                                     ("signature", "signature.ed25519", (pkg / "signature.ed25519").read_bytes()), ("archive", "plugin.zplug", (pkg / "plugin.zplug").read_bytes())]:
        body += (f"--{boundary}\r\nContent-Disposition: form-data; name=\"{field}\"; filename=\"{filename}\"\r\n"
                 "Content-Type: application/octet-stream\r\n\r\n").encode() + content + b"\r\n"
    body += f"--{boundary}--\r\n".encode()
    req = urllib.request.Request(f"http://127.0.0.1:{port}/api/v1/admin/plugins/import", data=body, method="POST",
                                 headers={"Content-Type": "multipart/form-data; boundary=" + boundary, "Authorization": "Bearer " + token})
    with urllib.request.urlopen(req, timeout=120) as r:
        assert r.status == 200
    return d["archiveSHA256"]


def pct(sorted_ms, p):
    if not sorted_ms:
        return None
    return round(sorted_ms[min(len(sorted_ms) - 1, int(len(sorted_ms) * p))], 1)


def summarize(samples, seconds):
    ok = sorted(s[1] for s in samples if s[2])
    every = sorted(s[1] for s in samples)
    by_status = {}
    for s in samples:
        by_status[str(s[3])] = by_status.get(str(s[3]), 0) + 1
    n = len(samples)
    return {"count": n, "ok": len(ok), "success_rate": round(len(ok) / n, 5) if n else None, "rate_per_second": round(n / seconds, 2),
            "p50_ms": pct(every, .50), "p95_ms": pct(every, .95), "p99_ms": pct(every, .99), "max_ms": round(every[-1], 1) if every else None,
            "ok_p99_ms": pct(ok, .99), "status": by_status}


def main():
    out = args.output or Path(tempfile.mkdtemp(prefix="zcard-ui3-load-", dir="/tmp"))
    out.mkdir(parents=True, exist_ok=True)
    root = Path(tempfile.mkdtemp(prefix="fixture-", dir=out))
    port, grpc_port, mock_port = free_port(), free_port(), free_port()
    print("输出目录:", out, flush=True)
    subprocess.run(["go", "run", "scripts/fixtures/plugin-sandbox/main.go", str(root), str(port), str(grpc_port)], cwd=REPO, check=True)
    # 数据库：连接池上限与 configs/config.example.yaml 一致（不设上限时 MySQL 会被打到 Too many connections）
    conf = root / "conf/config.yaml"
    text = conf.read_text()
    i = text.index("    driver: sqlite\n")
    j = text.index("\n", text.index("    source: ", i)) + 1
    database = ("    driver: mysql\n    source: " + json.dumps(args.mysql_dsn) + "\n") if args.mysql_dsn else text[i:j]
    pool = f"    max_open_conns: {args.max_open_conns}\n    max_idle_conns: {args.max_idle_conns}\n" if args.max_open_conns > 0 else ""
    conf.write_text(text[:i] + database + pool + text[j:])
    binary = Path(args.binary) if args.binary else root / "zcard"
    if not args.binary:
        subprocess.run(["go", "build", "-tags", "fullstack,plugintest", "-ldflags", "-X main.Version=1.2.144", "-o", str(binary), "./cmd/zcard"], cwd=SERVER, check=True)
    pkgs = {"telegram-support": pack("telegram", EXAMPLES / "telegram-support", root, ui=True),
            "member-purchase-gate": pack("gate", EXAMPLES / "member-purchase-gate", root),
            "dujiao-driver": pack("dujiao", EXAMPLES / "dujiao-driver", root)}
    token = f"{secrets.randbelow(9 * 10**9) + 10**9}:AA{secrets.token_urlsafe(24)}"
    chat = "-100" + str(secrets.randbelow(9 * 10**9) + 10**9)
    base = f"http://127.0.0.1:{port}"
    upstream = Upstream()
    results = {"binary": str(binary), "binary_sha256": hashlib.sha256(binary.read_bytes()).hexdigest(),
               "head": subprocess.check_output(["git", "rev-parse", "HEAD"], cwd=REPO, text=True).strip(),
               "config": {k: (str(v) if isinstance(v, Path) else v) for k, v in vars(args).items() if k != "mysql_dsn"}, "database": "mysql" if args.mysql_dsn else "sqlite", "phases": {}}
    with (out / "mock_telegram.log").open("w") as mock_log, (out / "server.log").open("w") as log:
        mock = subprocess.Popen(["python3", str(REPO / "scripts/fixtures/mock_telegram.py"), "--port", str(mock_port), "--token", token,
                                 "--chat", chat, "--instance", base], stdout=mock_log, stderr=mock_log)
        process = None
        try:
            wait_http(f"http://127.0.0.1:{mock_port}/_control/requests", mock, "模拟 Telegram")
            env = dict(os.environ, ZCARD_PLUGINTEST_OUTBOUND=f"api.telegram.org=http://127.0.0.1:{mock_port}", ZCARD_HTTPX_ALLOW_PRIVATE="1")
            login = json.loads((root / "login.json").read_text())
            conf = ["-conf", str(root / "conf")]
            # 先迁移，再用安装向导建管理员（任何数据库都一样），然后启动服务
            subprocess.run([str(binary), "migrate", *conf], cwd=root, check=True, stdout=log, stderr=log, env=env)
            subprocess.run([str(binary), "install", *conf], cwd=root, check=True, stdout=subprocess.DEVNULL, stderr=log, env=env,
                           input=f"{login['username']}\n{login['password']}\n\n\n".encode())
            process = subprocess.Popen([str(binary), "serve", *conf], cwd=root, stdout=log, stderr=log, env=env)
            wait_http(base + "/health", process, "服务")
            setup = Client(port)
            st, body = setup.call("POST", "/api/v1/admin/auth/login", login)
            assert st == 200, body
            admin_token = body.get("token") or body.get("access_token")

            def admin(path, data=None, method=None):
                st, body = setup.call(method or ("POST" if data is not None else "GET"), "/api/v1/admin" + path, data, {"Authorization": "Bearer " + admin_token})
                assert st == 200, f"{path} {st} {body}"
                return body

            def settle(pid):
                for _ in range(300):
                    s = admin(f"/plugins/{pid}")
                    if s["observed_generation"] == s["desired_generation"] and not s.get("reconciliation_pending"):
                        return s
                    time.sleep(.1)
                raise RuntimeError(pid + " 未收敛")

            for pid, pkg in pkgs.items():
                scopes = json.loads((EXAMPLES / pid / "manifest.json").read_text())["scopes"]
                digest = upload(port, admin_token, pkg, pid, scopes)
                s = settle(pid)
                admin(f"/plugins/{pid}/operations", {"operation_id": str(uuid.uuid4()), "action": "enable", "expected_generation": s["desired_generation"],
                                                      "target_digest": digest, "approved_scopes": scopes})
                assert settle(pid)["desired_enabled"]
            # 客服插件设置（站点地址须为 https；模拟 Telegram 的各项检查默认通过）
            admin("/settings", {"items": [{"group": "site", "key": "url", "value_json": json.dumps("https://shop.test")}]}, "PUT")
            admin("/plugins/telegram-support/settings", {"values": {"botToken": token, "chatId": chat, "allowGuests": True, "retentionDays": 90}}, "PUT")
            # 下单夹具：会员等级 + 带规则的商品 + 若干会员
            cat = admin("/categories", {"name": "压测分类"})
            product = admin("/products", {"name": "压测商品", "category_id": cat["id"], "price_cents": 1000, "stock_type": "url",
                                          "direct_content": "https://example.test/load", "stock_visible": True, "status": 1})["id"]
            level = admin("/member-levels", {"name": "压测等级", "threshold_type": "recharge", "acquire_mode": "manual", "display_mode": "hidden", "discount": 100, "enabled": True})
            gate = admin("/plugins/member-purchase-gate")
            admin(f"/products/{product}/plugin-rules/member-purchase-gate", {"expected_generation": gate["desired_generation"], "expected_config_revision": "0",
                  "expected_requirement_revision": "0", "schema_version": 1, "config": {"schema_version": 1, "revision": "0", "enabled": True, "allowed_level_ids": [str(level["id"])]}}, "PUT")
            buyers = []
            for i in range(args.order_workers):
                u = admin("/users", {"username": f"load-buyer-{i}-{secrets.token_hex(3)}", "password": login["password"]})
                admin(f"/users/{u['id']}/member-level", {"level_id": level["id"], "reason": "压测"}, "PUT")
                st, body = setup.call("POST", "/api/v1/storefront/user/login", {"username": u["username"], "password": login["password"]})
                assert st == 200, body
                buyers.append(body["access_token"])
            conn = admin("/supply/connections", {"name": "压测独角（插件）", "driver": "plugin:dujiao-driver", "base_url": upstream.base,
                                                 "credentials": json.dumps({"api_key": DJ_KEY, "api_secret": DJ_SECRET}), "exchange_rate": 1, "price_markup_percent": 0,
                                                 "auto_sync_price": False, "settings": json.dumps({})})["id"]
            assert admin(f"/supply/connections/{conn}/ping", {}).get("ok")
            # 访客标识：每个访客一个来源地址（经反代时的 X-Forwarded-For），签发按来源限流
            visitors = []
            for i in range(args.visitors):
                for _ in range(50):
                    st, body = setup.call("POST", "/api/v1/plugins/visitor", None, {"X-Forwarded-For": f"10.77.{i // 250}.{i % 250 + 1}"})
                    if st == 200:
                        break
                    time.sleep(.5)
                assert st == 200, body
                visitors.append({"token": body["visitor_token"], "ip": f"10.77.{i // 250}.{i % 250 + 1}", "after": 0})
            # 四分之一的访客先发一条消息（建话题），让轮询读到真实记录
            for v in visitors[::4]:
                st, body = setup.call("POST", "/api/v1/plugins/telegram-support/routes/send", {"text": "压测前的咨询"},
                                      {"X-Zcard-Visitor": v["token"], "X-Forwarded-For": v["ip"]})
                assert st == 200, body
            results["setup"] = {"visitors": len(visitors), "visitors_with_messages": len(visitors[::4]), "product_id": product, "connection_id": conn}
            print("PASS 夹具就绪：三个插件已启用，客服设置已保存，访客", len(visitors), flush=True)

            def log_counts():
                text = (out / "server.log").read_text(errors="replace")
                return {"driver_call_failed": text.count("plugin driver call failed"), "heap_watchdog": text.count("heap watchdog"),
                        "route_call_failed": text.count("plugin route call failed"), "hook_unavailable": text.count("plugin hook unavailable"),
                        "error_lines": sum(1 for line in text.splitlines() if "level=ERROR" in line or '"level":"ERROR"' in line or "panic" in line),
                        "log_lines": text.count("\n"), "too_many_connections": text.count("Too many connections")}

            vfile = out / "visitors.json"  # 只含本次运行的访客标识（临时库、随运行作废），供轮询子进程读取
            vfile.write_text(json.dumps(visitors))

            def run_phase(name):
                stop_at = time.monotonic() + args.seconds
                samples = {"order": [], "driver": []}
                failures = {"order": [], "driver": []}
                lock = threading.Lock()

                def timed(client, kind, method, path, body, headers, check):
                    began = time.monotonic()
                    try:
                        st, data = client.call(method, path, body, headers)
                        ok = check(st, data)
                    except Exception as e:  # noqa: BLE001 连接异常按失败计
                        st, data, ok = type(e).__name__, None, False
                    ms = (time.monotonic() - began) * 1000
                    with lock:
                        samples[kind].append((began, ms, ok, st))
                        if not ok and len(failures[kind]) < 5:
                            failures[kind].append({"status": st, "ms": round(ms, 1), "body": json.dumps(data, ensure_ascii=False)[:300]})

                def order_worker(i):
                    c = Client(port)
                    while time.monotonic() < stop_at:
                        timed(c, "order", "POST", "/api/v1/storefront/orders", {"items": [{"product_id": product, "quantity": 1}], "query_password": "load-test",
                              "contact": "load@example.test"}, {"Authorization": "Bearer " + buyers[i]}, lambda st, d: st == 200)
                        time.sleep(args.order_pause)

                def driver_worker():
                    c = Client(port)
                    while time.monotonic() < stop_at:
                        timed(c, "driver", "POST", f"/api/v1/admin/supply/connections/{conn}/ping", {}, {"Authorization": "Bearer " + admin_token},
                              lambda st, d: st == 200 and bool(d and d.get("ok")))
                        time.sleep(args.driver_pause)

                before = log_counts()
                up_before = dict(upstream.calls)
                start = time.monotonic()
                poll_proc = None
                if name != "baseline":
                    sfile = out / f"poll-samples-{name}.json"
                    cmd = ["python3", str(Path(__file__).resolve()), "--poll-worker", "--port", str(port), "--visitors-file", str(vfile),
                           "--seconds", str(args.seconds), "--interval", str(args.interval), "--samples-file", str(sfile)]
                    poll_proc = subprocess.Popen(cmd + (["--continuous"] if name == "saturate" else []))
                threads = [threading.Thread(target=order_worker, args=(i,)) for i in range(args.order_workers)]
                threads += [threading.Thread(target=driver_worker) for _ in range(args.driver_workers)]
                for t in threads:
                    t.start()
                for t in threads:
                    t.join()
                elapsed = time.monotonic() - start
                res = {k: summarize(v, elapsed) for k, v in samples.items() if v}
                if poll_proc:
                    assert poll_proc.wait(timeout=args.seconds + 120) == 0, "轮询子进程失败"
                    polled = json.loads(sfile.read_text())
                    res["poll"] = summarize(polled["samples"], polled["elapsed"])
                    res["poll"]["process_seconds"] = polled["elapsed"]
                    failures["poll"] = polled["failures"]
                res["failures"] = {k: v for k, v in failures.items() if v}
                time.sleep(1)  # 让在途日志写完
                after = log_counts()
                res["elapsed_seconds"] = round(elapsed, 1)
                res["server_log_delta"] = {k: after[k] - before[k] for k in after}
                res["upstream_pings"] = {k: upstream.calls[k] - up_before[k] for k in upstream.calls}
                res["server_alive"] = process.poll() is None
                results["phases"][name] = res
                print(f"PHASE {name}:", json.dumps({k: (v if not isinstance(v, dict) or "count" not in v else
                                                        {x: v[x] for x in ("count", "success_rate", "p50_ms", "p99_ms", "max_ms", "status")}) for k, v in res.items()}, ensure_ascii=False), flush=True)
                (out / "results.json").write_text(json.dumps(results, ensure_ascii=False, indent=2))

            for name in args.phases.split(","):
                run_phase(name)
                time.sleep(5)  # 两组之间让在途请求与后台任务落定
            results["server_alive_at_end"] = process.poll() is None
        finally:
            if process:
                stop(process)
            stop(mock)
            upstream.server.shutdown()
    # 凭据不能出现在服务日志里（与端到端用例一致）
    text = (out / "server.log").read_text(errors="replace")
    results["secrets_in_server_log"] = sum(text.count(n) for n in [token, token.split(":")[1], DJ_KEY, DJ_SECRET])
    problems = []
    for name, res in results["phases"].items():
        for kind in ("order", "driver"):
            if kind in res and res[kind]["success_rate"] != 1:
                problems.append(f"{name} 组{('下单' if kind == 'order' else '驱动')}成功率 {res[kind]['success_rate']}")
        if not res.get("server_alive"):
            problems.append(f"{name} 组结束时服务进程不在")
    results["isolation_problems"] = problems
    (out / "results.json").write_text(json.dumps(results, ensure_ascii=False, indent=2))
    print("结果:", out / "results.json", flush=True)
    if args.assert_isolation:
        if problems:
            print("FAIL 插件接口流量挤占了下单或驱动:", "；".join(problems), flush=True)
            raise SystemExit(1)
        print("PASS 每组下单与驱动成功率 100%", flush=True)


def poll_worker():
    """轮询子进程：每个访客一个线程、一条长连接；--continuous 时不间断轮询。样本写到 --samples-file。"""
    visitors = json.loads(args.visitors_file.read_text())
    samples, failures, lock = [], [], threading.Lock()
    start = time.monotonic()
    stop_at = start + args.seconds

    def run(v):
        c = Client(args.port)
        headers = {"X-Zcard-Visitor": v["token"], "X-Forwarded-For": v["ip"]}
        after = 0
        nxt = time.monotonic() + random.uniform(0, args.interval)
        while True:
            if not args.continuous:
                delay = nxt - time.monotonic()
                if delay > 0:
                    time.sleep(delay)
                nxt += args.interval
            if time.monotonic() >= stop_at:
                return
            began = time.monotonic()
            try:
                st, data = c.call("GET", f"/api/v1/plugins/telegram-support/routes/poll?after={after}", None, headers)
                ok = st == 200 and bool(data and data.get("allowed"))
            except Exception as e:  # noqa: BLE001
                st, data, ok = type(e).__name__, None, False
            ms = (time.monotonic() - began) * 1000
            with lock:
                samples.append((began, ms, ok, st))
                if not ok and len(failures) < 5:
                    failures.append({"status": st, "ms": round(ms, 1), "body": json.dumps(data, ensure_ascii=False)[:300]})
            if ok and data.get("messages"):
                after = max(m["seq"] for m in data["messages"])
            if args.continuous and st == 429:
                time.sleep(0.05)  # 被限流时稍等，避免空转占满压测机 CPU

    threads = [threading.Thread(target=run, args=(v,)) for v in visitors]
    for t in threads:
        t.start()
    for t in threads:
        t.join()
    args.samples_file.write_text(json.dumps({"elapsed": time.monotonic() - start, "samples": samples, "failures": failures}))


if __name__ == "__main__":
    poll_worker() if args.poll_worker else main()
