"""仅由 deployment.sh 调用，在本次回环演练库中通过正式管理接口写入停用的虚构线路。

只读取本轮生成的动态码种子和临时管理员环境。请求限定在指定的本机端口，禁止使用
系统代理、跟随跳转或打印响应。Cookie 和虚构线路授权只在内存中短暂持有。
"""

import base64
import hmac
import http.client
import json
import os
import secrets
import struct
import sys
import time
from contextlib import closing
from pathlib import Path


def current_code(env_file):
    """与管理端一致，按 30 秒窗口生成本次演练账号的 6 位 TOTP。"""
    lines = Path(env_file).read_text(encoding="utf-8").splitlines()
    seed, = (line.partition("=")[2] for line in lines if line.startswith("ADMIN_TOTP_SECRET="))
    digest = hmac.digest(base64.b32decode(seed), struct.pack(">Q", int(time.time()) // 30), "sha1")
    offset = digest[-1] & 15
    value = int.from_bytes(digest[offset:offset + 4], "big") & 0x7fffffff
    return f"{value % 1_000_000:06d}"


def seed_route(port, env_file):
    """先创建管理员会话，再写入加密线路。关闭线路可确保演练不产生任何上游调用。"""
    headers = {"Content-Type": "application/json", "X-Station": "1"}

    def post(path, **fields):
        """只检查状态和登录 Cookie，错误信息中不带凭据。"""
        with closing(http.client.HTTPConnection("127.0.0.1", port, timeout=10)) as client:
            client.request("POST", path, json.dumps(fields), headers)
            with client.getresponse() as response:
                if response.status != 200:
                    raise SystemExit(f"演练请求 {path} 失败，HTTP {response.status}")
                return response.getheader("Set-Cookie", "").partition(";")[0]

    headers["Cookie"] = post("/api/auth/login", email=os.environ["ADMIN_EMAIL"],
                             password=os.environ["ADMIN_PASSWORD"], code=current_code(env_file))
    if not headers["Cookie"].startswith("station="):
        raise SystemExit("演练管理员未取得会话")
    post("/api/admin/routes", id="recovery-route", provider="station", origin="http://127.0.0.1:1",
         key="fixture-" + secrets.token_hex(20), protocol="responses", priority=10, weight=1,
         active=False, compact=False, revision=0, models=["demo"], model_map={})


if __name__ == "__main__":
    seed_route(int(sys.argv[1]), sys.argv[2])
