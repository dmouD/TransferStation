/** 仅拦截本机控制台接口。用现有价格快照核对采购币种切换和实际请求，不发布真实报价。 */
import { expect, test, type Page } from "@playwright/test";

/** 同一模拟型号分别出现在模型管理、已绑定商家和代运营商家的管理入口。 */
async function pricingPage(
  page: Page,
  currency: "CNY" | "USD",
  managed: boolean,
  applicationID: number | null = 123,
) {
  const posts: { path: string; body: Record<string, unknown> }[] = [];
  const price = {
    id: 19,
    model: "ts-demo",
    active: true,
    compact: false,
    context_limit: 16384,
    output_limit: 2048,
    input: 1000000,
    cached: 500000,
    output: 2000000,
    currency,
    fx: currency === "USD" ? 7200000 : 1000000,
    buy_input: 120001,
    buy_cached: 0,
    buy_output: 300000,
  };
  const views: Record<string, object> = {
    "/api/public": { settings: { site: "TransferStation" }, prices: [] },
    "/api/me": { user: { admin: true, email: "admin@example.test" } },
    "/api/admin/data/prices": { items: [price], more: false },
    "/api/admin/market": {
      configured: ["north"],
      providers: [
        {
          id: "north",
          name: "北辰算力",
          active: true,
          configured: true,
          managed,
          ...(managed ? { application_id: applicationID } : {}),
        },
      ],
      models: [{ model: price.model, active: true }],
      offers: [{ ...price, provider: "north", offered: true }],
    },
  };
  await page.route("**/api/**", (route) => {
    const request = route.request();
    const path = new URL(request.url()).pathname;
    if (request.method() === "POST") {
      posts.push({ path, body: request.postDataJSON() });
      return route.fulfill({ json: { ok: true } });
    }
    return views[path]
      ? route.fulfill({ json: views[path] })
      : route.fulfill({ status: 404, json: {} });
  });
  return posts;
}

/** 从实际下拉框切换，保证触发表单的用户变更事件。 */
async function chooseCurrency(page: Page, currency: "USD" | "CNY") {
  await page.getByRole("dialog").locator("#currency").press("Enter");
  await page
    .locator(".ant-select-item-option")
    .filter({ hasText: currency })
    .click();
}

for (const action of ["采购与销售", "更新报价", "更新模型"]) {
  test(`${action}保留初始采购价，换币种必须重新填写，明确零成本可提交`, async ({
    page,
  }) => {
    const model = action === "更新模型";
    const managed = action === "采购与销售";
    const posts = await pricingPage(page, model ? "USD" : "CNY", managed);
    await page.goto(model ? "/app/#admin/prices" : "/app/#admin/providers");
    await page.getByRole("button", { name: action, exact: true }).click();
    const dialog = page.getByRole("dialog");
    const fx = dialog.locator("#fx");
    const costs = ["buyinput", "buycached", "buyoutput"].map((id) =>
      dialog.locator("#" + id),
    );
    const submit = dialog.locator("button[type=submit]");
    await expect(fx).toHaveValue(model ? "7.20" : "1.00");
    await expect(fx).toBeEditable({ editable: model });
    await expect(costs[0]).toHaveValue("0.120001");
    await expect(costs[1]).toHaveValue("0.00");
    await expect(costs[2]).toHaveValue("0.30");

    const next = model ? "CNY" : "USD";
    await chooseCurrency(page, next);
    await expect(fx).toHaveValue(model ? "1.00" : "");
    await expect(fx).toBeEditable({ editable: !model });
    for (const cost of costs) await expect(cost).toHaveValue("");

    // 先模拟漏填，不能将空白转换成默认的零成本或沿用旧汇率。
    await submit.click();
    await expect(dialog.locator(".ant-form-item-explain-error")).toHaveCount(
      model ? 3 : 4,
    );
    expect(posts).toEqual([]);
    if (!model) await fx.fill("7.21");
    await costs[0].fill("0");
    await costs[1].fill("0.000001");
    await costs[2].fill("0.45");
    await submit.click();
    await expect(dialog).toHaveCount(0);
    expect(posts).toHaveLength(1);
    expect(posts[0].path).toBe(model ? "/api/admin/price" : "/api/admin/offer");
    expect(posts[0].body).toMatchObject({
      model: "ts-demo",
      currency: next,
      fx: model ? 1000000 : 7210000,
      buyinput: 0,
      buycached: 1,
      buyoutput: 450000,
      input: 1000000,
      cached: 500000,
      output: 2000000,
      ...(managed ? { id: 19, provider: "north", application_id: 123 } : {}),
    });
  });
}

test("切回原币种不恢复原价，零汇率和纯空白采购价均不能提交", async ({
  page,
}) => {
  const posts = await pricingPage(page, "USD", false);
  await page.setViewportSize({ width: 390, height: 844 });
  await page.emulateMedia({ colorScheme: "dark", reducedMotion: "reduce" });
  await page.goto("/app/#admin/prices");
  await page.getByRole("button", { name: "更新模型" }).click();
  const dialog = page.getByRole("dialog");
  const submit = dialog.locator("button[type=submit]");
  const fx = dialog.locator("#fx");
  const costs = ["buyinput", "buycached", "buyoutput"].map((id) =>
    dialog.locator("#" + id),
  );
  await chooseCurrency(page, "CNY");
  for (const cost of costs) await cost.fill("2.10");
  await chooseCurrency(page, "USD");
  await expect(fx).toHaveValue("");
  for (const cost of costs) {
    await expect(cost).toHaveValue("");
    await cost.fill("0");
  }
  // 允许显式零成本的规则不适用于汇率。以空格占位也不能绕过必填检查。
  await fx.fill("0");
  await submit.click();
  await expect(page.getByText("请核对采购币种和汇率")).toBeVisible();
  await fx.fill("7.21");
  await costs[0].fill("   ");
  await submit.click();
  await expect(dialog.getByText(/请填写采购输入价/)).toBeVisible();
  expect(posts).toEqual([]);
});

test("已绑定商家缺少当前资格编号时禁用采购编辑", async ({ page }) => {
  // 模拟旧目录仅返回绑定状态。运营不能退回代运营模式或自行补猜编号。
  const posts = await pricingPage(page, "CNY", true, null);
  await page.goto("/app/#admin/providers");
  await expect(page.getByRole("button", { name: "采购与销售" })).toBeDisabled();
  await expect(page.getByRole("button", { name: "更新报价" })).toHaveCount(0);
  expect(posts).toEqual([]);
});
