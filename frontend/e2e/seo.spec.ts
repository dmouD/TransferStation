/** 在本机构建的静态站点上验证抓取和正常浏览。公开页检查不依赖用户数据，也不访问外部搜索服务。 */
import { expect, test } from "@playwright/test";

// 静态检查不依赖真实会话或目录。需要动态报价的用例会单独注册本机替身。
test.beforeEach(async ({ page }) => {
  await page.route("**/api/**", (route) => route.abort());
  await page.route("**/v1/**", (route) => route.abort());
});

// 独立列出对外承诺的地址，防止误删页面时站点地图和实现一起缩减却仍通过测试。
const paths = [
  "/",
  "/models/",
  "/prices/",
  "/guide/",
  "/guide/codex/",
  "/guide/claude-code/",
  "/guide/opencode/",
  "/guide/cc-switch/",
  "/guide/python/",
  "/guide/curl/",
  "/terms/",
];

test.describe("无脚本抓取", () => {
  test.use({ javaScriptEnabled: false });

  test("每个公开地址都有独立的标题、摘要、正文和规范网址", async ({
    page,
    baseURL,
  }) => {
    const titles = new Set<string>(),
      descriptions = new Set<string>();
    for (const path of paths) {
      const url = baseURL + path;
      expect((await page.goto(path))?.status(), path).toBe(200);
      const title = await page.title();
      const description = await page
        .locator('meta[name="description"]')
        .getAttribute("content");
      expect(title.length).toBeGreaterThan(8);
      expect(description?.length).toBeGreaterThan(12);
      titles.add(title);
      descriptions.add(description!);
      await expect(page.locator("h1")).toHaveCount(1);
      await expect(page.locator("main h1")).toBeVisible();
      await expect(page.locator('link[rel="canonical"]')).toHaveAttribute(
        "href",
        url,
      );
      await expect(page.locator('meta[property="og:title"]')).toHaveAttribute(
        "content",
        title,
      );
      await expect(page.locator('meta[property="og:url"]')).toHaveAttribute(
        "content",
        url,
      );
      await expect(page.locator('meta[property="og:image"]')).toHaveAttribute(
        "content",
        baseURL + "/share.png",
      );
      const schema = JSON.parse(
        await page.locator('script[type="application/ld+json"]').innerText(),
      );
      expect(schema).toMatchObject({ url, name: title, description });
      if (path === "/models/") {
        expect(schema["@type"]).toBe("CollectionPage");
        await expect(page.locator("main.modelMarket h1")).toContainText(
          "模型广场",
        );
        await expect(
          page
            .getByRole("navigation", { name: "主导航" })
            .locator("[aria-current=page]"),
        ).toHaveAttribute("href", "/models/");
      }
      if (path.startsWith("/guide/") && path !== "/guide/") {
        await expect(page.locator("pre")).toContainText(
          path === "/guide/claude-code/"
            ? `ANTHROPIC_BASE_URL="${baseURL}"`
            : baseURL + "/v1",
        );
        expect(schema["@type"]).toBe("TechArticle");
        expect(
          schema.mainEntityOfPage.breadcrumb.itemListElement.map(
            (item: { item: string }) => item.item,
          ),
        ).toEqual([baseURL + "/guide/", url]);
      }
    }
    expect(titles.size).toBe(paths.length);
    expect(descriptions.size).toBe(paths.length);
  });

  test("首页不内嵌广场，独立广场、指南及教程均可通过普通链接到达", async ({
    page,
  }) => {
    await page.goto("/");
    await expect(
      page.locator(
        "main table, main pre, main #prices, main #guide, main #showcase",
      ),
    ).toHaveCount(0);
    const browse = page.getByRole("link", { name: "浏览全部模型" });
    await expect(browse).toHaveAttribute("href", "/models/");
    await browse.click();
    await expect(page).toHaveURL(/\/models\/$/);
    await expect(page.locator("main h1")).toContainText("模型广场");
    await page
      .locator("header")
      .getByRole("link", { name: "接入指南" })
      .click();
    await expect(page).toHaveURL(/\/guide\/$/);
    await page.locator('main a[href="/guide/codex/"]').click();
    await expect(page.locator("pre")).toContainText("model_provider");
    await page
      .locator("header")
      .getByRole("link", { name: "模型价格" })
      .click();
    await expect(page.locator("main")).toContainText("未缓存输入单价");
    // Playwright 默认文本匹配会跳过 noscript，这里检查浏览器实际显示的文字。
    await expect(page.locator(".catalogNotice")).toContainText(
      "启用 JavaScript",
      { useInnerText: true },
    );
  });
});

test("站点地图只收录公开页面，账户页明确禁止索引，未知路径返回 404", async ({
  page,
  request,
  baseURL,
}) => {
  const robots = await (await request.get("/robots.txt")).text();
  expect(robots).toContain("Sitemap: " + baseURL + "/sitemap.xml");
  // 允许项精确覆盖首页目录与广场使用的查询串，不能顺带放开其他 API 或付费路径。
  const rules = robots.split(/\r?\n/);
  expect(rules.filter((rule) => rule.startsWith("Allow: "))).toEqual([
    "Allow: /api/public$",
    "Allow: /api/public?showcase=1$",
  ]);
  expect(rules).toContain("Disallow: /api/");
  expect(rules).toContain("Disallow: /v1/");
  const sitemap = await (await request.get("/sitemap.xml")).text();
  const urls = Array.from(
    sitemap.matchAll(/<loc>([^<]+)<\/loc>/g),
    (m) => m[1],
  );
  expect(urls.sort()).toEqual(paths.map((path) => baseURL + path).sort());
  const image = await request.get("/share.png");
  expect(image.headers()["content-type"]).toContain("image/png");
  await page.goto("/app/#login");
  await expect(page.locator('meta[name="robots"]')).toHaveAttribute(
    "content",
    "noindex,nofollow",
  );
  await expect(page.locator('link[rel="canonical"]')).toHaveCount(0);
  expect((await request.get("/guide/missing/")).status()).toBe(404);
  await page.goto("/guide/python?from=test");
  await expect(page).toHaveURL(baseURL + "/guide/python/?from=test");
  await page.goto("/models?model=team%2Fdemo");
  await expect(page).toHaveURL(baseURL + "/models/?model=team%2Fdemo");
  await expect(page.locator('link[rel="canonical"]')).toHaveAttribute(
    "href",
    baseURL + "/models/",
  );
});

test("旧书签可用，窄屏能用键盘切换页面并保留主题", async ({
  page,
  baseURL,
}) => {
  const errors: string[] = [];
  page.on("pageerror", (e) => errors.push(e.message));
  await page.setViewportSize({ width: 390, height: 844 });
  for (const name of ["prices", "terms", "guide"]) {
    await page.goto("/#" + name);
    await expect(page).toHaveURL(baseURL + "/" + name + "/");
    await expect(page.locator("main h1")).toBeVisible();
  }
  await page.getByRole("button", { name: "切换主题" }).press("Enter");
  await expect(page.locator("html")).toHaveAttribute("data-theme", "dark");
  await page.locator('main a[href="/guide/python/"]').press("Enter");
  await expect(page).toHaveURL(baseURL + "/guide/python/");
  await page.reload();
  await expect(page.locator("html")).toHaveAttribute("data-theme", "dark");
  await expect(page.locator("pre")).toContainText("client.responses.create");
  expect(
    await page.evaluate(() => document.documentElement.scrollWidth),
  ).toBeLessThanOrEqual(390);
  expect(errors).toEqual([]);
});

test("首页仅预览三款标准价，键盘打开指定型号后才读取广场报价", async ({
  page,
  baseURL,
}) => {
  // 同时覆盖最长型号和包含斜杠的型号。首页不显示商家费用，也不能在预览时探测模型接口。
  const models = ["x".repeat(128), "group/demo-2", "third", "fourth"];
  const prices = models.map((model) => ({
    model,
    input: 1000000,
    cached: 250000,
    output: 2000000,
    context_limit: 20000,
    output_limit: 2000,
    compact: false,
  }));
  const reads: string[] = [];
  const calls: string[] = [];
  await page.route("**/v1/**", (route) => {
    calls.push(route.request().method());
    return route.abort();
  });
  await page.route("**/api/me", (route) =>
    route.fulfill({ status: 401, json: {} }),
  );
  await page.route("**/api/public*", (route) => {
    const query = new URL(route.request().url()).search;
    reads.push(query);
    return route.fulfill({
      json: {
        settings: { site: "TransferStation" },
        prices: query
          ? prices.map((price) => ({
              ...price,
              available: true,
              protocols: ["responses", "messages", "chat"],
            }))
          : prices,
        ...(query && { offers: [] }),
      },
    });
  });
  await page.setViewportSize({ width: 320, height: 760 });
  await page.goto("/");
  const preview = page.getByRole("region", { name: "模型预览" });
  const links = preview.locator("li a");
  await expect(links).toHaveCount(3);
  await expect(links).toContainText(models.slice(0, 3));
  await expect(preview).not.toContainText(models[3]);
  await expect(links.nth(1)).toContainText("¥1.00");
  await expect(links.nth(1)).toContainText("¥2.00");
  await expect(page.getByRole("searchbox")).toHaveCount(0);
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBe(
    320,
  );
  expect(reads).toEqual([""]);
  const href = "/models/?model=group%2Fdemo-2";
  await expect(links.nth(1)).toHaveAttribute("href", href);
  await links.nth(1).press("Enter");
  await expect(page).toHaveURL(baseURL + href);
  await expect(page.getByRole("dialog")).toContainText(models[1]);
  expect(reads).toEqual(["", "?showcase=1"]);
  expect(calls).toEqual([]);
});

test("首页目录为空或读取失败时不虚构型号，广场入口仍可用", async ({ page }) => {
  await page.route("**/api/me", (route) =>
    route.fulfill({ status: 401, json: {} }),
  );
  let failed = false;
  await page.route("**/api/public*", (route) =>
    route.fulfill(
      failed
        ? { status: 503, json: {} }
        : { json: { settings: { site: "TransferStation" }, prices: [] } },
    ),
  );
  for (const problem of ["暂未开放模型", "暂时无法读取模型"]) {
    await page.goto("/");
    const preview = page.getByRole("region", { name: "模型预览" });
    await expect(preview.getByRole("status")).toContainText(problem);
    await expect(preview.locator("li")).toHaveCount(0);
    await expect(
      preview.getByRole("link", { name: "浏览全部模型" }),
    ).toHaveAttribute("href", "/models/");
    failed = true;
  }
});

test("目录服务离线时不展示过期价格，教程和静态计费说明仍可用", async ({
  page,
}) => {
  await page.route("**/api/public", (route) =>
    route.fulfill({ status: 503, json: {} }),
  );
  await page.goto("/prices/");
  await expect(page.getByRole("status")).toContainText("暂时无法读取实时价格");
  await expect(page.locator("table")).toHaveCount(0);
  await expect(page.locator("main")).toContainText("未缓存输入单价");
  await page.getByRole("link", { name: "查看接入指南" }).click();
  await page.locator('main a[href="/guide/curl/"]').click();
  await expect(page.locator("pre")).toContainText("MODEL_ID");
});
