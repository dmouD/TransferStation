/** 只拦截本机查询并返回虚构数据，验证切换期间的焦点、字段销毁和列表隔离。 */
import { test, expect, type Route } from "@playwright/test";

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

// 所有输入仅用于本机模拟表单。仅记录提交次数和字节数，不能在断言中打印密码。
for (const mode of ["register", "reset", "change"] as const) {
  test(`新密码按 UTF-8 字节校验上下限，完整提交有效值 · ${mode}`, async ({
    page,
  }) => {
    const change = mode === "change";
    await page.route("**/api/me", (route) =>
      route.fulfill(
        change
          ? {
              json: {
                user: {
                  id: 1,
                  admin: false,
                  email: "demo@example.test",
                  low_balance: 0,
                },
              },
            }
          : { status: 401, json: {} },
      ),
    );
    const bytes: number[] = [];
    await page.route(
      "**/api/" + (change ? "account/password" : "auth/" + mode),
      (route) => {
        const data = route.request().postDataJSON();
        bytes.push(Buffer.byteLength(data.password, "utf8"));
        return route.fulfill({ json: {} });
      },
    );
    await page.goto("/app/#" + (change ? "profile" : mode));
    const dialog = page.getByRole("dialog");
    if (change) {
      await page.getByRole("button", { name: "更改密码" }).click();
      await dialog.locator("#old").fill("旧值");
    } else {
      await dialog.locator("#email").fill("demo@example.test");
      await dialog.locator("#code").fill("123456");
    }
    const input = dialog.locator("#password"),
      submit = dialog.locator("button[type=submit]");
    for (const invalid of ["测".repeat(3), "测".repeat(24) + "x"]) {
      await input.fill(invalid);
      await submit.click();
      await expect(dialog.getByText(/密码长度应为 10 至 72/)).toBeVisible();
      expect(bytes).toEqual([]);
    }
    const valid = change
      ? "测试示例"
      : mode === "register"
        ? "测".repeat(3) + "a"
        : "😀".repeat(18);
    await input.fill(valid);
    await submit.click();
    await expect
      .poll(() => bytes)
      .toEqual([change ? 12 : mode === "register" ? 10 : 72]);
  });
}

test("登录只校验必填，多字节密码和已有短密码交由服务端核验", async ({
  page,
}) => {
  await page.route("**/api/me", (route) =>
    route.fulfill({ status: 401, json: {} }),
  );
  let requests = 0;
  await page.route("**/api/auth/login", (route) => {
    requests++;
    return route.fulfill({ status: 400, json: { error: "本地模拟登录" } });
  });
  await page.goto("/app/#login");
  const dialog = page.getByRole("dialog");
  await dialog.locator("#email").fill("demo@example.test");
  const submit = dialog.locator("button[type=submit]");
  await submit.click();
  await expect(dialog.getByText("请输入密码")).toBeVisible();
  expect(requests).toBe(0);
  for (const value of ["测试示例", "旧值"]) {
    const sent = page.waitForResponse("**/api/auth/login");
    await dialog.locator("#password").fill(value);
    await submit.click();
    await sent;
  }
  expect(requests).toBe(2);
});

test("窄屏发码后遮罩和 Esc 保留整批兑换码，键盘确认后清除", async ({
  page,
}) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await page.emulateMedia({ reducedMotion: "reduce", colorScheme: "dark" });
  await page.route("**/api/me", (route) =>
    route.fulfill({
      json: { user: { id: 1, admin: true, email: "operator@example.test" } },
    }),
  );
  await page.route("**/api/admin/data/codes?*", (route) =>
    route.fulfill({ json: { items: [], more: false } }),
  );
  let writes = 0;
  await page.route("**/api/admin/issue", (route) => {
    writes++;
    return route.fulfill({
      json: { codes: Array.from({ length: 100 }, (_, i) => "demo-" + i) },
    });
  });
  await page.goto("/app/#admin/codes");
  await page.getByRole("button", { name: "确认收款并发码" }).click();
  const dialog = page.getByRole("dialog");
  await dialog.locator("#reference").fill("demo-batch");
  await dialog.locator("#amount").fill("1.25");
  await dialog.locator("#quantity").fill("100");
  await dialog.locator("button[type=submit]").click();
  const codes = dialog.locator("textarea[readonly]");
  await expect(codes).toBeVisible();
  await page.keyboard.press("Escape");
  await page.mouse.click(3, 3);
  await expect(codes).toBeVisible();
  expect((await codes.inputValue()).split("\n").length).toBe(100);
  await expect(dialog.locator(".ant-modal-close")).toHaveCount(0);
  await expect(dialog).toContainText("作废");
  await dialog.getByRole("button", { name: "我已保存" }).press("Enter");
  await expect(page.locator("textarea[readonly]")).toHaveCount(0);
  expect(writes).toBe(1);
});

test("验证码发送中不提交注册，登录和发码明确失败后可重试", async ({ page }) => {
  let sent = 0,
    registered = 0,
    logins = 0;
  let release!: () => void;
  const blocked = new Promise<void>((resolve) => {
    release = resolve;
  });
  await page.route("**/api/me", (route) =>
    route.fulfill({ status: 401, json: {} }),
  );
  await page.route("**/api/auth/code", async (route) => {
    sent++;
    await blocked;
    await route.fulfill({
      status: 429,
      json: { error: { message: "发码请稍后再试" } },
    });
  });
  await page.route("**/api/auth/register", (route) => {
    registered++;
    return route.fulfill({
      status: 400,
      json: { error: { message: "意外注册" } },
    });
  });
  await page.route("**/api/auth/login", (route) =>
    route.fulfill({
      status: 401,
      json: { error: { message: "模拟登录失败 " + ++logins } },
    }),
  );
  await page.goto("/app/#register");
  const dialog = page.getByRole("dialog");
  const submit = dialog.locator("button[type=submit]");
  const send = dialog.getByRole("button", { name: "发送验证码" });
  await dialog.locator("#email").fill("demo@example.test");
  await dialog.locator("#password").fill("模拟测试");
  await dialog.locator("#code").fill("123456");
  try {
    await send.evaluate((b: HTMLButtonElement) => {
      b.click();
      b.click();
    });
    await expect.poll(() => sent).toBe(1);
    await expect(submit).toBeDisabled();
    await dialog
      .locator("form")
      .evaluate((form: HTMLFormElement) => form.requestSubmit());
  } finally {
    release();
  }
  await expect(page.getByText("发码请稍后再试")).toBeVisible();
  await expect(submit).toBeEnabled();
  await send.click();
  await expect.poll(() => sent).toBe(2);
  expect(registered).toBe(0);
  await dialog.getByText("返回登录").click();
  await expect(dialog.getByRole("heading", { name: "登录" })).toBeVisible();
  await dialog.locator("#email").fill("demo@example.test");
  await dialog.locator("#password").fill("模拟测试");
  await dialog.locator("form").evaluate((form: HTMLFormElement) => {
    form.requestSubmit();
    form.requestSubmit();
  });
  await expect(page.getByText("模拟登录失败 1")).toBeVisible();
  expect(logins).toBe(1);
  await submit.click();
  await expect(page.getByText("模拟登录失败 2")).toBeVisible();
  expect(logins).toBe(2);
});

test("发码后修改邮箱时丢弃旧邮箱的本机验证码", async ({ page }) => {
  await page.route("**/api/me", (r) => r.fulfill({ status: 401, json: {} }));
  // 暂存旧请求，直到输入框显示新邮箱后才模拟本机邮件替身的回执。
  let hold!: (route: Route) => void;
  const pending = new Promise<Route>((resolve) => {
    hold = resolve;
  });
  await page.route("**/api/auth/code", hold);
  await page.goto("/app/#reset");
  const dialog = page.getByRole("dialog");
  const email = dialog.locator("#email");
  await email.fill("first@example.test");
  await dialog.getByRole("button", { name: "发送验证码" }).click();
  const request = await pending;
  await email.fill("second@example.test");
  await request.fulfill({ json: { local_code: "123456" } });
  await expect(dialog.locator("button[type=submit]")).toBeEnabled();
  await expect(dialog.locator("#code")).toHaveValue("");
  await expect(page.getByText("本机验证码已填入")).toHaveCount(0);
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
