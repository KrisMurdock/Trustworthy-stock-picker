#!/usr/bin/env python3
"""Exercise the embedded dashboard in one real browser against the real CLI.

Requires Python Playwright and Chromium. No live prices, credentials, or persistent
test service are used. Pass --image IMAGE to exercise the published container.
"""

import argparse
from contextlib import contextmanager
from datetime import datetime, timedelta
import glob
import hashlib
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
import os
from pathlib import Path
import re
import signal
import socket
import subprocess
import sys
import tempfile
import threading
import time
from urllib.parse import urlparse
from zoneinfo import ZoneInfo

from playwright.sync_api import expect, sync_playwright

# Test helpers should not leave generated files in the checkout.
sys.dont_write_bytecode = True
from calculator_browser_checks import calculator_checks
from experiment_browser_checks import experiment_checks


ROOT = Path(__file__).resolve().parents[1]
LATEST = "2026-10-13"
PREVIOUS = "2026-10-12"
POOL = """schema_version: 1
stocks:
  - code: sz000001
    name: 测试银行
    sector: 银行
  - code: sh600519
    name: 测试消费
    sector: 消费
  - code: sz000002
    name: 测试缺失
    sector: 地产
  - code: sz000004
    name: 测试停牌
    sector: 运输
  - code: sz000005
    name: 测试缺口
    sector: 工业
"""


def run(command, **kwargs):
    return subprocess.run(command, check=True, timeout=180, **kwargs)


def available_port():
    with socket.socket() as listener:
        listener.bind(("127.0.0.1", 0))
        return listener.getsockname()[1]


def fixture(directory, empty, partial=False, gates=False):
    (directory / "data").mkdir()
    (directory / "logs").mkdir()
    (directory / "leaders.yaml").write_text(POOL)
    args = ["go", "run", "./tests/fixtures/dashboard", "-data", str(directory / "data")]
    if empty:
        args.append("-empty")
    else:
        args.append("-predictor")
    if partial:
        args.append("-partial")
    if gates:
        args.append("-gates")
    if not empty:
        args.append("-dayrange")
    run(args, cwd=ROOT, capture_output=True, text=True)


@contextmanager
def service(args, empty=False, partial=False, gates=False):
    with tempfile.TemporaryDirectory(prefix="stock-watcher-dashboard-") as temporary:
        directory = Path(temporary)
        fixture(directory, empty, partial, gates)
        if args.image:
            # Rootless Docker may map container root to another host user. Keep the
            # temporary bind mount traversable and writable inside the container.
            directory.chmod(0o755)
            for path in directory.rglob("*"):
                path.chmod(0o777 if path.is_dir() else 0o666)
        port = available_port()
        url = f"http://127.0.0.1:{port}"
        today = datetime.now(ZoneInfo("Asia/Shanghai")).date()
        closed = ",".join(str(today - timedelta(days=i)) for i in range(-1, 40))
        env = os.environ.copy()
        for key in ("FEISHU_WEBHOOK", "FEISHU_SECRET"):
            env.pop(key, None)
        env.update({
            "STOCK_WATCHER_DATA_DIR": str(directory / "data"),
            "STOCK_WATCHER_LOG_DIR": str(directory / "logs"),
            "STOCK_WATCHER_LOG_COLOR": "off",
            "STOCK_WATCHER_WEB_ADDR": f"127.0.0.1:{port}",
            "STOCK_WATCHER_REQUIRE_CIFS": "false",
            "STOCK_WATCHER_POOL_FILE": str(directory / "leaders.yaml"),
            "STOCK_WATCHER_FEISHU_ENABLED": "false",
            "STOCK_WATCHER_INTRADAY_ENABLED": "false",
            "STOCK_WATCHER_STRATEGY_ENABLED": "false",
            "STOCK_WATCHER_PREDICTOR_ENABLED": "true",
            "STOCK_WATCHER_PREDICTOR_PUSH_ENABLED": "true",
            "STOCK_WATCHER_DAYRANGE_ENABLED": "true",
            "STOCK_WATCHER_REQUEST_TIMEOUT": "1s",
            "STOCK_WATCHER_MARKET_PROVIDERS": "tencent",
            "STOCK_WATCHER_POLL_INTERVAL": "1h",
            "STOCK_WATCHER_CALENDAR_VALID_FROM": "2020-01-01",
            "STOCK_WATCHER_CALENDAR_VALID_THROUGH": "2099-12-31",
            "STOCK_WATCHER_CALENDAR_HOLIDAYS": closed,
            # Go's HTTP transport sends HTTPS requests through this closed local
            # proxy. Startup synchronization cannot reach a live provider.
            "HTTPS_PROXY": "http://127.0.0.1:9",
            "HTTP_PROXY": "http://127.0.0.1:9",
            "ALL_PROXY": "http://127.0.0.1:9",
            "NO_PROXY": "127.0.0.1,localhost",
        })
        name = f"stock-watcher-dashboard-{os.getpid()}-{'empty' if empty else 'data'}"
        process = None
        started = False
        log = (directory / "process.log").open("w+")
        try:
            if args.image:
                command = [
                    "docker", "run", "--detach", "--name", name, "--init", "--read-only",
                    "--cap-drop", "ALL", "--security-opt", "no-new-privileges:true",
                    "--cpus", "1", "--memory", "256m", "--pids-limit", "64",
                    "-p", f"127.0.0.1:{port}:8080",
                    "--mount", f"type=bind,src={directory},dst=/fixture",
                ]
                container_env = {
                    "STOCK_WATCHER_DATA_DIR": "/fixture/data",
                    "STOCK_WATCHER_LOG_DIR": "/fixture/logs",
                    "STOCK_WATCHER_LOG_COLOR": "off",
                    "STOCK_WATCHER_WEB_ADDR": "0.0.0.0:8080",
                    "STOCK_WATCHER_REQUIRE_CIFS": "false",
                    "STOCK_WATCHER_POOL_FILE": "/fixture/leaders.yaml",
                    "STOCK_WATCHER_FEISHU_ENABLED": "false",
                    "STOCK_WATCHER_INTRADAY_ENABLED": "false",
                    "STOCK_WATCHER_STRATEGY_ENABLED": "false",
                    "STOCK_WATCHER_PREDICTOR_ENABLED": "true",
                    "STOCK_WATCHER_PREDICTOR_PUSH_ENABLED": "true",
                    "STOCK_WATCHER_PREDICTOR_WRITE_MODE": "all",
                    "STOCK_WATCHER_DAYRANGE_ENABLED": "true",
                    "STOCK_WATCHER_REQUEST_TIMEOUT": "1s",
                    "STOCK_WATCHER_MARKET_PROVIDERS": "tencent",
                    "STOCK_WATCHER_POLL_INTERVAL": "1h",
                    "STOCK_WATCHER_CALENDAR_VALID_FROM": "2020-01-01",
                    "STOCK_WATCHER_CALENDAR_VALID_THROUGH": "2099-12-31",
                    "STOCK_WATCHER_CALENDAR_HOLIDAYS": closed,
                    "HTTPS_PROXY": "http://127.0.0.1:9",
                    "HTTP_PROXY": "http://127.0.0.1:9",
                    "NO_PROXY": "127.0.0.1,localhost",
                }
                for key, value in container_env.items():
                    command += ["-e", f"{key}={value}"]
                run(command + [args.image, "run"], capture_output=True, text=True)
                started = True
            else:
                process = subprocess.Popen(
                    [args.binary, "run"],
                    env=env, stdout=log, stderr=subprocess.STDOUT, start_new_session=True,
                )
            yield url, directory, env
        except BaseException:
            if args.image and started:
                result = subprocess.run(["docker", "logs", "--tail", "30", name], capture_output=True, text=True, timeout=15)
                print(result.stdout + result.stderr)
            else:
                log.flush()
                log.seek(0)
                print(log.read()[-6000:])
            raise
        finally:
            if args.image and started:
                run(["docker", "stop", "--time", "10", name], capture_output=True, text=True)
                try:
                    result = run(["docker", "inspect", "--format", "{{.State.ExitCode}}", name], capture_output=True, text=True)
                    assert result.stdout.strip() == "0", "container did not stop gracefully"
                finally:
                    run(["docker", "rm", "-f", name], capture_output=True, text=True)
                # Rootless Docker may create root-owned state under the bind
                # mount. Normalize it before TemporaryDirectory cleanup.
                subprocess.run(
                    [
                        "docker", "run", "--rm", "--network", "none", "--entrypoint", "/bin/sh",
                        "--mount", f"type=bind,src={directory},dst=/fixture",
                        args.image, "-c", "chmod -R a+rwX /fixture",
                    ],
                    capture_output=True, text=True, timeout=60,
                )
            if process:
                if process.poll() is None:
                    os.killpg(process.pid, signal.SIGTERM)
                try:
                    process.wait(timeout=12)
                except subprocess.TimeoutExpired:
                    os.killpg(process.pid, signal.SIGKILL)
                    process.wait(timeout=5)
                    raise AssertionError("service ignored SIGTERM")
                assert process.returncode == 0, f"service exit {process.returncode}"
            log.close()


def wait_ready(context, url):
    deadline = time.monotonic() + 20
    while time.monotonic() < deadline:
        try:
            response = context.request.get(url + "/api/dashboard", timeout=1000)
            if response.status == 200:
                return response.json()
        except Exception:
            pass
        time.sleep(0.15)
    raise AssertionError("dashboard did not become ready in 20s")


def dayrange_checks(page, url, state, args):
    page.goto(url + "/day-range", wait_until="networkidle")
    expect(page).to_have_title("全天区间 · 盘前高低价预测 · Stock Watcher")
    assert page.locator('nav.header-nav [aria-current="page"]').inner_text() == "全天区间"
    check_page_assets(page.context, page, url)
    expect(page.get_by_test_id("day-range-title")).to_have_text("全天区间.")
    expect(page.locator("#page-status-tag")).to_contain_text("已启用 · 只读研究")
    expect(page.locator("#target-date")).to_have_text("2026-10-20")
    expect(page.locator("#prediction-count")).to_have_text("2")
    expect(page.locator("#resolved-count")).to_have_text("1")
    expect(page.locator("#unresolved-count")).to_have_text("1")
    expect(page.get_by_test_id("remaining-model-status")).to_contain_text("unsupported")
    expect(page.locator("#status-issue-list")).to_contain_text("数据审计仍包含未核对样本")
    rows = page.get_by_test_id("day-range-table").locator("tbody tr")
    expect(rows).to_have_count(2)
    first = rows.filter(has_text="测试银行")
    expect(first).to_contain_text("10.25")
    expect(first).to_contain_text("10.76")
    expect(first).to_contain_text("9.53")
    expect(first).to_contain_text("高 10.56 – 11.07")
    expect(first).to_contain_text("联合覆盖")
    expect(first).to_contain_text("高覆盖")
    second = rows.filter(has_text="测试消费")
    expect(second).to_contain_text("目标日交易状态未知")
    expect(second).to_contain_text("待核对")
    expect(page.locator("#gate-tag")).to_contain_text("未通过 · 仅研究")
    expect(page.locator("#evaluation-grid")).to_contain_text("72.0%")
    expect(page.locator("#gate-reasons")).to_contain_text("边际覆盖率不在 75%–85%")

    response = page.context.request.get(url + "/api/day-range?date=2026-10-20")
    payload = response.json()
    assert response.status == 200 and payload["available"] and len(payload["predictions"]) == 2
    assert payload["remaining_model"] == "unsupported" and payload["remaining_reason"] == "phase_six_not_implemented"
    assert "no-store" in response.headers.get("cache-control", "")
    status = page.context.request.get(url + "/api/day-range/status").json()
    assert status["enabled"] and status["available"] and status["prediction_count"] == 2
    assert status["resolved_actuals"] == 1 and status["unresolved_actuals"] == 1
    evaluation = page.context.request.get(url + "/api/day-range/evaluation?date=2026-10-20").json()
    assert evaluation["gate"]["passed"] is False and evaluation["gate"]["joint_coverage"] == .72
    for path in ("/api/day-range?date=2026-10-20&code=sz999999", "/api/day-range/evaluation"):
        assert page.context.request.get(url + path).status == 400
    assert page.context.request.post(url + "/api/day-range?date=2026-10-20").status == 405

    state["injecting"] = True
    page.route("**/api/day-range?date=*", lambda route: route.abort())
    page.get_by_test_id("refresh-button").click()
    expect(page.get_by_test_id("error-state")).to_be_visible()
    expect(page.get_by_test_id("error-state")).to_contain_text("保留上次结果")
    expect(rows).to_have_count(2)
    page.unroute("**/api/day-range?date=*")
    state["injecting"] = False
    page.get_by_test_id("retry-button").click()
    expect(page.get_by_test_id("error-state")).to_be_hidden()
    expect(rows).to_have_count(2)

    page.set_viewport_size({"width": 390, "height": 844})
    expect(page.get_by_test_id("day-range-summary")).to_be_visible()
    assert page.evaluate("document.documentElement.scrollWidth <= innerWidth"), "day-range overflows mobile viewport"
    page.set_viewport_size({"width": 1440, "height": 1000})
    screenshots = ROOT / ".scratch" / "dashboard-verification"
    screenshots.mkdir(parents=True, exist_ok=True)
    kind = "container" if args.image else "native"
    page.screenshot(path=str(screenshots / f"{kind}-dayrange.png"), full_page=True)
    page.goto("about:blank")


def four_light_checks(page, url, state, args):
    page.goto(url + "/four-light", wait_until="networkidle")
    expect(page).to_have_title("全市场四灯 · 研究信号 · Stock Watcher")
    assert page.locator('nav.header-nav [aria-current="page"]').inner_text() == "全市场四灯"
    check_page_assets(page.context, page, url)
    expect(page.get_by_test_id("four-light-contract")).to_contain_text("这是研究信号，不是买点")
    expect(page.get_by_test_id("four-light-contract")).to_contain_text("量能红仅表示放量")
    expect(page.get_by_test_id("four-light-run-meta")).to_contain_text("four_light_approx_v1")
    expect(page.get_by_test_id("four-light-run-meta")).to_contain_text("未对齐目标软件")
    expect(page.locator("#four-light-total")).to_have_text("5")
    expect(page.locator("#four-light-all-red")).to_have_text("3")
    expect(page.locator("#four-light-first-count")).to_have_text("1")
    expect(page.locator("#four-light-continuing-count")).to_have_text("1")
    expect(page.locator("#four-light-exit-count")).to_have_text("1")
    expect(page.locator("#four-light-state-unknown-count")).to_have_text("1")
    expect(page.locator("#four-light-transition-unknown-count")).to_have_text("2")
    expect(page.get_by_test_id("four-light-first-range")).to_contain_text("共 1 条")
    expect(page.get_by_test_id("four-light-transition-unknown-range")).to_contain_text("共 2 条")
    expect(page.get_by_test_id("four-light-page-status")).to_contain_text("第 1 / 1 页")
    expect(page.get_by_test_id("four-light-prev")).to_be_disabled()
    expect(page.get_by_test_id("four-light-next")).to_be_disabled()
    first = page.get_by_test_id("four-light-row").filter(has_text="测试银行").first
    expect(first).to_contain_text("首次全红")
    expect(first).to_contain_text("趋势红")
    expect(first).to_contain_text("量能红")
    expect(first).to_contain_text("2026-10-12")
    expect(first).to_contain_text("就绪")
    expect(page.locator("#four-light-continuing-body")).to_contain_text("测试消费")
    expect(page.locator("#four-light-continuing-body")).to_contain_text("持续全红")
    expect(page.locator("#four-light-exit-body")).to_contain_text("测试退出")
    expect(page.locator("#four-light-exit-body")).to_contain_text("退出全红")
    expect(page.locator("#four-light-unknown-body")).to_contain_text("测试停牌")
    expect(page.locator("#four-light-unknown-body")).to_contain_text("无法判断")
    expect(page.locator("#four-light-unknown-body")).to_contain_text("没有已完成日线")
    expect(page.locator("#four-light-unknown-body")).to_contain_text("测试上一日缺失")
    expect(page.locator("#four-light-unknown-body")).to_contain_text("上一交易日")

    expect(page.locator("#four-light-history-code")).to_have_value("sz000001")
    expect(page.locator("#four-light-history-from")).to_have_value("2026-09-13")
    expect(page.locator("#four-light-history-through")).to_have_value("2026-10-13")
    page.get_by_test_id("four-light-history-submit").click()
    expect(page.get_by_test_id("four-light-history-status")).to_contain_text("1 条状态")
    expect(page.locator("#four-light-history-body")).to_contain_text("首次全红")

    assert page.context.request.get(url + "/api/four-light?as_of=bad").status == 400
    assert page.context.request.get(url + "/api/four-light?page=0").status == 400
    assert page.context.request.get(url + "/api/four-light?page_size=501").status == 400
    assert page.context.request.get(url + "/api/four-light/history?code=bad&from=2026-10-01&through=2026-10-13").status == 400
    assert page.context.request.post(url + "/api/four-light").status == 405
    paged = page.context.request.get(url + "/api/four-light?as_of=2026-10-13&page=2&page_size=1").json()
    assert paged["page"] == 2 and paged["page_size"] == 1 and paged["transition_unknown_total"] == 2
    assert len(paged["transition_unknown_records"]) == 1

    state["injecting"] = True
    pattern = "**/api/four-light?as_of=*"
    # Authentication is supplied by a gateway; exercise its denied responses.
    for status, message in ((401, "授权"), (403, "授权"), (503, "暂时不可用")):
        page.route(pattern, lambda route, *, status=status: route.fulfill(status=status, content_type="application/json", body='{"error":"market data is temporarily unavailable"}'))
        page.get_by_test_id("four-light-refresh").click()
        expect(page.get_by_test_id("four-light-error")).to_contain_text(message)
        expect(page.get_by_test_id("four-light-content")).to_be_hidden()
        page.unroute(pattern)
        page.get_by_test_id("four-light-retry").click()
        expect(page.get_by_test_id("four-light-error")).to_be_hidden()
        expect(page.get_by_test_id("four-light-content")).to_be_visible()
    with stalled_endpoint() as stalled_url:
        page.route(pattern, lambda route: route.continue_(url=stalled_url))
        page.get_by_test_id("four-light-refresh").click()
        expect(page.get_by_test_id("four-light-error")).to_contain_text("超时", timeout=15000)
        expect(page.get_by_test_id("four-light-content")).to_be_hidden()
        page.unroute(pattern)
    page.get_by_test_id("four-light-retry").click()
    expect(page.get_by_test_id("four-light-error")).to_be_hidden()
    expect(page.get_by_test_id("four-light-content")).to_be_visible()
    state["injecting"] = False
    state["injecting"] = True
    page.route("**/api/four-light?as_of=*", lambda route: route.fulfill(status=404, content_type="application/json", body='{"error":"four-light signals not found"}'))
    page.locator("#four-light-date").fill("2026-10-10")
    page.get_by_test_id("four-light-refresh").click()
    expect(page.get_by_test_id("four-light-empty")).to_be_visible()
    page.unroute("**/api/four-light?as_of=*")
    state["injecting"] = False
    page.locator("#four-light-date").fill("2026-10-13")
    page.get_by_test_id("four-light-refresh").click()
    expect(page.get_by_test_id("four-light-content")).to_be_visible()

    page.set_viewport_size({"width": 390, "height": 844})
    assert page.evaluate("document.documentElement.scrollWidth <= innerWidth"), "four-light page overflows mobile viewport"
    page.set_viewport_size({"width": 1440, "height": 1000})
    screenshots = ROOT / ".scratch" / "dashboard-verification"
    screenshots.mkdir(parents=True, exist_ok=True)
    kind = "container" if args.image else "native"
    page.screenshot(path=str(screenshots / f"{kind}-four-light.png"), full_page=True)
    page.goto("about:blank")


def news_checks(context, page, url, state):
    page.goto(url + "/news?sector=BK0475", wait_until="networkidle")
    expect(page).to_have_title("资讯榜单 · Stock Watcher")
    assert page.locator('nav.header-nav [aria-current="page"]').inner_text() == "资讯榜单"
    check_page_assets(context, page, url)
    expect(page.get_by_test_id("news-status-line")).to_contain_text("2026-10-13")
    expect(page.get_by_test_id("news-sector-item")).to_have_count(2)
    expect(page.get_by_test_id("news-board-title")).to_have_text("银行")
    cards = page.get_by_test_id("news-stock-card")
    expect(cards).to_have_count(2)
    bank = cards.filter(has_text="测试银行")
    expect(bank).to_contain_text("中标")
    expect(bank).to_contain_text("监管问询")
    expect(bank).to_contain_text("规则结果")
    page.get_by_test_id("news-refresh").click()
    expect(page.locator("#news-toast")).to_have_class(re.compile(r"\bshow\b"))
    expect(page.get_by_test_id("news-stock-card")).to_have_count(2)

    sectors = context.request.get(url + "/api/news/sectors?kind=industry")
    assert sectors.status == 200 and len(sectors.json()["sectors"]) == 2
    board = context.request.get(url + "/api/news/board?sector=BK0475&kind=industry&sort=net&limit=50")
    assert board.status == 200 and board.json()["total"] == 2
    assert board.json()["stocks"][0]["code"] == "sz000001"
    assert "no-store" in board.headers.get("cache-control", "")
    assert context.request.get(url + "/api/news/board?sector=bad").status == 400
    assert context.request.get(url + "/api/news/stock?code=sz000001&k=4").status == 400
    assert context.request.post(url + "/api/news/board?sector=BK0475").status == 405

    page.get_by_test_id("news-kind-concept").click()
    expect(page.get_by_test_id("news-sector-item")).to_have_count(1)
    expect(page.get_by_test_id("news-board-title")).to_have_text("中特估")
    expect(page.get_by_test_id("news-stock-card")).to_have_count(1)
    expect(page.get_by_test_id("news-stock-card").first).to_contain_text("测试银行")

    page.get_by_test_id("news-kind-industry").click()
    expect(page.get_by_test_id("news-sector-item")).to_have_count(2)
    page.get_by_test_id("news-search").fill("不存在的股票")
    expect(page.get_by_test_id("news-board-empty")).to_be_visible()
    page.get_by_test_id("news-search").fill("")
    expect(page.get_by_test_id("news-stock-card")).to_have_count(2)
    page.locator('[data-sector="BK0476"]').click()
    expect(page.get_by_test_id("news-stock-card")).to_have_count(1)
    expect(page.get_by_test_id("news-board-title")).to_have_text("消费")

    state["injecting"] = True
    page.route("**/api/news/board?*", lambda route: route.fulfill(status=503, content_type="application/json", body='{"error":"news data is temporarily unavailable"}'))
    page.get_by_test_id("news-refresh").click()
    expect(page.get_by_test_id("news-error")).to_contain_text("暂时不可用")
    expect(page.locator("#news-content")).to_be_visible()
    expect(page.get_by_test_id("news-stock-card")).to_have_count(1)
    page.unroute("**/api/news/board?*")
    state["injecting"] = False
    page.get_by_test_id("news-retry").click()
    expect(page.get_by_test_id("news-error")).to_be_hidden()
    expect(page.locator("#news-content")).to_be_visible()
    expect(page.get_by_test_id("news-refresh")).to_be_enabled()

    state["injecting"] = True
    with stalled_endpoint() as stalled_url:
        page.route("**/api/news/board?*", lambda route: route.continue_(url=stalled_url))
        page.get_by_test_id("news-refresh").click()
        expect(page.get_by_test_id("news-error")).to_contain_text("超时", timeout=15000)
        expect(page.locator("#news-content")).to_be_visible()
        page.unroute("**/api/news/board?*")
    state["injecting"] = False
    page.get_by_test_id("news-retry").click()
    expect(page.get_by_test_id("news-error")).to_be_hidden()
    expect(page.get_by_test_id("news-stock-card")).to_have_count(1)
    expect(page.get_by_test_id("news-refresh")).to_be_enabled()

    page.get_by_test_id("news-stock-card").first.click()
    expect(page).to_have_url(re.compile(re.escape(url) + r"/news/stock\?code=sh600519&k=5&from_kind=industry&from_sort=net&from_offset=0&from_sector=BK0476"))
    expect(page).to_have_title("个股资讯 · Stock Watcher")
    assert page.locator('nav.header-nav [aria-current="page"]').inner_text() == "资讯榜单"
    check_page_assets(context, page, url)
    expect(page.get_by_test_id("stock-news-title")).to_have_text("测试消费 sh600519")
    expect(page.get_by_test_id("positive-list")).to_contain_text("业绩超预期")
    expect(page.get_by_test_id("negative-empty")).to_be_visible()
    expect(page.get_by_test_id("positive-list")).to_contain_text("证据：营收和净利润均实现增长")
    expect(page.get_by_test_id("back-to-news")).to_have_attribute("href", "/news?kind=industry&sector=BK0476")
    assert context.request.get(url + "/api/news/stock?code=sh600519&k=5").status == 200
    assert context.request.get(url + "/api/news/status").status == 200

    page.get_by_test_id("stock-k-3").click()
    expect(page).to_have_url(re.compile(re.escape(url) + r"/news/stock\?code=sh600519&k=3&from_kind=industry&from_sort=net&from_offset=0&from_sector=BK0476"))
    expect(page.locator("#positive-k-label")).to_have_text("3")
    expect(page.locator("#negative-k-label")).to_have_text("3")

    state["injecting"] = True
    page.route("**/api/news/stock?*", lambda route: route.fulfill(status=503, content_type="application/json", body='{"error":"news data is temporarily unavailable"}'))
    page.get_by_test_id("stock-refresh").click()
    expect(page.get_by_test_id("stock-error")).to_contain_text("暂时不可用")
    expect(page.locator("#stock-content")).to_be_visible()
    expect(page.get_by_test_id("positive-list")).to_contain_text("业绩超预期")
    page.unroute("**/api/news/stock?*")
    state["injecting"] = False
    page.get_by_test_id("stock-retry").click()
    expect(page.get_by_test_id("stock-error")).to_be_hidden()
    expect(page.locator("#stock-content")).to_be_visible()

    page.goto(url + "/news/stock?code=sz000002&k=5&from_kind=industry&from_sector=BK0475", wait_until="networkidle")
    expect(page.get_by_test_id("stock-news-title")).to_have_text("测试缺失 sz000002")
    expect(page.get_by_test_id("stock-error")).to_be_hidden()
    expect(page.locator("#stock-content")).to_be_visible()
    expect(page.get_by_test_id("positive-empty")).to_be_visible()
    expect(page.get_by_test_id("negative-empty")).to_be_visible()
    expect(page.get_by_test_id("stock-status-line")).to_contain_text("等待 news-sync 生成信号")
    assert context.request.get(url + "/api/news/stock?code=sz000002&k=5").status == 200

    page.set_viewport_size({"width": 390, "height": 844})
    assert page.evaluate("document.documentElement.scrollWidth <= innerWidth"), "news detail overflows mobile viewport"
    page.goto(url + "/news", wait_until="networkidle")
    assert page.evaluate("document.documentElement.scrollWidth <= innerWidth"), "news board overflows mobile viewport"
    page.set_viewport_size({"width": 1440, "height": 1000})
    page.goto(url + "/news?kind=concept", wait_until="networkidle")
    expect(page.get_by_test_id("news-kind-concept")).to_have_class(re.compile(r"\bis-active\b"))
    expect(page.get_by_test_id("news-kind-concept")).to_have_attribute("aria-selected", "true")
    expect(page.get_by_test_id("news-kind-industry")).not_to_have_class(re.compile(r"\bis-active\b"))
    expect(page.get_by_test_id("news-board-title")).to_have_text("中特估")
    page.goto("about:blank")


def stock_codes(page):
    return page.get_by_test_id("stock-row").evaluate_all("rows => rows.map(row => row.dataset.code)")


def check_page_assets(context, page, url):
    assets = page.locator('script[src], link[rel="stylesheet"][href]').evaluate_all(
        "nodes => nodes.map(node => node.src || node.href)"
    )
    assert len(assets) >= 2
    for asset in assets:
        assert asset.startswith(url + "/"), f"unexpected external asset: {asset}"
        actual = context.request.get(asset)
        assert actual.status == 200 and len(actual.body()) > 100
        assert actual.headers.get("cache-control"), "asset cache policy missing"
        source = ROOT / "internal/dashboard/static" / Path(urlparse(asset).path).name
        assert hashlib.sha256(actual.body()).digest() == hashlib.sha256(source.read_bytes()).digest(), f"stale embedded asset: {asset}"


AMBIENT_ASSETS = (
    "/assets/ambient.css",
    "/assets/scene.js",
    "/assets/scene-poster.svg",
    "/assets/vendor/three-bundle.min.js",
    "/assets/models/dome.glb",
    "/assets/fonts/plex-serif-400.woff2",
    "/assets/fonts/plex-serif-600.woff2",
)


def ambient_checks(browser, context, page, url):
    page.goto(url, wait_until="networkidle")
    scene = page.get_by_test_id("ambient-scene")
    expect(scene).to_be_visible()
    assert scene.get_attribute("aria-hidden") == "true"
    assert page.evaluate("getComputedStyle(document.getElementById('ambient-scene')).pointerEvents") == "none"
    expect(page.locator("#ambient-canvas")).to_be_visible()
    expect(scene).to_have_attribute("data-scene-state", "degraded")
    box = page.locator("#ambient-canvas").bounding_box()
    assert box and box["width"] > 200 and box["height"] > 200, f"ambient canvas has no layout: {box}"
    assert page.evaluate("document.fonts.check('600 24px \"IBM Plex Serif\"')"), "display font not loaded"
    ratio = page.evaluate(
        """() => {
          const probe = document.createElement("span");
          document.body.append(probe);
          const parse = (value) => { probe.style.color = value; return getComputedStyle(probe).color.match(/[\\d.]+/g).slice(0, 3).map(Number); };
          const lum = (rgb) => rgb.map((v) => { v /= 255; return v <= 0.03928 ? v / 12.92 : ((v + 0.055) / 1.055) ** 2.4; })
            .reduce((acc, v, i) => acc + v * [0.2126, 0.7152, 0.0722][i], 0);
          const ink = lum(parse("var(--ink)"));
          const page = lum(parse("var(--page)"));
          probe.remove();
          return (Math.max(ink, page) + 0.05) / (Math.min(ink, page) + 0.05);
        }"""
    )
    assert ratio >= 4.5, f"body text contrast below AA: {ratio}"

    requests = []
    page.on("request", lambda request: requests.append(request.url))
    page.reload(wait_until="networkidle")
    external = [item for item in requests if not item.startswith(url + "/")]
    assert not external, f"ambient scene requested external resources: {external}"
    total = 0
    for path in AMBIENT_ASSETS:
        response = context.request.get(url + path)
        assert response.status == 200, f"missing ambient asset {path}"
        total += len(response.body())
    assert total <= 1_500_000, f"ambient asset budget exceeded: {total} bytes"

    mobile = browser.new_context(viewport={"width": 390, "height": 844}, is_mobile=True, has_touch=True)
    try:
        mobile_page = mobile.new_page()
        mobile_page.goto(url, wait_until="networkidle")
        card = mobile_page.locator(".summary-card").first.bounding_box()
        assert card and card["y"] < 844, f"summary card pushed below the first mobile viewport: {card}"
        assert mobile_page.evaluate("document.documentElement.scrollWidth <= innerWidth"), "ambient scene causes mobile overflow"
    finally:
        mobile.close()

    reduced = browser.new_context(viewport={"width": 1440, "height": 1000}, reduced_motion="reduce")
    reduced.add_init_script("Object.defineProperty(navigator, 'hardwareConcurrency', {get: () => 8});")
    try:
        reduced_page = reduced.new_page()
        reduced_page.goto(url, wait_until="networkidle")
        reduced_page.wait_for_timeout(1200)
        frames = reduced_page.evaluate("window.__ambientFrames || 0")
        assert frames <= 2, f"reduced motion kept animating: {frames} frames"
        if frames == 0:
            expect(reduced_page.locator(".ambient-poster")).to_be_visible()
    finally:
        reduced.close()

    capable = browser.new_context(viewport={"width": 1440, "height": 1000})
    capable.add_init_script("Object.defineProperty(navigator, 'hardwareConcurrency', {get: () => 8});")
    try:
        capable_page = capable.new_page()
        capable_page.goto(url, wait_until="networkidle")
        if capable_page.evaluate("!!document.createElement('canvas').getContext('webgl2')"):
            try:
                capable_page.wait_for_function("(window.__ambientFrames || 0) >= 1", timeout=6000)
            except Exception:
                expect(capable_page.locator(".ambient-poster")).to_be_visible()
    finally:
        capable.close()

    blocked = browser.new_context(viewport={"width": 1440, "height": 1000})
    blocked.add_init_script(
        """(() => {
          const original = HTMLCanvasElement.prototype.getContext;
          HTMLCanvasElement.prototype.getContext = function (type, ...args) {
            return String(type).startsWith("webgl") ? null : original.call(this, type, ...args);
          };
        })()"""
    )
    try:
        blocked_page = blocked.new_page()
        errors = []
        blocked_page.on("console", lambda message: errors.append(message.text) if message.type == "error" else None)
        blocked_page.goto(url, wait_until="networkidle")
        expect(blocked_page.locator(".ambient-poster")).to_be_visible()
        expect(blocked_page.get_by_test_id("dashboard-title")).to_be_visible()
        assert not errors, f"webgl fallback logged errors: {errors}"
    finally:
        blocked.close()


@contextmanager
def stalled_endpoint():
    release = threading.Event()

    class Handler(BaseHTTPRequestHandler):
        def do_GET(self):
            release.wait(15)
            try:
                self.send_response(200)
                self.send_header("Content-Type", "application/json")
                self.send_header("Access-Control-Allow-Origin", "*")
                self.end_headers()
                self.wfile.write(b"{}")
            except (BrokenPipeError, ConnectionResetError):
                pass  # The browser's AbortController already closed the socket.

        def log_message(self, *_):
            pass

    server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
    thread = threading.Thread(target=server.serve_forever, daemon=True)
    thread.start()
    try:
        yield f"http://127.0.0.1:{server.server_port}/stalled"
    finally:
        release.set()
        server.shutdown()
        server.server_close()
        thread.join(timeout=2)


def populated_checks(context, page, url, args, directory, env):
    payload = wait_ready(context, url)
    assert payload["schema_version"] == 1
    assert payload["as_of"] == LATEST
    assert payload["summary"]["pool_size"] == 5
    assert payload["summary"]["available"] == 3
    assert payload["summary"]["missing"] == 2
    assert payload["summary"]["complete"] == 3
    assert payload["summary"]["analyzable"] == 3
    assert payload["summary"]["suspended"] == 1
    assert payload["summary"]["gaps"] == 1
    assert payload["summary"]["complete_pct"] == 60
    assert payload["summary"]["analyzable_pct"] == 60
    assert payload["summary"]["selected"] == 1
    assert payload["dates"] == [LATEST, PREVIOUS]
    assert len(payload["report"]["ranking"]) == 2
    assert {row["code"] for row in payload["stocks"]} == {"sz000001", "sz000002", "sh600519", "sz000004", "sz000005"}
    missing = next(row for row in payload["stocks"] if row["code"] == "sz000002")
    assert missing["status"] == "isolated" and missing["reason"] == "missing_data" and missing["bar"] is None
    suspended = next(row for row in payload["stocks"] if row["code"] == "sz000004")
    assert suspended["status"] == "suspended" and suspended["reason"] == "complete_not_analyzable"
    assert suspended["session_state"] == "suspended" and suspended["complete"] and not suspended["analyzable"] and suspended["bar"] is None
    gap = next(row for row in payload["stocks"] if row["code"] == "sz000005")
    assert gap["status"] == "gap" and gap["reason"] == "history_gap" and gap["gaps"] == 1
    assert gap["complete"] is False and gap["analyzable"] is True and gap["bar"] is not None
    assert context.request.post(url + "/api/dashboard").status == 405
    assert context.request.get(url + "/api/reports?as_of=invalid").status == 400
    assert context.request.get(url + "/api/reports?as_of=2026-09-01").status == 404
    response = page.goto(url, wait_until="networkidle")
    assert response.status == 200
    assert page.url.rstrip("/") == url
    assert "股池观察" in page.title(), "unexpected browser title"
    expect(page.get_by_test_id("dashboard-title")).to_be_visible()
    expect(page.get_by_test_id("runtime-status")).to_contain_text("运行状态不可用")
    status_response = context.request.get(url + "/api/status")
    assert status_response.status == 200 and status_response.json()["schema_version"] == 1
    assert not status_response.json()["ready"]
    assert context.request.get(url + "/readyz").status == 503
    # The fixture deliberately closes 40 sessions to prevent background writes.
    # Exercise successful business status rendering with an explicit HTTP mock.
    healthy = {"schema_version": 1, "ready": True, "business": "syncing", "issues": [],
               "expected_date": LATEST, "available": 3, "pool_size": 5,
               "minute_enabled": False, "task": {"phase": "analyzing", "completed": 3,
               "total": 3, "updated_at": "2026-10-13T19:00:00+08:00"}}
    page.route("**/api/status", lambda route: route.fulfill(json=healthy))
    page.get_by_test_id("refresh-button").click()
    expect(page.get_by_test_id("runtime-status")).to_contain_text("分析 3/3")
    page.unroute("**/api/status")
    expect(page.get_by_test_id("snapshot-summary")).to_contain_text("3")
    assert page.locator('nav.header-nav [aria-current="page"]').inner_text() == "摘要快照"
    expect(page.locator("#complete-count")).to_have_text("3")
    expect(page.locator("#analyzable-count")).to_have_text("3")
    expect(page.locator("#suspended-count")).to_have_text("1")
    expect(page.locator("#gaps-count")).to_have_text("1")
    screenshots = ROOT / ".scratch" / "dashboard-verification"
    screenshots.mkdir(parents=True, exist_ok=True)
    kind = "container" if args.image else "native"
    page.screenshot(path=str(screenshots / f"{kind}-overview-desktop.png"), full_page=True)
    page.set_viewport_size({"width": 390, "height": 844})
    expect(page.get_by_test_id("dashboard-title")).to_be_visible()
    expect(page.locator(".entry-card")).to_have_count(3)
    assert page.evaluate("document.documentElement.scrollWidth <= window.innerWidth + 1"), "overview overflows mobile viewport"
    page.screenshot(path=str(screenshots / f"{kind}-overview-mobile.png"), full_page=True)
    page.set_viewport_size({"width": 1440, "height": 1000})
    page.goto(url + "/#stock-pool", wait_until="networkidle")
    expect(page).to_have_url(url + "/stocks")
    page.goto(url + "/#rankings", wait_until="networkidle")
    expect(page).to_have_url(url + "/rankings")
    page.goto(url + "/#stock-chart", wait_until="networkidle")
    expect(page).to_have_url(re.compile(re.escape(url) + r"/chart(\?code=sz000001)?$"))

    page.goto(url + "/stocks", wait_until="networkidle")
    expect(page).to_have_title("全部股票 · Stock Watcher")
    assert page.locator('nav.header-nav [aria-current="page"]').inner_text() == "全部股票"
    check_page_assets(context, page, url)
    expect(page.get_by_test_id("stock-row")).to_have_count(5)
    expect(page.get_by_test_id("stock-row").filter(has_text="测试缺失")).to_contain_text("数据隔离")
    expect(page.get_by_test_id("stock-row").filter(has_text="测试缺失")).to_contain_text("尚无行情数据")
    expect(page.get_by_test_id("stock-row").filter(has_text="测试停牌")).to_contain_text("当日停牌")
    expect(page.get_by_test_id("stock-row").filter(has_text="测试缺口")).to_contain_text("数据缺口")
    expect(page.get_by_test_id("stock-row").filter(has_text="测试银行")).to_contain_text("10.25")
    expect(page.locator('#stock-body td[title$="（股）"]')).to_have_count(3)

    actual = context.request.get(url + "/api/dashboard")
    assert "no-store" in actual.headers.get("cache-control", "")

    search = page.get_by_test_id("stock-search")
    search.fill("银行")
    expect(page.get_by_test_id("stock-row")).to_have_count(1)
    assert stock_codes(page) == ["sz000001"]
    search.fill("NO_MATCH")
    expect(page.get_by_test_id("stock-empty-state")).to_be_visible()
    expect(page.get_by_test_id("stock-row")).to_have_count(0)
    search.fill("")
    page.get_by_test_id("pool-filter").select_option(label="消费")
    expect(page.get_by_test_id("stock-row")).to_have_count(1)
    assert stock_codes(page) == ["sh600519"]
    page.get_by_test_id("pool-filter").select_option(index=0)
    page.goto(url, wait_until="networkidle")
    page.locator("#view-synced").click()
    expect(page).to_have_url(url + "/stocks?status=available")
    expect(page.locator("#data-filter")).to_have_value("available")
    expect(page.get_by_test_id("stock-row")).to_have_count(3)
    assert "sz000002" not in stock_codes(page) and "sz000004" not in stock_codes(page)
    search.fill("银行")
    assert stock_codes(page) == ["sz000001"]
    page.locator("#data-filter").select_option("missing")
    expect(page.get_by_test_id("stock-empty-state")).to_be_visible()
    page.locator("#clear-filters").click()
    expect(page.locator("#data-filter")).to_have_value("")
    expect(search).to_have_value("")
    expect(page.get_by_test_id("stock-row")).to_have_count(5)
    expect(page).to_have_url(url + "/stocks")
    page.locator("#data-filter").select_option("missing")
    assert stock_codes(page) == ["sz000002"]
    page.locator("#data-filter").select_option("suspended")
    assert stock_codes(page) == ["sz000004"]
    page.locator("#data-filter").select_option("gap")
    assert stock_codes(page) == ["sz000005"]
    page.locator("#data-filter").select_option("")
    page.get_by_test_id("stock-sort").select_option("close")
    expect(page.get_by_test_id("stock-row")).to_have_count(5)
    before = stock_codes(page)
    page.get_by_test_id("sort-direction").click()
    after = stock_codes(page)
    assert before != after, "sort direction did not change stock order"
    assert before.index("sz000001") < before.index("sh600519") or after.index("sz000001") < after.index("sh600519")
    assert set(before[-2:]) == set(after[-2:]) == {"sz000002", "sz000004"}, "rows without prices must remain last"
    page.screenshot(path=str(screenshots / f"{kind}-stocks-desktop.png"), full_page=True)
    page.set_viewport_size({"width": 390, "height": 844})
    expect(page.get_by_test_id("stock-search")).to_be_visible()
    assert page.evaluate("document.documentElement.scrollWidth <= window.innerWidth + 1"), "stocks page overflows mobile viewport"
    page.screenshot(path=str(screenshots / f"{kind}-stocks-mobile.png"), full_page=True)
    page.set_viewport_size({"width": 1440, "height": 1000})

    page.goto(url + "/rankings?as_of=" + PREVIOUS, wait_until="networkidle")
    expect(page).to_have_title("日推排名 · Stock Watcher")
    assert page.locator('nav.header-nav [aria-current="page"]').inner_text() == "日推排名"
    check_page_assets(context, page, url)
    expect(page.locator("#report-date-select")).to_have_value(PREVIOUS)
    page.get_by_test_id("report-date-select").select_option(PREVIOUS)
    expect(page.get_by_test_id("ranking-row")).to_have_count(1)
    expect(page.get_by_test_id("ranking-row")).to_contain_text("测试消费")
    # A historical ranking selection must survive a reload and keep the stock pool unchanged.
    page.goto(url + "/stocks", wait_until="networkidle")
    expect(page.get_by_test_id("stock-row").filter(has_text="测试银行")).to_contain_text("10.25")
    page.goto(url + "/rankings?as_of=" + PREVIOUS, wait_until="networkidle")
    expect(page.locator("#report-date-select")).to_have_value(PREVIOUS)
    expect(page.get_by_test_id("ranking-row")).to_have_count(1)
    page.screenshot(path=str(screenshots / f"{kind}-rankings-desktop.png"), full_page=True)
    page.set_viewport_size({"width": 390, "height": 844})
    expect(page.locator("#report-date-select")).to_be_visible()
    assert page.evaluate("document.documentElement.scrollWidth <= window.innerWidth + 1"), "rankings page overflows mobile viewport"
    page.screenshot(path=str(screenshots / f"{kind}-rankings-mobile.png"), full_page=True)
    page.set_viewport_size({"width": 1440, "height": 1000})
    page.get_by_test_id("report-date-select").select_option(LATEST)
    expect(page.get_by_test_id("ranking-row")).to_have_count(2)
    expect(page.get_by_test_id("ranking-row").filter(has_text="测试银行")).to_contain_text("推荐")
    expect(page.get_by_test_id("ranking-row").filter(has_text="测试银行")).to_contain_text("延续分 46.0")
    expect(page.get_by_test_id("ranking-row").filter(has_text="测试银行").get_by_test_id("four-light-evidence")).to_contain_text("研究信号 · 近似四灯状态：全红")
    expect(page.get_by_test_id("ranking-row").filter(has_text="测试银行").get_by_test_id("four-light-evidence")).to_contain_text("未对齐目标软件")
    expect(page.get_by_test_id("ranking-row").filter(has_text="测试消费")).to_contain_text("观察")
    expect(page.get_by_test_id("ranking-row").filter(has_text="测试消费")).to_contain_text("延续分 —（今日未涨）")
    expect(page.get_by_test_id("ranking-row").filter(has_text="测试消费").get_by_test_id("four-light-evidence")).to_contain_text("数据不足")
    expect(page.locator("#ranking-body")).not_to_contain_text("四灯买入")
    expect(page).to_have_url(url + "/rankings")
    expect(page.get_by_test_id("predictor-panel")).to_be_visible()
    expect(page.get_by_test_id("predictor-row")).to_have_count(2)
    expect(page.get_by_test_id("predictor-row").filter(has_text="sz000001")).to_contain_text("+0.60%")
    toggle = page.get_by_test_id("predictor-push-toggle")
    expect(toggle).to_be_checked()
    toggle.uncheck()
    expect(page.locator("#predictor-push-state")).to_have_text("已关闭")
    predictor_state = context.request.get(url + "/api/predictor").json()
    assert predictor_state["push_enabled"] is False
    page.reload(wait_until="networkidle")
    expect(page.get_by_test_id("predictor-row")).to_have_count(2)
    expect(page.get_by_test_id("predictor-push-toggle")).not_to_be_checked()

    if not args.image:
        missing_pool_env = dict(env)
        missing_pool_env["STOCK_WATCHER_POOL_FILE"] = str(directory / "absent-leaders.yaml")
        missing_pool = subprocess.run(
            [args.binary, "check-config"],
            env=missing_pool_env, capture_output=True, text=True, timeout=10,
        )
        assert missing_pool.returncode == 1, "missing stock pool must fail before serving"


def chart_checks(page, url, state, args):
    page.goto(url + "/chart?code=sz000001", wait_until="networkidle")
    # A pointer left over the chart from another page must not select a candle
    # while the SVG is redrawn under it.
    page.mouse.move(0, 0)
    expect(page).to_have_title("个股 K 线 · Stock Watcher")
    assert page.locator('nav.header-nav [aria-current="page"]').inner_text() == "个股 K 线"
    check_page_assets(page.context, page, url)
    history = page.context.request.get(url + "/api/history?code=sz000001").json()
    assert len(history["bars"]) == 80 and history["adjust"] == "qfq"
    expect(page.locator("#chart-stock")).to_have_value("sz000001")
    expect(page.locator("#chart-meta")).to_contain_text("腾讯")
    expect(page.locator("#chart-meta")).to_contain_text("成交量单位：手")
    snapshot = page.context.request.get(url + "/api/dashboard").json()
    for stock in snapshot["stocks"]:
        if stock["bar"]:
            scale = 1 if stock["source"] == "baostock" else 100
            assert stock["bar"]["volume_shares"] == stock["bar"]["volume"] * scale
    expect(page.get_by_test_id("kline-candle")).to_have_count(60)
    expect(page.get_by_test_id("kline-volume")).to_have_count(60)
    for period in (5, 10, 20):
        expect(page.get_by_test_id(f"kline-ma{period}")).to_have_count(1)
        expected = sum(bar["close"] for bar in history["bars"][-period:]) / period
        actual_text = page.locator(f"#chart-ma{period}").inner_text()
        expect(page.locator(f"#chart-ma{period}")).to_contain_text(f"{expected:.2f}")
    # Actual SVG geometry reflects OHLC; fixtures include rising and falling bodies.
    candle = page.get_by_test_id("kline-candle").last
    assert float(candle.get_attribute("height")) > 1
    page.locator("#chart-range").select_option("0")
    expect(page.get_by_test_id("kline-candle")).to_have_count(80)
    page.locator("#chart-day").fill("0")
    expect(page.locator("#chart-detail")).to_contain_text(history["bars"][0]["date"])
    expect(page.locator("#chart-ma20")).to_have_text("MA20 —")
    page.locator("#chart-day").press("ArrowRight")
    expect(page.locator("#chart-detail")).to_contain_text(history["bars"][1]["date"])
    page.locator("#chart-range").select_option("60")
    expect(page.get_by_test_id("kline-candle")).to_have_count(60)
    page.locator("#chart-day").fill("0")
    expect(page.locator("#chart-ma20")).to_have_text("MA20 10.00")
    page.locator("#chart-range").select_option("120")
    expect(page.get_by_test_id("kline-candle")).to_have_count(80)
    page.locator("#chart-range").select_option("60")
    expect(page.locator("#chart-detail")).to_contain_text(LATEST)
    page.get_by_role("link", name="个股 K 线", exact=True).click()
    expect(page).to_have_url(url + "/chart?code=sz000001")
    raw = page.context.request.get(url + "/api/history?code=sz000001&adjust=none").json()
    assert raw["adjust"] == "none" and len(raw["bars"]) == 2700 and raw["bars"][0]["date"] < "2016-10-13"
    assert raw["bars"][-1]["close"] != history["bars"][-1]["close"]
    with page.expect_response(lambda r: "/api/history?code=sz000001&adjust=none" in r.url and r.status == 200):
        page.locator("#chart-adjust").select_option("none")
    expect(page.locator("#chart-detail")).to_contain_text("20.50")
    expect(page.locator("#chart-meta")).to_contain_text(raw["bars"][0]["date"])
    expect(page.locator("#chart-meta")).to_contain_text("2700 根已保存日线")
    expect(page.locator("#chart-basis-note")).to_contain_text("除权除息")
    page.locator("#chart-range").select_option("250")
    expect(page.get_by_test_id("kline-candle")).to_have_count(250)
    page.locator("#chart-range").select_option("0")
    expect(page.get_by_test_id("kline-candle")).to_have_count(2700)
    assert page.get_by_test_id("kline-candle").last.evaluate("e => e.getBoundingClientRect().width") > 4
    assert page.locator("#chart-plot").evaluate("e => e.scrollLeft > 0")
    kind = "container" if args.image else "native"
    page.locator("#stock-chart").screenshot(path=str(ROOT / ".scratch/dashboard-verification" / f"{kind}-raw-history.png"))
    page.locator("#chart-day").focus()
    page.locator("#chart-day").fill("0")
    expect(page.locator("#chart-detail")).to_contain_text(raw["bars"][0]["date"])
    assert page.locator("#chart-plot").evaluate("e => e.scrollLeft === 0")
    page.set_viewport_size({"width": 390, "height": 844})
    expect(page.locator("#chart-adjust")).to_be_visible()
    assert page.evaluate("document.documentElement.scrollWidth <= window.innerWidth + 1"), "long archive overflows mobile page"
    page.locator("#stock-chart").screenshot(path=str(ROOT / ".scratch/dashboard-verification" / f"{kind}-raw-mobile.png"))
    page.set_viewport_size({"width": 1440, "height": 1000})
    page.get_by_test_id("refresh-button").click()
    expect(page.locator("#chart-adjust")).to_have_value("none")
    expect(page.get_by_test_id("kline-candle")).to_have_count(2700)
    page.locator("#chart-adjust").select_option("qfq")
    expect(page.get_by_test_id("kline-candle")).to_have_count(80)
    expect(page.locator("#chart-detail")).to_contain_text("10.25")
    page.locator("#chart-range").select_option("60")
    page.goto(url + "/stocks", wait_until="networkidle")
    page.locator('[data-code="sh600519"] .stock-link').click()
    expect(page).to_have_url(url + "/chart?code=sh600519")
    expect(page.locator("#chart-stock")).to_have_value("sh600519")
    expect(page.locator("#chart-meta")).to_contain_text("BaoStock")
    expect(page.locator("#chart-meta")).to_contain_text("成交量单位：股")
    expect(page.locator("#chart-detail")).to_contain_text("198.00")
    expect(page.locator("#chart-plot .chart-fall .chart-candle")).to_have_count(60)
    for source, label in (("tushare", "Tushare"), ("eastmoney", "东方财富"), ("sina", "新浪")):
        page.route("**/api/history?code=sz000001", lambda route, *, source=source: route.fulfill(
            status=200, content_type="application/json", body=json.dumps({**history, "source": source})))
        page.locator("#chart-stock").select_option("sz000001")
        expect(page.locator("#chart-meta")).to_contain_text(label)
        expect(page.locator("#chart-meta")).to_contain_text("成交量单位：股" if source == "sina" else "成交量单位：手")
        expect(page.get_by_test_id("kline-candle")).to_have_count(60)
        page.unroute("**/api/history?code=sz000001")
        page.locator("#chart-stock").select_option("sh600519")
        expect(page.locator("#chart-meta")).to_contain_text("BaoStock")
    page.locator("#chart-stock").select_option("sz000002")
    expect(page.locator("#chart-error")).to_contain_text("暂无通过校验")
    expect(page.get_by_test_id("kline-candle")).to_have_count(0)
    expect(page.locator("#chart-body")).to_be_hidden()
    assert page.context.request.get(url + "/api/history?code=sz000002").status == 404
    assert page.context.request.get(url + "/api/history?code=sz999999").status == 404
    assert page.context.request.get(url + "/api/history?code=sz000001&code=sh600519").status == 400
    assert page.context.request.post(url + "/api/history?code=sz000001").status == 405
    state["injecting"] = True
    pattern = "**/api/history?*"
    for status, message in ((403, "授权"), (503, "暂时不可用")):
        page.route(pattern, lambda route, *, status=status: route.fulfill(status=status, content_type="application/json", body='{"error":"market data is temporarily unavailable"}'))
        page.locator("#chart-stock").select_option("sz000001")
        expect(page.locator("#chart-error")).to_contain_text(message)
        expect(page.get_by_test_id("kline-candle")).to_have_count(0)
        page.unroute(pattern)
        page.locator("#chart-retry").click()
        expect(page.get_by_test_id("kline-candle")).to_have_count(60)
        page.locator("#chart-stock").select_option("sz000002")
    with stalled_endpoint() as stalled_url:
        page.route(pattern, lambda route: route.continue_(url=stalled_url))
        page.locator("#chart-stock").select_option("sz000001")
        expect(page.locator("#chart-loading")).to_be_visible()
        expect(page.locator("#chart-error")).to_contain_text("超时", timeout=15000)
        expect(page.get_by_test_id("kline-candle")).to_have_count(0)
        page.unroute(pattern)
    page.locator("#chart-retry").click()
    expect(page.get_by_test_id("kline-candle")).to_have_count(60)
    # Abort an in-flight selection; a late response cannot repaint a different stock.
    with stalled_endpoint() as stalled_url:
        delayed = "**/api/history?code=sh600519"
        page.route(delayed, lambda route: route.continue_(url=stalled_url))
        page.locator("#chart-stock").select_option("sh600519")
        expect(page.locator("#chart-loading")).to_be_visible()
        page.locator("#chart-stock").select_option("sz000001")
        expect(page.locator("#chart-detail")).to_contain_text("10.25")
        page.unroute(delayed)
    raw_pattern = "**/api/history?code=sz000001&adjust=none"
    for status, payload, message in ((404, {"error": "history not found"}, "暂无通过校验"), (200, history, "日线数据不完整")):
        page.route(raw_pattern, lambda route, *, status=status, payload=payload: route.fulfill(status=status, content_type="application/json", body=json.dumps(payload)))
        page.locator("#chart-adjust").select_option("none")
        expect(page.locator("#chart-error")).to_contain_text(message)
        expect(page.get_by_test_id("kline-candle")).to_have_count(0)
        page.unroute(raw_pattern)
        page.locator("#chart-adjust").select_option("qfq")
        expect(page.locator("#chart-detail")).to_contain_text("10.25")
    expect(page.locator("#chart-title")).to_contain_text("测试银行")
    # Changing price basis cancels an older response for the same stock too.
    with stalled_endpoint() as stalled_url:
        delayed = "**/api/history?code=sz000001&adjust=none"
        page.route(delayed, lambda route: route.continue_(url=stalled_url))
        page.locator("#chart-adjust").select_option("none")
        expect(page.locator("#chart-loading")).to_be_visible()
        page.locator("#chart-adjust").select_option("qfq")
        expect(page.locator("#chart-detail")).to_contain_text("10.25")
        page.unroute(delayed)
    page.route(pattern, lambda route: route.abort())
    page.locator("#chart-stock").select_option("sh600519")
    expect(page.locator("#chart-error")).to_be_visible()
    page.unroute(pattern)
    page.locator("#chart-stock").select_option("sz000001")
    expect(page.locator("#chart-detail")).to_contain_text("10.25")
    page.wait_for_load_state("networkidle")
    state["injecting"] = False


def error_checks(page, url, state):
    page.goto(url + "/rankings", wait_until="networkidle")
    pattern = "**/api/dashboard"
    fresh = page.context.request.get(url + "/api/dashboard").json()
    fresh["as_of"] = "2026-10-14"
    fresh["report"]["as_of"] = "2026-10-14"
    fresh["report"]["target_trading_date"] = "2026-10-15"
    fresh["dates"].insert(0, "2026-10-14")
    page.route(pattern, lambda route: route.fulfill(status=200, content_type="application/json", body=json.dumps(fresh)))
    page.get_by_test_id("refresh-button").click()
    expect(page.get_by_test_id("report-date-select")).to_have_value("2026-10-14")
    page.get_by_test_id("report-date-select").select_option(PREVIOUS)
    expect(page.get_by_test_id("ranking-row")).to_have_count(1)
    page.get_by_test_id("refresh-button").click()
    expect(page.get_by_test_id("report-date-select")).to_have_value(PREVIOUS)
    expect(page.get_by_test_id("ranking-row")).to_have_count(1)
    page.get_by_test_id("report-date-select").select_option("2026-10-14")
    page.unroute(pattern)
    page.get_by_test_id("refresh-button").click()
    expect(page.get_by_test_id("report-date-select")).to_have_value(LATEST)
    expect(page.get_by_test_id("ranking-row")).to_have_count(2)

    page.goto(url + "/stocks", wait_until="networkidle")
    state["injecting"] = True
    for status in (403, 503):
        # 403 models a gateway denying access; the app has no login or roles.
        page.route(pattern, lambda route: route.fulfill(status=status, content_type="application/json", body='{"error":"test_unavailable"}'))
        page.get_by_test_id("refresh-button").click()
        expect(page.get_by_test_id("error-state")).to_be_visible(timeout=5000)
        if status == 403:
            expect(page.get_by_test_id("error-state")).to_contain_text("授权")
        expect(page.get_by_test_id("stock-row")).to_have_count(5)
        page.unroute(pattern)
        page.get_by_test_id("retry-button").click()
        expect(page.get_by_test_id("error-state")).to_be_hidden()
        expect(page.get_by_test_id("stock-row")).to_have_count(5)

    # A real HTTP connection stalls until the browser's own timeout fires.
    with stalled_endpoint() as stalled_url:
        page.route(pattern, lambda route: route.continue_(url=stalled_url))
        page.get_by_test_id("refresh-button").click()
        expect(page.get_by_test_id("error-state")).to_be_visible(timeout=15000)
        expect(page.get_by_test_id("error-state")).to_contain_text("超时")
        expect(page.get_by_test_id("stock-row")).to_have_count(5)
        page.unroute(pattern)
    page.get_by_test_id("retry-button").click()
    expect(page.get_by_test_id("error-state")).to_be_hidden()

    # The overview and chart pages keep their last successful content on refresh errors.
    page.goto(url, wait_until="networkidle")
    page.route(pattern, lambda route: route.fulfill(status=503, content_type="application/json", body='{"error":"test_unavailable"}'))
    page.get_by_test_id("refresh-button").click()
    expect(page.get_by_test_id("error-state")).to_be_visible()
    expect(page.get_by_test_id("snapshot-summary")).to_contain_text("3")
    page.unroute(pattern)
    page.get_by_test_id("retry-button").click()
    expect(page.get_by_test_id("error-state")).to_be_hidden()

    page.goto(url + "/chart?code=sz000001", wait_until="networkidle")
    page.route(pattern, lambda route: route.fulfill(status=503, content_type="application/json", body='{"error":"test_unavailable"}'))
    page.get_by_test_id("refresh-button").click()
    expect(page.get_by_test_id("error-state")).to_be_visible()
    expect(page.get_by_test_id("kline-candle")).to_have_count(60)
    page.unroute(pattern)
    page.get_by_test_id("retry-button").click()
    expect(page.get_by_test_id("error-state")).to_be_hidden()

    page.goto(url + "/rankings", wait_until="networkidle")
    history_pattern = "**/api/reports?*"
    page.route(history_pattern, lambda route: route.fulfill(status=503, content_type="application/json", body='{"error":"test_unavailable"}'))
    page.get_by_test_id("report-date-select").select_option(PREVIOUS)
    expect(page.get_by_test_id("report-error-state")).to_be_visible()
    page.unroute(history_pattern)
    page.get_by_test_id("report-retry-button").click()
    expect(page.get_by_test_id("report-error-state")).to_be_hidden()
    expect(page.get_by_test_id("ranking-row")).to_have_count(1)
    page.goto(url + "/rankings?as_of=not-a-date", wait_until="networkidle")
    expect(page.locator("#report-date-select")).to_have_value(LATEST)
    expect(page).to_have_url(url + "/rankings")
    page.wait_for_load_state("networkidle")
    state["injecting"] = False


def minute_checks(page, url, state, args):
    page.goto(url + "/chart?code=sz000001", wait_until="networkidle")
    # The preceding chart checks hover historical candles. A DOM redraw under
    # that pointer can select an old bar before the latest-bar assertion.
    page.mouse.move(0, 0)
    page.locator("#chart-stock").select_option("sz000001")
    page.locator("#chart-range").select_option("0")
    assert page.locator('#chart-period option[value="1"]').count() == 0
    for period in (5, 15, 30, 60):
        data = page.context.request.get(f"{url}/api/intraday?code=sz000001&period={period}").json()
        assert data["base_period_minutes"] == 5 and data["adjust"] == "none"
        assert data["sync"]["calibrated_date"] == "2026-10-13"
        assert data["bars"][-1]["final"] is False
        with page.expect_response(lambda r: f"/api/intraday?code=sz000001&period={period}" in r.url and r.status == 200):
            page.locator("#chart-period").select_option(str(period))
        expect(page.get_by_test_id("kline-candle")).to_have_count(len(data["bars"]))
        expect(page.get_by_test_id("kline-volume")).to_have_count(len(data["bars"]))
        expect(page.locator("#chart-title")).to_contain_text(f"{period} 分钟 K")
        expect(page.locator("#chart-adjust")).to_be_disabled()
        expect(page.locator("#chart-adjust")).to_have_value("none")
        expect(page.locator("#chart-detail")).to_contain_text("形成中")
        expect(page.locator("#chart-plot .chart-forming")).to_have_count(1)
        expect(page.locator("#chart-sync-note")).to_contain_text("2026-10-13")
        expect(page.locator("#chart-meta")).to_contain_text("不复权")
        for n in (5, 10, 20):
            average = sum(b["close"] for b in data["bars"][-n:]) / n
            shown = float(page.locator(f"#chart-ma{n}").inner_text().split()[1])
            assert abs(shown - average) <= 0.005001, (period, n, shown, average)
    kind = "container" if args.image else "native"
    page.locator("#stock-chart").screenshot(path=str(ROOT / ".scratch/dashboard-verification" / f"{kind}-minutes.png"))
    page.set_viewport_size({"width":390,"height":844})
    assert page.evaluate("document.documentElement.scrollWidth <= window.innerWidth + 1")
    expect(page.locator("#chart-period")).to_be_visible()
    page.set_viewport_size({"width":1440,"height":1000})
    # Minute history is visible even when the stock has no usable daily data.
    page.locator("#chart-stock").select_option("sz000002")
    expect(page.locator("#chart-detail")).to_contain_text("11.50")
    expect(page.locator("#chart-error")).to_be_hidden()
    state["injecting"] = True
    page.locator("#chart-stock").select_option("sh600519")
    expect(page.locator("#chart-error")).to_contain_text("暂无分钟数据")
    expect(page.get_by_test_id("kline-candle")).to_have_count(0)
    pattern="**/api/intraday?*"
    for sync_status, message in (("failed", "同步失败"), ("stale", "延迟"), ("partial", "缺口")):
        payload = {**data, "sync": {**data["sync"], "status": sync_status}}
        page.route(pattern, lambda route, *, payload=payload: route.fulfill(status=200,content_type="application/json",body=json.dumps(payload)))
        page.locator("#chart-stock").select_option("sz000001")
        expect(page.locator("#chart-sync-note")).to_contain_text(message)
        expect(page.get_by_test_id("kline-candle")).to_have_count(len(data["bars"]))
        page.unroute(pattern)
    for payload, message in (({**data,"bars":[]},"暂无该周期"),({**data,"period_minutes":1},"分钟数据不完整")):
        page.route(pattern, lambda route, *, payload=payload: route.fulfill(status=200,content_type="application/json",body=json.dumps(payload)))
        page.locator("#chart-stock").select_option("sz000001")
        expect(page.locator("#chart-error")).to_contain_text(message)
        expect(page.get_by_test_id("kline-candle")).to_have_count(0)
        page.unroute(pattern)
    for status, message in ((403,"授权"),(503,"暂时不可用")):
        page.route(pattern,lambda route,*,status=status:route.fulfill(status=status,content_type="application/json",body='{"error":"market data is temporarily unavailable"}'))
        page.locator("#chart-stock").select_option("sz000001")
        expect(page.locator("#chart-error")).to_contain_text(message)
        expect(page.get_by_test_id("kline-candle")).to_have_count(0)
        page.unroute(pattern)
        page.locator("#chart-retry").click()
        expect(page.locator("#chart-detail")).to_contain_text("11.50")
    with stalled_endpoint() as stalled_url:
        page.route(pattern,lambda route:route.continue_(url=stalled_url))
        page.locator("#chart-period").select_option("5")
        expect(page.locator("#chart-error")).to_contain_text("超时",timeout=15000)
        expect(page.get_by_test_id("kline-candle")).to_have_count(0)
        page.unroute(pattern)
    page.locator("#chart-retry").click()
    expect(page.locator("#chart-detail")).to_contain_text("11.50")
    with stalled_endpoint() as stalled_url:
        page.route("**/api/intraday?*period=15",lambda route:route.continue_(url=stalled_url))
        page.locator("#chart-period").select_option("15")
        expect(page.locator("#chart-loading")).to_be_visible()
        page.locator("#chart-period").select_option("day")
        expect(page.locator("#chart-detail")).to_contain_text("10.25")
        page.unroute("**/api/intraday?*period=15")
    expect(page.locator("#chart-adjust")).to_be_enabled()
    expect(page.locator("#chart-adjust")).to_have_value("qfq")
    for query, status in (("code=sz000001&period=1",400),("code=sz000001&period=05",400),("code=sz000001&period=5&adjust=qfq",400),("code=sh600000&period=5",404)):
        assert page.context.request.get(url+"/api/intraday?"+query).status==status
    assert page.context.request.post(url+"/api/intraday?code=sz000001&period=5").status==405
    state["injecting"] = False


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("binary", nargs="?", default=str(ROOT / "bin" / "stock-watcher"))
    parser.add_argument("--image", help="test a built runtime image instead of the native binary")
    parser.add_argument("--browser", default=os.environ.get("PLAYWRIGHT_CHROMIUM_EXECUTABLE"))
    args = parser.parse_args()
    args.binary = str(Path(args.binary).resolve())
    browser_path = args.browser
    if not browser_path:
        candidates = sorted(glob.glob(str(Path.home() / ".cache/ms-playwright/chromium-*/chrome-linux64/chrome")))
        browser_path = candidates[-1] if candidates else None
    problems = []
    state = {"injecting": False}
    with sync_playwright() as playwright:
        browser = playwright.chromium.launch(headless=True, executable_path=browser_path, args=["--no-sandbox"])
        try:
            context = browser.new_context(viewport={"width": 1440, "height": 1000})
            context.set_default_timeout(6000)
            page = context.new_page()
            page.on("pageerror", lambda error: problems.append(f"pageerror: {error}"))
            page.on("console", lambda message: problems.append(f"console: {message.text}") if message.type == "error" and not state["injecting"] else None)
            # Switching stock/report intentionally cancels the preceding fetch.
            # DOM assertions below verify the selected result wins the race.
            def network_failure(request):
                canceled_selection = request.failure == "net::ERR_ABORTED" and urlparse(request.url).path in ("/api/status", "/api/dashboard", "/api/history", "/api/reports", "/api/experiments", "/api/experiment-history", "/api/intraday", "/api/news/status", "/api/news/sectors", "/api/news/board", "/api/news/stock")
                # Context teardown (reduced-motion/mobile/WebGL-fallback probes)
                # aborts in-flight static assets; those never reach the user.
                canceled_asset = request.failure == "net::ERR_ABORTED" and request.resource_type in ("script", "stylesheet", "font", "image")
                if not state["injecting"] and not canceled_selection and not canceled_asset:
                    problems.append(f"network: {request.url} {request.failure}")
            page.on("requestfailed", network_failure)
            with service(args) as (url, directory, env):
                populated_checks(context, page, url, args, directory, env)
                ambient_checks(browser, context, page, url)
                dayrange_checks(page, url, state, args)
                four_light_checks(page, url, state, args)
                news_checks(context, page, url, state)
                chart_checks(page, url, state, args)
                minute_checks(page, url, state, args)
                experiment_checks(context, page, url, ROOT, args, state, stalled_endpoint)
                calculator_checks(context, page, url, ROOT, args, state, stalled_endpoint)
                error_checks(page, url, state)
                page.goto("about:blank")
            with service(args, gates=True) as (url, _, _):
                payload = wait_ready(context, url)
                saved = context.request.get(url + "/api/reports?as_of=" + LATEST).json()
                diagnosis = saved["diagnostics"]
                assert diagnosis == payload["report"]["diagnostics"]
                assert diagnosis["schema_version"] == 1
                assert diagnosis["validation"]["status"] == "no_recommendations"
                assert not saved["selected"] and not any(row["recommended"] for row in saved["ranking"])
                page.goto(url, wait_until="networkidle")
                assert page.url.rstrip("/") == url and "股池观察" in page.title()
                page.goto(url + "/rankings", wait_until="networkidle")
                panel = page.locator("#report-diagnostics")
                expect(panel).to_contain_text("无合格推荐样本")
                expect(panel).to_contain_text("入场样本 0 / 要求 ≥30")
                expect(panel).to_contain_text("不同信号日 0 / 要求 ≥30")
                expect(panel).not_to_contain_text("达标率0.00%")
                failed = page.get_by_test_id("ranking-row").filter(has_text="测试银行")
                expect(failed).to_contain_text("历史单笔净亏损超限")
                failed.locator("summary").click()
                expect(failed.locator("details[open]")).to_contain_text("209笔")
                expect(failed.locator("details[open]")).to_contain_text("-15.38%")
                expect(failed.locator("details[open]")).to_contain_text("要求每笔净收益严格高于 -3.00%")
                expect(page.get_by_test_id("ranking-row").filter(has_text="测试消费")).to_contain_text("未触发买入规则")
                expect(page.locator("#ranking-body")).not_to_contain_text("historical_net_loss_limit_breached")
                expect(page.locator("#ranking-body")).not_to_contain_text("历史证据不足")
                kind = "container" if args.image else "native"
                panel.screenshot(path=str(ROOT / ".scratch/dashboard-verification" / f"{kind}-gate-diagnostics.png"))
                page.set_viewport_size({"width": 390, "height": 844})
                expect(panel).to_be_visible()
                assert page.evaluate("document.documentElement.scrollWidth <= innerWidth"), "diagnostics overflow mobile viewport"
                page.locator("#report-date-select").select_option(PREVIOUS)
                expect(panel).to_be_hidden()
                page.locator("#report-date-select").select_option(LATEST)
                expect(panel).to_contain_text("无合格推荐样本")
                page.set_viewport_size({"width": 1440, "height": 1000})
                page.goto("about:blank")
            with service(args, empty=True) as (url, _, _):
                payload = wait_ready(context, url)
                assert payload["report"] is None and payload["summary"]["available"] == 0
                page.goto(url, wait_until="networkidle")
                expect(page.get_by_test_id("empty-state")).to_be_visible()
                page.goto(url + "/stocks", wait_until="networkidle")
                expect(page.get_by_test_id("stock-row")).to_have_count(5)
                page.goto(url + "/rankings", wait_until="networkidle")
                expect(page.get_by_test_id("ranking-empty-state")).to_be_visible()
                state["injecting"] = True
                page.goto(url + "/news", wait_until="networkidle")
                expect(page.get_by_test_id("news-error")).to_be_visible()
                expect(page.locator("#news-error-message")).to_contain_text("尚未初始化")
                state["injecting"] = False
                page.get_by_role("link", name="策略实验室", exact=True).click()
                expect(page.locator("#lab-empty")).to_be_visible()
                expect(page.locator("#lab-workspace")).to_be_hidden()
                page.get_by_role("link", name="仓位计算", exact=True).click()
                expect(page.get_by_role("button", name="计算仓位", exact=True)).to_be_enabled()
                page.get_by_role("button", name="载入 215 股示例").click()
                page.get_by_role("button", name="计算仓位", exact=True).click()
                expect(page.locator('[data-result="target_price"]')).to_have_text("48.61 元")
                page.goto("about:blank")
            with service(args, partial=True) as (url, _, _):
                payload = wait_ready(context, url)
                assert payload["report"] is None and payload["summary"]["available"] == 3
                assert payload["latest_sync"]["status"] == "failed" and not payload["report_current"]
                page.goto(url, wait_until="networkidle")
                expect(page.locator("#market-notice")).to_contain_text("尚无对应推荐报告")
                expect(page.locator("#eligible-count")).to_have_text("—")
                expect(page.get_by_test_id("empty-state")).to_be_hidden()
                page.goto(url + "/rankings", wait_until="networkidle")
                expect(page.get_by_test_id("ranking-row")).to_have_count(0)
                expect(page.get_by_test_id("ranking-empty-state")).to_be_visible()
                page.goto(url + "/chart?code=sz000001", wait_until="networkidle")
                expect(page.get_by_test_id("kline-candle")).to_have_count(60)
                page.locator("#chart-adjust").select_option("none")
                expect(page.locator("#chart-meta")).to_contain_text("2700 根已保存日线")
                expect(page.locator("#chart-detail")).to_contain_text("20.50")
                page.goto("about:blank")
            assert not problems, "Unexpected browser errors: " + json.dumps(problems, ensure_ascii=False)
            context.close()
        finally:
            browser.close()
    if args.image:
        artifact = run(["docker", "image", "inspect", "--format", "{{.Id}}", args.image], capture_output=True, text=True).stdout.strip()
    else:
        artifact = hashlib.sha256(Path(args.binary).read_bytes()).hexdigest()
    print(json.dumps({"result": "passed", "mode": "container" if args.image else "native", "artifact": artifact,
                      "identity": "anonymous (no application authentication)",
                      "checks": "dayrange/four-light/first/continuing/exit/unknown/history/retry/empty-signal/mobile/coverage/gate/mobile/error-recovery/rule-gate-diagnostics/measured-thresholds/zero-sample-unavailable/legacy-history/mobile/minute-5-15-30-60/forming/calibrated/status/independent-daily/volume-MA/experiments/lineage/comparison/snapshot-evidence/empty/errors/cancel/raw-2700-bars/price-basis-switch/cancel/mismatched-basis/raw-missing/synced-filter/candles/volume/MA/stock-switch/isolation/partial-coverage/snapshot/pool/ranking/history/follow-latest/search/filter/sort/mobile/assets/ambient-scene/reduced-motion/webgl-fallback/asset-budget/contrast/read-only API/gateway-403/503/timeout/recovery/empty/calculator/initial/add/holdings/net-target/validation/offline/no-account-upload/model-load-failure/SIGTERM"}, ensure_ascii=False))


if __name__ == "__main__":
    main()
