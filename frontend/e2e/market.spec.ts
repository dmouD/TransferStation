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
  const picker = page.getByRole("combobox", { name: "模型", exact: true });
  await expect(picker).toHaveValue("demo-long");
  await expect(picker).toBeFocused();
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
      json: loads <= 3 ? { providers, offers } : { providers: [], offers: [] },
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
  // 收到 409 后重新拉取权威订阅状态，不能自行假设已退订或自动发第二次写入。
  await expect.poll(() => loads).toBe(3);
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

/** 两家刻意使用相反的质量排序。没有上报新接口的第三家不能套用 Responses 样本。 */
const sampleByEndpoint = offers.map((offer) => {
  const north = offer.provider === "north";
  const normal = {
    ...offer,
    availability: "available",
    samples: 10,
    success_bps: north ? 6000 : 10000,
    latency_ms: 115,
  };
  return offer.provider === "west"
    ? normal
    : {
        ...normal,
        compact_availability: "available",
        compact_samples: 8,
        compact_success_bps: 8750,
        compact_latency_ms: 440,
        chat_availability: "available",
        chat_samples: 8,
        chat_success_bps: north ? 10000 : 7500,
        chat_latency_ms: north ? 62 : 95,
        messages_availability: "available",
        messages_samples: 6,
        messages_success_bps: north ? 0 : 8333,
        messages_latency_ms: north ? null : 210,
      };
});

test("入口协议独立排序和预检，切换后清除旧结果，Compact 仅限 Responses", async ({
  page,
}) => {
  await profile(page);
  await page.route("**/api/market", (route) =>
    route.fulfill({ json: { providers, offers: sampleByEndpoint } }),
  );
  const checks: unknown[] = [];
  await page.route("**/api/market/compare", (route) => {
    const params = route.request().postDataJSON();
    checks.push(params);
    // 模拟网关识别到首选商家无法完整保留工具调用。预检结果可覆盖本地推算，仅对当前入口生效。
    return route.fulfill({
      json: params.compact
        ? { provider: "north", price_id: 2, maximum: 28000 }
        : {
            provider: "south",
            price_id: 3,
            maximum: 28000,
            skipped: [{ provider: "north", reason: "protocol" }],
          },
    });
  });
  await page.goto("/app/#providers?model=ts-demo&protocol=chat");
  const protocol = page.getByRole("combobox", { name: "入口协议" });
  const compact = page.getByRole("switch", { name: "仅比较 Compact" });
  const verify = page.getByRole("button", { name: "核对可用报价" });
  const north = page.getByRole("row").filter({ hasText: "北辰算力" });
  const winner = page.locator(".winner");
  await expect(protocol).toHaveValue("chat");
  await expect(compact).toBeDisabled();
  await page.getByRole("radio", { name: "质量优先" }).press("Space");
  await expect(winner).toContainText("北辰算力");
  await expect(north).toContainText("100% · 62 ms");
  await expect(
    page.getByRole("row").filter({ hasText: "西岸数据" }),
  ).toContainText("暂无样本");
  await verify.click();
  await expect(winner).toContainText("南星模型");
  await expect(page.locator(".compareNotice")).toContainText(
    "Chat Completions",
  );
  await expect(north).toContainText("无法完整保留工具或参数");

  await protocol.selectOption("messages");
  await expect(page.locator(".compareNotice")).toHaveCount(0);
  await expect(compact).toBeDisabled();
  await expect(north).toContainText("0% · —");
  await expect(winner).toContainText("南星模型");
  await verify.click();
  await expect(page.locator(".compareNotice")).toContainText("Messages");
  await protocol.selectOption("responses");
  await expect(north).toContainText("60% · 115 ms");
  const limit = page.getByLabel("最大输出 Token");
  await limit.fill("120");
  await compact.press("Space");
  await expect(limit).toBeDisabled();
  await expect(north).toContainText("87.5% · 440 ms");
  await verify.click();
  await expect(page.locator(".compareNotice")).toContainText(
    "Responses Compact",
  );
  await protocol.selectOption("chat");
  await expect(compact).not.toBeChecked();
  await expect(limit).toHaveValue("120");
  await expect(limit).toBeEnabled();
  const common = {
    model: "ts-demo",
    output: 4000,
    routing: expect.objectContaining({ strategy: "quality" }),
  };
  expect(checks).toEqual([
    { ...common, compact: false, protocol: "chat" },
    { ...common, compact: false, protocol: "messages" },
    { ...common, compact: true },
  ]);
});

test("从广场带入的型号没有商家报价时不自动改选，浏览器前进后退还原各自协议", async ({
  page,
}) => {
  await profile(page);
  await page.route("**/api/market", (route) =>
    route.fulfill({
      json: {
        providers,
        offers: sampleByEndpoint.map((offer) => ({
          ...offer,
          chat_availability:
            offer.provider === "north" ? "missing" : "available",
          messages_availability:
            offer.provider === "north" ? "unavailable" : "available",
        })),
      },
    }),
  );
  await page.goto("/app/#providers?model=unlisted&protocol=unknown");
  const protocol = page.getByRole("combobox", { name: "入口协议" });
  const model = page.getByRole("combobox", { name: "模型", exact: true });
  const winner = page.locator(".winner");
  await expect(model).toHaveValue("");
  await expect(winner).toContainText("暂无商家报价");
  await expect(
    page.getByRole("button", { name: "创建比价密钥" }),
  ).toBeDisabled();
  await expect(
    page.getByRole("button", { name: "核对可用报价" }),
  ).toBeDisabled();
  await expect(protocol).toHaveValue("responses");
  await page.goto("/app/#providers?model=ts-demo&protocol=chat");
  await expect(protocol).toHaveValue("chat");
  await expect(winner).toContainText("南星模型");
  await page.goto("/app/#providers?model=ts-demo&protocol=messages");
  await expect(protocol).toHaveValue("messages");
  await expect(winner).toContainText("未允许切换");
  await page.goBack();
  await expect(protocol).toHaveValue("chat");
  await expect(model).toHaveValue("ts-demo");
  await page.goForward();
  await expect(protocol).toHaveValue("messages");
  await page.getByRole("button", { name: "切换主题" }).click();
  for (const width of [320, 390, 768, 880, 1024, 1221, 1280]) {
    await page.setViewportSize({ width, height: 820 });
    expect(
      await page.evaluate(() => document.documentElement.scrollWidth),
      "协议控件视口 " + width,
    ).toBeLessThanOrEqual(width);
  }
});

test("切换协议立即中止旧预检，即使迟到的结果属于同一型号和商家也不复用", async ({
  page,
}) => {
  await profile(page);
  await page.route("**/api/market", (route) =>
    route.fulfill({ json: { providers, offers: sampleByEndpoint } }),
  );
  // 两次查询具有相同金额和报价版本，单看型号、价格或商家无法判断响应属于哪个协议。
  let release!: () => void;
  const slow = new Promise<void>((resolve) => {
    release = resolve;
  });
  await page.route("**/api/market/compare", async (route) => {
    const { model, protocol } = route.request().postDataJSON();
    expect(model).toBe("demo-long");
    if (protocol === "messages") await slow;
    await route.fulfill({
      json: {
        provider: "south",
        price_id: 5,
        maximum: 28000,
        reason: protocol === "messages" ? "fallback" : "price",
      },
    });
  });
  await page.goto("/app/#providers?model=demo-long&protocol=messages");
  await expect(
    page.getByRole("combobox", { name: "模型", exact: true }),
  ).toHaveValue("demo-long");
  const verify = page.getByRole("button", { name: "核对可用报价" });
  const started = page.waitForRequest("**/api/market/compare");
  const aborted = page.waitForEvent("requestfailed", (req) =>
    req.url().endsWith("/market/compare"),
  );
  try {
    await verify.click();
    await started;
    await page.getByRole("combobox", { name: "入口协议" }).selectOption("chat");
    await aborted;
    await verify.click();
    await expect(page.locator(".compareNotice")).toContainText(
      "Chat Completions",
    );
  } finally {
    release();
  }
  await expect(page.locator(".winner")).toContainText(
    "核对时可用 · 预留金额最低",
  );
});
