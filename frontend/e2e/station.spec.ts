/** 浏览器验收从管理员收款到客户消费的完整路径。必须使用临时数据库、模拟邮件和本机测试上游。 */
import { test, expect, type Page } from "@playwright/test";
import { TOTP } from "otpauth";
import { randomBytes } from "node:crypto";
import { verifyMerchantFlow } from "./merchantFlow";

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
  const direct = process.env.TS_DIRECT_TEST === "1";
  test.setTimeout(150000);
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
  // 纯独立部署从空线路表启动。主线目录异常，备线必须执行别名映射，运营端不回显一次性授权。
  if (direct) {
    await admin
      .getByRole("link", { name: "上游调度", exact: true })
      .first()
      .click();
    for (const [pool, name, priority] of [
      ["station", "platform", "0"],
      ["north", "north-primary", "0"],
      ["north", "north-backup", "1"],
      ["south", "south-main", "0"],
    ]) {
      await admin.getByRole("button", { name: "新增线路" }).click();
      const form = admin.getByRole("dialog");
      await form.getByLabel("线路编号").fill(name);
      await form.getByLabel("线路池编号").fill(pool);
      await form
        .getByLabel("上游来源")
        .selectOption("http://127.0.0.1:" + process.env.TS_MOCK_PORT);
      await form.getByLabel("优先级").fill(priority);
      await form.getByLabel("公开模型范围").fill("ts-demo");
      if (name === "north-backup")
        await form.getByLabel("模型映射").fill("ts-demo = internal/demo");
      await form.getByLabel("启用线路").check();
      await form.getByLabel("支持 Compact").check();
      await form.getByLabel("上游密钥").fill("fixture-" + name);
      await form.getByRole("button", { name: "保存线路" }).click();
      await expect(form).toHaveCount(0);
      await expect(admin.getByRole("article", { name })).toBeVisible();
    }
    const routes = await admin.request.get("/api/admin/routes");
    expect(routes.status()).toBe(200);
    const config = await routes.json();
    expect(config.legacy).toEqual([]);
    expect(config.routes).toHaveLength(4);
    expect(JSON.stringify(config)).not.toContain("fixture-");
  }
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
  // 运营通过页面登记两家隔离商家。每个型号沿用标准上限，两个销售版本各自保留采购字段。
  await admin
    .getByRole("navigation")
    .getByRole("link", { name: "商家管理" })
    .click();
  const editor = admin.getByRole("dialog");
  for (const [name, input, output] of [
    ["北辰算力", "1", "10"],
    ["南星模型", "2", "1"],
  ]) {
    await admin.getByRole("button", { name: "登记商家" }).click();
    await editor.locator("#name").fill(name);
    await editor.locator("#active").click();
    await editor.locator("button[type=submit]").click();
    const card = admin.getByRole("article", { name });
    await expect(card).toContainText("开放订阅");
    await card.getByRole("button", { name: "新增报价" }).click();
    for (const [field, value] of Object.entries({
      input,
      output,
      cached: "0.25",
      buyinput: "0.5",
      buycached: "0.1",
      buyoutput: "0.8",
    })) {
      await editor.locator("#" + field).fill(value);
    }
    await editor.locator("#active").click();
    await editor.locator("button[type=submit]").click();
    await expect(card).toContainText("1 个在售模型");
  }
  // 再次发布同一报价时不能更改商家和型号。下架版本要立即隐藏，重新打开后方可订阅使用。
  await admin.getByLabel("筛选商家").selectOption("north");
  const quoteRow = admin
    .getByRole("table", { name: "商家报价管理" })
    .locator("tbody tr");
  await expect(quoteRow).toHaveCount(1);
  for (const state of ["已下架", "在售"]) {
    await quoteRow.getByRole("button", { name: "更新报价" }).click();
    await expect(editor).toContainText("north · ts-demo");
    await expect(editor.locator("#input")).toHaveValue("1.00");
    await editor.locator("#active").click();
    await editor.locator("button[type=submit]").click();
    await expect(quoteRow).toContainText(state);
  }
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
  // 从模型目录创建受限密钥。向本机模拟上游发送一次付费试调，核对密钥权限、请求编号和金额。
  await page.getByRole("link", { name: "模型价格" }).click();
  await page.getByRole("button", { name: "创建密钥" }).click();
  await expect(dialog.getByRole("radio", { name: "指定模型" })).toBeChecked();
  await dialog.locator("#name").fill("试调项目");
  await dialog.locator("button[type=submit]").click();
  const trialKey = await dialog.locator("textarea[readonly]").inputValue();
  await page.getByText("我已保存").click();
  await page.getByRole("link", { name: "API 密钥" }).click();
  const project = page.getByRole("row").filter({ hasText: "试调项目" });
  await expect(project).toContainText("ts-demo");
  await project.getByRole("button", { name: "模型权限" }).click();
  await expect(dialog.getByRole("radio", { name: "指定模型" })).toBeChecked();
  await dialog.getByRole("button", { name: "取消" }).click();
  await page.getByRole("link", { name: "在线试调" }).click();
  const temporary = page.locator('.trialForm input[type="password"]');
  await temporary.fill(trialKey);
  await page.getByRole("button", { name: "查询可用模型" }).click();
  await expect(page.locator(".modelNotice")).toContainText("当前可用 1 个模型");
  await page.getByLabel("输入内容").fill("test");
  await page.getByRole("button", { name: "发送并计费" }).click();
  await expect(temporary).toHaveValue("");
  await expect(page.locator(".trialResult pre")).toHaveText("test");
  await expect(page.locator(".trialResult")).toContainText("已完成");
  await expect(page.locator(".trialMetrics")).toContainText("缓存 80");
  const requestId = await page.locator(".trialId code").innerText();
  await page.getByRole("link", { name: "查看使用记录" }).click();
  await expect(page.getByPlaceholder("搜索当前记录")).toHaveValue(requestId);
  await expect(page.locator("tbody tr")).toHaveCount(1);
  await expect(page.locator("tbody")).toContainText("¥0.00006");
  await page.getByRole("link", { name: "用量分析" }).click();
  await expect(page.locator(".usageTotals")).toContainText("¥0.00012");
  await page.getByText("按密钥", { exact: true }).click();
  const usageRow = page.getByRole("row").filter({ hasText: "试调项目" });
  await expect(usageRow).toContainText("¥0.00006");
  await usageRow.getByRole("link", { name: "查看记录" }).click();
  await expect(page.locator(".requestFilters")).toContainText("近 7 天");
  await expect(page.locator("tbody tr")).toHaveCount(1);
  await page.getByRole("link", { name: "清除筛选" }).click();
  await expect(page.locator("tbody tr")).toHaveCount(2);
  // 预览只按同一上限比较已订阅商家。正式请求的策略与切换结果由网关响应头和结算明细复核。
  await page.getByRole("link", { name: "商家市场" }).click();
  const createComparison = page.getByRole("button", { name: "创建比价密钥" });
  await expect(createComparison).toBeDisabled();
  for (const name of ["北辰算力", "南星模型"]) {
    const card = page.getByRole("article", { name });
    await card.getByRole("button", { name: "订阅商家" }).click();
    await dialog.locator("button[type=submit]").click();
    await expect(card).toContainText("已订阅");
  }
  const winner = page.locator(".winner");
  await expect(winner).toContainText("南星模型");
  await expect(winner).toContainText("¥0.044");
  await page.getByRole("button", { name: "核对可用报价" }).click();
  await expect(page.locator(".compareNotice")).toContainText(
    "未发送推理或扣费",
  );
  await expect(winner).toContainText("核对时可用");
  await page.getByLabel("最大输出 Token").fill("256");
  await expect(winner).toContainText("北辰算力");
  await expect(winner).toContainText("¥0.02256");
  await expect(page.locator(".compareNotice")).toHaveCount(0);
  if (direct) {
    await page.getByRole("radio", { name: "指定顺序" }).press("Space");
    await page.getByRole("radio", { name: "指定商家" }).click();
    const pick = page.getByLabel("添加商家", { exact: true });
    await pick.selectOption("north");
    await pick.selectOption("south");
    await page.getByLabel("单次预留上限（元）").fill("0.03");
    await page.getByRole("button", { name: "核对可用报价" }).click();
    await expect(winner).toContainText("核对时可用");
  }
  await createComparison.click();
  await expect(
    dialog.getByRole("radio", { name: "跨商家自动比价" }),
  ).toBeChecked();
  await dialog.locator("#name").fill("比价项目");
  await dialog.locator("button[type=submit]").click();
  const comparisonKey = await dialog.locator("textarea[readonly]").inputValue();
  await page.getByText("我已保存").click();
  await page.getByRole("link", { name: "在线试调" }).click();
  await temporary.fill(comparisonKey);
  await page.getByRole("button", { name: "查询可用模型" }).click();
  await expect(page.locator(".trialForm .note")).toContainText(
    "自动比价密钥按本次输出上限",
  );
  await page.getByLabel("输入内容").fill("test");
  await page.getByRole("button", { name: "发送并计费" }).click();
  await expect(page.locator(".trialResult")).toContainText("商家 north");
  if (direct) {
    await expect(page.locator(".trialResult")).toContainText("指定顺序");
    await expect(page.locator(".trialResult")).toContainText("预检后切换");
    const history = await (
      await page.request.get("/api/data/requests?provider=north")
    ).json();
    expect(history.items).toHaveLength(1);
    expect(history.items[0]).toMatchObject({
      route_strategy: "priority",
      route_reason: "fallback",
      route_switched: true,
      fee: 140,
    });
    expect(history.items[0]).not.toHaveProperty("route_id");
  }
  await page.getByRole("link", { name: "用量分析" }).click();
  await page.getByText("按商家", { exact: true }).click();
  const merchant = page.getByRole("row").filter({ hasText: "北辰算力" });
  await expect(merchant).toContainText("¥0.00014");
  await merchant.getByRole("link", { name: "查看记录" }).click();
  await expect(page.locator(".requestFilters")).toContainText("商家 north");
  await page.getByRole("button", { name: /报价 #/ }).click();
  await expect(dialog).toContainText("原始预留");
  await expect(dialog).toContainText("¥0.02256");
  await expect(dialog).toContainText("¥0.00014");
  await dialog.getByRole("button", { name: "关闭" }).click();
  await expect(page.locator("tbody tr")).toHaveCount(1);
  await page.getByRole("link", { name: "商家市场" }).click();
  const north = page.getByRole("article", { name: "北辰算力" });
  await north.getByRole("button", { name: "取消订阅" }).click();
  await dialog.locator("button[type=submit]").click();
  await expect(north.getByRole("button", { name: "订阅商家" })).toBeVisible();
  await page.getByLabel("最大输出 Token").fill("256");
  await expect(winner).toContainText("南星模型");
  await verifyMerchantFlow(admin, page);
  await admin.close();
  // 四个汉字共 12 字节。通过真实改密接口后旧会话应失效，再用同一密码从登录页进入。
  await page.getByRole("link", { name: "个人设置" }).click();
  await page.getByRole("button", { name: "更改密码" }).click();
  const nextPassword = Array.from(randomBytes(4), (byte) =>
    String.fromCharCode(0x4e00 + byte),
  ).join("");
  await dialog.locator("#old").fill(password);
  await dialog.locator("#password").fill(nextPassword);
  await dialog.locator("button[type=submit]").click();
  await expect(dialog.getByRole("heading", { name: "登录" })).toBeVisible();
  expect((await page.request.get("/api/me")).status()).toBe(401);
  await login(page, email, nextPassword);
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
