"""只在随机回环端口检查三协议替身，不读取测试库、已有预览地址或系统代理。

从仓库根目录执行 python -B tests/test_mock.py。所有请求使用虚构授权和固定文本。
"""

import json
import os
import threading
import unittest
from contextlib import closing
from http.client import HTTPConnection
from http.server import ThreadingHTTPServer
from unittest.mock import patch

if __package__:
    from .mock import MockRouter
else:
    from mock import MockRouter

RESPONSES = "/v1/responses"
CHAT = "/v1/chat/completions"
MESSAGES = "/v1/messages"
BEARER = {"Authorization": "Bearer fixture-demo"}
ANTHROPIC = {"X-Api-Key": "fixture-demo", "Anthropic-Version": "2023-06-01"}


class MockRouterTest(unittest.TestCase):
    """每条测试独占一个临时监听器。用事件精确控制终帧，避免依赖一秒定时造成误判。"""

    def setUp(self):
        """测试线程必须在上游暂停期间读到完整文本增量，随后才允许发送终态。"""
        paused, resume = threading.Event(), threading.Event()

        class ControlledRouter(MockRouter):
            """仅替换原有的一秒停顿，协议序列化与 HTTP 写入路径保持不变。"""

            def _after_text(self):
                paused.set()
                resume.wait(5)

        self.paused, self.resume = paused, resume
        server = ThreadingHTTPServer(("127.0.0.1", 0), ControlledRouter)
        self.address = server.server_address
        thread = threading.Thread(target=server.serve_forever, args=(0.01,), daemon=True)
        thread.start()
        self.addCleanup(thread.join, 2)
        self.addCleanup(server.server_close)
        self.addCleanup(server.shutdown)
        self.addCleanup(resume.set)

    def request(self, path, body=None, headers=None):
        """HTTPConnection 直接访问本测试的回环端口，避免继承演示站的代理或配置。"""
        conn = HTTPConnection(*self.address, timeout=2)
        self.addCleanup(conn.close)
        if headers is None:
            headers = ANTHROPIC if path == MESSAGES else BEARER
        payload = None if body is None else json.dumps(body)
        conn.request("GET" if body is None else "POST", path, payload, headers)
        resp = conn.getresponse()
        self.addCleanup(resp.close)
        return resp

    def fixture(self, path, **options):
        """选择入口对应的最小文本请求；输出始终固定，不得以提示词作为模拟回复。"""
        body = {"model": "ts-demo", **options}
        if path in (CHAT, MESSAGES):
            body["messages"] = [{"role": "user", "content": "private-text"}]
            body["max_tokens"] = 128
        else:
            body["input"] = "private-text"
        return body

    def test_catalog(self):
        """默认目录须与原浏览器场景一致。两种目录协议均只在显式开启时出现附加型号。"""
        default = ["ts-demo", "internal/demo"]
        extra = ["ts-code-mini", "ts-reasoner", "lab/atlas-2.3", "claude-demo", "orchid-2"]
        for setting in ("0", "true", "1"):
            with self.subTest(setting=setting), patch.dict(os.environ, {"TS_MOCK_EXTRA_MODELS": setting}):
                expected = default + extra if setting == "1" else default
                for headers in (BEARER, ANTHROPIC):
                    response = self.request("/v1/models", headers=headers)
                    self.assertEqual(response.status, 200)
                    data = json.load(response)
                    self.assertEqual([m["id"] for m in data["data"]], expected)
                    if headers == ANTHROPIC:
                        self.assertEqual(data["last_id"], expected[-1])
                        self.assertFalse(data["has_more"])

    def test_auth_shape(self):
        """无凭据、空值、重复和混合身份在目录、普通与压缩端点都不得通过。"""
        for path in ("/v1/models", RESPONSES, RESPONSES + "/compact", CHAT, MESSAGES):
            for headers in ({}, {"Authorization": "Bearer "}, {"Authorization": "Bearer demo extra"},
                            {"Authorization": "Basic demo"}, {**BEARER, **ANTHROPIC}):
                with self.subTest(path=path, names=tuple(headers)):
                    self.assertEqual(self.request(path, None if path == "/v1/models" else self.fixture(path), headers).status, 401)
        for headers in (BEARER, ANTHROPIC):
            with closing(HTTPConnection(*self.address, timeout=2)) as conn:
                conn.putrequest("GET", "/v1/models")
                for k, v in headers.items():
                    conn.putheader(k, v)
                    conn.putheader(k, v)
                conn.endheaders()
                self.assertEqual(conn.getresponse().status, 401)

    def test_route_failures(self):
        """目录失败和错误的主备型号映射继续触发旧场景，Messages 还要验证版本和认证头。"""
        primary = {"Authorization": "Bearer fixture-north-primary"}
        backup = {"Authorization": "Bearer fixture-north-backup"}
        self.assertEqual(self.request("/v1/models", headers=primary).status, 503)
        self.assertEqual(self.request(RESPONSES, self.fixture(RESPONSES), primary).status, 400)
        self.assertEqual(self.request(RESPONSES, self.fixture(RESPONSES), backup).status, 400)
        body = self.fixture(RESPONSES, model="internal/demo")
        self.assertEqual(self.request(RESPONSES, body, backup).status, 200)
        for bad in ({"X-Api-Key": "fixture-demo"}, {**ANTHROPIC, **BEARER}, {**ANTHROPIC, "Anthropic-Version": "wrong"}):
            self.assertEqual(self.request("/v1/models", headers=bad).status, 401)
            self.assertEqual(self.request(MESSAGES, self.fixture(MESSAGES), bad).status, 401)
        self.assertEqual(self.request(CHAT, self.fixture(CHAT), ANTHROPIC).status, 401)
        self.assertEqual(self.request(MESSAGES, self.fixture(MESSAGES), BEARER).status, 401)

    def test_json(self):
        """三种报文中的输入总量均为 100，其中缓存 80，输出为 10。Compact 仍没有普通正文。"""
        for path in (RESPONSES, RESPONSES + "/compact", CHAT, MESSAGES):
            with self.subTest(path=path):
                response = self.request(path, self.fixture(path))
                self.assertEqual(response.status, 200)
                self.assertTrue(response.getheader("X-Routerapi-Request-Id"))
                self.assertTrue(response.getheader("X-Request-Id"))
                raw = response.read()
                self.assertNotIn(b"private-text", raw)
                self.assertNotIn(b"fixture-demo", raw)
                doc = json.loads(raw)
                usage = doc["usage"]
                self.assertEqual(doc["model"], "ts-demo")
                if path == CHAT:
                    self.assertEqual(doc["choices"][0]["message"]["content"], "test")
                    self.assertEqual(doc["choices"][0]["finish_reason"], "stop")
                    self.assertEqual(usage, dict(prompt_tokens=100, completion_tokens=10, total_tokens=110,
                                                 prompt_tokens_details=dict(cached_tokens=80)))
                elif path == MESSAGES:
                    self.assertEqual(doc["content"][0]["text"], "test")
                    self.assertEqual(doc["stop_reason"], "end_turn")
                    self.assertEqual(usage, dict(input_tokens=20, cache_read_input_tokens=80,
                                                 cache_creation_input_tokens=0, output_tokens=10))
                else:
                    self.assertEqual(doc["status"], "completed")
                    if path == RESPONSES:
                        self.assertEqual(doc["output"][0]["content"][0]["text"], "test")
                    else:
                        self.assertEqual(doc["output"], [])
                    self.assertEqual(usage, dict(input_tokens=100, output_tokens=10, total_tokens=110,
                                                 input_tokens_details=dict(cached_tokens=80)))

    def frame(self, response):
        """每个帧必须由空行分隔，具名事件的协议类型和 SSE 事件名保持一致。"""
        first = response.readline()
        if not first:
            return None
        event = None
        if first.startswith(b"event: "):
            event = first[7:].strip().decode()
            first = response.readline()
        self.assertTrue(first.startswith(b"data: "))
        self.assertEqual(response.readline(), b"\n")
        self.assertNotIn(b"private-text", first)
        self.assertNotIn(b"fixture-demo", first)
        if first == b"data: [DONE]\n":
            return "[DONE]"
        doc = json.loads(first[6:])
        if event is not None:
            self.assertEqual(event, doc["type"])
        return doc

    def stream(self, path, delta_count, **options):
        """在终态被阻塞时读取首字，后续必须正常结束，不能依靠 TCP 断开假装成功。"""
        self.paused.clear()
        self.resume.clear()
        response = self.request(path, self.fixture(path, stream=True, **options))
        self.assertEqual(response.status, 200)
        self.assertEqual(response.getheader("Content-Type"), "text/event-stream")
        self.assertTrue(self.paused.wait(2), "上游未发送首字")
        data = [self.frame(response) for _ in range(delta_count)]
        self.resume.set()
        while (event := self.frame(response)) is not None:
            data.append(event)
        return data

    def test_responses_stream(self):
        """跨协议消费时，已发增量必须是终帧正文的前缀。"""
        frames = self.stream(RESPONSES, 4)
        self.assertEqual([e["sequence_number"] for e in frames], list(range(8)))
        created, added, _, delta, _, _, item, done = frames
        self.assertEqual(created["response"]["id"], done["response"]["id"])
        self.assertEqual(delta["type"], "response.output_text.delta")
        self.assertEqual(delta["delta"], "test")
        self.assertEqual(delta["item_id"], added["item"]["id"])
        self.assertEqual(item["item"], done["response"]["output"][0])
        self.assertEqual(done["type"], "response.completed")
        self.assertEqual(done["response"]["output"][0]["content"][0]["text"], delta["delta"])
        self.assertEqual(done["response"]["usage"]["input_tokens_details"]["cached_tokens"], 80)

    def test_chat_stream(self):
        """独立用量帧必须位于候选结束后和 [DONE] 之前；未请求时不伪造尾帧。"""
        for enabled in (True, False):
            chunks = self.stream(CHAT, 2, stream_options={"include_usage": enabled})
            self.assertEqual(len(chunks), 5 if enabled else 4)
            self.assertEqual(chunks[0]["choices"][0]["delta"]["role"], "assistant")
            self.assertEqual(chunks[1]["choices"][0]["delta"]["content"], "test")
            self.assertEqual(chunks[2]["choices"][0]["finish_reason"], "stop")
            self.assertEqual(chunks[-1], "[DONE]")
            self.assertTrue(all(c["id"] == chunks[0]["id"] for c in chunks[:-1]))
            if enabled:
                self.assertEqual(chunks[3]["choices"], [])
                self.assertEqual(chunks[3]["usage"]["total_tokens"], 110)
                self.assertEqual(chunks[3]["usage"]["prompt_tokens_details"]["cached_tokens"], 80)

    def test_messages_stream(self):
        """首帧未缓存输入与缓存独立，末帧增量仅报告累计输出，message_stop 最后出现。"""
        chunks = self.stream(MESSAGES, 3)
        self.assertEqual([c["type"] for c in chunks], [
            "message_start", "content_block_start", "content_block_delta",
            "content_block_stop", "message_delta", "message_stop",
        ])
        self.assertEqual(chunks[0]["message"]["usage"], dict(
            input_tokens=20, cache_read_input_tokens=80, cache_creation_input_tokens=0, output_tokens=0))
        self.assertEqual(chunks[2]["delta"], {"type": "text_delta", "text": "test"})
        self.assertEqual(chunks[4]["usage"], {"output_tokens": 10})
        self.assertEqual(chunks[4]["delta"]["stop_reason"], "end_turn")


if __name__ == "__main__":
    unittest.main()
