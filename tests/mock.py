"""仅监听回环地址的 Responses 替身。按固定用量报价，便于核对缓存扣减和多并发流水。"""
import json
import time
import os
import uuid
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer


class MockRouter(BaseHTTPRequestHandler):
    """只提供测试所需的目录、响应与压缩入口，不保存提示词或请求头。"""

    def log_message(self, *args):
        pass

    def do_GET(self):
        # 主线目录返回临时故障。网关只能在发起推理前选择同一商家的备线。
        if self.headers.get("Authorization") == "Bearer fixture-north-primary":
            self.send_error(503)
            return
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.end_headers()
        self.wfile.write(b'{"data":[{"id":"ts-demo"},{"id":"internal/demo"}]}')

    def do_POST(self):
        body = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        auth = self.headers.get("Authorization")
        if auth == "Bearer fixture-north-primary" or (
                auth == "Bearer fixture-north-backup" and body.get("model") != "internal/demo"):
            self.send_error(400)
            return
        result = dict(id="resp_" + uuid.uuid4().hex, status="completed", model=body.get("model"),
                      output=[], usage=dict(input_tokens=100, output_tokens=10,
                                            input_tokens_details=dict(cached_tokens=80)))
        self.send_response(200)
        self.send_header("x-routerapi-request-id", uuid.uuid4().hex)
        self.send_header("x-request-id", uuid.uuid4().hex)
        if body.get("stream"):
            self.send_header("Content-Type", "text/event-stream")
            self.end_headers()
            self.wfile.write(b'data: {"type":"response.output_text.delta","delta":"test"}\n\n')
            self.wfile.flush()
            time.sleep(1)
            event = json.dumps(dict(type="response.completed", response=result))
            self.wfile.write(f"event: response.completed\ndata: {event}\n\n".encode())
        else:
            self.send_header("Content-Type", "application/json")
            self.end_headers()
            self.wfile.write(json.dumps(result).encode())


if __name__ == "__main__":
    ThreadingHTTPServer(("127.0.0.1", int(os.getenv('TS_MOCK_PORT', '8324'))), MockRouter).serve_forever()
