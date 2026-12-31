/** 只拦截本机查询并返回虚构数据，验证切换期间的焦点、字段销毁和列表隔离。 */
import { test, expect } from "@playwright/test";

test.beforeEach(async ({ page }) => {
  await page.route("**/api/public", (route) =>
    route.fulfill({
      json: {
        settings: { site: "TransferStation", registration: "open" },
        prices: [],
      },
    }),
  );
});

test("账户切换保留弹窗，收起动态码立即移除字段，跟随系统减少动效", async ({
  page,
}) => {
  await page.route("**/api/me", (route) =>
    route.fulfill({ status: 401, json: {} }),
  );
  await page.emulateMedia({ reducedMotion: "no-preference" });
  await page.goto("/app/#login");
  const dialog = page.getByRole("dialog");
  const toggle = dialog.getByRole("button", { name: "管理员登录" });
  const code = dialog.locator("#code");
  await toggle.press("Enter");
  // 不提交表单。仅写入不完整的虚构内容，重新展开时不得回填。
  await code.fill("12");
  await toggle.press("Enter");
  await expect(code).toHaveCount(0);
  await toggle.press("Enter");
  await expect(code).toHaveValue("");
  await expect(dialog.locator(".authStep")).toHaveCSS(
    "animation-name",
    "auth-step-in",
  );

  const shell = await dialog.elementHandle();
  await dialog.getByText("注册账号").press("Enter");
  await expect(dialog.getByRole("heading", { name: "注册" })).toBeFocused();
  // 系统设置并非模式切换，偏好改变时必须保留当前表单。
  const email = dialog.locator("#email");
  await email.fill("demo@example.test");
  await page.emulateMedia({ reducedMotion: "reduce" });
  await expect(dialog.locator(".authStep")).toHaveCSS("animation-name", "none");
  await expect(email).toHaveValue("demo@example.test");
  await dialog.getByText("返回登录").press("Enter");
  await expect(toggle).toHaveAttribute("aria-expanded", "false");
  await expect(email).toHaveValue("");
  await dialog.getByText("忘记密码").press("Enter");
  await expect(dialog.getByRole("heading", { name: "重置密码" })).toBeFocused();
  expect(await dialog.evaluate((node, old) => node === old, shell)).toBe(true);
  await expect(dialog.locator(".authFrame")).toHaveCSS(
    "transition-duration",
    "0s",
  );
});

test("搜索立即移除旧行，后一条查询取消仍在等待的前一条", async ({ page }) => {
  await page.route("**/api/me", (route) =>
    route.fulfill({
      json: { user: { admin: false, email: "demo@example.test" } },
    }),
  );
  // 按测试步骤释放慢请求，避免靠固定延迟碰运气。
  let release!: () => void;
  const pending = new Promise<void>((resolve) => {
    release = resolve;
  });
  await page.route("**/api/data/keys?*", async (route) => {
    const query = new URL(route.request().url()).searchParams.get("q");
    if (query === "slow") await pending;
    await route.fulfill({
      json: {
        items: [{ name: query || "初始结果", active: true, quota: 0 }],
        more: false,
      },
    });
  });
  await page.emulateMedia({ reducedMotion: "reduce" });
  await page.goto("/app/#keys");
  const rows = page.locator("tbody");
  await expect(rows).toContainText("初始结果");
  const search = page.getByPlaceholder("搜索当前记录");
  const started = page.waitForRequest(/q=slow$/);
  const canceled = page.waitForEvent("requestfailed", (request) =>
    request.url().endsWith("q=slow"),
  );
  try {
    await search.fill("slow");
    await search.press("Enter");
    await started;
    await expect(rows).toHaveCount(0);
    await expect(page.locator(".recordResults")).toHaveAttribute(
      "aria-busy",
      "true",
    );
    // 控件库的加载圆点有独立的循环动画。减少动态时必须有可读的进度文字且圆点静止。
    await expect(page.getByText("查询中…")).toBeVisible();
    await expect(page.locator(".ant-spin-dot-spin")).toHaveCSS(
      "animation-name",
      "none",
    );
    await search.fill("latest");
    await search.press("Enter");
    await canceled;
  } finally {
    release();
  }
  await expect(rows).toContainText("latest");
  await expect(rows).not.toContainText("slow");
});
