/** 报价流程使用隔离的浏览器内会话与版本快照。拦截所有请求，不触达付费上游或真实审批接口。
 * 对照读取、预览和提交三个阶段核实字段范围，尤其是当前价与尚未发布的申请必须分开展示。
 */
import { expect, test, type Page, type Route } from "@playwright/test";

const merchant = "/app/#merchant",
  admin = "/app/#admin/merchants?tab=listings";
const time = "2026-05-15T08:09:10Z";
const scheduled = "2026-05-15T11:09:10Z";
const access = { id: 6, provider: "north", name: "北辰", active: true };
const rates = { input: 2_000_000, cached: 0, output: 3_500_000 };
const model = {
  model: "lab/test-a",
  base_id: 71,
  available: true,
  context_limit: 32768,
  output_limit: 8192,
  compact: true,
  ...rates,
};
const offer = { ...model, id: 84, offered: true, created: time };
const proposal = {
  id: 105,
  application_id: access.id,
  provider: access.provider,
  name: access.name,
  model: model.model,
  base_id: model.base_id,
  current_id: 0,
  kind: "listing",
  status: "pending",
  ...rates,
  old_input: 0,
  old_cached: 0,
  old_output: 0,
  requires_review: true,
  delay_hours: 0,
  base_compact: true,
  context_limit: model.context_limit,
  output_limit: model.output_limit,
  created: time,
  effective_at: null as string | null,
  published_at: null as string | null,
  reason: "",
  price_id: null as number | null,
};
const increase = {
  ...proposal,
  current_id: offer.id,
  kind: "increase",
  delay_hours: 3,
  old_input: offer.input,
  old_output: offer.output,
  old_cached: 0,
  cached: 1,
};
const base = {
  application_id: access.id,
  provider: access.provider,
  name: access.name,
  active: true,
  models: [model],
  offers: [] as (typeof offer)[],
  pending: [] as (typeof proposal)[],
  history: [] as (typeof proposal)[],
  more: false,
};

/** 仅传递当前身份可以使用的 API。测试替身附加的意外字段不能成为下一次写请求的一部分。 */
async function mock(page: Page, isAdmin = false) {
  const unexpected: string[] = [];
  await page.route("**/v1/**", (r) => {
    unexpected.push("推理接口");
    return r.abort();
  });
  await page.route("**/api/**", (r) => {
    unexpected.push(new URL(r.request().url()).pathname);
    return r.abort();
  });
  await page.route("**/api/me", (route) =>
    route.fulfill({
      json: {
        user: {
          id: 11,
          admin: isAdmin,
          email: "test@example.test",
          balance: 0,
          held: 0,
        },
        stats: [],
      },
    }),
  );
  await page.route("**/api/public", (route) =>
    route.fulfill({
      json: { settings: { site: "TransferStation" }, prices: [] },
    }),
  );
  if (!isAdmin)
    await page.route("**/api/merchant/access", (route) =>
      route.fulfill({
        json: {
          applications: [
            {
              ...access,
              description: "说明",
              status: "approved",
              created: time,
              reviewed: time,
            },
          ],
          access,
          can_apply: false,
        },
      }),
    );
  return unexpected;
}

/** 输入框采用各自命名，特别避免把采购币种的微单位当作零售元提交。 */
async function fillRetail(page: Page, values: string[]) {
  const dialog = page.getByRole("dialog");
  for (const [i, name] of [
    "未缓存输入售价",
    "缓存输入售价",
    "输出售价",
  ].entries()) {
    await dialog.getByLabel(name, { exact: true }).fill(values[i]);
  }
}

test("全局通道暂停时商家仍能撤回和下架，恢复后重新读取才开放调价", async ({
  page,
}) => {
  const unexpected = await mock(page);
  // 刻意保留可用的型号，确保全局暂停独立于单个商家和型号的状态。
  let active = false;
  await page.route("**/api/merchant/listings?page=1", (r) =>
    r.fulfill({
      json: {
        ...base,
        channel_active: active,
        models: [model, { ...model, model: "lab/new" }],
        offers: [offer],
        pending: [{ ...proposal, model: "lab/pending" }],
      },
    }),
  );
  await page.setViewportSize({ width: 360, height: 760 });
  await page.goto(merchant);
  const board = page.getByRole("region", { name: "商家报价" });
  const adjust = board.getByRole("button", { name: "调整报价" });
  await expect(board).toContainText("全局通道已暂停");
  await expect(board.getByRole("button", { name: "上架模型" })).toBeDisabled();
  await expect(adjust).toBeDisabled();
  await expect(board.getByRole("button", { name: "撤回申请" })).toBeEnabled();
  await expect(
    board.getByRole("button", { name: "下架", exact: true }),
  ).toBeEnabled();
  await expect(board.getByLabel("当前报价", { exact: true })).not.toContainText(
    "在售",
  );
  expect(
    await page.evaluate(() => document.documentElement.scrollWidth),
  ).toBeLessThanOrEqual(360);
  active = true;
  await board.getByRole("button", { name: "刷新报价" }).click();
  await expect(adjust).toBeEnabled();
  await expect(board.getByRole("button", { name: "上架模型" })).toBeEnabled();
  await expect(board).not.toContainText("全局通道已暂停");
  expect(unexpected).toEqual([]);
});

test("通过审核时遇全局暂停会保留申请，刷新后仍可驳回或取消排期", async ({
  page,
}) => {
  const unexpected = await mock(page, true);
  let writes = 0;
  await page.route("**/api/admin/listings?*", (r) => {
    const queued =
      new URL(r.request().url()).searchParams.get("status") === "scheduled";
    return r.fulfill({
      json: {
        channel_active: writes === 0,
        items: queued
          ? [
              {
                ...increase,
                id: 109,
                status: "scheduled",
                effective_at: scheduled,
              },
            ]
          : [increase],
        more: false,
      },
    });
  });
  await page.route("**/api/admin/listings/review", (r) => {
    writes++;
    return r.fulfill({
      status: 409,
      json: { error: { message: "全局通道已暂停，恢复后再审核" } },
    });
  });
  await page.goto(admin);
  const queue = page.getByRole("region", { name: "报价审核" });
  const modal = page.getByRole("dialog");
  const approve = queue.getByRole("button", { name: "通过审核" });
  await approve.click();
  await modal.getByRole("button", { name: "确认通过审核" }).click();
  await expect(modal.getByRole("alert")).toContainText("全局通道已暂停");
  await expect(modal.getByRole("button", { name: "确认通过审核" })).toHaveCount(
    0,
  );
  await modal.getByRole("button", { name: "刷新并核对" }).click();
  await expect(queue).toContainText("全局通道已暂停");
  await expect(approve).toBeDisabled();
  await expect(
    queue.getByRole("button", { name: "驳回", exact: true }),
  ).toBeEnabled();
  await queue.getByLabel("报价审核状态").selectOption("scheduled");
  await expect(queue).toContainText("19:09:10");
  await expect(queue.getByRole("button", { name: "取消排期" })).toBeEnabled();
  expect(writes).toBe(1);
  expect(unexpected).toEqual([]);
});

test("预览和提交限流时保留报价草稿，手动重试遇全局暂停后必须重新核对", async ({
  page,
}) => {
  const unexpected = await mock(page);
  let reads = 0,
    writes = 0;
  const limit = {
    status: 429,
    json: { error: { message: "操作过于频繁，请稍后再试" } },
  };
  await page.route("**/api/merchant/listings?page=1", (r) =>
    r.fulfill({ json: { ...base, channel_active: writes < 2 } }),
  );
  await page.route("**/api/merchant/listings/preview", (r) =>
    r.fulfill(
      ++reads === 1
        ? limit
        : {
            json: {
              proposal: {
                ...proposal,
                ...r.request().postDataJSON(),
                status: "preview",
              },
            },
          },
    ),
  );
  await page.route("**/api/merchant/listings/submit", (r) =>
    r.fulfill(
      ++writes === 1
        ? limit
        : {
            status: 409,
            json: { error: { message: "全局通道已暂停，恢复后再调价" } },
          },
    ),
  );
  await page.goto(merchant);
  const add = page.getByRole("button", { name: "上架模型" });
  await add.click();
  const dialog = page.getByRole("dialog");
  await dialog.getByLabel("上架型号").selectOption(model.model);
  await fillRetail(page, ["1.000001", "0", "3.5"]);
  const preview = dialog.getByRole("button", { name: "预览变更" });
  await preview.click();
  await expect(dialog.getByRole("alert")).toContainText("过于频繁");
  await expect(dialog.getByLabel("未缓存输入售价")).toHaveValue("1.000001");
  expect(reads).toBe(1);
  await preview.click();
  const submit = dialog.getByRole("button", { name: "确认提交" });
  await submit.click();
  await expect(dialog.getByRole("alert")).toContainText("过于频繁");
  await expect(
    dialog.getByRole("group", { name: "只读报价预览" }),
  ).toContainText("¥1.000001");
  expect(writes).toBe(1);
  await submit.click();
  await expect(dialog.getByRole("alert")).toContainText("全局通道已暂停");
  await expect(submit).toHaveCount(0);
  await dialog.getByRole("button", { name: "刷新并核对" }).click();
  await expect(add).toBeDisabled();
  expect([reads, writes]).toEqual([2, 2]);
  expect(unexpected).toEqual([]);
});

test("商家核对首发型号与六位小数，预览不写入，退回修改必须重新预览，提交后可撤回", async ({
  page,
}) => {
  const unexpected = await mock(page);
  const final = { ...proposal, input: 1_000_001 };
  let data = base;
  const reads: unknown[] = [];
  const writes: unknown[] = [];
  await page.route("**/api/merchant/listings?page=1", (r) =>
    r.fulfill({ json: data }),
  );
  await page.route("**/api/merchant/listings/preview", (r) => {
    const body = r.request().postDataJSON();
    reads.push(body);
    return r.fulfill({
      json: { proposal: { ...proposal, ...body, status: "preview" } },
    });
  });
  await page.route("**/api/merchant/listings/submit", (r) => {
    writes.push(r.request().postDataJSON());
    data = { ...base, pending: [final] };
    return r.fulfill({ json: { proposal: final } });
  });
  await page.route("**/api/merchant/listings/withdraw", (r) => {
    expect(r.request().postDataJSON()).toEqual({ id: final.id });
    data = { ...base, history: [{ ...final, status: "withdrawn" }] };
    return r.fulfill({ json: { ok: true } });
  });
  await page.goto(merchant);
  await page.getByRole("button", { name: "上架模型" }).press("Enter");
  const modal = page.getByRole("dialog");
  await modal.getByLabel("上架型号").selectOption(model.model);
  await expect(modal.getByText(/采购|上游|密钥/)).toHaveCount(0);
  const preview = modal.getByRole("button", { name: "预览变更" });
  await fillRetail(page, ["1.0000001", "0", "3.50"]);
  await preview.click();
  await expect(modal.getByRole("alert")).toContainText("六位小数");
  await fillRetail(page, ["1", "1.1", "3.50"]);
  await preview.click();
  await expect(modal.getByRole("alert")).toContainText("不能超过");
  expect(reads).toHaveLength(0);
  await fillRetail(page, ["2", "0", "3.50"]);
  await preview.press("Enter");
  await expect(
    modal.getByRole("group", { name: "只读报价预览" }),
  ).toContainText("运营审核通过后立即生效");
  await expect(modal.getByRole("textbox")).toHaveCount(0);
  expect(writes).toHaveLength(0);
  await modal.getByRole("button", { name: "返回修改" }).click();
  await expect(modal.getByRole("button", { name: "确认提交" })).toHaveCount(0);
  await modal.getByLabel("未缓存输入售价").fill("1.000001");
  await preview.click();
  await expect(
    modal.getByRole("group", { name: "只读报价预览" }),
  ).toContainText("¥1.000001");
  await modal.getByRole("button", { name: "确认提交" }).click();
  const pending = page.getByRole("region", { name: "处理中" });
  await expect(pending).toContainText("待审核");
  await expect(page.getByRole("button", { name: "上架模型" })).toBeDisabled();
  const payload = {
    application_id: access.id,
    model: model.model,
    base_id: model.base_id,
    current_id: 0,
    base_compact: model.compact,
    active: true,
    ...rates,
  };
  expect(reads).toEqual([payload, { ...payload, input: 1_000_001 }]);
  expect(writes).toEqual([reads[1]]);
  await pending.getByRole("button", { name: "撤回申请" }).click();
  await modal.getByRole("button", { name: "确认撤回申请" }).click();
  await expect(page.getByRole("region", { name: "申请历史" })).toContainText(
    "已撤回",
  );
  await expect(page.getByRole("button", { name: "上架模型" })).toBeEnabled();
  expect(unexpected).toEqual([]);
});

test("零缓存变正不冲掉当前在售价，排期显示北京时间，停售型号仍可按旧版本下架", async ({
  page,
}) => {
  await mock(page);
  let data = { ...base, offers: [offer] };
  const delist = {
    ...increase,
    ...rates,
    id: 111,
    kind: "delist",
    requires_review: false,
    delay_hours: 0,
  };
  let count = 0;
  await page.route("**/api/merchant/listings?page=1", (r) =>
    r.fulfill({ json: data }),
  );
  const change = (r: Route, save = false) => {
    const body = r.request().postDataJSON();
    const ids = {
      application_id: access.id,
      model: model.model,
      base_id: model.base_id,
      current_id: offer.id,
    };
    expect(body).toEqual(
      body.active
        ? {
            ...ids,
            active: true,
            base_compact: model.compact,
            ...rates,
            cached: 1,
          }
        : { ...ids, active: false },
    );
    const next = body.active ? increase : delist;
    if (!save)
      return r.fulfill({ json: { proposal: { ...next, status: "preview" } } });
    count++;
    if (body.active) data = { ...data, pending: [next] };
    else
      data = {
        ...data,
        offers: [{ ...offer, id: 102, offered: false, available: false }],
      };
    return r.fulfill({
      json: {
        proposal: { ...next, status: body.active ? "pending" : "published" },
      },
    });
  };
  await page.route("**/api/merchant/listings/preview", (r) => change(r));
  await page.route("**/api/merchant/listings/submit", (r) => change(r, true));
  await page.goto(merchant);
  const modal = page.getByRole("dialog"),
    current = page.getByRole("region", { name: "当前报价" });
  await current.getByRole("button", { name: "调整报价" }).click();
  await modal.getByLabel("缓存输入售价", { exact: true }).fill("0.000001");
  await modal.getByRole("button", { name: "预览变更" }).click();
  await expect(modal).toContainText("运营审核通过后延迟 3 小时");
  await modal.getByRole("button", { name: "确认提交" }).click();
  const pending = page.getByRole("region", { name: "处理中" });
  await expect(pending).toContainText("¥0.000001");
  await expect(current).not.toContainText("¥0.000001");
  await expect(current.getByRole("button", { name: "下架" })).toHaveCount(0);
  data = {
    ...data,
    pending: [{ ...increase, status: "scheduled", effective_at: scheduled }],
  };
  await page.getByRole("button", { name: "刷新报价" }).click();
  await expect(pending).toContainText("19:09:10");
  await expect(pending).toContainText("待生效");
  data = {
    ...data,
    models: [],
    offers: [{ ...offer, available: false }],
    pending: [],
  };
  await page.getByRole("button", { name: "刷新报价" }).click();
  await current.getByRole("button", { name: "下架" }).click();
  await expect(modal.getByRole("textbox")).toHaveCount(0);
  await modal.getByRole("button", { name: "预览变更" }).click();
  await expect(modal).toContainText("提交后立即下架");
  await modal.getByRole("button", { name: "确认提交" }).click();
  await expect(current).toContainText("已下架");
  await expect(
    current.getByRole("button", { name: "重新上架" }),
  ).toBeDisabled();
  expect(count).toBe(2);
});

test("审批首发与重新上架，采购快照显式填写，切换币种清空旧数值，普通涨价不提交采购字段", async ({
  page,
}) => {
  const unexpected = await mock(page, true);
  const first = { ...proposal, model: "org/" + "long-".repeat(22) + "v1" };
  const relist = { ...increase, id: 106, kind: "relist", base_compact: false };
  let items = [first, relist, { ...increase, id: 107 }];
  const writes: unknown[] = [];
  await page.route("**/api/admin/listings?status=pending&page=1", (r) =>
    r.fulfill({ json: { items, more: false } }),
  );
  await page.route("**/api/admin/listings/review", (r) => {
    writes.push(r.request().postDataJSON());
    const accepted = items.shift()!;
    return r.fulfill({
      json: {
        proposal: {
          ...accepted,
          status: accepted.delay_hours ? "scheduled" : "published",
        },
      },
    });
  });
  await page.setViewportSize({ width: 320, height: 780 });
  await page.goto(admin);
  const queue = page.getByRole("region", { name: "报价审核" });
  await expect(queue).toContainText(first.model);
  await page.getByRole("button", { name: "切换主题" }).click();
  await expect(page.locator("html")).toHaveAttribute("data-theme", "dark");
  for (const width of [390, 780, 1051, 1320, 320]) {
    await page.setViewportSize({ width, height: 812 });
    expect(
      await page.evaluate(() => document.documentElement.scrollWidth),
    ).toBeLessThanOrEqual(width);
    // 工作区通用 dl 样式曾让金额的每个字符各占一行，即使没有页面横向溢出也必须能读清整笔单价。
    const prices = queue.getByRole("article").first().locator("dd strong");
    await expect(prices).toHaveCount(3);
    expect(
      await prices.evaluateAll((nodes) =>
        nodes.every((node) => {
          const range = document.createRange();
          range.selectNodeContents(node);
          return range.getClientRects().length === 1;
        }),
      ),
      "视口宽度 " + width + " 下首条报价应完整显示每个单价",
    ).toBe(true);
  }
  const modal = page.getByRole("dialog");
  const approve = queue.getByRole("button", { name: "通过审核" }).first();
  await approve.press("Enter");
  await expect(modal.getByLabel("采购币种")).toHaveValue("");
  await expect(modal.getByLabel("Compact 能力")).toHaveValue("");
  const confirm = modal.getByRole("button", { name: "确认通过审核" });
  await confirm.click();
  expect(writes).toHaveLength(0);
  await modal.getByLabel("采购币种").selectOption("CNY");
  await expect(modal.getByLabel("汇率（人民币）")).toHaveValue("1.00");
  await modal.getByLabel("采购输入价").fill("18");
  await modal.getByLabel("采购币种").selectOption("USD");
  await expect(modal.getByLabel("采购输入价")).toHaveValue("");
  await expect(modal.getByLabel("汇率（人民币）")).toHaveValue("");
  await modal.getByLabel("汇率（人民币）").fill("7.123456");
  await modal.getByLabel("采购输入价").fill("0.000001");
  await modal.getByLabel("采购缓存价").fill("0");
  await modal.getByLabel("采购输出价").fill("1.1");
  await modal.getByLabel("Compact 能力").selectOption("yes");
  expect(await modal.evaluate((e) => e.scrollWidth <= e.clientWidth)).toBe(
    true,
  );
  await confirm.click();
  await expect(queue.getByRole("article")).toHaveCount(2);
  await approve.click();
  await expect(modal).toContainText("重新上架");
  await expect(modal).toContainText("延迟 3 小时");
  await modal.getByLabel("采购币种").selectOption("CNY");
  await modal.getByLabel("Compact 能力").selectOption("no");
  await expect(
    modal.getByLabel("Compact 能力").locator("option[value=yes]"),
  ).toHaveCount(0);
  for (const label of ["采购输入价", "采购缓存价", "采购输出价"])
    await modal.getByLabel(label).fill("0");
  await confirm.click();
  await expect(queue.getByRole("article")).toHaveCount(1);
  await approve.click();
  await expect(modal.getByLabel("采购币种")).toHaveCount(0);
  await confirm.click();
  await expect(queue).toContainText("暂无申请");
  expect(writes).toEqual([
    {
      id: 105,
      action: "approve",
      procurement: {
        currency: "USD",
        fx: 7123456,
        buy_input: 1,
        buy_cached: 0,
        buy_output: 1_100_000,
        compact: true,
      },
    },
    {
      id: 106,
      action: "approve",
      procurement: {
        currency: "CNY",
        fx: 1_000_000,
        buy_input: 0,
        buy_cached: 0,
        buy_output: 0,
        compact: false,
      },
    },
    { id: 107, action: "approve" },
  ]);
  expect(unexpected).toEqual([]);
});

test("运营拒绝与取消排期须留理由，翻页和筛选不复用上次列表，迟到快照不能覆盖新页面", async ({
  page,
}) => {
  await mock(page, true);
  const writes: unknown[] = [];
  let release!: () => void;
  const delayed = new Promise<void>((resolve) => (release = resolve));
  let loading = false;
  const future = {
    ...increase,
    id: 109,
    status: "scheduled",
    effective_at: scheduled,
  };
  await page.route("**/api/admin/listings?*", async (r) => {
    const qs = new URL(r.request().url()).searchParams;
    const state = qs.get("status");
    const first = qs.get("page") === "1";
    if (state === "all") {
      loading = true;
      await delayed;
      return r.fulfill({
        json: { items: [{ ...proposal, model: "late-response" }], more: false },
      });
    }
    const items =
      state === "pending" && !writes.length
        ? [proposal]
        : state === "scheduled" && writes.length < 2
          ? [future]
          : state === "cancelled"
            ? [
                {
                  ...future,
                  id: first ? 11 : 10,
                  status: "cancelled",
                  reason: first ? "成本调整" : "较早的记录",
                },
              ]
            : [];
    await r.fulfill({ json: { items, more: first && state === "cancelled" } });
  });
  await page.route("**/api/admin/listings/review", (r) => {
    const body = r.request().postDataJSON();
    writes.push(body);
    return r.fulfill({
      json: {
        proposal: {
          ...proposal,
          id: body.id,
          status: body.action === "reject" ? "rejected" : "cancelled",
        },
      },
    });
  });
  await page.goto(admin);
  const status = page.getByLabel("报价审核状态"),
    modal = page.getByRole("dialog");
  for (const [i, decision] of ["驳回", "取消排期"].entries()) {
    if (i) await status.selectOption("scheduled");
    await page.getByRole("button", { name: decision, exact: true }).click();
    await modal.getByLabel("处理理由").fill("   ");
    const confirm = modal.getByRole("button", { name: "确认" + decision });
    await confirm.click();
    await expect(modal.getByRole("alert")).toContainText("请填写处理理由");
    expect(writes).toHaveLength(i);
    await modal.getByLabel("处理理由").fill("  成本调整  ");
    await confirm.click();
    await expect(page.getByText("此状态下暂无申请")).toBeVisible();
  }
  expect(writes).toEqual([
    { id: 105, action: "reject", reason: "成本调整" },
    { id: 109, action: "cancel", reason: "成本调整" },
  ]);
  await status.selectOption("all");
  try {
    await expect.poll(() => loading).toBe(true);
    await status.selectOption("cancelled");
    await expect(page.getByText(/处理说明.*成本调整/)).toBeVisible();
  } finally {
    release();
  }
  await page.getByRole("button", { name: "下一页" }).click();
  await expect(page.getByText(/较早的记录/)).toBeVisible();
  await expect(page.getByText("late-response")).toHaveCount(0);
  await expect(page.getByRole("button", { name: "下一页" })).toBeDisabled();
  await page.getByRole("button", { name: "上一页" }).click();
  await expect(page.getByText(/处理说明.*成本调整/)).toBeVisible();
});

test("拒绝跨商家快照，断网后手动重读，旧版本冲突或提交结果未确认时不能重放", async ({
  page,
}) => {
  await mock(page);
  let reads = 0,
    submissions = 0;
  let price = offer;
  await page.route("**/api/merchant/listings?page=1", (r) => {
    if (++reads === 1)
      return r.fulfill({
        json: {
          ...base,
          provider: "another",
          offers: [{ ...offer, model: "only-for-neighbor" }],
        },
      });
    if (reads === 2) return r.abort();
    return r.fulfill({ json: { ...base, offers: [price] } });
  });
  const reduction = {
    ...increase,
    kind: "decrease",
    input: 1_000_000,
    cached: 0,
    requires_review: false,
    delay_hours: 0,
    status: "preview",
  };
  await page.route("**/api/merchant/listings/preview", (r) =>
    r.fulfill({ json: { proposal: { ...reduction, current_id: price.id } } }),
  );
  await page.route("**/api/merchant/listings/submit", (r) => {
    expect(r.request().postDataJSON().current_id).toBe(price.id);
    if (++submissions === 1) {
      price = { ...offer, id: 85 };
      return r.fulfill({
        status: 409,
        json: { error: { message: "版本冲突" } },
      });
    }
    price = { ...price, id: 86, input: reduction.input };
    return r.abort();
  });
  await page.goto(merchant);
  const modal = page.getByRole("dialog"),
    again = page.getByRole("button", { name: "重新加载报价" });
  await expect(page.getByText(/当前商家或权限已变化/)).toBeVisible();
  await expect(page.getByText("only-for-neighbor")).toHaveCount(0);
  await again.click();
  await expect(page.getByText(/报价读取失败/)).toBeVisible();
  await again.click();
  for (const [i, note] of ["申请状态已变化", "未能确认提交结果"].entries()) {
    await page.getByRole("button", { name: "调整报价" }).click();
    await modal.getByLabel("未缓存输入售价").fill("1");
    await modal.getByRole("button", { name: "预览变更" }).click();
    await expect(modal).toContainText("提交后立即生效");
    await modal.getByRole("button", { name: "确认提交" }).click();
    await expect(modal.getByRole("alert")).toContainText(note);
    await expect(modal.getByRole("button", { name: "确认提交" })).toHaveCount(
      0,
    );
    await modal.getByRole("button", { name: "刷新并核对" }).click();
    await expect(page.getByRole("region", { name: "当前报价" })).toContainText(
      "#" + (85 + i),
    );
  }
  expect(submissions).toBe(2);
  expect(reads).toBe(5);
});

test("恰好涨 25% 且输出降价时按服务端排期，重复确认只写一次，撤回后纯降价立即发布", async ({
  page,
}) => {
  const unexpected = await mock(page);
  const mixed = {
    ...increase,
    input: 2_500_000,
    cached: 0,
    output: 3_000_000,
    requires_review: false,
  };
  const cheaper = {
    ...mixed,
    id: 106,
    input: 1_500_000,
    kind: "decrease",
    delay_hours: 0,
  };
  let data = { ...base, offers: [offer] };
  const writes: unknown[] = [];
  // 模拟已送达但尚未应答的写操作。连按两次确认不得并发写入，期间也不能退回重新预览。
  let release!: () => void;
  const answering = new Promise<void>((resolve) => {
    release = resolve;
  });
  await page.route("**/api/merchant/listings?page=1", (r) =>
    r.fulfill({ json: data }),
  );
  await page.route("**/api/merchant/listings/preview", (r) => {
    const p = writes.length ? cheaper : mixed;
    return r.fulfill({ json: { proposal: { ...p, status: "preview" } } });
  });
  await page.route("**/api/merchant/listings/submit", async (r) => {
    writes.push(r.request().postDataJSON());
    if (writes.length === 1) {
      await answering;
      const p = { ...mixed, status: "scheduled", effective_at: scheduled };
      data = { ...data, pending: [p] };
      return r.fulfill({ json: { proposal: p } });
    }
    const p = {
      ...cheaper,
      status: "published",
      price_id: 85,
      published_at: time,
    };
    data = {
      ...data,
      offers: [{ ...offer, id: 85, input: p.input, output: p.output }],
      history: [p, ...data.history],
    };
    return r.fulfill({ json: { proposal: p } });
  });
  await page.route("**/api/merchant/listings/withdraw", (r) => {
    expect(r.request().postDataJSON()).toEqual({ id: mixed.id });
    data = {
      ...data,
      pending: [],
      history: [{ ...mixed, status: "withdrawn" }],
    };
    return r.fulfill({ json: { ok: true } });
  });
  await page.goto(merchant);
  const modal = page.getByRole("dialog");
  const current = page.getByRole("region", { name: "当前报价" });
  const pending = page.getByRole("region", { name: "处理中" });
  const edit = current.getByRole("button", { name: "调整报价" });
  const preview = modal.getByRole("button", { name: "预览变更" });
  await edit.click();
  await fillRetail(page, ["2.5", "0", "3"]);
  await preview.click();
  const summary = modal.getByRole("group", { name: "只读报价预览" });
  await expect(summary).toContainText("提交后延迟 3 小时");
  await expect(summary).not.toContainText("运营审核");
  try {
    await modal.locator("form").evaluate((form: HTMLFormElement) => {
      form.requestSubmit();
      form.requestSubmit();
    });
    await expect.poll(() => writes.length).toBe(1);
    await expect(
      modal.getByRole("button", { name: "返回修改" }),
    ).toBeDisabled();
  } finally {
    release();
  }
  await expect(pending).toContainText("19:09:10");
  await expect(current).not.toContainText("¥2.50");
  await pending.getByRole("button", { name: "撤回申请" }).click();
  await modal.getByRole("button", { name: "确认撤回申请" }).click();
  await edit.click();
  await fillRetail(page, ["1.5", "0", "3"]);
  await preview.press("Enter");
  await expect(summary).toContainText("提交后立即生效");
  await modal.getByRole("button", { name: "确认提交" }).press("Enter");
  await expect(current).toContainText("¥1.50");
  await expect(page.getByRole("region", { name: "申请历史" })).toContainText(
    "报价版本 #85",
  );
  expect(writes).toHaveLength(2);
  expect(unexpected).toEqual([]);
});

test("取消慢预览后重新上架使用下架版本，迟到响应不能改变新草稿", async ({
  page,
}) => {
  const unexpected = await mock(page);
  const listing = { ...increase, ...rates, kind: "relist", delay_hours: 0 };
  const previews: unknown[] = [];
  const writes: unknown[] = [];
  let data = {
    ...base,
    offers: [{ ...offer, offered: false, available: false }],
  };
  let release!: () => void;
  const answer = new Promise<void>((resolve) => {
    release = resolve;
  });
  await page.route("**/api/merchant/listings?page=1", (r) =>
    r.fulfill({ json: data }),
  );
  await page.route("**/api/merchant/listings/preview", async (r) => {
    const body = r.request().postDataJSON();
    previews.push(body);
    if (previews.length === 1) await answer;
    return r.fulfill({
      json: { proposal: { ...listing, ...body, status: "preview" } },
    });
  });
  await page.route("**/api/merchant/listings/submit", (r) => {
    writes.push(r.request().postDataJSON());
    data = { ...data, pending: [listing] };
    return r.fulfill({ json: { proposal: listing } });
  });
  await page.goto(merchant);
  const modal = page.getByRole("dialog");
  const relist = page.getByRole("button", { name: "重新上架" });
  const preview = modal.getByRole("button", { name: "预览变更" });
  await relist.click();
  await fillRetail(page, ["1", "0", "2"]);
  await preview.click();
  try {
    await expect.poll(() => previews.length).toBe(1);
    await page.keyboard.press("Escape");
    await expect(modal).toHaveCount(0);
    await relist.click();
    await expect(
      modal.getByLabel("未缓存输入售价", { exact: true }),
    ).toHaveValue("2.00");
  } finally {
    release();
  }
  await preview.click();
  await expect(modal).toContainText("运营审核通过后立即生效");
  await modal.getByRole("button", { name: "确认提交" }).click();
  await expect(page.getByRole("region", { name: "处理中" })).toContainText(
    "重新上架",
  );
  expect(writes).toEqual([
    {
      application_id: access.id,
      model: model.model,
      base_id: model.base_id,
      current_id: offer.id,
      base_compact: model.compact,
      active: true,
      ...rates,
    },
  ]);
  expect(previews[1]).toEqual(writes[0]);
  expect(unexpected).toEqual([]);
});

test("运营审核超时后不能重放，须刷新核对已落库的审批结果", async ({ page }) => {
  const unexpected = await mock(page, true);
  await page.clock.install();
  let writes = 0;
  let release!: () => void;
  const answer = new Promise<void>((resolve) => {
    release = resolve;
  });
  const accepted = {
    ...increase,
    status: "scheduled",
    effective_at: scheduled,
  };
  await page.route("**/api/admin/listings?status=pending&page=1", (r) =>
    r.fulfill({ json: { items: writes ? [] : [increase], more: false } }),
  );
  await page.route("**/api/admin/listings?status=scheduled&page=1", (r) =>
    r.fulfill({ json: { items: [accepted], more: false } }),
  );
  await page.route("**/api/admin/listings/review", async (r) => {
    writes++;
    // 写入已完成，只有应答延迟。服务端下次读取已经能看到排期。
    await answer;
    return r.fulfill({ json: { proposal: accepted } });
  });
  await page.goto(admin);
  const queue = page.getByRole("region", { name: "报价审核" });
  const modal = page.getByRole("dialog");
  await queue.getByRole("button", { name: "通过审核" }).click();
  try {
    await modal.getByRole("button", { name: "确认通过审核" }).click();
    await expect.poll(() => writes).toBe(1);
    await page.clock.fastForward(31_000);
    await expect(modal.getByRole("alert")).toContainText("未能确认提交结果");
    await expect(
      modal.getByRole("button", { name: "确认通过审核" }),
    ).toHaveCount(0);
    await modal.getByRole("button", { name: "刷新并核对" }).click();
    await expect(queue).toContainText("此状态下暂无申请");
    await queue.getByLabel("报价审核状态").selectOption("scheduled");
    await expect(queue).toContainText("19:09:10");
  } finally {
    release();
  }
  expect(writes).toBe(1);
  expect(unexpected).toEqual([]);
});

test("原报价规格失配时按新能力重新上架，能力再次变化必须刷新预览", async ({
  page,
}) => {
  const unexpected = await mock(page);
  const data = {
    ...base,
    models: [{ ...model, compact: false, context_limit: 65_536, base_id: 90 }],
    offers: [{ ...offer, available: false, relist_required: true }],
  };
  await page.route("**/api/merchant/listings?page=1", (r) =>
    r.fulfill({ json: data }),
  );
  let submits = 0;
  await page.route("**/api/merchant/listings/preview", (r) => {
    expect(r.request().postDataJSON()).toMatchObject({
      base_compact: false,
      base_id: 90,
      current_id: offer.id,
    });
    return r.fulfill({
      status: 409,
      json: {
        error: { message: "型号的 Compact 能力已变化，请刷新后重新预览" },
      },
    });
  });
  await page.route("**/api/merchant/listings/submit", (r) => {
    submits++;
    return r.abort();
  });
  await page.goto(merchant);
  const current = page.getByRole("region", { name: "当前报价" });
  await expect(current).toContainText("需重新上架");
  await expect(current.getByRole("button", { name: "调整报价" })).toHaveCount(
    0,
  );
  await current.getByRole("button", { name: "重新上架" }).click();
  const modal = page.getByRole("dialog");
  await expect(modal).toContainText("平台规格或 Compact 能力已变化");
  await expect(modal).toContainText("65,536");
  await modal.getByRole("button", { name: "预览变更" }).click();
  await expect(modal.getByRole("alert")).toBeVisible();
  await expect(modal.getByRole("button", { name: "确认提交" })).toHaveCount(0);
  expect(submits).toEqual(0);
  expect(unexpected).toEqual([]);
});
