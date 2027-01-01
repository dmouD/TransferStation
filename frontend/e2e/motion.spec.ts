/** 动效回归使用虚构目录和会话。不访问上游，以浏览器事件和最终位置判断过渡，不用固定延时。 */
import { expect, test, type Page } from "@playwright/test";

test.beforeEach(async ({ page }) => {
  await page.emulateMedia({ reducedMotion: "no-preference" });
  await page.route("**/api/**", (route) => route.abort());
  await page.route("**/v1/**", (route) => route.abort());
  await page.route("**/api/public*", (route) =>
    route.fulfill({
      json: {
        settings: { site: "TransferStation" },
        prices: ["demo-large", "demo-small"].map((model, index) => ({
          model,
          compact: index === 0,
          input: 1000000,
          cached: 250000,
          output: 2000000,
          context_limit: 20000,
          output_limit: 4000,
        })),
      },
    }),
  );
});

// 以下场景只使用当前浏览器上下文里的虚构资料，不经过真实账户和计费服务。
const fakeAccount = {
  user: {
    id: 7,
    admin: false,
    email: "demo@example.test",
    balance: 0,
    held: 0,
    low_balance: 0,
    rpm: 20,
    concurrency: 1,
  },
  stats: [{ day: "05-01", calls: 0, tokens: 0, cached: 0, fee: 0 }],
};

/** 同时兼容开发期源码和生产哈希文件名。用可释放的网络阻塞验证依赖顺序，不把测试机耗时作为阈值。 */
async function pauseScript(page: Page, name: string) {
  const pattern = new RegExp(
    "/(?:assets/" + name + "-[^/]+\\.js|src/" + name + "\\.tsx)(?:\\?.*)?$",
  );
  let release!: () => void;
  const waiting = new Promise<void>((resolve) => {
    release = resolve;
  });
  let requested = false;
  await page.route(pattern, async (route) => {
    requested = true;
    await waiting;
    await route.fallback();
  });
  return { release, requested: () => requested };
}

test("账户脚本尚未到达就开始读取会话和目录，键盘聚焦只预热静态模块", async ({
  page,
}) => {
  const reads: string[] = [];
  page.on("request", (request) => {
    const path = new URL(request.url()).pathname;
    if (path.startsWith("/api/")) reads.push(path);
  });
  await page.route("**/api/me", (route) =>
    route.fulfill({ json: fakeAccount }),
  );
  await page.route("**/api/usage?*", (route) =>
    route.fulfill({ json: { items: [] } }),
  );
  const bundle = await pauseScript(page, "app");
  const usage = await pauseScript(page, "usage");
  try {
    await page.goto("/app/#profile", { waitUntil: "commit" });
    await expect.poll(bundle.requested).toBe(true);
    await expect
      .poll(() => [...reads].sort())
      .toEqual(["/api/me", "/api/public"]);
    await expect(page.getByText("正在载入账户…")).toBeVisible();
  } finally {
    bundle.release();
  }
  try {
    await expect(page.getByRole("button", { name: "调整提醒" })).toBeVisible();
    expect(usage.requested()).toBe(false);
    const link = page.getByRole("link", { name: "用量分析" });
    await link.focus();
    await expect.poll(usage.requested).toBe(true);
    expect([...reads].sort()).toEqual(["/api/me", "/api/public"]);
    await link.press("Enter");
    // 即使下载被阻塞，标题和导航也应立即切换。此时不得保留旧表单或提前查询用量。
    await expect(page.getByRole("heading", { name: "用量分析" })).toBeVisible();
    await expect(page.getByText("正在载入用量分析…")).toBeVisible();
    await expect(page.getByRole("button", { name: "调整提醒" })).toHaveCount(0);
    expect(reads).not.toContain("/api/usage");
  } finally {
    usage.release();
  }
  await expect(page.getByText("所选时间内暂无请求")).toBeVisible();
  expect([...reads].sort()).toEqual(["/api/me", "/api/public", "/api/usage"]);
});

test("账户入口独立于首页，打开控制台教程时才加载配置与价格模块", async ({
  page,
}) => {
  // 开发环境检查实际源码，生产环境检查两个 HTML 的独立入口与延迟模块。
  const resources = new Set<string>();
  page.on("request", (request) =>
    resources.add(new URL(request.url()).pathname),
  );
  const requested = (pattern: RegExp) =>
    Array.from(resources).some((path) => pattern.test(path));
  const site =
    /\/(?:assets\/site-[^/]+\.(?:js|css)|src\/(?:main|public|showcase)\.tsx)$/;
  const catalog = /\/(?:assets\/catalog-[^/]+\.js|src\/(?:prices|guide)\.tsx)$/;
  await page.route("**/api/me", (route) =>
    route.fulfill({ json: fakeAccount }),
  );
  await page.goto("/app/#profile");
  await expect(page.getByRole("button", { name: "调整提醒" })).toBeVisible();
  expect(requested(site)).toBe(false);
  expect(requested(catalog)).toBe(false);
  await page
    .locator("aside")
    .getByRole("link", { name: "接入指南" })
    .press("Enter");
  await expect(page.locator("#guide pre")).toContainText(
    'web_search = "disabled"',
  );
  expect(requested(catalog)).toBe(true);
  expect(requested(site)).toBe(false);
  resources.clear();
  await page.goto("/");
  await expect(page.locator(".modelPreview li").first()).toBeVisible();
  expect(requested(site)).toBe(true);
  expect(
    requested(/\/(?:assets\/showcase-[^/]+\.js|src\/showcase\.tsx)$/),
  ).toBe(false);
  expect(
    requested(
      /\/(?:assets\/(?:account|app)-[^/]+\.js|src\/(?:app|account)\.tsx)$/,
    ),
  ).toBe(false);
});

test("广场脚本延迟时保留预渲染标题并并行读取报价，接管时不重复查询", async ({
  page,
}) => {
  const bundle = await pauseScript(page, "showcase");
  const reads: string[] = [];
  const errors: string[] = [];
  page.on("pageerror", (error) => errors.push(error.message));
  page.on("request", (request) => {
    const url = new URL(request.url());
    if (url.pathname === "/api/public") reads.push(url.search);
  });
  await page.route("**/api/me", (route) =>
    route.fulfill({ status: 401, json: {} }),
  );
  try {
    await page.goto("/models/", { waitUntil: "commit" });
    await expect.poll(bundle.requested).toBe(true);
    await expect.poll(() => reads).toEqual(["?showcase=1"]);
    // 开发服务器使用空模板。构建后的页面要在脚本尚未到达时提供真实标题和导航。
    if (await page.locator('link[rel="canonical"]').count()) {
      await expect(page.locator("main.modelMarket h1")).toHaveText("模型广场");
      await expect(page.locator('nav a[href="/models/"]')).toHaveAttribute(
        "aria-current",
        "page",
      );
    }
  } finally {
    bundle.release();
  }
  await expect(
    page.getByRole("searchbox", { name: "搜索模型或商家" }),
  ).toBeVisible();
  expect(reads).toEqual(["?showcase=1"]);
  expect(errors).toEqual([]);
});

test("广场脚本离线时展示可重试入口，恢复后保留原地址", async ({ page }) => {
  const errors: string[] = [];
  page.on("pageerror", (error) => errors.push(error.message));
  await page.route("**/api/me", (route) =>
    route.fulfill({ status: 401, json: {} }),
  );
  await page.route(
    /\/(?:assets\/showcase-[^/]+\.js|src\/showcase\.tsx)(?:\?.*)?$/,
    (route) => route.abort(),
    { times: 1 },
  );
  await page.goto("/models/?model=demo-small");
  await expect(page.getByRole("alert")).toContainText("未能加载模型广场");
  await page.getByRole("button", { name: "重新加载" }).click();
  await expect(page.getByRole("dialog")).toContainText("demo-small");
  await expect(page).toHaveURL(/\/models\/\?model=demo-small$/);
  expect(errors).toEqual([]);
});

test("折叠侧栏保留键盘操作与高亮，移动抽屉仍显示完整名称", async ({ page }) => {
  await page.route("**/api/me", (route) =>
    route.fulfill({ json: fakeAccount }),
  );
  await page.goto("/app/#profile");
  const toggle = page.getByRole("button", { name: "收起侧栏" });
  await toggle.press("Enter");
  await expect(toggle).toHaveCount(0);
  await expect(page.getByRole("button", { name: "展开侧栏" })).toHaveAttribute(
    "aria-expanded",
    "false",
  );
  await checkHighlight(page);
  await page
    .locator("aside")
    .getByRole("link", { name: "接入指南" })
    .press("Enter");
  await expect(page.getByRole("button", { name: "Python SDK" })).toBeVisible();
  await checkHighlight(page);
  await page.getByRole("button", { name: "跳到主要内容" }).press("Enter");
  await expect(page.getByRole("main")).toBeFocused();
  await page.setViewportSize({ width: 320, height: 630 });
  await page.emulateMedia({ reducedMotion: "reduce" });
  await page.getByRole("button", { name: "展开菜单" }).press("Enter");
  const drawer = page.getByRole("dialog");
  await expect(drawer.getByText("个人设置")).toBeVisible();
  await drawer.getByRole("link", { name: "个人设置" }).press("Enter");
  await expect(drawer).toHaveCount(0);
  await expect(page.getByRole("button", { name: "调整提醒" })).toBeVisible();
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBe(
    320,
  );
});

test("编辑器按需下载，创建成功后刷新故障和主题变化不会提前清空一次性密钥", async ({
  page,
}) => {
  let writes = 0;
  await page.route("**/api/me", (route) =>
    route.fulfill(writes ? { status: 503, json: {} } : { json: fakeAccount }),
  );
  await page.route("**/api/data/requests?*", (route) =>
    route.fulfill({ json: { items: [], more: false } }),
  );
  await page.route("**/api/account/create", (route) => {
    writes++;
    return route.fulfill({ json: { secret: "fixture-only" } });
  });
  const editor = await pauseScript(page, "editor");
  try {
    await page.goto("/app/#overview", { waitUntil: "domcontentloaded" });
    await expect(page.getByText("调用明细")).toBeVisible();
    expect(editor.requested()).toBe(false);
    await page.getByRole("button", { name: "创建密钥" }).click();
    await expect.poll(editor.requested).toBe(true);
    await expect(
      page.getByRole("status").filter({ hasText: "正在载入表单" }),
    ).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(page.getByRole("dialog")).toHaveCount(0);
    await page.getByRole("button", { name: "创建密钥" }).press("Enter");
    expect(writes).toBe(0);
  } finally {
    editor.release();
  }
  const dialog = page.getByRole("dialog");
  await dialog.getByLabel("名称").fill("浏览器测试");
  await dialog.getByRole("button", { name: "确认创建密钥" }).click();
  await expect(page.getByText(/账户资料刷新失败/)).toBeAttached();
  await page.emulateMedia({ reducedMotion: "reduce" });
  await page.evaluate(() =>
    window.dispatchEvent(
      new StorageEvent("storage", { key: "theme", newValue: "dark" }),
    ),
  );
  await expect(page.locator("html")).toHaveAttribute("data-theme", "dark");
  await expect(dialog.locator("textarea[readonly]")).not.toHaveValue("");
  await page.keyboard.press("Escape");
  await page.mouse.click(5, 5);
  await expect(dialog.locator("textarea[readonly]")).toHaveValue(
    "fixture-only",
  );
  await expect(dialog.locator(".ant-modal-close")).toHaveCount(0);
  await expect(dialog).toContainText("停用");
  await dialog.getByRole("button", { name: "我已保存" }).press("Space");
  await expect(page.locator("textarea[readonly]")).toHaveCount(0);
  expect(writes).toBe(1);
});

test("建钥后会话过期仍须清除明文，不将一次性值留在浏览器存储或网址中", async ({
  page,
}) => {
  // 首次加载有会话。建钥后等弹窗出现再让刷新请求返回 401，区分身份失效与临时网络故障。
  let writes = 0;
  let expire!: () => void;
  const expiry = new Promise<void>((resolve) => {
    expire = resolve;
  });
  await page.route("**/api/me", async (route) => {
    if (!writes) return route.fulfill({ json: fakeAccount });
    await expiry;
    return route.fulfill({ status: 401, json: {} });
  });
  await page.route("**/api/data/requests?*", (route) =>
    route.fulfill({ json: { items: [], more: false } }),
  );
  const marker = "one-time-fixture-only";
  await page.route("**/api/account/create", (route) => {
    writes++;
    return route.fulfill({ json: { secret: marker } });
  });
  await page.goto("/app/#overview");
  await page.getByRole("button", { name: "创建密钥" }).click();
  const dialog = page.getByRole("dialog");
  await dialog.getByLabel("名称").fill("会话测试");
  const value = dialog.getByLabel("新建 API 密钥");
  try {
    // 同一轮事件连续触发表单提交。明文出现前后都只应有一次写入。
    await dialog.locator("form").evaluate((node: HTMLFormElement) => {
      node.requestSubmit();
      node.requestSubmit();
    });
    await expect(value).toHaveValue(marker);
    expect(
      await page.evaluate(
        (text) =>
          [
            location.href,
            JSON.stringify(localStorage),
            JSON.stringify(sessionStorage),
          ].some((item) => item.includes(text)),
        marker,
      ),
    ).toBe(false);
  } finally {
    expire();
  }
  await expect(dialog.getByRole("heading", { name: "登录" })).toBeVisible();
  await expect(value).toHaveCount(0);
  expect(writes).toBe(1);
});

test("账户切换恰逢公开目录故障时立即移除旧资料，重试只显示新身份", async ({
  page,
}) => {
  let change = false;
  let offline = false;
  await page.route("**/api/me", (route) =>
    route.fulfill({
      json: change
        ? {
            ...fakeAccount,
            user: { ...fakeAccount.user, id: 8, email: "other@example.test" },
          }
        : fakeAccount,
    }),
  );
  await page.route("**/api/public", (route) =>
    offline ? route.fulfill({ status: 503, json: {} }) : route.fallback(),
  );
  await page.goto("/app/#profile");
  await expect(
    page.getByRole("heading", { name: fakeAccount.user.email }),
  ).toBeVisible();
  change = true;
  offline = true;
  await page.getByRole("button", { name: "刷新工作区" }).click();
  const retry = page.getByRole("button", { name: "连接失败，重新加载" });
  await expect(retry).toBeVisible();
  await expect(page.locator("body")).not.toContainText(fakeAccount.user.email);
  offline = false;
  await retry.click();
  await expect(
    page.getByRole("heading", { name: "other@example.test" }),
  ).toBeVisible();
});

test("公开目录返回 401 时首次加载可以重试，后续刷新也不会注销有效会话", async ({
  page,
}) => {
  // 模拟代理只拦截公开目录。身份由 /me 确认，目录错误不能中断账户加载或关闭正在编辑的资料。
  let blocked = true;
  await page.route("**/api/me", (route) =>
    route.fulfill({ json: fakeAccount }),
  );
  await page.route("**/api/public", (route) =>
    blocked ? route.fulfill({ status: 401, json: {} }) : route.fallback(),
  );
  await page.goto("/app/#profile");
  const retry = page.getByRole("button", { name: "连接失败，重新加载" });
  await expect(retry).toBeVisible();
  blocked = false;
  await retry.click();
  const account = page.getByRole("heading", { name: fakeAccount.user.email });
  await expect(account).toBeVisible();
  blocked = true;
  await page.getByRole("button", { name: "刷新工作区" }).click();
  await expect(page.getByText(/账户资料刷新失败/)).toBeVisible();
  await expect(page).toHaveURL(/#profile$/);
  await expect(account).toBeVisible();
});

test("由试调进入商家市场时会话过期，重新登录返回当前报价和协议", async ({
  page,
}) => {
  // 首次进入的是试调，401 发生在下一页。登录后只重取当前商家目录，不执行任何付费调用。
  let restored = false;
  await page.route("**/api/me", (route) =>
    route.fulfill({ json: fakeAccount }),
  );
  await page.route("**/api/auth/login", (route) => {
    restored = true;
    return route.fulfill({ json: { ok: true } });
  });
  await page.route("**/api/market", (route) =>
    route.fulfill(
      restored
        ? { json: { providers: [], offers: [] } }
        : { status: 401, json: {} },
    ),
  );
  await page.goto("/app/#playground?model=demo-small&protocol=messages");
  await page.getByRole("link", { name: "查看商家报价" }).click();
  await expect(page).toHaveURL(/#login$/);
  const dialog = page.getByRole("dialog");
  await dialog.locator("#email").fill(fakeAccount.user.email);
  await dialog.locator("#password").fill("fixture-only");
  await dialog.locator("button[type=submit]").click();
  await expect(page).toHaveURL(
    /#providers\?model=demo-small&protocol=messages$/,
  );
  await expect(page.getByText("暂无可订阅商家")).toBeVisible();
});

test("旧广场书签转到独立页面，控制台模型书签和试调参数仍经登录回到正确页", async ({
  page,
}) => {
  let logged = false;
  await page.route("**/api/me", (route) =>
    route.fulfill(logged ? { json: fakeAccount } : { status: 401, json: {} }),
  );
  await page.route("**/api/auth/login", (route) => {
    logged = true;
    return route.fulfill({ json: { ok: true } });
  });
  await page.goto("/#showcase");
  await expect(page).toHaveURL(/\/models\/$/);
  await expect(page.locator("main.modelMarket h1")).toContainText("模型广场");
  await page.setViewportSize({ width: 320, height: 760 });
  await page.goto("/#playground?model=demo-small&protocol=messages");
  await expect(page).toHaveURL(
    /\/app\/#playground\?model=demo-small&protocol=messages$/,
  );
  const dialog = page.getByRole("dialog");
  await dialog.locator("#email").fill("demo@example.test");
  await dialog.locator("#password").fill("fixture-only");
  await dialog.locator("button[type=submit]").click();
  await expect(page.locator(".trialForm select")).toHaveValue("demo-small");
  const protocol = page.locator(".trialProtocol");
  await expect(protocol).toContainText("/v1/messages");
  const claude = protocol.getByRole("radio", { name: "Claude Code" });
  await expect(claude).toBeChecked();
  await claude.press("ArrowRight");
  await expect(claude).not.toBeChecked();
  expect(
    await protocol
      .locator(".ant-segmented-item-label")
      .evaluateAll((labels) =>
        labels.every((label) => label.scrollWidth <= label.clientWidth),
      ),
  ).toBe(true);
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBe(
    320,
  );
  await page.goto("/#models");
  await expect(page).toHaveURL(/\/app\/#models$/);
  await expect(page.getByRole("searchbox", { name: "搜索模型" })).toBeVisible();
});

test("公开导航保留独立地址，键盘切换教程时选中项、示例和规范网址一致", async ({
  page,
  baseURL,
}) => {
  await page.route("**/api/me", (route) =>
    route.fulfill({ status: 401, json: {} }),
  );
  // 用内存替身核对实际写入内容，不触碰测试机的系统剪贴板。
  await page.addInitScript(() => {
    let content = "";
    Object.defineProperty(navigator, "clipboard", {
      value: {
        async writeText(value: string) {
          content = value;
        },
        async readText() {
          return content;
        },
      },
    });
  });
  await page.goto("/");
  await expect(page.locator(".endpoint code")).toHaveText(baseURL + "/v1");
  await page.getByRole("button", { name: "复制 API 地址" }).click();
  await expect(page.getByText("已复制")).toBeVisible();
  expect(await page.evaluate(() => navigator.clipboard.readText())).toBe(
    baseURL + "/v1",
  );
  await page
    .getByRole("navigation", { name: "主导航" })
    .getByText("接入指南")
    .press("Enter");
  const nav = page.getByRole("navigation", { name: "客户端教程" });
  await nav.getByText("Codex").press("Enter");
  await expect(nav.locator("[aria-current=page]")).toHaveText("Codex");
  await expect(page.locator(".docsMarker")).toHaveCSS(
    "view-transition-name",
    "guide-nav",
  );
  await expect(page.locator("article")).toHaveCSS("animation-name", "arrive");
  await nav.getByText("Python SDK").press("Enter");
  await expect(page.locator('link[rel="canonical"]')).toHaveAttribute(
    "href",
    baseURL + "/guide/python/",
  );
  await expect(page.locator("pre")).toContainText("client.responses.create");
  await page.getByRole("button", { name: "复制示例" }).click();
  await expect(page.getByText("已复制")).toBeVisible();
  expect(await page.evaluate(() => navigator.clipboard.readText())).toBe(
    await page.locator("pre").textContent(),
  );
  await page.goBack();
  await expect(page.locator("pre")).toContainText("model_provider");
  await page.goForward();
  await expect(nav.locator("[aria-current=page]")).toHaveText("Python SDK");
});

test("窄屏价格搜索和能力筛选使用同一份目录，减少动态时立即切换", async ({
  page,
}) => {
  await page.setViewportSize({ width: 320, height: 760 });
  await page.route("**/api/me", (route) =>
    route.fulfill({ status: 401, json: {} }),
  );
  await page.goto("/prices/");
  const search = page.getByRole("searchbox", { name: "搜索模型" });
  const compact = page.getByRole("button", { name: "支持 Compact" });
  await expect(page.locator("tbody tr")).toHaveCount(2);
  await compact.press("Space");
  await expect(compact).toHaveAttribute("aria-pressed", "true");
  await expect(page.locator("tbody tr")).toHaveCount(1);
  await expect(page.locator("tbody tr")).toHaveCSS(
    "animation-name",
    "priceReveal",
  );
  await page.emulateMedia({ reducedMotion: "reduce" });
  await page.getByRole("button", { name: "切换主题" }).click();
  await search.fill("SMALL");
  await expect(page.getByRole("status")).toHaveText("共 0 个模型");
  await page.getByRole("button", { name: "全部", exact: true }).click();
  await expect(page.locator("tbody tr")).toContainText("demo-small");
  await expect(page.locator("tbody tr")).toHaveCSS("animation-name", "none");
  await expect(page.locator(".navMarker")).toHaveCSS(
    "view-transition-name",
    "none",
  );
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBe(
    320,
  );
});

/** 快速连点可能打断前一次移动。最终高亮应与当前链接对齐，包括滚动后的长管理菜单。 */
async function checkHighlight(page: Page) {
  await expect
    .poll(() =>
      page.locator("aside nav").evaluate((nav) => {
        const marker = nav
          .querySelector(".navHighlight")!
          .getBoundingClientRect();
        const selected = nav
          .querySelector("[aria-current=page]")!
          .getBoundingClientRect();
        return (
          Math.abs(marker.y - selected.y) +
          Math.abs(marker.height - selected.height)
        );
      }),
    )
    .toBeLessThan(1);
}

test("工作区指标、侧栏与教程可连续切换，切换示例保留键盘焦点", async ({
  page,
}) => {
  await page.route("**/api/me", (route) =>
    route.fulfill({
      json: {
        user: {
          email: "demo@example.test",
          admin: true,
          balance: 0,
          held: 0,
          low_balance: 0,
          rpm: 20,
          concurrency: 1,
        },
        stats: [1, 2].map((n) => ({
          day: "05-0" + n,
          calls: n,
          tokens: 300 - 100 * n,
          cached: 0,
          fee: 0,
        })),
      },
    }),
  );
  await page.route(/\/api\/(admin\/)?data\//, (route) =>
    route.fulfill({ json: { items: [], more: false } }),
  );
  await page.goto("/app/#overview");
  await page.getByRole("radio", { name: "请求数" }).press("ArrowRight");
  await expect(
    page.getByRole("img", { name: /05-01.*200 Token/ }),
  ).toBeVisible();
  const nav = page.locator("aside");
  const events = await page.evaluateHandle(() => {
    const seen: string[] = [];
    document.addEventListener("transitionrun", (event) => {
      if (
        event.target instanceof HTMLElement &&
        event.target.matches(".navHighlight")
      )
        seen.push(event.propertyName);
    });
    return seen;
  });
  await nav.getByText("模型价格").click();
  await nav.getByText("接入指南").click();
  await expect.poll(() => events.jsonValue()).toContain("transform");
  await checkHighlight(page);
  const python = page.getByRole("button", { name: "Python SDK" });
  await python.press("Enter");
  await expect(python).toBeFocused();
  await expect(page.locator(".guideExample")).toHaveCSS(
    "animation-name",
    "arrive",
  );
  await expect(page.locator("pre")).toContainText("client.responses.create");
  await page.emulateMedia({ reducedMotion: "reduce" });
  await nav.getByText("个人设置").click();
  // 哈希先于 React 提交改变，等设置页可操作后再返回，避免测到浏览器合并的连续导航。
  await expect(page.getByRole("button", { name: "调整提醒" })).toBeVisible();
  await page.goBack();
  await expect(page.locator("pre")).toContainText("model_provider");
  await expect(page.locator(".work main > .panel")).toHaveCSS(
    "animation-name",
    "none",
  );
  await expect(nav.locator(".navHighlight")).toHaveCSS(
    "transition-duration",
    "0s",
  );
  await page.setViewportSize({ width: 1024, height: 600 });
  await page.goto("/app/#admin/audit");
  await expect(nav.locator("[aria-current=page]")).toHaveText("操作审计");
  await expect(nav.locator("[aria-current=page]")).toBeInViewport();
  await checkHighlight(page);
});
