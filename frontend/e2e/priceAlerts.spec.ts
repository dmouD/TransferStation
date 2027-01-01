/** 低价上架提醒使用虚构的站内消息和隔离会话。浏览器只操作本地页面，
 * 设置、收件和冲突全部由拦截器响应，禁止访问真实邮箱、订阅商家或调用模型。
 */
import { expect, test } from "@playwright/test";

const path = "/api/price-alerts";
const fresh = { enabled: false, email: false, revision: 0, items: [] };
const quote = {
  price_id: 17,
  provider: "north",
  name: "北辰算力",
  model: "lab/atlas-2.3",
  current: true,
  reserve: 3456,
  previous: 1000000,
  context_limit: 200000,
  output_limit: 4000,
  created: "2026-06-01T18:26:28Z",
};

test.beforeEach(async ({ page }) => {
  await page.route("**/v1/**", (route) => route.abort());
  await page.route("**/api/**", (route) => route.abort());
  await page.route("**/api/me", (route) =>
    route.fulfill({
      json: {
        user: { id: 1, admin: false, email: "demo@example.test" },
      },
    }),
  );
  await page.route("**/api/public", (route) =>
    route.fulfill({
      json: { settings: { site: "TransferStation" }, prices: [] },
    }),
  );
});

test("站内先开启才能自选邮件，键盘关闭站内会同时撤销邮件，不提交其他授权", async ({
  page,
}) => {
  const attempts: string[] = [];
  const writes: unknown[] = [];
  let data: {
    enabled: boolean;
    email: boolean;
    revision: number;
    items: never[];
  } = fresh;
  page.on("request", (req) => {
    const url = new URL(req.url());
    if (
      url.pathname.startsWith("/v1/") ||
      (req.method() === "POST" && url.pathname !== path)
    )
      attempts.push(url.pathname);
  });
  await page.route("**" + path, async (route) => {
    if (route.request().method() === "POST") {
      const body = route.request().postDataJSON();
      writes.push(body);
      data = {
        ...data,
        enabled: body.enabled,
        email: body.email,
        revision: data.revision + 1,
      };
    }
    await route.fulfill({ json: data });
  });
  await page.goto("/app/#alerts");
  const station = page.getByRole("switch", { name: "站内提醒" });
  const mail = page.getByRole("switch", { name: "邮件摘要" });
  await expect(
    page.getByRole("heading", { name: "低价提醒", exact: true }),
  ).toBeVisible();
  await expect(page.getByText("站内提醒尚未开启")).toBeVisible();
  await expect(mail).toBeDisabled();
  await expect(station).not.toBeChecked();
  await expect(page.getByText(/上次实际可售的同规格报价/)).toContainText(
    "同一版本只提醒一次",
  );
  await expect(
    page.getByRole("link", { name: "浏览模型广场" }),
  ).toHaveAttribute("href", "/models/");
  await station.focus();
  await station.press("Space");
  await expect(mail).toBeEnabled();
  await expect(station).toBeChecked();
  await expect(page.getByText("暂时没有新的低价提醒")).toBeVisible();
  await mail.click();
  await expect(mail).toBeChecked();
  await station.click();
  await expect(station).not.toBeChecked();
  await expect(mail).not.toBeChecked();
  await expect(mail).toBeDisabled();
  expect(writes).toEqual([
    { enabled: true, email: false, revision: 0 },
    { enabled: true, email: true, revision: 1 },
    { enabled: false, email: false, revision: 2 },
  ]);
  expect(attempts).toEqual([]);
});

test("提醒只显示整笔预留，区分原版本和最新报价，窄屏与深色下可读长型号", async ({
  page,
}) => {
  const long = "lab/" + "atlas-v2".repeat(15);
  const rows = [
    quote,
    {
      ...quote,
      model: long,
      price_id: 16,
      current: false,
      name: "north".repeat(9),
      reserve: 1,
      previous: 9000000000000000,
    },
  ];
  await page.route("**" + path, (route) =>
    route.fulfill({
      json: { enabled: false, email: false, revision: 5, items: rows },
    }),
  );
  await page.emulateMedia({ reducedMotion: "reduce" });
  await page.setViewportSize({ width: 390, height: 812 });
  await page.goto("/app/#alerts");
  await page.getByRole("button", { name: "切换主题", exact: true }).click();
  await expect(page.locator("html")).toHaveAttribute("data-theme", "dark");
  const first = page.getByRole("listitem").filter({ hasText: quote.model });
  await expect(first).toContainText("此版本在售");
  await expect(first).toContainText("¥0.003456");
  await expect(first).toContainText("此前最低预留 ¥1.00");
  await expect(first).toContainText("2026/06/02 02:26");
  await expect(
    first.getByRole("link", { name: "查看最新报价" }),
  ).toHaveAttribute("href", "/models/?model=lab%2Fatlas-2.3");
  const prior = page.getByRole("listitem").filter({ hasText: long });
  await expect(prior).toContainText("此版本当前不可售");
  await expect(prior).toContainText("¥0.000001");
  await expect(prior).toContainText("¥9000000000.00");
  await expect(page.getByText(/最低预留不保证实付最低/)).toBeVisible();
  for (const width of [320, 390, 841, 1000, 1440]) {
    await page.setViewportSize({ width, height: 880 });
    expect(
      await page.evaluate(() => document.documentElement.scrollWidth),
    ).toBeLessThanOrEqual(width);
  }
});

test("读取异常可重试，设置冲突后只重新读取，不重放旧页面的开启请求", async ({
  page,
}) => {
  let reads = 0,
    writes = 0;
  await page.route("**" + path, async (route) => {
    if (route.request().method() === "POST") {
      writes++;
      return route.fulfill({
        status: 409,
        json: { error: { message: "设置已修改" } },
      });
    }
    reads++;
    if (reads === 1) return route.fulfill({ status: 503, json: {} });
    return route.fulfill({
      json: reads === 2 ? fresh : { ...fresh, revision: 3, items: [quote] },
    });
  });
  await page.goto("/app/#alerts");
  await page
    .getByRole("button", { name: "低价提醒读取失败，重新加载" })
    .click();
  const station = page.getByRole("switch", { name: "站内提醒" });
  await station.click();
  await expect(
    page.getByText("提醒设置已在别处修改，已重新读取。"),
  ).toBeVisible();
  await expect(page.getByText(quote.model)).toBeVisible();
  await expect(station).not.toBeChecked();
  expect([reads, writes]).toEqual([3, 1]);
});

test("保存等待期间不能重复提交，切到其他页面后迟到的提醒不能重新显示", async ({
  page,
}) => {
  let release!: () => void;
  const gate = new Promise<void>((resolve) => {
    release = resolve;
  });
  let writes = 0;
  await page.route("**" + path, async (route) => {
    if (route.request().method() === "GET")
      return route.fulfill({ json: fresh });
    writes++;
    await gate;
    return route.fulfill({
      json: { enabled: true, email: false, revision: 1, items: [quote] },
    });
  });
  await page.goto("/app/#alerts");
  const station = page.getByRole("switch", { name: "站内提醒" });
  const cancelled = page.waitForEvent(
    "requestfailed",
    (r) => r.method() === "POST" && r.url().endsWith(path),
  );
  try {
    await station.click();
    await expect.poll(() => writes).toBe(1);
    await expect(station).toBeDisabled();
    await expect(station).not.toBeChecked();
    await page.getByRole("link", { name: "个人设置" }).click();
    await expect(page.getByRole("heading", { name: "个人设置" })).toBeVisible();
  } finally {
    release();
  }
  await cancelled;
  await expect(page.getByRole("button", { name: "调整提醒" })).toBeVisible();
  await expect(page.getByText(quote.model)).toHaveCount(0);
  expect(writes).toBe(1);
});

test("保存超时只读回一次，核对也超时时提供手工重读并保留历史", async ({
  page,
}) => {
  await page.clock.install();
  let release!: () => void;
  const paused = new Promise<void>((resolve) => {
    release = resolve;
  });
  const methods: string[] = [];
  let saved = { ...fresh, items: [quote] };
  await page.route("**" + path, async (route) => {
    const method = route.request().method();
    methods.push(method);
    if (method === "POST") {
      const { enabled, email, revision } = route.request().postDataJSON();
      saved = { ...saved, enabled, email, revision: revision + 1 };
      // 第一次设置已写入，但代理未返回。第二次代理只返回通用成功标记，不能当作最新收件箱。
      if (saved.revision === 1) await paused;
      else return route.fulfill({ json: { ok: true } });
    } else if (methods.length === 5) {
      await paused;
    }
    return route.fulfill({ json: saved });
  });
  await page.goto("/app/#alerts");
  const station = page.getByRole("switch", { name: "站内提醒" });
  const mail = page.getByRole("switch", { name: "邮件摘要" });
  try {
    await station.click();
    await expect.poll(() => methods.length).toBe(2);
    await page.clock.fastForward(31_000);
    await expect(
      page.getByText("保存结果未确认，已重新读取当前设置。"),
    ).toBeVisible();
    await expect(station).toBeChecked();
    await expect(mail).toBeEnabled();
    await mail.click();
    await expect.poll(() => methods.length).toBe(5);
    await page.clock.fastForward(31_000);
    await expect(
      page.getByText("保存结果未确认，请重新加载后核对提醒设置。"),
    ).toBeVisible();
    await page
      .getByRole("button", { name: "低价提醒读取失败，重新加载" })
      .click();
    await expect(mail).toBeChecked();
    await expect(page.getByRole("listitem")).toContainText(quote.model);
  } finally {
    release();
  }
  expect(methods).toEqual(["GET", "POST", "GET", "POST", "GET", "GET"]);
});

test("仅已开启的工作区轻量复查，确认旧提醒不会勾掉在途的新消息", async ({
  page,
}) => {
  await page.clock.install();
  const inbox = {
    enabled: true,
    email: false,
    revision: 2,
    items: [{ ...quote, unread: true }],
  };
  let enabled = false,
    checks = 0,
    feeds = 0;
  await page.route("**/api/me", (r) =>
    r.fulfill({
      json: {
        user: {
          id: 1,
          admin: false,
          email: "demo@example.test",
          alerts_enabled: enabled,
          alerts_unread: false,
          balance: 0,
          held: 0,
          low_balance: 0,
        },
        stats: [],
      },
    }),
  );
  await page.route("**/api/price-alerts/status", (r) => {
    checks++;
    return r.fulfill({ json: { alerts_enabled: true, alerts_unread: true } });
  });
  await page.route("**/api/price-alerts", (r) => {
    feeds++;
    return r.fulfill({ json: inbox });
  });
  const marked: number[] = [];
  await page.route("**/api/price-alerts/read", (r) => {
    expect(r.request().method()).toBe("POST");
    const id = r.request().postDataJSON().price_id;
    marked.push(id);
    inbox.items.forEach((row) => {
      if (row.price_id <= id) row.unread = false;
    });
    if (id === 17)
      inbox.items.unshift({
        ...quote,
        model: "ts-new",
        price_id: 18,
        unread: true,
      });
    return r.fulfill({ json: inbox });
  });
  await page.setViewportSize({ width: 360, height: 812 });
  await page.goto("/app/#profile");
  const refresh = page.getByRole("button", { name: "刷新工作区" });
  const bell = page.getByRole("link", { name: "查看未读低价提醒" });
  await expect(refresh).toBeVisible();
  await page.clock.fastForward(61_000);
  expect(checks).toBe(0);
  enabled = true;
  const updated = page.waitForResponse("**/api/me");
  await refresh.click();
  await updated;
  await expect(refresh).toBeEnabled();
  await page.clock.fastForward(61_000);
  await expect(bell).toBeVisible();
  expect(checks).toBe(1);
  expect(feeds).toBe(0);
  expect(
    await page.evaluate(() => document.documentElement.scrollWidth),
  ).toBeLessThanOrEqual(360);
  await bell.click();
  const mark = page.getByRole("button", { name: "全部标为已读" });
  await mark.click();
  await expect(
    page.getByRole("listitem").filter({ hasText: "ts-new" }),
  ).toContainText("未读");
  await expect(
    page.getByRole("listitem").filter({ hasText: quote.model }),
  ).not.toContainText("未读");
  await mark.click();
  await expect(mark).toHaveCount(0);
  expect(marked).toEqual([17, 18]);
  await page.clock.fastForward(61_000);
  expect(checks).toBe(1);
  await page.goBack();
  await expect(refresh).toBeVisible();
  await expect(bell).toHaveCount(0);
});
