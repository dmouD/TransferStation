/** 浏览器验收从管理员收款到客户消费的完整路径。必须使用临时数据库、模拟邮件和本机测试上游。 */
import { test, expect, type Page } from "@playwright/test";
import { TOTP } from "otpauth";
import { randomBytes } from "node:crypto";

/** 登录时普通客户留空动态码，管理员测试从隔离配置获取本轮一次性验证码。 */
async function login(
  page: Page,
  email: string,
  password: string,
  otp?: string,
) {
  await page.goto("/#login");
  const modal = page.getByRole("dialog");
  await modal.locator("#email").fill(email);
  await modal.locator("#password").fill(password);
  await expect(modal.locator("#code")).toHaveCount(0);
  if (otp) {
    // 管理员漏填时必须被拒绝，页面提示补充动态码。折叠后再次展开仍可正常登录。
    await modal.locator("button[type=submit]").click();
    const toggle = modal.getByRole("button", { name: "管理员登录" });
    await expect(toggle).toHaveAttribute("aria-expanded", "true");
    await toggle.click();
    await expect(modal.locator("#code")).toHaveCount(0);
    await toggle.click();
    await expect(modal.getByText(/每 30 秒更新/)).toBeVisible();
    await modal.locator("#code").fill(otp);
  }
  await modal.locator("button[type=submit]").click();
  await expect(page.getByRole("heading", { name: "控制台" })).toBeVisible();
}

test("人工发码、邮箱注册、充值、流式调用与账单查询", async ({ browser }) => {
  test.skip(!process.env.TS_BROWSER_TEST, "须使用测试数据库运行");
  const errors: string[] = [];
  const id = randomBytes(6).toString("hex");
  const email = id + "@example.test",
    password = randomBytes(16).toString("hex");
  const admin = await browser.newPage();
  admin.on("pageerror", (e) => errors.push(e.message));
  await login(
    admin,
    process.env.ADMIN_EMAIL!,
    process.env.ADMIN_PASSWORD!,
    new TOTP({ secret: process.env.ADMIN_TOTP_SECRET! }).generate(),
  );
  // 新库默认无可售模型。示例价对应 60 微元一次，后面会在客户账单中交叉验证。
  const price = await admin.request.post("/api/admin/price", {
    headers: { "X-Station": "1" },
    data: {
      model: "ts-demo",
      active: true,
      compact: true,
      input: 1000000,
      cached: 250000,
      output: 2000000,
      buyinput: 600000,
      buycached: 150000,
      buyoutput: 1000000,
      currency: "CNY",
      fx: 1000000,
      contextlimit: 20000,
      outputlimit: 4000,
    },
  });
  expect(price.status()).toBe(200);
  await admin.getByText("进入管理端").click();
  await expect(admin.getByText("累计收款")).toBeVisible();
  await admin
    .getByRole("link", { name: "兑换码管理", exact: true })
    .first()
    .click();
  await admin.getByRole("button", { name: "确认收款并发码" }).click();
  await admin.locator("#reference").fill(id);
  await admin.locator("#amount").fill("1.23");
  await admin.getByRole("dialog").locator("button[type=submit]").click();
  const code = await admin.locator("textarea[readonly]").inputValue();
  await admin.getByText("我已保存").click();
  await admin.getByText("注册邀请").first().click();
  await admin.getByRole("button", { name: "邀请用户" }).click();
  await admin.locator("#email").fill(email);
  await admin.getByRole("dialog").locator("button[type=submit]").click();
  await expect(admin.getByText(email, { exact: true })).toBeVisible();
  // 模拟 RouterAPI 的中文导出，两个日期的 Token 不能相互串入。
  await admin
    .getByRole("link", { name: "成本对账", exact: true })
    .first()
    .click();
  await admin.locator("input[type=file]").setInputFiles({
    name: "usage.csv",
    mimeType: "text/csv",
    buffer: Buffer.from(
      '\ufeff"时间","TOKEN"\r\n"2026/4/2 13:40:00","7"\r\n"2026/4/2 14:45:00","10"\r\n"2026/4/1 10:00:00","8"',
    ),
  });
  await expect(admin.getByText("17 Token", { exact: true })).toBeVisible();
  await admin
    .getByRole("dialog")
    .getByRole("button", { name: "核对", exact: true })
    .first()
    .click();
  await expect(admin.locator("#day")).toHaveValue("2026-04-02");
  await admin.locator("#amount").fill("0.45");
  await admin.getByRole("dialog").locator("button[type=submit]").click();
  await expect(admin.getByText("¥0.45", { exact: true })).toBeVisible();
  await admin.getByRole("link", { name: "运营概览", exact: true }).click();
  await admin.getByRole("button", { name: "立即核对" }).click();
  await expect(admin.getByText(/最近一次核对通过/)).toBeVisible();
  await admin.close();

  const page = await browser.newPage();
  page.on("pageerror", (e) => errors.push(e.message));
  // 公开目录应立即反映刚发布的单价和模型，无须重新构建页面。
  await page.goto("/prices/");
  await expect(page.locator("tbody")).toContainText("ts-demo");
  await expect(page.locator("tbody")).toContainText("¥0.25");
  await page.goto("/guide/codex/");
  await expect(page.locator("pre")).toContainText('model = "ts-demo"');
  await page.goto("/#register");
  const dialog = page.getByRole("dialog");
  await dialog.locator("#email").fill(email);
  await dialog.locator("#password").fill(password);
  await dialog.getByText("发送验证码").click();
  await expect(dialog.locator("#code")).toHaveValue(/^[0-9]{6}$/);
  await dialog.locator("button[type=submit]").click();
  await expect(page).toHaveURL(/#login/);
  await login(page, email, password);
  // 普通用户即使手填管理路径也不允许读取后台数据。
  expect((await page.request.get("/api/admin/data/users")).status()).toBe(403);
  await page.getByRole("link", { name: "充值中心" }).click();
  await page.getByText("兑换充值").click();
  await dialog.locator("#code").fill(code);
  await dialog.locator("button[type=submit]").click();
  await expect(page.getByText("可用余额 ¥1.23")).toBeVisible();
  await page.getByText("API 密钥", { exact: true }).click();
  await page.getByRole("button", { name: "创建密钥" }).click();
  await dialog.locator("#name").fill("临时测试");
  await dialog.locator("button[type=submit]").click();
  const key = await page.locator("textarea[readonly]").inputValue();
  await page.getByText("我已保存").click();
  await expect(page.getByText("临时测试")).toBeVisible();
  const res = await page.request.post("/v1/responses", {
    headers: { authorization: "Bearer " + key },
    data: { model: "ts-demo", input: "test", stream: true },
  });
  expect(res.status()).toBe(200);
  expect(await res.text()).toContain("response.completed");
  await page.getByText("账单中心").click();
  await expect(page.getByText("已结算")).toBeVisible();
  await expect(page.getByText("¥-0.00006")).toBeVisible();
  await page.getByRole("link", { name: "控制台" }).click();
  await page.getByRole("button", { name: "切换主题" }).click();
  await page.setViewportSize({ width: 390, height: 844 });
  await expect(page.getByText("可用余额", { exact: true })).toBeVisible();
  expect(
    await page.evaluate(() => document.documentElement.scrollWidth),
  ).toBeLessThanOrEqual(390);
  await page.getByRole("button", { name: "展开菜单" }).click();
  await page.getByRole("link", { name: "使用记录" }).click();
  await expect(page.getByRole("heading", { name: "使用记录" })).toBeVisible();
  expect(errors).toEqual([]);
  await page.close();
});
