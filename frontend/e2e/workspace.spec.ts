/** 工作区回归只使用回环站点和虚构会话。通过手动阻塞接口复现切页、重复操作及迟到响应。 */
import { expect, test, type Locator } from "@playwright/test";
import { recordPagination } from "../src/api";

const operator = {
  user: {
    id: 12,
    admin: true,
    email: "operator@example.test",
    balance: 0,
    held: 0,
    rpm: 10,
    concurrency: 1,
  },
  stats: [{ day: "06-01", calls: 1, tokens: 0, cached: 0, fee: 0 }],
};

// 直接验证共用分页边界，无需连续发出 1000 次列表请求。
test("通用表格、报价和入驻审核最多查看 1000 页，按可用的筛选条件给出提示", () => {
  expect(recordPagination(999, true)).toEqual({ canAdvance: true, notice: "" });
  expect(recordPagination(1000, false)).toEqual({
    canAdvance: false,
    notice: "",
  });
  expect(recordPagination(1000, true, "search")).toEqual({
    canAdvance: false,
    notice: expect.stringContaining("缩小搜索范围"),
  });
  expect(recordPagination(1000, true, "status")).toEqual({
    canAdvance: false,
    notice: expect.stringContaining("按报价状态筛选"),
  });
  // 商家历史和运营入驻审核没有关键词搜索，也无法缩小到比单个状态更小的范围。
  const limited = recordPagination(1000, true);
  expect(limited.canAdvance).toBe(false);
  expect(limited.notice).toContain("前 1000 页");
  expect(limited.notice).not.toMatch(/搜索|筛选/);
});

/** 在本轮事件结束前重复触发操作，覆盖仅禁用下一帧按钮无法保证的同步重入。 */
async function clickTwice(button: Locator) {
  await button.evaluate((node: HTMLButtonElement) => {
    node.click();
    node.click();
  });
}

/** 等操作和页面切换均已发生再放行旧请求。禁止使用固定延时模拟响应顺序。 */
function pause() {
  let resume!: () => void;
  const pending = new Promise<void>((done) => {
    resume = done;
  });
  return { pending, resume };
}

test.beforeEach(async ({ page }) => {
  await page.route("**/api/**", (route) => route.abort());
  await page.route("**/v1/**", (route) => route.abort());
  await page.route("**/api/public", (route) =>
    route.fulfill({
      json: { settings: { site: "TransferStation" }, prices: [] },
    }),
  );
  await page.route("**/api/me", (route) => route.fulfill({ json: operator }));
  await page.route("**/api/admin/data/channel?*", (route) =>
    route.fulfill({
      json: { items: [{ id: "router", active: false }], more: false },
    }),
  );
  await page.route("**/api/data/requests?*", (route) =>
    route.fulfill({ json: { items: [], more: false } }),
  );
});

test("渠道停用、真实零值和缺失项分别展示，恢复服务前说明待发布规则", async ({
  page,
}) => {
  await page.route("**/api/admin/data/settings?*", (route) =>
    route.fulfill({
      json: {
        items: [
          { id: 1, site: "TransferStation", alert_count: 0, announcement: "" },
        ],
        more: false,
      },
    }),
  );
  await page.goto("/app/#admin/channel");
  await expect(page.locator("dl dd")).toHaveText(["router", "否"]);
  await page.getByRole("button", { name: "恢复服务" }).click();
  const dialog = page.getByRole("dialog");
  await expect(dialog).toContainText("原定时间");
  await expect(dialog).toContainText("重新核对");
  await dialog.getByRole("button", { name: "取消" }).click();
  await page.getByRole("link", { name: "系统设置" }).click();
  await expect(page.locator("dl dd")).toHaveText(["TransferStation", "0", "—"]);
});

test("检测中切换工作区会取消目录读取，迟到的模型不会显示在用户端", async ({
  page,
}) => {
  const gate = pause();
  let checks = 0;
  await page.route("**/api/admin/health", async (route) => {
    checks++;
    await gate.pending;
    await route.fulfill({ json: { models: ["internal-late"] } });
  });
  await page.goto("/app/#admin/channel");
  const testButton = page.getByRole("button", { name: "测试上游连接" });
  const started = page.waitForRequest("**/api/admin/health");
  const canceled = page.waitForEvent("requestfailed", {
    predicate: (r) => r.url().endsWith("/api/admin/health"),
    timeout: 5000,
  });
  try {
    await clickTwice(testButton);
    await started;
    await page.getByRole("link", { name: "返回用户端" }).click();
    await canceled;
    await expect(page.getByText("调用明细")).toBeVisible();
  } finally {
    gate.resume();
  }
  expect(checks).toBe(1);
  await expect(page.getByRole("dialog")).toHaveCount(0);
  await expect(page.locator("body")).not.toContainText("internal-late");
});

test("已打开的目录弹窗跟随管理页销毁，身份失效后不残留模型", async ({
  page,
}) => {
  await page.route("**/api/admin/health", (route) =>
    route.fulfill({ json: { models: ["internal-demo"] } }),
  );
  await page.goto("/app/#admin/channel");
  const button = page.getByRole("button", { name: "测试上游连接" });
  const modal = page.getByRole("dialog");
  await button.click();
  await expect(modal).toContainText("internal-demo");
  // 弹窗打开时使用浏览器导航，任何已挂载的旧工作区弹窗都应清理。
  await page.evaluate(() => {
    location.hash = "overview";
  });
  await expect(page.getByText("调用明细")).toBeVisible();
  await expect(modal).toHaveCount(0);
  await page.goBack();
  await button.click();
  await expect(modal).toContainText("internal-demo");
  await page.evaluate(() => window.dispatchEvent(new Event("expired")));
  await expect(modal.getByRole("heading", { name: "登录" })).toBeVisible();
  await expect(modal).toHaveCount(1);
  await expect(page.locator("body")).not.toContainText("internal-demo");
});

test("核对商家目录只使用对应商家编号，切回客户工作区即关闭", async ({
  page,
}) => {
  const requests: unknown[] = [];
  await page.route("**/api/admin/market", (r) =>
    r.fulfill({
      json: {
        providers: [
          { id: "north", name: "北辰", active: true, configured: true },
        ],
        offers: [],
      },
    }),
  );
  await page.route("**/api/admin/health", (r) => {
    requests.push(r.request().postDataJSON());
    return r.fulfill({ json: { models: ["internal-north"] } });
  });
  await page.goto("/app/#admin/providers");
  await clickTwice(page.getByRole("button", { name: "核对目录" }));
  const dialog = page.getByRole("dialog");
  await expect(dialog).toContainText("北辰 · 上游可用模型");
  await expect(dialog).toContainText("internal-north");
  expect(requests).toEqual([{ provider: "north" }]);
  await page.evaluate(() => {
    location.hash = "overview";
  });
  await expect(page.getByText("调用明细")).toBeVisible();
  await expect(dialog).toHaveCount(0);
});

test("搜索限流时清除旧行但保留关键词，主动刷新仅重读当前条件", async ({
  page,
}) => {
  const filters: string[] = [];
  await page.route("**/api/data/requests?*", (r) => {
    const params = new URL(r.request().url()).searchParams;
    filters.push(params.get("page") + "/" + params.get("q"));
    const index = filters.length;
    return r.fulfill(
      index === 2
        ? {
            status: 429,
            json: { error: { message: "操作过于频繁，请稍后再试" } },
          }
        : {
            json: {
              items: [
                {
                  id: "req_demo",
                  model: index === 1 ? "older" : "newer",
                  state: "settled",
                },
              ],
              more: index === 1,
            },
          },
    );
  });
  await page.goto("/app/#overview");
  const rows = page.locator("tbody");
  await expect(rows).toContainText("older");
  const next = page.getByRole("button", { name: "下一页" });
  await expect(next).toBeEnabled();
  const search = page.getByPlaceholder("搜索当前记录");
  await search.fill("newer");
  await search.press("Enter");
  await expect(page.getByText("操作过于频繁，请稍后再试")).toBeVisible();
  await expect(rows).toHaveCount(0);
  await expect(search).toHaveValue("newer");
  await expect(next).toBeDisabled();
  await page.getByRole("button", { name: "刷新数据" }).click();
  await expect(rows).toContainText("newer");
  await expect(next).toBeDisabled();
  expect(filters).toEqual(["1/", "1/newer", "1/newer"]);
});

test("连续复制时仅最后一次的计时器能清除成功标记", async ({ page }) => {
  // 不接触系统剪贴板。用浏览器虚拟时间跨过第一次复制的截止点。
  await page.addInitScript(() =>
    Object.defineProperty(navigator, "clipboard", {
      value: { writeText: async () => {} },
    }),
  );
  await page.clock.install();
  await page.goto("/app/#overview");
  const copy = page.getByRole("button", { name: "复制", exact: true });
  await copy.click();
  await expect(copy.locator(".lucide-check")).toBeVisible();
  await page.clock.fastForward(900);
  await copy.click();
  await page.clock.fastForward(800);
  await expect(copy.locator(".lucide-check")).toBeVisible();
  await page.clock.fastForward(800);
  await expect(copy.locator(".lucide-copy")).toBeVisible();
});

test("刷新控制台时请求总数不变，仍要读取最新结算记录", async ({ page }) => {
  let reads = 0;
  await page.route("**/api/data/requests?*", (route) => {
    const pending = ++reads === 1;
    return route.fulfill({
      json: {
        items: [
          {
            id: "req_demo",
            model: "demo",
            state: pending ? "pending" : "settled",
            fee: pending ? null : 10,
          },
        ],
        more: false,
      },
    });
  });
  await page.goto("/app/#overview");
  const rows = page.locator("tbody");
  await expect(rows).toContainText("处理中");
  await page.getByRole("button", { name: "刷新工作区" }).click();
  await expect(rows).toContainText("已结算");
  await expect(rows).toContainText("¥0.00001");
  expect(reads).toBe(2);
});

test("钱包核对和退出登录同轮只提交一次，明确失败后允许再次操作", async ({
  page,
}) => {
  await page.route("**/api/admin/data/summary", (route) =>
    route.fulfill({
      json: { items: [{ mismatches: null, fee: 0, cost: 0 }], more: false },
    }),
  );
  let checks = 0,
    logouts = 0;
  await page.route("**/api/admin/check", (route) =>
    route.fulfill(
      ++checks === 1
        ? { status: 503, json: { error: { message: "核对暂不可用" } } }
        : { json: { mismatches: 0 } },
    ),
  );
  await page.route("**/api/account/logout", (route) =>
    route.fulfill({
      status: 503,
      json: { error: { message: "退出暂不可用 " + ++logouts } },
    }),
  );
  await page.goto("/app/#admin/summary");
  const check = page.getByRole("button", { name: "立即核对" });
  await clickTwice(check);
  await expect(page.getByText("核对暂不可用")).toBeVisible();
  expect(checks).toBe(1);
  await check.click();
  await expect(page.getByText(/最近一次核对通过/)).toBeVisible();
  expect(checks).toBe(2);
  const logout = page.getByRole("button", { name: "退出登录" });
  await clickTwice(logout);
  await expect(page.getByText("退出暂不可用 1")).toBeVisible();
  expect(logouts).toBe(1);
  await logout.click();
  await expect(page.getByText("退出暂不可用 2")).toBeVisible();
  expect(logouts).toBe(2);
});
