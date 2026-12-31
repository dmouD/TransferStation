/** 在本机构建的静态站点上验证抓取和正常浏览。公开页检查不依赖用户数据，也不访问外部搜索服务。 */
import { expect, test } from "@playwright/test";

// 独立列出对外承诺的地址，防止误删页面时站点地图和实现一起缩减却仍通过测试。
const paths = [
  "/",
  "/prices/",
  "/guide/",
  "/guide/codex/",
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
      if (path.startsWith("/guide/") && path !== "/guide/") {
        await expect(page.locator("pre")).toContainText(baseURL + "/v1");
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

  test("首页只保留入口，指南及教程可以通过普通链接到达", async ({ page }) => {
    await page.goto("/");
    await expect(
      page.locator("main table, main pre, main #prices, main #guide"),
    ).toHaveCount(0);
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
