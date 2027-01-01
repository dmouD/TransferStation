"""用临时 TLS 证书和真实 Nginx 检查两站点共用监听端口时的请求边界。

运行 python3 -I -B tests/proxy.py。只使用本机回环替身，不读宿主机配置、证书或业务数据。
测试证书仅显式受本客户端信任，SNI、主机名和证书链照常验证。
"""

import socket
import ssl
import subprocess
import tempfile
import threading
import time
from http.client import HTTPSConnection
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
SITE = "api.dcloud9.top"
OTHER = "other.example.test"


class Receiver(BaseHTTPRequestHandler):
    """用事件证明未发完的请求已到后端，只返回固定头是否匹配，不在日志中复述内容。"""

    def log_message(self, *args):
        """关闭临时服务的逐请求日志。"""

    def do_POST(self):
        """上传首字节即可确认，完整收齐后才返回结果。"""
        size = int(self.headers["Content-Length"])
        if self.rfile.read(1):
            self.server.started.set()
        if len(self.rfile.read(size - 1)) == size - 1:
            self.do_GET()

    def do_GET(self):
        """核对合法的会话提示和代理覆盖的来源。"""
        self.send_response(200)
        self.send_header("Cache-Control", "no-store")
        name = self.path.rsplit("/", 1)[-1]
        if self.headers.get(name) == "demo":
            self.send_header("X-Station-Hint", "received")
        self.send_header("X-Station-Peer", self.headers.get("X-Real-IP", ""))
        self.end_headers()


def prepare_config(folder, backend):
    """仅替换临时目录和随机端口，在本站之前声明不接受下划线头的默认站点。"""
    deploy = ROOT / "deploy"
    template = (deploy / "nginx.conf").read_text(encoding="utf-8")
    for name in ("logs", "temp", "assets"):
        (folder / name).mkdir()
    (folder / "index.html").write_bytes(b"demo")
    (folder / "assets" / "app-aBc_xYz2.js").write_bytes(b"demo")
    # 同时保留三个临时端口，避免操作系统连续分配同一端口。
    with socket.socket() as http, socket.socket() as https, socket.socket() as router:
        for sock in (http, https, router):
            sock.bind(("127.0.0.1", 0))
        port = https.getsockname()[1]
        template = (template.replace("listen 80;", f"listen 127.0.0.1:{http.getsockname()[1]};")
                    .replace("listen 443 ssl;", f"listen 127.0.0.1:{port} ssl;")
                    .replace("/etc/letsencrypt/live/" + SITE + "/", "")
                    .replace("/srv/transferstation/current", ".")
                    .replace("127.0.0.1:8210", f"127.0.0.1:{backend}"))
        config = f"""
daemon off;
master_process off;
error_log stderr crit;
pid nginx.pid;
events {{}}
http {{
    access_log off;
    client_body_temp_path temp/body;
    proxy_temp_path temp/proxy;
    fastcgi_temp_path temp/fastcgi;
    uwsgi_temp_path temp/uwsgi;
    scgi_temp_path temp/scgi;
    server {{
        listen 127.0.0.1:{port} ssl default_server;
        server_name {OTHER};
        ssl_certificate fullchain.pem;
        ssl_certificate_key privkey.pem;
        add_header X-Other-Hint $http_session_id always;
        return 204;
    }}
    {template}
    server {{
        listen 127.0.0.1:{router.getsockname()[1]};
        {(deploy / 'router-access.conf').read_text(encoding='utf-8')}
    }}
}}
"""
        (folder / "nginx.conf").write_text(config, encoding="utf-8")
    return port


def check_server(port, ca, started):
    """直接连接回环地址并使用目标域名的 SNI，避免外部 DNS、代理和真实客户请求。"""
    context = ssl.create_default_context(cafile=str(ca))

    def request(path, status, host=SITE, hint=None, size=0):
        """超限时只声明长度，入口应在读取完整请求体前返回 413。"""
        conn = HTTPSConnection(host, port, timeout=5, context=context)
        try:
            conn.sock = context.wrap_socket(socket.create_connection(("127.0.0.1", port), 5), server_hostname=host)
            conn.putrequest("POST" if size else "GET", path)
            if hint:
                conn.putheader(hint, "demo")
            conn.putheader("X-Real-IP", "203.0.113.1")
            if size:
                conn.putheader("Content-Length", str(size))
            conn.endheaders()
            if size and status == 200:
                started.clear()
                conn.send(b"x" * 16384)
                assert started.wait(3), f"{path} 等待整个请求才交给后端"
                conn.send(b"x" * (size - 16384))
            resp = conn.getresponse()
            resp.read()
            assert resp.status == status, (path, resp.status, status)
            if host == SITE:
                assert "form-action 'self'" in resp.getheader("Content-Security-Policy", ""), path
                assert "max-age=" in resp.getheader("Strict-Transport-Security", ""), path
            return resp.headers
        finally:
            conn.close()

    # 对照默认站点仍忽略下划线，本站同时支持两种提示写法，代理覆盖客户自传的来源。
    assert not request("/", 204, OTHER, hint="session_id").get("X-Other-Hint")
    for hint in ("session_id", "thread_id", "Session-Id", "Thread-Id"):
        headers = request("/v1/" + hint, 200, hint=hint)
        assert headers.get("X-Station-Hint") == "received", hint
        assert headers.get("X-Station-Peer") == "127.0.0.1"
        assert headers.get_all("Cache-Control") == ["no-store"]
    for api in ("/api/auth/login", "/api/account/password", "/api/admin/issue", "/api/admin/routes"):
        request(api, 413, size=(1 << 20) + 1)
        request(api, 200, size=1 << 20)
    request("/v1/responses", 200, size=(1 << 20) + 1)
    request("/v1/responses", 413, size=(16 << 20) + 1)
    assert request("/", 200).get("Cache-Control") == "no-cache"
    assert "immutable" in request("/assets/app-aBc_xYz2.js", 200).get("Cache-Control", "")
    assert "immutable" not in request("/assets/app-missing0.js", 404).get("Cache-Control", "")
    request("/assets/", 404)


def run():
    """只停止本次启动的前台实例，超时或断言失败时同样回收测试目录与线程。"""
    with tempfile.TemporaryDirectory(prefix="ts-proxy-") as root, ThreadingHTTPServer(("127.0.0.1", 0), Receiver) as backend:
        folder = Path(root).resolve()
        port = prepare_config(folder, backend.server_port)
        subprocess.run(["openssl", "req", "-x509", "-newkey", "rsa:2048", "-nodes", "-days", "1",
                        "-subj", "/CN=" + SITE, "-addext", f"subjectAltName=DNS:{SITE},DNS:{OTHER}",
                        "-keyout", "privkey.pem", "-out", "fullchain.pem"],
                       check=True, cwd=folder, stderr=subprocess.DEVNULL)
        cmd = ["nginx", "-p", folder.as_posix() + "/", "-e", "stderr", "-c", "nginx.conf"]
        subprocess.run(cmd + ["-t"], check=True, cwd=folder)
        backend.started = threading.Event()
        thread = threading.Thread(target=backend.serve_forever, daemon=True)
        thread.start()
        try:
            with subprocess.Popen(cmd, cwd=folder) as proxy:
                try:
                    for _ in range(100):
                        if proxy.poll() is not None:
                            raise RuntimeError("本轮 Nginx 启动失败")
                        try:
                            with socket.create_connection(("127.0.0.1", port), timeout=0.2):
                                break
                        except OSError:
                            time.sleep(0.05)
                    else:
                        raise TimeoutError("Nginx 未在 5 秒内就绪")
                    check_server(port, folder / "fullchain.pem", backend.started)
                finally:
                    proxy.terminate()
                    proxy.wait(5)
        finally:
            backend.shutdown()
            thread.join(2)
    print("双站点 TLS、会话头、控制台与推理体积限制、无缓冲上传和静态缓存检查通过")


if __name__ == "__main__":
    if not __debug__:
        raise SystemExit("请勿关闭 Python 断言")
    run()
