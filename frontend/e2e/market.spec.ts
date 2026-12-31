/** 客户市场交互测试使用虚构目录，检查键盘操作、移动端布局、同价排序及失败恢复。
 * 真正的充值、预扣和工作空间路由由 station.spec.ts 和 Go 集成用例覆盖。 */
import { test, expect, type Page } from "@playwright/test";

const providers = [
  {
    id: "north",
    name: "北辰算力",
    description: "输入优惠，支持上下文压缩。",
    subscribed: true,
    active: true,
  },
  {
    id: "south",
    name: "南星模型",
    description: "按量计费。",
    subscribed: true,
    active: true,
  },
  {
    id: "west",
    name: "西岸数据",
    description: "模拟报价。",
    subscribed: false,
    active: true,
  },
];
const sample = {
  model: "ts-demo",
  input: 1000000,
  cached: 250000,
  output: 2000000,
  context_limit: 20000,
  output_limit: 4000,
};
const offers = [
  { ...sample, id: 3, provider: "south", compact: false },
  { ...sample, id: 2, provider: "north", compact: true },
  {
    ...sample,
    id: 4,
    provider: "west",
    input: 100000,
    cached: 50000,
    compact: true,
  },
  { ...sample, id: 5, model: "demo-long", provider: "south", compact: false },
];

/** 目录直接进入工作区，不存储会话、客户密钥、口令或上游地址。 */
async function profile(page: Page) {
  await page.route("**/api/public", (route) =>
    route.fulfill({
      json: { settings: { site: "TransferStation" }, prices: [sample] },
    }),
  );
  await page.route("**/api/me", (route) =>
    route.fulfill({
      json: { user: { admin: false, email: "demo@example.test" } },
    }),
  );
}
test("同价按编号选择，忽略未订阅报价，窄屏可用键盘筛选 Compact 和商家", async ({
  page,
}) => {
  await profile(page);
  await page.setViewportSize({ width: 375, height: 812 });
  await page.route("**/api/market", (route) =>
    route.fulfill({ json: { providers, offers } }),
  );
  await page.goto("/app/#providers");
  const winner = page.locator(".winner");
  await expect(winner).toContainText("北辰算力");
  await expect(winner).toContainText("¥0.028");
  // 未订阅商家的用量估价可以更低，但不能影响密钥真实的候选集合和优先报价。
  await page.getByRole("button", { name: "按预计用量比较费用" }).press("Enter");
  await expect(page.locator(".estimateBest")).toContainText("¥0.00026");
  await expect(page.locator(".compareTable .estimatedBest")).toContainText(
    "¥0.00026",
  );
  await expect(winner).toContainText("北辰算力");
  await page.getByLabel("其中缓存命中").fill("1001");
  await expect(page.getByRole("alert")).toContainText("不能超过输入总量");
  await page.getByLabel("恢复试算示例").click();
  // 模拟当前较低编号的商家目录不提供此模型。页面需要采用网关核对结果，改动上限后取消该结果。
  await page.route("**/api/market/compare", (route) => {
    expect(route.request().postDataJSON()).toEqual({
      model: "ts-demo",
      output: 4000,
      compact: false,
    });
    return route.fulfill({
      json: { provider: "south", price_id: 3, maximum: 28000 },
    });
  });
  await page.getByRole("button", { name: "核对可用报价" }).press("Enter");
  await expect(winner).toContainText("南星模型");
  await expect(winner).toContainText("核对时可用");
  const cap = page.getByLabel("最大输出 Token");
  await cap.fill("4001");
  await expect(
    page.getByRole("button", { name: "创建比价密钥" }),
  ).toBeDisabled();
  await cap.fill("1");
  await expect(winner).toContainText("¥0.020002");
  await cap.press("Tab");
  const compact = page.getByRole("switch", { name: "仅比较 Compact" });
  await expect(compact).toBeFocused();
  await compact.press("Space");
  await expect(cap).toBeDisabled();
  await expect(winner).toContainText("¥0.028");
  await expect(page.locator("tbody tr")).toHaveCount(2);
  await page.getByRole("button", { name: "仅看已订阅" }).press("Enter");
  await expect(page.getByRole("article")).toHaveCount(2);
  await page.getByLabel("搜索商家或模型").fill("demo-long");
  await expect(page.getByRole("article")).toHaveCount(1);
  await page
    .getByRole("button", { name: "demo-long", exact: true })
    .press("Enter");
  await expect(page.locator(".comparison select")).toHaveValue("demo-long");
  await expect(page.locator(".comparison select")).toBeFocused();
  await page.getByRole("button", { name: "切换主题" }).click();
  await expect(page.locator("html")).toHaveAttribute("data-theme", "dark");
  for (const width of [320, 390, 820, 880, 1280]) {
    await page.setViewportSize({ width, height: 844 });
    expect(
      await page.evaluate(() => document.documentElement.scrollWidth),
    ).toBeLessThanOrEqual(width);
  }
});

test("目录失败可重试，退订失败不隐藏商家，失效的上架价格不会残留", async ({
  page,
}) => {
  await profile(page);
  let loads = 0;
  await page.route("**/api/market", (route) => {
    loads++;
    if (loads === 1) return route.fulfill({ status: 503, json: {} });
    return route.fulfill({
      json: loads === 2 ? { providers, offers } : { providers: [], offers: [] },
    });
  });
  await page.route("**/api/subscriptions", (route) => {
    expect(route.request().postDataJSON()).toEqual({
      provider: "north",
      subscribed: false,
    });
    return route.fulfill({
      status: 409,
      json: { error: { message: "订阅更新失败" } },
    });
  });
  await page.goto("/app/#providers");
  await page
    .getByRole("button", { name: "商家目录读取失败，重新加载" })
    .click();
  const north = page.getByRole("article", { name: "北辰算力" });
  await north.getByRole("button", { name: "取消订阅" }).click();
  const modal = page.getByRole("dialog");
  await modal.locator("button[type=submit]").click();
  await expect(page.getByText("订阅更新失败")).toBeVisible();
  await modal.getByRole("button", { name: "取消", exact: true }).click();
  await expect(north).toContainText("已订阅");
  await page.getByRole("button", { name: "刷新工作区" }).click();
  await expect(page.getByText("暂无可订阅商家")).toBeVisible();
  await expect(page.locator(".winner")).toHaveCount(0);
});

test("已有密钥单独切换到自动比价，完整保留模型范围和额度", async ({ page }) => {
  await profile(page);
  await page.route("**/api/data/keys?*", (route) =>
    route.fulfill({
      json: {
        items: [
          {
            id: 20,
            market: false,
            name: "演示项目",
            active: true,
            allowed_models: ["ts-demo"],
            quota: 123,
            spent: 0,
            held: 0,
          },
        ],
        more: false,
      },
    }),
  );
  let changes = 0;
  await page.route("**/api/account/key-models", (route) => {
    changes++;
    expect(route.request().postDataJSON()).toEqual({
      id: 20,
      market: true,
      models: ["ts-demo"],
    });
    return route.fulfill({ json: { ok: true } });
  });
  await page.goto("/app/#keys");
  await page.getByRole("button", { name: "模型权限" }).click();
  const modal = page.getByRole("dialog");
  await modal.getByText("跨商家自动比价", { exact: true }).click();
  await modal.locator("button[type=submit]").click();
  await expect(modal).toHaveCount(0);
  expect(changes).toBe(1);
});
