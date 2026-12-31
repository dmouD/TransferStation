/** 客户端教程与试调验证只依赖虚构账户和站内请求替身。
 * 不使用系统剪贴板，不连接真实供应商，测试故障时也不得把用过的密钥保存在控件中。
 */
import { test, expect } from "@playwright/test";

const model = "team/demo-1";
const prices = [
  {
    model,
    input: 1000000,
    cached: 250000,
    output: 2000000,
    output_limit: 100,
    context_limit: 20000,
    protocols: ["chat", "messages", "responses"],
    available: true,
  },
];

test.beforeEach(async ({ page }) => {
  await page.route("**/api/public*", (route) =>
    route.fulfill({
      json: { settings: { site: "TransferStation" }, prices, offers: [] },
    }),
  );
  await page.route("**/api/me", (route) =>
    route.fulfill({
      json: { user: { email: "reader@example.test", admin: false } },
    }),
  );
});

test("首页切换根地址、教程与两代 OpenCode 配置使用当前模型，不携带真实密钥", async ({
  page,
  baseURL,
}) => {
  await page.goto("/");
  const address = page.getByRole("group", { name: "切换客户端基址" });
  await expect(page.locator(".endpoint code")).toHaveText(baseURL + "/v1");
  await address.getByRole("button", { name: "Claude Code" }).click();
  await expect(page.locator(".endpoint code")).toHaveText(baseURL!);
  await page
    .getByRole("navigation", { name: "主导航" })
    .getByText("模型广场")
    .click();
  await expect(page).toHaveURL(baseURL + "/models/");
  await expect(page.locator('nav a[href="/models/"]')).toHaveAttribute(
    "aria-current",
    "page",
  );
  await page.goto("/guide/claude-code/?model=" + encodeURIComponent(model));
  const code = page.locator("pre");
  await expect(code).toContainText('ANTHROPIC_BASE_URL="' + baseURL + '"');
  await expect(code).toContainText('ANTHROPIC_MODEL="' + model + '"');
  await expect(code).toContainText("CLAUDE_CODE_MAX_OUTPUT_TOKENS=100");
  await expect(code).not.toContainText("sk-ts-");
  await page.getByRole("link", { name: "OpenCode", exact: true }).click();
  // 静态示例先使用占位型号，等公开目录核实型号后再检查可复制配置。
  await expect(code).toContainText("station/" + model);
  const config = JSON.parse(await code.innerText());
  expect(config.model).toBe("station/" + model);
  expect(config.providers.station.settings.baseURL).toBe(baseURL + "/v1");
  expect(config.providers.station.env).toEqual(["TRANSFERSTATION_API_KEY"]);
  const limit = { context: 20000, output: 100 };
  expect(config.providers.station.models[model].limit).toEqual(limit);
  await page.getByRole("button", { name: "OpenCode 1" }).press("Enter");
  const previous = JSON.parse(await code.innerText());
  expect(previous.provider.station.options.apiKey).toBe(
    "{env:TRANSFERSTATION_API_KEY}",
  );
  expect(previous.provider.station.models[model].name).toBe(model);
  expect(previous.provider.station.models[model].limit).toEqual(limit);
  await page.getByRole("link", { name: "在线试调" }).click();
  await expect(page.getByRole("radio", { name: "OpenCode" })).toBeChecked();
  await expect(page.locator(".trialForm select")).toHaveValue(model);
  await expect(page.locator(".trialKey input")).toHaveValue("");
});

for (const messages of [true, false]) {
  const client = messages ? "Claude Code" : "OpenCode";
  test(
    client + " 试调按所选协议发一次请求，流式和普通响应均可核对缓存",
    async ({ page }) => {
      const p = messages ? "messages" : "chat",
        path = messages ? "/v1/messages" : "/v1/chat/completions";
      let calls = 0;
      await page.route("**/v1/**", async (route) => {
        calls++;
        const req = route.request(),
          headers = req.headers(),
          body = req.postDataJSON();
        expect(new URL(req.url()).pathname).toBe(path);
        expect(headers.cookie).toBeUndefined();
        expect(headers["x-api-key"]).toBe(
          messages ? "sk-ts-fixture" : undefined,
        );
        expect(headers.authorization).toBe(
          messages ? undefined : "Bearer sk-ts-fixture",
        );
        expect(body.messages).toEqual([{ role: "user", content: "测试" }]);
        expect(body[messages ? "max_tokens" : "max_completion_tokens"]).toBe(
          100,
        );
        expect(body.input).toBeUndefined();
        const usage = messages
          ? { input_tokens: 20, cache_read_input_tokens: 80, output_tokens: 10 }
          : {
              prompt_tokens: 100,
              prompt_tokens_details: { cached_tokens: 80 },
              completion_tokens: 10,
            };
        if (!body.stream)
          return route.fulfill({
            json: messages
              ? {
                  id: "m",
                  role: "assistant",
                  content: [{ type: "text", text: "完整" }],
                  stop_reason: "end_turn",
                  usage,
                }
              : {
                  id: "c",
                  choices: [
                    { message: { content: "完整" }, finish_reason: "stop" },
                  ],
                  usage,
                },
          });
        if (!messages) expect(body.stream_options.include_usage).toBe(true);
        const events = messages
          ? [
              {
                type: "message_start",
                message: {
                  id: "m",
                  usage: {
                    input_tokens: 20,
                    cache_read_input_tokens: 80,
                    output_tokens: 1,
                  },
                },
              },
              {
                type: "content_block_delta",
                delta: { type: "text_delta", text: "接收" },
              },
              {
                type: "message_delta",
                delta: { stop_reason: "end_turn" },
                usage: { output_tokens: 10 },
              },
              { type: "message_stop" },
            ]
          : [
              {
                choices: [
                  { delta: { content: "接收" }, finish_reason: "stop" },
                ],
              },
              { choices: [], usage },
              "[DONE]",
            ];
        if (calls > 2) events.pop();
        return route.fulfill({
          contentType: "text/event-stream",
          body: events
            .map(
              (v) =>
                "data: " +
                (typeof v === "string" ? v : JSON.stringify(v)) +
                "\r\n\r\n",
            )
            .join(""),
        });
      });
      await page.setViewportSize({ width: 320, height: 850 });
      await page.goto(
        "/app/#playground?model=" +
          encodeURIComponent(model) +
          "&protocol=" +
          p,
      );
      await expect(page.getByRole("radio", { name: client })).toBeChecked();
      await expect(page.locator(".trialResult code")).toContainText(path);
      await page.getByLabel("输入内容").fill("测试");
      const password = page.locator(".trialKey input");
      for (let i = 0; i < 3; i++) {
        if (i) await page.getByRole("switch").click();
        await password.fill("sk-ts-fixture");
        await page.getByRole("button", { name: "发送并计费" }).click();
        await expect(password).toHaveValue("");
        await expect(page.locator(".trialResult pre")).toHaveText(
          i === 1 ? "完整" : "接收",
        );
        if (i < 2) {
          await expect(page.locator(".trialMetrics")).toContainText("输入 100");
          await expect(page.locator(".trialMetrics")).toContainText("缓存 80");
          await expect(page.locator(".trialMetrics")).toContainText("输出 10");
          await expect(page.getByRole("status")).toContainText("已完成");
        } else {
          await expect(page.getByRole("status")).toContainText(
            "未收到完成事件",
          );
          await expect(page.locator(".trialMetrics")).toHaveCount(0);
        }
        expect(calls).toBe(i + 1);
      }
      expect(
        await page.evaluate(() => document.documentElement.scrollWidth),
      ).toBeLessThanOrEqual(320);
    },
  );
}
