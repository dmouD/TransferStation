"""仅用于回环开发的三协议替身，不请求外部服务，不保存请求正文或授权。

TS_MOCK_PORT 指定监听端口，默认 8324。只有显式设置 TS_MOCK_EXTRA_MODELS=1
才增加演示型号，真实商业目录、模型价格和数据库始终由网关独立管理。
"""

import json
import os
import time
import uuid
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

# 默认目录还包含原主备线路测试使用的内部型号，不应在客户目录中直接售卖。
DEFAULT_MODELS = ("ts-demo", "internal/demo")
EXTRA_MODELS = ("ts-code-mini", "ts-reasoner", "lab/atlas-2.3", "claude-demo", "orchid-2")
CHAT = "/v1/chat/completions"
MESSAGES = "/v1/messages"
RESPONSES = "/v1/responses"
COMPACT = "/v1/responses/compact"

# 三种上游都按相同的虚构用量回报。输入总数包含缓存，Messages 则分别报告两者。
INPUT, CACHED, OUTPUT = 100, 80, 10
TEXT = "test"


class MockRouter(BaseHTTPRequestHandler):
    """模拟模型目录、普通调用和 SSE，不回显提示词或请求头。"""

    def log_message(self, *args):
        """禁止默认访问日志输出带查询参数的请求行和诊断信息。"""

    def _models(self):
        """额外型号只在演示进程显式开启后提供，不改变原有浏览器测试目录。"""
        return DEFAULT_MODELS + (EXTRA_MODELS if os.getenv("TS_MOCK_EXTRA_MODELS") == "1" else ())

    def _credential(self, messages):
        """对每个入口核对唯一的非空身份，避免模拟上游掩盖网关遗漏或混合认证头的问题。"""
        auth = self.headers.get_all("Authorization", [])
        key = self.headers.get_all("X-Api-Key", [])
        version = self.headers.get_all("Anthropic-Version", [])
        if messages:
            if auth or len(key) != 1 or version != ["2023-06-01"]:
                return None
            value = key[0]
        elif key or version or len(auth) != 1 or not auth[0].startswith("Bearer "):
            return None
        else:
            value = auth[0][len("Bearer "):]
        return value if value and not any(c.isspace() for c in value) else None

    def do_GET(self):
        """主线目录模拟临时故障。网关只能在发起付费推理之前切换备线。"""
        if self.path.partition("?")[0] != "/v1/models":
            self.send_error(404)
            return
        messages = "X-Api-Key" in self.headers or "Anthropic-Version" in self.headers
        key = self._credential(messages)
        if key is None:
            self.send_error(401)
            return
        if key == "fixture-north-primary":
            self.send_error(503)
            return
        models = self._models()
        if messages:
            data = [dict(id=m, type="model", display_name=m, created_at="2025-01-01T00:00:00Z")
                    for m in models]
            catalog = dict(data=data, first_id=models[0], last_id=models[-1], has_more=False)
        else:
            catalog = dict(data=[dict(id=m) for m in models])
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.end_headers()
        self.wfile.write(json.dumps(catalog, separators=(",", ":")).encode())

    def do_POST(self):
        """只接受四个固定推理路径。异常请求返回固定 HTTP 错误，不输出解析异常或请求正文。"""
        path = self.path.partition("?")[0]
        if path not in (RESPONSES, COMPACT, CHAT, MESSAGES):
            self.send_error(404)
            return
        key = self._credential(path == MESSAGES)
        if key is None:
            self.send_error(401)
            return
        try:
            size = int(self.headers.get("Content-Length", "0"))
            if not 0 < size <= 16 << 20:
                self.send_error(413 if size > 16 << 20 else 400)
                return
            body = json.loads(self.rfile.read(size))
        except ConnectionError:
            return
        except (ValueError, RecursionError):
            self.send_error(400)
            return
        if not isinstance(body, dict) or not isinstance(body.get("model"), str):
            self.send_error(400)
            return
        model = body["model"]
        if key == "fixture-north-primary" or (
                key == "fixture-north-backup" and model != "internal/demo"):
            self.send_error(400)
            return
        stream = body.get("stream", False)
        options = body.get("stream_options", {})
        if not isinstance(stream, bool) or not isinstance(options, dict):
            self.send_error(400)
            return

        # 仅保留生成固定响应所需的字段。两个诊断头各自独立，均不使用客户内容或密钥。
        include_usage = options.get("include_usage") is True
        del body
        try:
            self.send_response(200)
            self.send_header("x-routerapi-request-id", uuid.uuid4().hex)
            self.send_header("x-request-id", uuid.uuid4().hex)
            self.send_header("Content-Type", "text/event-stream" if stream else "application/json")
            self.end_headers()
            if path == MESSAGES:
                self._messages(model, stream)
            elif path == CHAT:
                self._chat(model, stream, include_usage)
            else:
                self._responses(model, stream, path == COMPACT)
        except ConnectionError:
            # 网关取消上游时停止写入，不能补发终态或把客户断开当成另一次推理。
            return

    def _event(self, payload, name=""):
        """一次写入一个完整 SSE 帧并立即刷新，Chat 的 [DONE] 是非 JSON 哨兵。"""
        if name:
            self.wfile.write(f"event: {name}\n".encode())
        data = payload if isinstance(payload, str) else json.dumps(payload, separators=(",", ":"))
        self.wfile.write(f"data: {data}\n\n".encode())
        self.wfile.flush()

    def _after_text(self):
        """保留原来一秒的首字与终态间隔，以便本地试调分辨缓冲、断流和真正的完成。"""
        time.sleep(1)

    def _responses(self, model, stream, compact):
        """保留旧版增量与计数，最终快照正文和已交付增量必须相同。Compact 无普通文本。"""
        text = dict(type="output_text", text=TEXT, annotations=[])
        message = dict(id="msg_" + uuid.uuid4().hex, type="message", role="assistant",
                       status="completed", content=[text])
        result = dict(id="resp_" + uuid.uuid4().hex, object="response", created_at=int(time.time()),
                      status="completed", model=model,
                      output=[] if compact else [message],
                      usage=dict(input_tokens=INPUT, output_tokens=OUTPUT, total_tokens=INPUT + OUTPUT,
                                 input_tokens_details=dict(cached_tokens=CACHED)))
        if not stream:
            self.wfile.write(json.dumps(result).encode())
            return
        # Codex 依靠条目事件关联增量并提交消息，只有文本和完成帧会漏掉实际显示的消息。
        def event(index, kind, **fields):
            name = "response." + kind
            self._event(dict(type=name, sequence_number=index, **fields), name)
        part = dict(item_id=message["id"], output_index=0, content_index=0)
        event(0, "created", response=dict(result, status="in_progress", output=[], usage=None))
        event(1, "output_item.added", output_index=0, item=dict(message, status="in_progress", content=[]))
        event(2, "content_part.added", part=dict(text, text=""), **part)
        event(3, "output_text.delta", delta=TEXT, **part)
        self._after_text()
        event(4, "output_text.done", text=TEXT, **part)
        event(5, "content_part.done", part=text, **part)
        event(6, "output_item.done", output_index=0, item=message)
        event(7, "completed", response=result)

    def _chat(self, model, stream, include_usage):
        """Chat 先结束单候选，再按 include_usage 发送独立计量尾帧，最后才发送 [DONE]。"""
        base = dict(id="chatcmpl-" + uuid.uuid4().hex, model=model, created=int(time.time()),
                    object="chat.completion.chunk" if stream else "chat.completion")
        usage = dict(prompt_tokens=INPUT, completion_tokens=OUTPUT, total_tokens=INPUT + OUTPUT,
                     prompt_tokens_details=dict(cached_tokens=CACHED))
        if not stream:
            choice = dict(index=0, message=dict(role="assistant", content=TEXT), finish_reason="stop")
            self.wfile.write(json.dumps(dict(base, choices=[choice], usage=usage)).encode())
            return
        if include_usage:
            base["usage"] = None
        self._event(dict(base, choices=[dict(index=0, delta=dict(role="assistant", content=""),
                                            finish_reason=None)]))
        self._event(dict(base, choices=[dict(index=0, delta=dict(content=TEXT), finish_reason=None)]))
        self._after_text()
        self._event(dict(base, choices=[dict(index=0, delta={}, finish_reason="stop")]))
        if include_usage:
            self._event(dict(base, choices=[], usage=usage))
        self._event("[DONE]")

    def _messages(self, model, stream):
        """Messages 输入不含缓存命中数。流的首帧只报告输入，末尾增量报告累计输出。"""
        usage = dict(input_tokens=INPUT - CACHED, cache_read_input_tokens=CACHED,
                     cache_creation_input_tokens=0, output_tokens=0 if stream else OUTPUT)
        message = dict(id="msg_" + uuid.uuid4().hex, type="message", role="assistant", model=model,
                       content=[] if stream else [dict(type="text", text=TEXT)],
                       stop_reason=None if stream else "end_turn", stop_sequence=None, usage=usage)
        if not stream:
            self.wfile.write(json.dumps(message).encode())
            return

        def event(name, **fields):
            """事件名称和 data.type 必须一致，客户端可使用任一字段识别帧。"""
            self._event(dict(type=name, **fields), name)

        event("message_start", message=message)
        event("content_block_start", index=0, content_block=dict(type="text", text=""))
        event("content_block_delta", index=0, delta=dict(type="text_delta", text=TEXT))
        self._after_text()
        event("content_block_stop", index=0)
        event("message_delta", delta=dict(stop_reason="end_turn", stop_sequence=None),
              usage=dict(output_tokens=OUTPUT))
        event("message_stop")


if __name__ == "__main__":
    ThreadingHTTPServer(("127.0.0.1", int(os.getenv("TS_MOCK_PORT", "8324"))), MockRouter).serve_forever()
