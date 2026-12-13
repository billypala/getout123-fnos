#!/usr/bin/env python3
"""123 网盘 mock 服务 —— 供端到端验收脚本使用。

只依赖标准库。行为可以通过 POST /_control 切换，让验收脚本能构造各种场景：

    GET  /_control            查看当前状态（请求日志、收到的 Range 等）
    POST /_control            {"mode":"expire"} 让所有数据接口返回 20101（模拟登录态失效）

模拟的接口：
    GET  /api/user/qr-code/generate      生成 uniID
    GET  /api/user/qr-code/result        扫码结果（直接返回已登录）
    GET  /b/api/user/info                 账号信息（token 不对就返回 20101 未登录）
    GET  /b/api/file/list/new            文件列表
    POST /b/api/file/download_info       取下载地址（params 里放 base64 的真实地址）
    GET  /dl                              302 跳到 CDN
    GET  /cdn/file.bin                    支持 Range 的文件下载

用法：python3 mock_123pan.py --port 12478
"""

import argparse
import base64
import json
import re
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

STATE = {
    "mode": "ok",            # ok | expire
    "token": "good-token",
    "nickname": "mock账号",
    "used": 1024,
    "total": 2048,
    "uniID": "mock-uni-0001",
    "files": [               # 根目录下的条目
        {"FileId": 111, "FileName": "固件.bin", "Size": 2048, "Type": 0,
         "Etag": "0123456789abcdef0123456789abcdef", "S3KeyFlag": "231-0"},
        {"FileId": 222, "FileName": "子目录", "Size": 0, "Type": 1,
         "Etag": "", "S3KeyFlag": "231-0"},
    ],
    "children": {            # parentId -> 条目
        "222": [
            {"FileId": 333, "FileName": "说明书.pdf", "Size": 512, "Type": 0,
             "Etag": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "S3KeyFlag": "231-0"},
        ]
    },
    "content": "0123456789abcdef" * 128,   # 2048 字节
    "last_range": "",
    "requests": [],
    "delay_ms": 0,        # 让列表接口变慢，用来制造"扫描进行中"的窗口
}

LOCK = threading.Lock()
BASE = ""


def record(name):
    with LOCK:
        STATE["requests"].append(name)


def send_json(handler, obj, status=200):
    body = json.dumps(obj, ensure_ascii=False).encode("utf-8")
    handler.send_response(status)
    handler.send_header("Content-Type", "application/json; charset=utf-8")
    handler.send_header("Content-Length", str(len(body)))
    handler.end_headers()
    handler.wfile.write(body)


def bearer(handler):
    auth = handler.headers.get("Authorization", "")
    return auth[len("Bearer "):] if auth.startswith("Bearer ") else ""


class Handler(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def log_message(self, fmt, *args):
        pass  # 安静点，脚本的输出要干净

    # ---------- 控制面 ----------
    def do_GET(self):
        path = self.path.split("?")[0]
        if path == "/_control":
            with LOCK:
                send_json(self, {k: v for k, v in STATE.items() if k != "children"})
            return
        if path == "/api/user/qr-code/generate":
            record("qr/generate")
            with LOCK:
                uni = STATE["uniID"]
            send_json(self, {"code": 0, "message": "ok", "data": {"uniID": uni}})
            return
        if path == "/api/user/qr-code/result":
            record("qr/result")
            with LOCK:
                tok = STATE["token"]
            send_json(self, {"code": 0, "message": "ok",
                             "data": {"status": 3, "loginStatus": 3, "token": tok}})
            return
        if path == "/b/api/user/info":
            record("user/info")
            if self.expired():
                send_json(self, {"code": 20101, "message": "未登录"})
                return
            if bearer(self) != STATE["token"]:
                send_json(self, {"code": 20101, "message": "未登录"})
                return
            with LOCK:
                d = {"nickname": STATE["nickname"], "used": STATE["used"], "total": STATE["total"]}
            send_json(self, {"code": 0, "message": "ok", "data": d})
            return
        if path == "/b/api/file/list/new":
            record("file/list")
            with LOCK:
                delay_ms = STATE.get("delay_ms", 0)
            if delay_ms:
                time.sleep(delay_ms / 1000.0)
            if self.expired():
                send_json(self, {"code": 20101, "message": "未登录"})
                return
            if bearer(self) != STATE["token"]:
                send_json(self, {"code": 20101, "message": "未登录"})
                return
            parent = "0"
            m = re.search(r"parentFileId=(\d+)", self.path)
            if m:
                parent = m.group(1)
            with LOCK:
                items = STATE["files"] if parent == "0" else STATE["children"].get(parent, [])
                items = [dict(i) for i in items]
            send_json(self, {"code": 0, "message": "ok",
                             "data": {"InfoList": items, "Next": "-1", "Total": len(items)}})
            return
        if path == "/dl":
            record("dl")
            inner = BASE + "/cdn/file.bin"
            enc = base64.b64encode(inner.encode()).decode()
            self.send_response(302)
            self.send_header("Location", BASE + "/dl?params=" + enc)
            self.send_header("Content-Length", "0")
            self.end_headers()
            return
        if path == "/cdn/file.bin":
            record("cdn")
            content = STATE["content"].encode()
            rng = self.headers.get("Range", "")
            with LOCK:
                STATE["last_range"] = rng
            if rng:
                m = re.match(r"bytes=(\d+)-", rng)
                if m:
                    start = int(m.group(1))
                    if start >= len(content):
                        self.send_response(416)
                        self.send_header("Content-Length", "0")
                        self.end_headers()
                        return
                    body = content[start:]
                    self.send_response(206)
                    self.send_header("Content-Range",
                                     "bytes %d-%d/%d" % (start, len(content) - 1, len(content)))
                    self.send_header("Content-Length", str(len(body)))
                    self.end_headers()
                    self.wfile.write(body)
                    return
            self.send_response(200)
            self.send_header("Content-Length", str(len(content)))
            self.end_headers()
            self.wfile.write(content)
            return
        send_json(self, {"code": 404, "message": "mock 里没有这个路径"}, 404)

    def do_POST(self):
        length = int(self.headers.get("Content-Length", "0"))
        raw = self.rfile.read(length) if length else b"{}"
        path = self.path.split("?")[0]
        if path == "/_control":
            try:
                payload = json.loads(raw.decode("utf-8") or "{}")
            except Exception:
                payload = {}
            with LOCK:
                for k in ("mode", "token", "nickname", "uniID", "delay_ms"):
                    if k in payload:
                        STATE[k] = payload[k]
                if "files" in payload:
                    STATE["files"] = payload["files"]
                if "children" in payload:
                    STATE["children"] = payload["children"]
                if "content" in payload:
                    STATE["content"] = payload["content"]
            send_json(self, {"ok": True})
            return
        if path == "/b/api/file/download/traffic/check":
            record("traffic/check")
            if self.expired() or bearer(self) != STATE["token"]:
                send_json(self, {"code": 20101, "message": "未登录"})
                return
            try:
                body = json.loads(raw.decode("utf-8") or "{}")
            except Exception:
                body = {}
            fids = body.get("fids") or [0]
            fid = fids[0] if fids else 0
            if fid == 0:
                # 干净的余额探针
                data = {"isBlocked": False, "isTrafficExceeded": False,
                        "clientFileSize": 0, "needPay": 0,
                        "balance": 777, "isIdleFreeTime": False,
                        "totalFileSize": 0}
            else:
                data = {"isBlocked": True, "isTrafficExceeded": True,
                        "clientFileSize": 131977292, "originalFileSize": 131977292,
                        "originalRemainTraffic": 0, "needPay": 131977292,
                        "balance": 777, "isIdleFreeTime": False,
                        "allowPayCombination": True, "totalFileSize": 0}
            send_json(self, {"code": 0, "message": "ok", "data": data})
            return
        if path == "/b/api/file/download_info":
            record("download_info")
            if self.expired():
                send_json(self, {"code": 20101, "message": "未登录"})
                return
            inner = BASE + "/cdn/file.bin"
            enc = base64.b64encode(inner.encode()).decode()
            send_json(self, {"code": 0, "message": "ok",
                             "data": {"DownloadUrl": BASE + "/dl?params=" + enc}})
            return
        send_json(self, {"code": 404, "message": "mock 里没有这个路径"}, 404)

    def expired(self):
        with LOCK:
            return STATE["mode"] == "expire"


def main():
    global BASE
    ap = argparse.ArgumentParser()
    ap.add_argument("--port", type=int, default=12478)
    args = ap.parse_args()
    BASE = "http://127.0.0.1:%d" % args.port
    srv = ThreadingHTTPServer(("127.0.0.1", args.port), Handler)
    print("mock 123 listening on %s" % BASE, flush=True)
    srv.serve_forever()


if __name__ == "__main__":
    main()
