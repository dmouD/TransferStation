/** 独立模型广场只用本机虚构目录和内存剪贴板。区分上架、线路可用与客户真正获准调用的范围，
 * 不访问真实商家、登录账户或付费接口。
 */
import { expect, test } from "@playwright/test";

const settings = { site: "TransferStation" };
const base = {
  model: "group/demo-M",
  input: 3000000,
  cached: 0,
  output: 9000000,
  context_limit: 131072,
  output_limit: 4096,
  compact: true,
};
const price = { ...base, protocols: ["responses"], available: true };
// 两家分别有输入、输出优势。切换协议后仍必须显示同一家整组报价，不能按列拼出不存在的价格。
const offers = [
  {
    ...base,
    name: "星港",
    provider: "north",
    protocols: ["messages"],
    available: true,
    input: 1000000,
    cached: 1,
    output: 12000000,
  },
  {
    ...base,
    name: "溪桥",
    provider: "south",
    protocols: ["chat"],
    available: true,
    input: 8000000,
    cached: 250000,
    output: 2000000,
  },
];

test.beforeEach(async ({ page }) => {
  await page.route("**/api/me", (route) =>
    route.fulfill({ status: 401, json: {} }),
  );
});

test("模型广场按准确型号聚合来源，协议和商家交叉筛选，复制与接入保留原 ID", async ({
  page,
}) => {
  const requests: string[] = [];
  await page.route("**/api/public*", (route) => {
    requests.push(new URL(route.request().url()).search);
    return route.fulfill({ json: { settings, prices: [price], offers } });
  });
  await page.route("**/v1/**", (route) => {
    requests.push("发生了不应有的模型请求");
    return route.abort();
  });
  await page.addInitScript(() => {
    let copied = "";
    Object.defineProperty(navigator, "clipboard", {
      value: {
        async writeText(text: string) {
          copied = text;
        },
        async readText() {
          return copied;
        },
      },
    });
  });
  await page.goto("/models/");
  const showcase = page.locator("#showcase");
  const card = showcase.getByRole("article", { name: base.model });
  await expect(showcase.getByRole("status")).toHaveText("共 1 个模型");
  await expect(card).toContainText("2 家商家");
  await expect(card).toContainText("上下文 131,072");
  await expect(card).toContainText("输出上限 4,096");
  await expect(card).toContainText("Compact");
  await expect(card.locator("dd")).toHaveText(["¥3.00", "¥0.00", "¥9.00"]);
  await card
    .getByRole("button", { name: "复制模型 ID " + base.model })
    .press("Enter");
  await expect(card.getByText("已复制")).toBeVisible();
  expect(await page.evaluate(() => navigator.clipboard.readText())).toBe(
    base.model,
  );

  const messages = showcase.getByRole("button", { name: "Messages" });
  await messages.press("Space");
  await expect(messages).toHaveAttribute("aria-pressed", "true");
  await expect(card).toContainText("星港");
  await expect(card).not.toContainText("Compact");
  await expect(card.locator("dd")).toHaveText(["¥1.00", "¥0.000001", "¥12.00"]);
  const query = "?model=group%2Fdemo-M";
  await expect(card.getByRole("link", { name: "试调" })).toHaveAttribute(
    "href",
    "/app/#playground" + query + "&protocol=messages",
  );
  const search = showcase.getByRole("searchbox");
  await search.fill(" SoUTH ");
  await expect(showcase.getByRole("status")).toHaveText("共 0 个模型");
  await showcase.getByRole("button", { name: "Chat Completions" }).click();
  await expect(card).toContainText("溪桥");
  await expect(card.locator("dd")).toHaveText(["¥8.00", "¥0.25", "¥2.00"]);
  const open = card.getByRole("button", { name: "报价与接入" });
  await open.press("Enter");
  const dialog = page.getByRole("dialog", { name: base.model + " 报价与接入" });
  const rows = dialog.getByRole("listitem");
  await expect(rows).toHaveCount(3);
  await expect(rows.filter({ hasText: "星港" }).locator("dd")).toHaveText([
    "¥1.00",
    "¥0.000001",
    "¥12.00",
  ]);
  for (const [name, path] of [
    ["Codex", "/guide/codex/"],
    ["Claude Code", "/guide/claude-code/"],
    ["OpenCode", "/guide/opencode/"],
  ]) {
    await expect(dialog.getByRole("link", { name })).toHaveAttribute(
      "href",
      path + query,
    );
  }
  await expect(dialog.getByRole("link", { name: "商家市场" })).toHaveAttribute(
    "href",
    "/app/#providers" + query + "&protocol=chat",
  );
  await page.keyboard.press("Escape");
  await expect(dialog).toHaveCount(0);
  await expect(open).toBeFocused();
  expect(requests).toEqual(["?showcase=1"]);
});

test("平台没有可用线路时选择可用商家，停用报价只作展示且不能试调", async ({
  page,
}) => {
  const offline = { protocols: [], available: false };
  await page.route("**/api/public*", (route) =>
    route.fulfill({
      json: {
        settings,
        prices: [{ ...base, ...offline }],
        offers: [{ ...offers[0], ...offline }, offers[1]],
      },
    }),
  );
  await page.goto("/models/");
  const showcase = page.locator("#showcase");
  const card = showcase.getByRole("article");
  await expect(card).toContainText("溪桥");
  await expect(card.getByRole("link", { name: "试调" })).toHaveAttribute(
    "href",
    /&protocol=chat$/,
  );
  await card.getByRole("button", { name: "报价与接入" }).click();
  const dialog = page.getByRole("dialog");
  await expect(dialog.getByRole("link", { name: "商家市场" })).toHaveAttribute(
    "href",
    /&protocol=chat$/,
  );
  await dialog.getByRole("button", { name: "关闭详情" }).click();
  await showcase.getByRole("searchbox").fill("星港");
  await expect(card).toContainText("本地不可用");
  await expect(card.getByRole("link", { name: "试调" })).toHaveCount(0);
  await showcase.getByRole("button", { name: "Messages" }).click();
  await expect(card).toHaveCount(0);
});

test("旧目录只推断 Responses，空协议不补默认线路，搜索与排序覆盖尚未展开的型号", async ({
  page,
}) => {
  const prices = [
    base,
    { ...base, model: "offline", protocols: [], available: false },
    ...Array.from({ length: 6 }, (_, i) => ({
      ...price,
      model: "demo-" + i,
      output: 7000000 - i,
    })),
  ];
  await page.route("**/api/public*", (route) =>
    route.fulfill({ json: { settings, prices } }),
  );
  await page.goto("/models/");
  const showcase = page.locator("#showcase");
  const cards = showcase.getByRole("article");
  await expect(cards).toHaveCount(6);
  await expect(cards.first()).toContainText("已上架");
  await expect(cards.first()).toContainText("Responses");
  await expect(cards.nth(1)).toContainText("本地不可用");
  await expect(cards.nth(1).getByRole("link", { name: "试调" })).toHaveCount(0);
  await showcase.getByRole("button", { name: "查看更多模型" }).press("Enter");
  await expect(cards).toHaveCount(8);
  await expect(cards.nth(6)).toBeFocused();
  await showcase.getByLabel("模型排序").selectOption("output");
  await expect(cards).toHaveCount(6);
  await expect(cards.first()).toContainText("demo-5");
  await showcase.getByRole("button", { name: "Responses" }).click();
  await expect(showcase.getByRole("status")).toHaveText("共 7 个模型");
  await showcase.getByRole("searchbox").fill("GROUP/");
  await expect(cards).toHaveCount(1);
  await expect(cards.first()).toContainText(base.model);
  await showcase.getByRole("button", { name: "Messages" }).click();
  await showcase.getByRole("button", { name: "清除筛选" }).press("Enter");
  await expect(showcase.getByRole("searchbox")).toBeFocused();
  await expect(showcase.getByRole("status")).toHaveText("共 8 个模型");
});

test("窄屏可用键盘查看长型号和商家，减少动态时跳过卡片和对话框动效", async ({
  page,
}) => {
  const model = "lab/" + "very-long-id-".repeat(7);
  const prices = [
    { ...price, model, protocols: ["responses", "messages", "chat"] },
    price,
    { ...price, model: "demo-S" },
  ];
  const merchant = {
    ...offers[0],
    model,
    name: "example".repeat(7),
    input: 8999999999999999,
  };
  await page.route("**/api/public*", (route) =>
    route.fulfill({ json: { settings, prices, offers: [merchant] } }),
  );
  await page.emulateMedia({ reducedMotion: "reduce" });
  await page.setViewportSize({ width: 1280, height: 850 });
  await page.goto("/models/");
  const cards = page.locator("#showcase").getByRole("article");
  await expect(cards).toHaveCount(3);
  expect(
    await cards.evaluateAll(
      (items) =>
        new Set(items.map((item) => item.getBoundingClientRect().top)).size,
    ),
  ).toBe(1);
  await page.getByRole("button", { name: "切换主题" }).press("Enter");
  await expect(page.locator("html")).toHaveAttribute("data-theme", "dark");
  for (const width of [1024, 820, 390, 320]) {
    await page.setViewportSize({ width, height: 780 });
    expect(
      await page.evaluate(() => document.documentElement.scrollWidth),
      "整页宽度 " + width,
    ).toBeLessThanOrEqual(width);
  }
  await expect(cards.first()).toHaveCSS("animation-name", "none");
  await expect(
    cards
      .first()
      .getByRole("button", { name: /复制模型 ID/ })
      .locator("svg"),
  ).toBeVisible();
  await cards
    .first()
    .getByRole("button", { name: "报价与接入" })
    .press("Enter");
  const dialog = page.getByRole("dialog");
  await expect(dialog).toHaveCSS("animation-name", "none");
  await expect(dialog).toContainText("¥8999999999.999999");
  expect(
    await dialog.evaluate(
      (element) => element.scrollWidth - element.clientWidth,
    ),
  ).toBe(0);
  await dialog.getByRole("button", { name: "关闭详情" }).press("Enter");
  await expect(dialog).toHaveCount(0);
});

test("目录离线和未上架均不显示缓存或演示报价，价格说明链接仍可用", async ({
  page,
}) => {
  let offline = false;
  await page.route("**/api/public*", (route) =>
    route.fulfill(
      offline ? { status: 503, json: {} } : { json: { settings, prices: [] } },
    ),
  );
  await page.goto("/models/");
  const showcase = page.locator("#showcase");
  await expect(showcase.getByRole("status")).toContainText("暂未上架");
  offline = true;
  await page.reload();
  await expect(showcase.getByRole("status")).toContainText("暂时无法读取");
  await expect(showcase.getByRole("article")).toHaveCount(0);
  await expect(
    showcase.getByRole("link", { name: "价格试算" }),
  ).toHaveAttribute("href", "/prices/");
});

test("从广场实际进入教程、试调和商家市场，非首项的完整型号与协议保持一致", async ({
  page,
}) => {
  // 用不同的目录首项捕获丢失型号后静默改选，页面跳转本身不应查询或调用模型接口。
  const first = { ...base, model: "first" };
  const paid: string[] = [];
  await page.route("**/v1/**", (route) => {
    paid.push(route.request().method());
    return route.abort();
  });
  await page.route("**/api/me", (route) =>
    route.fulfill({
      json: {
        user: { admin: false, id: 1, email: "demo@example.test" },
      },
    }),
  );
  await page.route("**/api/public*", (route) =>
    route.fulfill({ json: { settings, prices: [first, price], offers } }),
  );
  await page.route("**/api/market", (route) =>
    route.fulfill({
      json: {
        providers: [{ id: "north", name: "星港", active: true }],
        offers: [
          { ...first, id: 1, provider: "north" },
          { ...offers[0], id: 2 },
        ],
      },
    }),
  );
  const showcase = page.locator("#showcase");
  const card = showcase.getByRole("article", { name: base.model });
  const marketModel = page.getByRole("combobox", { name: "模型", exact: true });
  const marketProtocol = page.getByRole("combobox", { name: "入口协议" });
  await page.goto("/models/");
  await card.getByRole("button", { name: "报价与接入" }).click();
  await page
    .getByRole("dialog")
    .getByRole("link", { name: "Claude Code" })
    .click();
  await expect(page.getByLabel("示例模型")).toHaveValue(base.model);
  await expect(page.locator("pre")).toContainText(base.model);
  await page.goto("/models/");
  await showcase.getByRole("button", { name: "Messages" }).click();
  await card.getByRole("link", { name: "试调" }).click();
  await expect(page.locator(".trialForm select")).toHaveValue(base.model);
  await expect(page.locator(".trialProtocol")).toContainText("/v1/messages");
  await page.getByRole("link", { name: "查看商家报价" }).click();
  await expect(marketModel).toHaveValue(base.model);
  await expect(marketProtocol).toHaveValue("messages");
  await page.goto("/models/");
  await showcase.getByRole("button", { name: "Chat Completions" }).click();
  await card.getByRole("button", { name: "报价与接入" }).click();
  await page
    .getByRole("dialog")
    .getByRole("link", { name: "商家市场" })
    .click();
  await expect(marketModel).toHaveValue(base.model);
  await expect(marketProtocol).toHaveValue("chat");
  // 从工作区重新浏览公开目录不会卸载比价表单，也不会把客户输入附在链接里。
  const gallery = page.getByRole("link", { name: "模型广场", exact: true });
  await expect(gallery).toHaveAttribute("href", "/models/");
  await expect(gallery).toHaveAttribute("target", "_blank");
  await expect(gallery).toHaveAttribute("rel", "noopener noreferrer");
  expect(paid).toHaveLength(0);
});

test("按来源、价格、商家和规格比较，刷新后可分享包含斜杠的型号详情", async ({
  page,
}) => {
  const lookups: string[] = [];
  await page.route("**/api/public*", (route) => {
    lookups.push(new URL(route.request().url()).search);
    return route.fulfill({
      json: { settings, prices: [price, { ...price, model: "solo" }], offers },
    });
  });
  await page.setViewportSize({ width: 1360, height: 820 });
  await page.goto("/models/");
  const grid = page.locator("#showcase");
  await expect(grid.getByRole("heading", { level: 1 })).toHaveText("模型广场");
  await grid.getByRole("button", { name: "商家报价", exact: true }).click();
  const card = grid.getByRole("article");
  await expect(card).toHaveCount(1);
  await grid.getByLabel("模型排序").selectOption("output");
  await expect(card).toContainText("溪桥");
  await expect(card.locator("dd")).toHaveText(["¥8.00", "¥0.25", "¥2.00"]);
  await grid.getByLabel("筛选商家").selectOption("north");
  await expect(card).toContainText("星港");
  await grid.getByLabel("支持 Compact").check();
  await expect(card).toHaveCount(0);
  await grid.getByRole("button", { name: "平台标准价", exact: true }).click();
  await expect(card).toHaveCount(2);
  await expect(grid.getByLabel("筛选商家")).toHaveValue("");
  await grid.getByLabel("上下文长度").selectOption("256000");
  await expect(card).toHaveCount(0);
  await grid.getByRole("button", { name: "重置", exact: true }).click();
  await grid.getByRole("button", { name: "列表视图" }).click();
  await expect(grid.locator(".showcaseGrid")).toHaveAttribute(
    "data-view",
    "list",
  );
  await card
    .first()
    .getByRole("button", { name: base.model, exact: true })
    .click();
  await expect(page).toHaveURL(/\/models\/\?model=group%2Fdemo-M$/);
  const dialog = page.getByRole("dialog");
  await expect(dialog).toContainText(base.model);
  await page.goBack();
  await expect(dialog).toHaveCount(0);
  await page.goForward();
  await expect(dialog).toBeVisible();
  expect(lookups).toEqual(["?showcase=1"]);
  await page.reload();
  await expect(dialog).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(page).toHaveURL(/\/models\/$/);
  await page.goto("/models/?model=unknown");
  await expect(page.getByRole("alert")).toContainText("下架");
  await expect(dialog).toHaveCount(0);
});

test("手机折叠筛选只保留本地可用项，切换列表不丢失已选条件", async ({
  page,
}) => {
  await page.route("**/api/public*", (route) =>
    route.fulfill({
      json: {
        settings,
        prices: [
          price,
          { ...price, model: "offline", available: false, protocols: [] },
        ],
        offers,
      },
    }),
  );
  await page.setViewportSize({ width: 375, height: 800 });
  await page.goto("/models/");
  const main = page.locator("#showcase");
  await main.getByRole("button", { name: "更多筛选" }).click();
  await main.getByLabel("仅本地可用").check();
  await main.getByLabel("上下文长度").selectOption("128000");
  await main.getByRole("button", { name: /更多筛选/ }).click();
  await main.getByRole("button", { name: "列表视图" }).click();
  await expect(main.getByRole("status")).toHaveText("共 1 个模型");
  await expect(main.getByRole("article")).toHaveCount(1);
  await page.setViewportSize({ width: 320, height: 780 });
  await main.getByRole("button", { name: /更多筛选/ }).click();
  await expect(main.getByLabel("仅本地可用")).toBeChecked();
  expect(
    await page.evaluate(() => document.documentElement.scrollWidth),
  ).toBeLessThanOrEqual(320);
});
