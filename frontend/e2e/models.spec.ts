/** 模型目录、密钥授权和试调失败路径均使用本机虚构响应，不访问外部服务。 */
import { test, expect } from "@playwright/test";

const prices = ["demo-large", "team/demo-small"].map((model, i) => ({
  model,
  input: i ? 1000000 : 4000000,
  cached: i ? 250000 : 1000000,
  output: i ? 2000000 : 8000000,
  compact: !i,
  context_limit: 20000,
  output_limit: i ? 100 : 4000,
}));

test.beforeEach(async ({ page }) => {
  await page.route("**/api/public", (route) =>
    route.fulfill({ json: { settings: { site: "TransferStation" }, prices } }),
  );
  await page.route("**/api/me", (route) =>
    route.fulfill({
      json: { user: { admin: false, email: "test@example.test" } },
    }),
  );
});

test("缓存从输入中扣除，按整笔微元比较价格，配置链接保留准确型号", async ({
  page,
}) => {
  await page.goto("/prices/");
  await page.getByLabel("输出量").fill("10");
  await expect(page.locator(".estimateBest")).toContainText("¥0.00042");
  await page.getByLabel("输入总量").fill("100");
  await expect(page.getByRole("alert")).toContainText("缓存命中量不能超过");
  await page.getByLabel("其中缓存命中").fill("80");
  await expect(page.locator(".estimateBest")).toContainText("¥0.00006");
  await page.getByLabel("模型排序").selectOption("cost");
  const first = page.locator("tbody tr").first();
  await expect(first).toContainText("team/demo-small");
  await page.getByLabel("输出量").fill("101");
  await expect(first).toContainText("demo-large");
  await expect(page.locator("tbody tr").last()).toContainText("超出上限");
  await page.getByLabel("恢复试算示例").click();
  await first.getByRole("link", { name: "配置" }).click();
  await expect(page.getByLabel("示例模型")).toHaveValue("team/demo-small");
  await expect(page.locator("pre")).toContainText('model = "team/demo-small"');
  await page.getByRole("link", { name: "Python SDK" }).click();
  await expect(page.locator("pre")).toContainText('model="team/demo-small"');
  await page.getByLabel("示例模型").selectOption("demo-large");
  await page.reload();
  await expect(page.getByLabel("示例模型")).toHaveValue("demo-large");
  await page.goto("/guide/curl/?model=removed");
  await expect(page.getByLabel("示例模型")).toContainText("原模型未开放");
  await expect(page.locator("pre")).toContainText("MODEL_ID");
});

test("受限密钥清空后必须明确选择全部，保存时只提交模型范围", async ({
  page,
}) => {
  await page.route("**/api/data/keys?*", (route) =>
    route.fulfill({
      json: {
        items: [
          {
            name: "项目",
            id: 12,
            allowed_models: ["removed"],
            quota: 1234,
            active: true,
          },
        ],
        more: false,
      },
    }),
  );
  const submitted: unknown[] = [];
  await page.route("**/api/account/key-models", (route) => {
    submitted.push(route.request().postDataJSON());
    return route.fulfill({ json: { ok: true } });
  });
  await page.goto("/app/#keys");
  await page.getByRole("button", { name: "模型权限" }).click();
  const modal = page.getByRole("dialog");
  await expect(modal).toContainText("removed（已下架）");
  await modal.getByRole("combobox").press("Backspace");
  await modal.locator("button[type=submit]").click();
  await expect(page.getByText("请至少选择一个模型")).toBeVisible();
  expect(submitted).toHaveLength(0);
  await modal.getByText("全部开放模型", { exact: true }).click();
  await modal.locator("button[type=submit]").click();
  await expect(modal).toHaveCount(0);
  expect(submitted).toEqual([{ id: 12, models: [] }]);
});

test("试调保留断流前的文本，普通请求读取 JSON，页面切换销毁密钥", async ({
  page,
}) => {
  let calls = 0;
  await page.route("**/v1/responses", async (route) => {
    calls++;
    const body = route.request().postDataJSON();
    expect(body.model).toBe("team/demo-small");
    expect(body.max_output_tokens).toBe(100);
    expect(
      route.request().headers().authorization === "Bearer sk-ts-mock",
    ).toBeTruthy();
    if (body.stream)
      return route.fulfill({
        contentType: "text/event-stream",
        body: 'event: response.output_text.delta\r\ndata: {"type":"response.output_text.delta",\r\ndata: "delta":"半句"}\r\n\r\ndata: [DONE]\n\n',
      });
    return route.fulfill({
      json: {
        status: "completed",
        id: "example",
        output: [{ content: [{ type: "output_text", text: "完整响应" }] }],
      },
    });
  });
  await page.setViewportSize({ width: 320, height: 800 });
  await page.goto("/prices/");
  await page
    .getByRole("row")
    .filter({ hasText: "team/demo-small" })
    .getByRole("link", { name: "试调" })
    .click();
  const password = page.locator("input[type=password]");
  await page.getByLabel("输入内容").fill("test");
  await password.fill("sk-ts-mock");
  const send = page.getByRole("button", { name: "发送并计费" });
  await send.click();
  await expect(password).toHaveValue("");
  await expect(page.locator(".trialResult pre")).toHaveText("半句");
  await expect(page.getByRole("status")).toContainText("未收到完成事件");
  await page.getByRole("switch").click();
  await password.fill("sk-ts-mock");
  await send.click();
  await expect(page.locator(".trialResult pre")).toHaveText("完整响应");
  expect(calls).toBe(2);
  await page.getByLabel("切换主题").click();
  expect(
    await page.evaluate(() => document.documentElement.scrollWidth),
  ).toBeLessThanOrEqual(320);
  await password.fill("sk-ts-mock");
  await page.goto("/app/#models");
  await expect(
    page.getByRole("heading", { name: "模型价格" }).first(),
  ).toBeVisible();
  await page.goBack();
  await expect(password).toHaveValue("");
  await expect(page.getByLabel("输入内容")).toHaveValue("");
});

test("目录查询不触发计费，受限密钥不能自动切换型号，换密钥后撤销旧查询结果", async ({
  page,
}) => {
  let paid = 0;
  await page.route("**/v1/models", (route) =>
    route.fulfill({ json: { data: [{ id: "team/demo-small" }] } }),
  );
  await page.route("**/v1/responses", (route) => {
    paid++;
    return route.abort();
  });
  await page.goto("/app/#playground?model=demo-large");
  const password = page.locator("input[type=password]");
  const select = page.locator(".trialForm select");
  const send = page.getByRole("button", { name: "发送并计费" });
  await page.getByLabel("输入内容").fill("test");
  await password.fill("sk-ts-mock");
  await page.getByRole("button", { name: "查询可用模型" }).click();
  await expect(select).toHaveValue("");
  await expect(send).toBeDisabled();
  await expect(page.locator(".modelNotice")).toContainText("请重新选择");
  await select.selectOption("team/demo-small");
  await expect(send).toBeEnabled();
  await password.fill("sk-ts-different");
  await expect(page.locator(".modelNotice")).toHaveCount(0);
  await expect(select.locator("option")).toHaveCount(2);
  expect(paid).toBe(0);
});
