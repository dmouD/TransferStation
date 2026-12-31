/** 动效回归使用虚构目录和会话。不访问上游，以浏览器事件和最终位置判断过渡，不用固定延时。 */
import { expect, test, type Page } from "@playwright/test";

test.beforeEach(async ({ page }) => {
  await page.emulateMedia({ reducedMotion: "no-preference" });
  await page.route("**/api/public", (route) =>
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
