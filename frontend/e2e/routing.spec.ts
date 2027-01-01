/** 客户路由使用虚构报价和本机接口替身，绝不向真实供应商提交。核对预览、配置与调用快照的边界。 */
import { test, expect, type Page } from "@playwright/test";

const providers = ["北辰算力", "南星模型", "东海模型", "西岸数据"].map(
  (name, i) => ({
    id: ["north", "south", "east", "west"][i],
    name,
    active: true,
    subscribed: i < 3,
  }),
);
const base = {
  model: "ts-demo",
  input: 1_000_000,
  output: 2_000_000,
  cached: 250_000,
  context_limit: 20_000,
  output_limit: 4_000,
  compact: true,
  available: true,
  samples: 10,
  success_bps: 9_000,
  latency_ms: 300,
  compact_available: true,
  compact_samples: 4,
  compact_success_bps: 10_000,
  compact_latency_ms: 30,
};
const offers = [
  {
    ...base,
    id: 11,
    provider: "north",
    samples: 4,
    success_bps: 10_000,
    latency_ms: 15,
    compact_samples: 8,
    compact_success_bps: 8_750,
  },
  { ...base, id: 12, provider: "south", input: 2_000_000, output: 3_000_000 },
  {
    ...base,
    id: 13,
    provider: "east",
    input: 1_500_000,
    latency_ms: null,
    compact_samples: 0,
  },
  {
    ...base,
    id: 14,
    provider: "west",
    input: 500_000,
    samples: 12,
    success_bps: 10_000,
  },
];
const policy = {
  strategy: "price",
  providers: [] as string[],
  max_reserve: 0,
  fallback: false,
  rules: [] as unknown[],
};

test.beforeEach(async ({ page }) => {
  await page.route("**/api/public", (route) =>
    route.fulfill({
      json: {
        settings: { site: "TransferStation" },
        prices: [base, { ...base, model: "ts-second" }],
      },
    }),
  );
  await page.route("**/api/me", (route) =>
    route.fulfill({
      json: {
        user: { id: 1, admin: false, email: "demo@example.test" },
        stats: [{ calls: 0, tokens: 0, fee: 0 }],
      },
    }),
  );
  await page.route("**/api/market", (route) =>
    route.fulfill({ json: { providers, offers } }),
  );
});

/** 键盘操作后，还要核对深色和窄屏布局。不能让只有横向滑动才可找到的按钮阻止客户修改规则。 */
async function checkWidth(page: Page, sizes: number[]) {
  for (const width of sizes) {
    await page.setViewportSize({ width, height: 844 });
    expect(
      await page.evaluate(() => document.documentElement.scrollWidth),
      "视口宽度 " + width,
    ).toBeLessThanOrEqual(width);
  }
}

test("质量优先按接口区分样本，忽略未订阅报价与未满五次的高成功率商家", async ({
  page,
}) => {
  await page.goto("/app/#providers");
  const winner = page.locator(".winner");
  await expect(winner).toContainText("北辰算力");
  await page.getByRole("radio", { name: "质量优先" }).press("Space");
  // east 与 south 同成功率，east 预留更低但耗时未知，north 只有四个样本。
  await expect(winner).toContainText("南星模型");
  await expect(winner).toContainText("¥0.052");
  await expect(
    page.getByRole("row").filter({ hasText: "北辰算力" }),
  ).toContainText("样本不足");
  await expect(
    page.getByRole("row").filter({ hasText: "东海模型" }),
  ).toContainText("90% · —");
  await page.getByRole("switch", { name: "仅比较 Compact" }).press("Space");
  await expect(winner).toContainText("北辰算力");
  await expect(
    page.getByRole("row").filter({ hasText: "北辰算力" }),
  ).toContainText("87.5% · 30 ms");
  await page.getByRole("button", { name: "高级设置", exact: true }).click();
  await page.getByRole("radio", { name: "指定商家" }).click();
  await expect(
    page.getByRole("button", { name: "核对可用报价" }),
  ).toBeDisabled();
  const pick = page.getByLabel("添加商家", { exact: true });
  await expect(pick.locator("option[value=west]")).toHaveCount(0);
  await pick.selectOption("south");
  await pick.selectOption("east");
  await expect(winner).toContainText("东海模型");
  await expect(winner).toContainText("预留金额最低");
  await page.getByRole("button", { name: "切换主题" }).click();
  await checkWidth(page, [320, 375, 768, 900, 1180, 1440]);
});

test("按顺序选商家，型号规则缩小范围，免费核对与创建密钥传递相同的整数限额", async ({
  page,
}) => {
  const routing = {
    ...policy,
    strategy: "priority",
    providers: ["south", "north"],
    max_reserve: 52_001,
    rules: [
      {
        model: "ts-demo",
        providers: ["north"],
        max_input: 1_000_001,
        max_output: 2_000_000,
      },
    ],
  };
  let verified = 0,
    saved = 0;
  await page.route("**/api/market/compare", (route) => {
    verified++;
    expect(route.request().postDataJSON()).toEqual({
      model: "ts-demo",
      output: 4000,
      compact: false,
      routing,
    });
    return route.fulfill({
      json: {
        strategy: "priority",
        reason: "priority",
        provider: "north",
        price_id: 11,
        maximum: 28_000,
        skipped: [],
      },
    });
  });
  await page.route("**/api/account/create", (route) => {
    saved++;
    expect(route.request().postDataJSON()).toEqual({
      models: ["ts-demo"],
      market: true,
      name: "前端项目",
      quota: 0,
      routing,
    });
    return route.fulfill({ json: { ok: true } });
  });
  await page.goto("/app/#providers");
  const winner = page.locator(".winner");
  await page.getByRole("radio", { name: "指定顺序" }).press("Space");
  await page.getByRole("radio", { name: "指定商家" }).click();
  const pick = page.getByLabel("添加商家", { exact: true });
  await pick.selectOption("north");
  await pick.selectOption("south");
  await page.getByRole("button", { name: "上移 south" }).press("Enter");
  await expect(winner).toContainText("南星模型");
  const reserve = page.getByLabel("单次预留上限（元）");
  await reserve.fill("0.027999");
  await expect(winner).toContainText("没有符合规则的报价");
  await reserve.fill("0.028");
  await expect(winner).toContainText("北辰算力");
  await reserve.fill("0.052001");
  await page.getByRole("button", { name: "添加模型规则" }).click();
  const verify = page.getByRole("button", { name: "核对可用报价" });
  await expect(verify).toBeDisabled();
  await expect(page.getByRole("alert")).toContainText("至少要指定一家商家");
  await page.getByLabel("输入单价上限").fill("1.000001");
  await page.getByLabel("输出单价上限").fill("2");
  await expect(winner).toContainText("北辰算力");
  await page
    .locator(".routeRule")
    .getByRole("radio", { name: "指定商家" })
    .click();
  const rulePick = page.getByLabel("ts-demo 添加商家");
  await expect(rulePick.locator("option[value=east]")).toHaveCount(0);
  await rulePick.selectOption("north");
  // 删除全局商家不能把型号限制偷偷升级为不限。
  await page.getByRole("button", { name: "移除 north", exact: true }).click();
  await expect(verify).toBeDisabled();
  await expect(page.getByRole("alert")).toContainText("须在密钥指定范围内");
  await pick.selectOption("north");
  await verify.click();
  await expect(page.locator(".compareNotice")).toContainText(
    "未发送推理或扣费",
  );
  await page.getByRole("button", { name: "创建比价密钥" }).click();
  const modal = page.getByRole("dialog");
  await expect(modal.getByRole("radio", { name: "指定顺序" })).toBeChecked();
  await expect(modal).toContainText("1 条模型规则");
  await modal.locator("#name").fill("前端项目");
  await modal.locator("button[type=submit]").click();
  await expect(modal).toHaveCount(0);
  expect([verified, saved]).toEqual([1, 1]);
});

test("预检故障默认不切，显式开启后显示跳过原因，改变策略撤销已核对结果", async ({
  page,
}) => {
  await page.route("**/api/market", (route) =>
    route.fulfill({
      json: {
        providers,
        offers: offers.map((p) => ({
          ...p,
          available: p.provider !== "north",
        })),
      },
    }),
  );
  let paid = 0;
  await page.route("**/v1/responses", (route) => {
    paid++;
    return route.abort();
  });
  await page.route("**/api/market/compare", (route) => {
    expect(route.request().postDataJSON().routing).toEqual({
      ...policy,
      fallback: true,
    });
    return route.fulfill({
      json: {
        provider: "south",
        price_id: 12,
        maximum: 52_000,
        strategy: "price",
        reason: "fallback",
        skipped: [
          { provider: "north", reason: "unavailable" },
          { provider: "east", reason: "error" },
        ],
      },
    });
  });
  await page.goto("/app/#providers");
  const winner = page.locator(".winner");
  await expect(winner).toContainText("未允许切换");
  await expect(
    page.getByRole("button", { name: "创建比价密钥" }),
  ).toBeDisabled();
  await page.getByRole("button", { name: "高级设置" }).click();
  const fallback = page.getByRole("switch", { name: "预检故障时切换商家" });
  await expect(fallback).not.toBeChecked();
  await fallback.press("Space");
  await expect(page.locator(".routeWarning")).toContainText("费用都可能更高");
  await expect(winner).toContainText("东海模型");
  await page.getByRole("button", { name: "核对可用报价" }).click();
  await expect(winner).toContainText("南星模型");
  await expect(page.locator(".routeSkips")).toContainText(
    "北辰算力 · 暂无可用线路",
  );
  await expect(page.locator(".routeSkips")).toContainText(
    "东海模型 · 目录预检失败",
  );
  await page.getByText("质量优先", { exact: true }).click();
  await expect(page.locator(".compareNotice")).toHaveCount(0);
  expect(paid).toBe(0);
});

test("密钥修订保留旧限制，冲突时保留草稿并刷新，重新核对后才能提交", async ({
  page,
}) => {
  const calls: unknown[] = [];
  const routing = {
    ...policy,
    strategy: "priority",
    providers: ["retired"],
    max_reserve: 12_345,
  };
  await page.route("**/api/data/keys?*", (route) =>
    route.fulfill({
      json: {
        items: [
          {
            id: 33,
            market: true,
            name: calls.length ? "已更新的应用甲" : "应用甲",
            active: true,
            allowed_models: [],
            quota: 123,
            spent: 0,
            held: 0,
            routing,
            routing_revision: calls.length ? 8 : 7,
          },
        ],
        more: false,
      },
    }),
  );
  await page.route("**/api/account/key-models", (route) => {
    calls.push(route.request().postDataJSON());
    if (calls.length === 1)
      return route.fulfill({
        status: 409,
        json: { error: { message: "路由版本已变更，请刷新" } },
      });
    return route.fulfill({ json: { ok: true } });
  });
  await page.goto("/app/#keys");
  await expect(page.locator("tbody")).toContainText("固定 retired");
  await page.getByRole("button", { name: "模型权限" }).click();
  const modal = page.getByRole("dialog");
  await modal.getByRole("button", { name: "高级设置" }).click();
  await expect(modal).toContainText("已退订");
  await modal.getByRole("button", { name: "移除 retired" }).click();
  const submit = modal.locator("button[type=submit]");
  await submit.click();
  await expect(modal.getByRole("alert")).toContainText("请至少选择一家商家");
  await modal.getByLabel("添加商家", { exact: true }).selectOption("north");
  const amount = modal.getByLabel("单次预留上限（元）");
  await expect(amount).toHaveValue("0.012345");
  for (const invalid of ["-1", "0.1234567", "9000000000.000001"]) {
    await amount.fill(invalid);
    await submit.click();
    await expect(modal.getByRole("alert")).toContainText("最多保留六位小数");
  }
  expect(calls).toHaveLength(0);
  await amount.fill("0.080001");
  await modal.getByRole("button", { name: "添加模型规则" }).click();
  await modal.getByLabel("输入单价上限").fill("1.15");
  await modal.getByRole("button", { name: "添加模型规则" }).click();
  await modal.getByLabel("输出单价上限").last().fill("2");
  await checkWidth(page, [320, 390, 900]);
  await submit.click();
  await expect(page.getByText("路由版本已变更，请刷新")).toBeVisible();
  await expect(amount).toHaveValue("0.080001");
  await expect(page.locator("tbody")).toContainText("已更新的应用甲");
  await expect(modal).toContainText("重新打开");
  await expect(submit).toBeDisabled();
  await amount.press("Enter");
  expect(calls).toEqual([
    {
      id: 33,
      models: [],
      routing_revision: 7,
      routing: {
        ...routing,
        providers: ["north"],
        max_reserve: 80_001,
        rules: [
          {
            model: "ts-demo",
            providers: [],
            max_input: 1_150_000,
            max_output: 0,
          },
          {
            model: "ts-second",
            providers: [],
            max_input: 0,
            max_output: 2_000_000,
          },
        ],
      },
    },
  ]);
  // 页面只刷新底层列表，不把新版本静默塞回旧草稿。重新打开时才使用其他标签页的新版本。
  await modal.getByRole("button", { name: "取消", exact: true }).click();
  await page.getByRole("button", { name: "模型权限" }).click();
  await expect(modal).toContainText("已更新的应用甲");
  await modal.getByRole("radio", { name: "平台标准价" }).click();
  await submit.click();
  await expect(modal).toHaveCount(0);
  expect(calls[1]).toEqual({
    id: 33,
    models: [],
    market: false,
    routing_revision: 8,
  });
});

test("切换策略会中止进行中的预检，旧报价不会覆盖新结果", async ({ page }) => {
  let release!: () => void;
  const pending = new Promise<void>((resolve) => {
    release = resolve;
  });
  await page.route("**/api/market/compare", async (route) => {
    const strategy = route.request().postDataJSON().routing?.strategy;
    if (!strategy) await pending;
    await route.fulfill({
      json: strategy
        ? {
            strategy,
            reason: "quality",
            provider: "south",
            price_id: 12,
            maximum: 52_000,
          }
        : {
            strategy: "price",
            reason: "price",
            provider: "north",
            price_id: 11,
            maximum: 28_000,
          },
    });
  });
  await page.goto("/app/#providers");
  const button = page.getByRole("button", { name: "核对可用报价" });
  const started = page.waitForRequest("**/api/market/compare");
  const canceled = page.waitForEvent("requestfailed", (request) =>
    request.url().endsWith("/market/compare"),
  );
  try {
    await button.click();
    await started;
    await expect(
      page.getByRole("button", { name: "创建比价密钥" }),
    ).toBeDisabled();
    await page.getByRole("radio", { name: "质量优先" }).press("Space");
    await canceled;
    await button.click();
    await expect(page.locator(".winner")).toContainText("核对时可用");
  } finally {
    release();
  }
  await expect(page.locator(".winner")).toContainText("南星模型");
});

test("试调和报价详情显示请求发生时的原因，不向客户展示线路编号或管理员入口", async ({
  page,
}) => {
  const headers = {
    "X-Station-Provider": "south",
    "X-Station-Price-Id": "12",
    "X-Station-Strategy": "quality",
    "X-Station-Reason": "bound",
    "X-Request-Id": "req_example",
  };
  await page.route("**/v1/models", (route) =>
    route.fulfill({
      headers: {
        "X-Station-Pricing": "market",
        "X-Station-Strategy": "quality",
        "X-Station-Catalog": "partial",
      },
      json: { data: [{ id: "ts-demo" }] },
    }),
  );
  await page.route("**/v1/responses", (route) =>
    route.fulfill({
      headers,
      json: { status: "completed", id: "example", output: [] },
    }),
  );
  await page.route("**/api/data/requests?*", (route) =>
    route.fulfill({
      json: {
        items: [
          {
            model: "ts-demo",
            provider: "south",
            price_id: 12,
            route_strategy: "quality",
            route_reason: "bound",
            route_id: "private-route",
            multiplier: 10_000,
            state: "settled",
            reserved: 52_000,
            fee: 100,
          },
        ],
        more: false,
      },
    }),
  );
  await page.goto("/app/#playground");
  await expect(page.getByRole("link", { name: "上游调度" })).toHaveCount(0);
  await page.locator("input[type=password]").fill("sk-ts-mock");
  await page.getByRole("button", { name: "查询可用模型" }).click();
  await expect(page.locator(".modelNotice")).toContainText(
    "部分上游目录暂时无法核对",
  );
  await expect(page.locator(".trialForm .note")).toContainText("质量优先");
  await page.getByLabel("输入内容").fill("test");
  await page.getByRole("switch", { name: "流式响应" }).click();
  await page.getByRole("button", { name: "发送并计费" }).click();
  // 清空试调密钥时同时清除对应的计费提示，已提交请求仍展示服务端返回的策略。
  await expect(page.locator(".trialForm .note")).not.toContainText("质量优先");
  await expect(page.locator(".trialResult")).toContainText(
    "质量优先 · 续聊沿用原商家和原线路",
  );
  await page.getByRole("link", { name: "查看使用记录" }).click();
  await page.getByRole("button", { name: "报价 #12" }).click();
  await expect(page.getByRole("dialog")).toContainText("续聊沿用原商家");
  await expect(page.locator("body")).not.toContainText("private-route");
});

// 用量分析只在完整响应下计算耗时。截断与待核可同时出现，不能把历史 502 推断成截断。
test("客户可分辨截断、完整响应和待核，旧记录保留原状态", async ({ page }) => {
  await page.route("**/api/usage?*", (route) =>
    route.fulfill({
      json: {
        items: [
          {
            label: "ts-demo",
            value: "ts-demo",
            calls: 4,
            completed: 0,
            limited: 2,
            unresolved: 1,
            average_ms: null,
            fee: "120",
            input: "200",
            cached: "160",
            output: "20",
          },
        ],
      },
    }),
  );
  const item = {
    model: "ts-demo",
    price_id: 12,
    multiplier: 10000,
    status: 200,
    limited: true,
    reserved: 2034,
    input: 100,
    cached: 80,
    output: 10,
    state: "settled",
    fee: 60,
  };
  await page.route("**/api/data/requests?*", (route) =>
    route.fulfill({
      json: {
        items: [
          { ...item, id: "req_partial" },
          { ...item, id: "req_closed", status: 499 },
          {
            ...item,
            id: "req_wait",
            state: "review",
            fee: 0,
            input: null,
            cached: null,
            output: null,
          },
          {
            model: "ts-demo",
            id: "req_old",
            status: 502,
            state: "released",
            fee: 0,
          },
        ],
        more: false,
      },
    }),
  );
  await page.goto("/app/#usage");
  const line = page.getByRole("row").filter({ hasText: "ts-demo" });
  await expect(line).toContainText("0 / 4");
  await expect(line).toContainText("已截断 2 次");
  await expect(line.locator('[data-label="平均耗时"]')).toHaveText("—");
  await line.getByRole("link", { name: "查看记录" }).click();
  const paid = page.getByRole("row").filter({ hasText: "req_partial" });
  await expect(paid).toContainText("200 · 已截断");
  await expect(paid).toContainText("已结算");
  const waiting = page.getByRole("row").filter({ hasText: "req_wait" });
  await expect(waiting).toContainText("200 · 已截断");
  await expect(waiting).toContainText("待核");
  const closed = page.getByRole("row").filter({ hasText: "req_closed" });
  await expect(closed).toContainText("499 · 交付中断");
  await expect(closed).toContainText("已结算");
  const old = page.getByRole("row").filter({ hasText: "req_old" });
  await expect(old).toContainText("502");
  await expect(old).not.toContainText("已截断");
  await paid.getByRole("button", { name: "报价 #12" }).click();
  await expect(page.getByRole("dialog")).toContainText("200 · 已截断");
});

test("运营请求表可查线路和选路快照，扩展的内部字段不会自动显示", async ({
  page,
}) => {
  await page.route("**/api/me", (route) =>
    route.fulfill({
      json: { user: { admin: true, email: "ops@example.test" } },
    }),
  );
  await page.route("**/api/admin/data/requests?*", (route) =>
    route.fulfill({
      json: {
        items: [
          {
            id: "req_demo",
            model: "ts-demo",
            provider: "north",
            route_id: "north-b",
            route_strategy: "price",
            route_reason: "fallback",
            route_switched: true,
            route_ok: null,
            status: 200,
            limited: true,
            state: "settled",
            route_revision: 3,
            route_generation: 1,
            internal_hint: "private-marker",
          },
        ],
        more: false,
      },
    }),
  );
  await page.goto("/app/#admin/requests");
  const table = page.getByRole("table");
  await expect(table).toContainText("north-b");
  await expect(table).toContainText("价格优先");
  await expect(table).toContainText("预检后切换线路或商家");
  await expect(table).toContainText("200 · 已截断");
  await expect(table).toContainText("已结算");
  await expect(table).not.toContainText("private-marker");
});

test("缺少型号会跳过，停用或冷却仍须授权，普通与 Compact 分别核对", async ({
  page,
}) => {
  // 普通目录中 north 明确缺型号，因此应直接选 east。Compact 再遇到 east 冷却，
  // 默认必须停下，只有开启切换后才能改用价格更高的 south。
  let allMissing = false;
  await page.route("**/api/market", (route) =>
    route.fulfill({
      json: {
        providers,
        offers: offers.map((p) => ({
          ...p,
          availability: p.provider === "north" ? "missing" : "available",
          available: p.provider !== "north",
          compact_availability:
            allMissing || p.provider === "north"
              ? "missing"
              : p.provider === "east"
                ? "unavailable"
                : "available",
          compact_available:
            !allMissing && !["north", "east"].includes(p.provider),
        })),
      },
    }),
  );
  await page.goto("/app/#providers");
  const winner = page.locator(".winner");
  const create = page.getByRole("button", { name: "创建比价密钥" });
  await expect(winner).toContainText("东海模型");
  await expect(create).toBeEnabled();
  await expect(
    page.getByRole("row").filter({ hasText: "北辰算力" }),
  ).toContainText("线路不支持该模型或接口");
  await page.getByRole("switch", { name: "仅比较 Compact" }).click();
  await expect(winner).toContainText("未允许切换");
  await expect(create).toBeDisabled();
  await page.getByRole("button", { name: "高级设置" }).click();
  await page.getByRole("switch", { name: "预检故障时切换商家" }).click();
  await expect(winner).toContainText("南星模型");
  allMissing = true;
  await page.getByRole("button", { name: "刷新工作区" }).click();
  await expect(winner).toContainText("没有线路支持当前模型或接口");
  await expect(create).toBeDisabled();
  // 免费核对允许读取最新配置。即使本地快照已过期，也应信任服务端确认的原报价。
  await page.route("**/api/market/compare", (route) =>
    route.fulfill({
      json: {
        provider: "north",
        price_id: 11,
        maximum: 28_000,
        strategy: "price",
        reason: "price",
        skipped: [],
      },
    }),
  );
  await page.getByRole("button", { name: "核对可用报价" }).click();
  await expect(winner).toContainText("北辰算力");
  await expect(create).toBeEnabled();
});

for (const perModel of [false, true]) {
  test(
    (perModel ? "模型规则" : "密钥范围") +
      "中的商家已退订时阻止创建，重新订阅可继续使用原草稿",
    async ({ page }) => {
      // 草稿只允许 north、south。退订 north 后，仍有 south 可选，但保存原名单会被服务端拒绝。
      // 即使高级设置已折叠，也必须解释原因并保留原名单，不能把付费范围悄悄放宽。
      let subscribed = true;
      await page.route("**/api/market", (route) =>
        route.fulfill({
          json: {
            providers: providers.map((v) =>
              v.id === "north" ? { ...v, subscribed } : v,
            ),
            offers,
          },
        }),
      );
      await page.route("**/api/subscriptions", (route) => {
        subscribed = route.request().postDataJSON().subscribed;
        return route.fulfill({ json: { ok: true } });
      });
      await page.goto("/app/#providers");
      await page.getByRole("button", { name: "高级设置" }).click();
      if (perModel)
        await page.getByRole("button", { name: "添加模型规则" }).click();
      const scope = page.locator(perModel ? ".routeRule" : ".routeSettings");
      await scope.getByRole("radio", { name: "指定商家" }).click();
      const pick = scope.getByRole("combobox", { name: /添加商家$/ });
      await pick.selectOption("north");
      await pick.selectOption("south");
      await page.getByRole("button", { name: "收起高级设置" }).click();
      const create = page.getByRole("button", { name: "创建比价密钥" });
      const verify = page.getByRole("button", { name: "核对可用报价" });
      const north = page.getByRole("article", { name: "北辰算力" });
      const confirm = page.getByRole("dialog").locator("button[type=submit]");
      await expect(create).toBeEnabled();
      await north.getByRole("button", { name: "取消订阅" }).click();
      await confirm.click();
      const problem = page.locator('.routeSettings [role="alert"]');
      await expect(problem).toContainText("north 已退订");
      await expect(create).toBeDisabled();
      await expect(verify).toBeDisabled();
      await north
        .getByRole("button", { name: "订阅商家", exact: true })
        .click();
      await confirm.click();
      await expect(problem).toHaveCount(0);
      await expect(create).toBeEnabled();
      await expect(verify).toBeEnabled();
      await page.getByRole("button", { name: "高级设置" }).click();
      await expect(scope.getByRole("listitem")).toHaveCount(2);
    },
  );
}
