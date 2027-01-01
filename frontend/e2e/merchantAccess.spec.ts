/** 只使用受控的同源接口替身验证入驻交互。数据库权限、并发和回滚由
 * backend/internal/merchant_access_test.go 在隔离的真实数据库中验收。
 */
import { test, expect, type Page } from "@playwright/test";

const application = {
  id: 27,
  name: "星辰算力",
  description: "获准销售文本模型",
  status: "pending",
  created: "2026-06-10T10:00:00Z",
  reason: "",
  provider: null,
};
const pending = { ...application, email: "applicant@example.test", uid: 42 };
const approved = {
  ...pending,
  status: "approved",
  provider: "north",
  reviewed: "2026-06-11T00:00:00Z",
};
const pools = [
  { provider: "north", name: "北辰算力", bound: false, active: false },
  { provider: "fresh", name: null, bound: false, active: false },
  { provider: "taken", name: "已有属主", bound: true, active: true },
];

/** 测试上下文独立模拟登录，记录任何未约定的后台请求，禁止向真实服务提交入驻资料。 */
async function prepare(page: Page, admin = false) {
  const unexpected: string[] = [];
  await page.route("**/api/**", (route) => {
    unexpected.push(new URL(route.request().url()).pathname);
    return route.abort();
  });
  await page.route("**/v1/**", (route) => {
    unexpected.push("推理请求");
    return route.abort();
  });
  await page.route("**/api/public", (route) =>
    route.fulfill({
      json: { settings: { site: "TransferStation" }, prices: [] },
    }),
  );
  await page.route("**/api/me", (route) =>
    route.fulfill({
      json: {
        user: {
          admin,
          id: admin ? 1 : 42,
          email: admin ? "obs@example.test" : "applicant@example.test",
          balance: 0,
          held: 0,
          rpm: 20,
          concurrency: 1,
        },
        stats: [{ day: "06-10", calls: 0, fee: 0, tokens: 0, cached: 0 }],
      },
    }),
  );
  return unexpected;
}

test("入驻申请限流保留商家资料，客户手动重试后才重新读取", async ({ page }) => {
  const unexpected = await prepare(page);
  let reads = 0;
  const writes: unknown[] = [];
  await page.route("**/api/merchant/access", (route) => {
    reads++;
    return route.fulfill({
      json: {
        applications: writes.length === 2 ? [application] : [],
        can_apply: writes.length < 2,
        access: null,
      },
    });
  });
  await page.route("**/api/merchant/apply", (route) => {
    writes.push(route.request().postDataJSON());
    return route.fulfill(
      writes.length === 1
        ? {
            status: 429,
            json: { error: { message: "操作过于频繁，请稍后再试" } },
          }
        : { json: { ok: true } },
    );
  });
  await page.goto("/app/#merchant");
  const panel = page.getByRole("region", { name: "入驻管理" });
  await panel.getByLabel("商家名称").fill(application.name);
  await panel.getByLabel("业务说明").fill(application.description);
  await panel.getByRole("checkbox", { name: /商业使用授权/ }).check();
  await panel.getByRole("button", { name: "提交申请" }).click();
  const dialog = page.getByRole("dialog");
  const submit = dialog.getByRole("button", { name: "确认提交" });
  await submit.click();
  await expect(dialog.getByRole("alert")).toContainText("过于频繁");
  await expect(dialog).toContainText(application.description);
  await expect(submit).toBeEnabled();
  expect([reads, writes.length]).toEqual([1, 1]);
  await submit.click();
  await expect(panel).toContainText("待审核");
  expect(writes).toEqual([writes[0], writes[0]]);
  expect(reads).toBe(2);
  expect(unexpected).toEqual([]);
});

test("普通客户核对授权后提交，重复点击只写一次，可撤回并重新申请", async ({
  page,
}) => {
  const unexpected = await prepare(page);
  await page.setViewportSize({ width: 360, height: 810 });
  let reads = 0;
  let state = "empty";
  let releases!: () => void;
  const gate = new Promise<void>((resolve) => {
    releases = resolve;
  });
  const submitted: unknown[] = [];
  await page.route("**/api/merchant/access", (route) => {
    if (++reads === 1) return route.fulfill({ status: 503, json: {} });
    return route.fulfill({
      json: {
        applications:
          state === "empty" ? [] : [{ ...application, status: state }],
        can_apply: state !== "pending",
        access: null,
      },
    });
  });
  await page.route("**/api/merchant/apply", async (route) => {
    submitted.push(route.request().postDataJSON());
    await gate;
    state = "pending";
    await route.fulfill({ json: { ok: true } });
  });
  await page.route("**/api/merchant/withdraw", (route) => {
    submitted.push(route.request().postDataJSON());
    state = "withdrawn";
    return route.fulfill({ json: { ok: true } });
  });
  await page.goto("/app/#merchant");
  await page.getByRole("button", { name: "重新加载", exact: true }).click();
  const panel = page.getByRole("region", { name: "入驻管理" });
  await expect(
    panel.getByRole("heading", { name: "申请商家入驻" }),
  ).toBeVisible();
  await expect(panel.getByRole("combobox")).toHaveCount(0);
  const name = panel.getByLabel("商家名称");
  await name.fill("  ");
  await panel.getByLabel("业务说明").fill(application.description);
  await panel.getByRole("checkbox", { name: /商业使用授权/ }).check();
  await panel.getByRole("button", { name: "提交申请" }).click();
  await expect(panel.getByRole("alert")).toContainText("不能只输入空格");
  await name.fill(" " + application.name + " ");
  await panel.getByRole("button", { name: "提交申请" }).click();
  const dialog = page.getByRole("dialog");
  await expect(dialog).toContainText(application.name);
  await page.keyboard.press("Escape");
  await expect(dialog).toHaveCount(0);
  expect(submitted).toHaveLength(0);
  await panel.getByRole("button", { name: "提交申请" }).press("Enter");
  try {
    await dialog.getByRole("button", { name: "确认提交" }).click();
    await expect.poll(() => submitted.length).toBe(1);
    await page.keyboard.press("Enter");
    await expect(dialog.getByRole("button", { name: "取消" })).toBeDisabled();
    expect(submitted).toEqual([
      {
        name: application.name,
        description: application.description,
        authorized: true,
      },
    ]);
  } finally {
    releases();
  }
  await expect(panel).toContainText("待审核");
  await panel.getByRole("button", { name: "撤回申请" }).click();
  await dialog.getByRole("button", { name: "确认撤回" }).click();
  await expect(panel).toContainText("已撤回");
  await expect(panel.getByRole("button", { name: "重新申请" })).toBeVisible();
  await expect(panel.getByRole("checkbox")).not.toBeChecked();
  expect(submitted.at(-1)).toEqual({ id: application.id });
  expect(unexpected).toEqual([]);
  expect(
    await page.evaluate(
      () => document.documentElement.scrollWidth <= innerWidth,
    ),
  ).toBe(true);
});

test("授权获批后才读取当前商家报价，撤销或断网后卸载原代次的报价", async ({
  page,
}) => {
  const unexpected = await prepare(page);
  let result = "approved";
  let boardReads = 0;
  await page.route("**/api/merchant/access", (route) => {
    if (result === "offline") return route.fulfill({ status: 503, json: {} });
    const active = result === "approved";
    return route.fulfill({
      json: {
        access: active
          ? { id: 27, provider: "north", name: "北辰算力", active: true }
          : null,
        applications: [
          {
            ...approved,
            status: result,
            reason: active ? "" : "委托协议已到期",
          },
        ],
        can_apply: !active,
      },
    });
  });
  await page.route("**/api/merchant/listings?*", (route) => {
    boardReads++;
    return route.fulfill({
      json: {
        application_id: 27,
        provider: "north",
        name: "北辰算力",
        active: true,
        models: [],
        offers: [],
        pending: [],
        history: [],
        more: false,
      },
    });
  });
  await page.goto("/app/#merchant");
  const reload = page.getByRole("button", { name: "刷新入驻状态" });
  await expect(page.getByRole("region", { name: "入驻管理" })).toContainText(
    "北辰算力",
  );
  await expect(page.getByRole("button", { name: "刷新报价" })).toBeVisible();
  result = "offline";
  await reload.click();
  await expect(page.getByRole("alert")).toContainText("无法读取入驻状态");
  await expect(page.getByRole("button", { name: "刷新报价" })).toHaveCount(0);
  result = "revoked";
  await page.getByRole("button", { name: "重新加载", exact: true }).click();
  await expect(page.getByText(/委托协议已到期/)).toBeVisible();
  await expect(page.getByRole("button", { name: "重新申请" })).toBeVisible();
  expect(boardReads).toBe(1);
  expect(unexpected).toEqual([]);
});

test("运营必须选择授权池，绑定已有商家再次确认，冲突后重新核对且保留商家资料", async ({
  page,
}) => {
  const unexpected = await prepare(page, true);
  await page.emulateMedia({ reducedMotion: "reduce" });
  await page.addInitScript(() => localStorage.setItem("theme", "dark"));
  await page.setViewportSize({ width: 375, height: 800 });
  let writes = 0;
  let visible = true;
  await page.route("**/api/admin/merchant/access?*", (route) =>
    route.fulfill({
      json: {
        applications: visible ? [pending] : [],
        pools,
        more: false,
      },
    }),
  );
  await page.route("**/api/admin/merchant/approve", (route) => {
    writes++;
    expect(route.request().postDataJSON()).toEqual({
      id: 27,
      provider: "north",
      confirm_existing: true,
      expected_name: "北辰算力",
    });
    if (writes === 1)
      return route.fulfill({
        status: 409,
        json: { error: { message: "申请状态已变化" } },
      });
    visible = false;
    return route.fulfill({ json: { ok: true } });
  });
  await page.goto("/app/#admin/merchants");
  const approve = page.getByRole("button", { name: "通过申请", exact: true });
  await approve.click();
  const modal = page.getByRole("dialog");
  const confirm = modal.getByRole("button", { name: "确认通过" });
  const pool = modal.getByRole("combobox", { name: "商家授权池" });
  await expect(pool).toHaveValue("");
  await expect(pool.locator('option[value="taken"]')).toBeDisabled();
  await expect(confirm).toBeDisabled();
  await pool.selectOption("north");
  await expect(confirm).toBeDisabled();
  await expect(modal).toContainText("暂停");
  await modal.getByRole("checkbox").check();
  await expect(confirm).toBeEnabled();
  await pool.selectOption("fresh");
  await expect(modal.getByRole("checkbox")).toHaveCount(0);
  await expect(modal).toContainText("登记并启用");
  await pool.selectOption("north");
  await expect(confirm).toBeDisabled();
  await modal.getByRole("checkbox").check();
  await expect(modal).toContainText("零售价由商家提交");
  expect(
    await page.evaluate(
      () => document.documentElement.scrollWidth <= innerWidth,
    ),
  ).toBe(true);
  await confirm.click();
  await expect(modal.getByRole("alert")).toContainText("状态已变化");
  await modal.getByRole("button", { name: "重新读取" }).click();
  await approve.click();
  await expect(pool).toHaveValue("");
  await pool.selectOption("north");
  await modal.getByRole("checkbox").check();
  await confirm.click();
  await expect(page.getByText("暂无此状态的申请")).toBeVisible();
  expect(writes).toBe(2);
  expect(unexpected).toEqual([]);
});
test("拒绝和撤销必须说明原因，运营不能审批自己的申请，已发布报价保留", async ({
  page,
}) => {
  const unexpected = await prepare(page, true);
  const writes: unknown[] = [];
  let revoked = false;
  let rejected = false;
  await page.route("**/api/admin/merchant/access?*", (route) => {
    const params = new URL(route.request().url()).searchParams;
    const current = params.get("status") === "approved";
    return route.fulfill({
      json: {
        applications: current
          ? revoked
            ? []
            : [approved]
          : rejected
            ? []
            : [{ ...pending, id: 25, self: true }, pending],
        pools,
        more: false,
      },
    });
  });
  await page.route("**/api/admin/merchant/reject", (route) => {
    rejected = true;
    writes.push(route.request().postDataJSON());
    return route.fulfill({ json: { ok: true } });
  });
  await page.route("**/api/admin/merchant/revoke", (route) => {
    revoked = true;
    writes.push(route.request().postDataJSON());
    return route.fulfill({ json: { ok: true } });
  });
  await page.goto("/app/#admin/merchants");
  const self = page.getByRole("article").filter({ hasText: "申请 #25" });
  await expect(self).toContainText("无法审核本人");
  await expect(self.getByRole("button")).toHaveCount(0);
  const modal = page.getByRole("dialog");
  await page.getByRole("button", { name: "拒绝申请" }).click();
  await modal.getByLabel("拒绝原因").fill("   ");
  await expect(modal.getByRole("button", { name: "确认拒绝" })).toBeDisabled();
  await modal.getByLabel("拒绝原因").fill(" 请补齐资料 ");
  await modal.getByRole("button", { name: "确认拒绝" }).click();
  await expect(page.getByText("暂无此状态的申请")).toBeVisible();
  await page
    .getByRole("combobox", { name: "申请状态" })
    .selectOption("approved");
  await page.getByRole("button", { name: "撤销资格" }).click();
  await expect(modal).toContainText("取消");
  await expect(modal).toContainText("已生效的报价仍在售");
  await expect(modal.getByRole("button", { name: "确认撤销" })).toBeDisabled();
  await modal.getByLabel("撤销原因").fill("委托结束");
  await modal.getByRole("button", { name: "确认撤销" }).click();
  await expect(page.getByText("暂无此状态的申请")).toBeVisible();
  expect(writes).toEqual([
    { id: 27, reason: "请补齐资料" },
    { id: 27, reason: "委托结束" },
  ]);
  expect(unexpected).toEqual([]);
});

test("新登记只提交池编号，操作结果不明时重新读取服务端状态，不自动重试", async ({
  page,
}) => {
  const unexpected = await prepare(page, true);
  let completed = false;
  const writes: unknown[] = [];
  const reads: string[] = [];
  await page.route("**/api/admin/merchant/access?*", (route) => {
    const params = new URL(route.request().url()).searchParams;
    const number = params.get("page") || "";
    reads.push(number);
    const applications =
      number === "1" ? [{ ...pending, id: 10 }] : completed ? [] : [pending];
    return route.fulfill({
      json: { applications, pools, more: number === "1" },
    });
  });
  await page.route("**/api/admin/merchant/approve", (route) => {
    writes.push(route.request().postDataJSON());
    // 模拟成功写入后由代理替换了响应正文。避免再次提交副作用，必须通过重新读取确认。
    completed = true;
    return route.fulfill({ json: { ok: false } });
  });
  await page.goto("/app/#admin/merchants");
  await page.getByRole("button", { name: "下一页申请" }).click();
  await expect(page.getByRole("article")).toContainText("#27");
  await page.getByRole("button", { name: "通过申请" }).click();
  const modal = page.getByRole("dialog");
  await modal
    .getByRole("combobox", { name: "商家授权池" })
    .selectOption("fresh");
  await expect(modal).toContainText("业务说明不会公开");
  await modal.getByRole("button", { name: "确认通过" }).click();
  await expect(modal.getByRole("alert")).toContainText("结果待确认");
  await modal.getByRole("button", { name: "重新读取" }).click();
  await expect(page.getByText(/本页已无申请/)).toBeVisible();
  await expect(page.getByRole("button", { name: "下一页申请" })).toBeDisabled();
  await page.getByRole("button", { name: "上一页申请" }).click();
  await expect(page.getByRole("article")).toContainText("#10");
  expect(writes).toEqual([{ id: 27, provider: "fresh" }]);
  expect(reads).toEqual(["1", "2", "2", "1"]);
  expect(unexpected).toEqual([]);
});

test("入驻读取超时后可重试，审批回执超时只允许核对服务端结果", async ({
  page,
}) => {
  const unexpected = await prepare(page, true);
  await page.clock.install();
  let reads = 0,
    writes = 0;
  let release!: () => void;
  const paused = new Promise<void>((resolve) => {
    release = resolve;
  });
  await page.route("**/api/admin/merchant/access?*", async (route) => {
    const applications = writes ? [] : [pending];
    if (++reads === 1) await paused;
    return route.fulfill({ json: { applications, pools, more: false } });
  });
  await page.route("**/api/admin/merchant/approve", async (route) => {
    // 已完成审批，只有 HTTP 回执挂起。核对时队列已空，不可以重新递交相同审批。
    writes++;
    await paused;
    return route.fulfill({ json: { ok: true } });
  });
  try {
    await page.goto("/app/#admin/merchants");
    await expect.poll(() => reads).toBe(1);
    await page.clock.fastForward(31_000);
    await page.getByRole("button", { name: "重新加载", exact: true }).click();
    await page.getByRole("button", { name: "通过申请", exact: true }).click();
    const dialog = page.getByRole("dialog");
    await dialog.getByLabel("商家授权池").selectOption("fresh");
    const confirm = dialog.getByRole("button", { name: "确认通过" });
    await confirm.click();
    await expect.poll(() => writes).toBe(1);
    await page.clock.fastForward(31_000);
    await expect(dialog.getByRole("alert")).toContainText("结果待确认");
    await expect(confirm).toHaveCount(0);
    await dialog.getByRole("button", { name: "重新读取" }).click();
    await expect(page.getByText("暂无此状态的申请")).toBeVisible();
  } finally {
    release();
  }
  expect([reads, writes]).toEqual([3, 1]);
  expect(unexpected).toEqual([]);
});

test("撤回等待时浏览器后退会取消旧请求，迟到的 401 不得让新页面退出登录", async ({
  page,
}) => {
  const unexpected = await prepare(page);
  let writes = 0;
  let release!: () => void;
  const paused = new Promise<void>((resolve) => {
    release = resolve;
  });
  await page.route("**/api/merchant/access", (r) =>
    r.fulfill({
      json: { applications: [application], can_apply: false, access: null },
    }),
  );
  await page.route("**/api/merchant/withdraw", async (route) => {
    writes++;
    await paused;
    return route.fulfill({
      status: 401,
      json: { error: { message: "已过期" } },
    });
  });
  await page.goto("/app/#profile");
  await page.getByRole("link", { name: "商家中心", exact: true }).click();
  await page.getByRole("button", { name: "撤回申请" }).click();
  const cancelled = page.waitForEvent("requestfailed", (r) =>
    r.url().endsWith("/api/merchant/withdraw"),
  );
  try {
    await page.getByRole("button", { name: "确认撤回" }).click();
    await expect.poll(() => writes).toBe(1);
    await page.goBack();
    await expect(page.getByRole("heading", { name: "个人设置" })).toBeVisible();
  } finally {
    release();
  }
  await cancelled;
  await expect(page.getByRole("button", { name: "调整提醒" })).toBeVisible();
  await expect(page).toHaveURL(/#profile$/);
  expect(writes).toBe(1);
  expect(unexpected).toEqual([]);
});
