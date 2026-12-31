/** 调度页只使用浏览器内模拟的管理员会话和演示线路。网络请求全部拦截，
 * 密钥只用无效的测试占位值，不把提交内容或失败响应写进调试输出。 */
import { expect, test, type Page } from "@playwright/test";

const origin = "https://upstream.example.test";
const healthy = {
  failures: 0,
  cooldown_until: null as string | null,
  samples: 80,
  success_bps: 9875 as number | null,
  latency_ms: 210 as number | null,
};
const upstream = {
  id: "north-1",
  provider: "north",
  origin,
  allowed: true,
  priority: 10,
  weight: 75,
  active: true,
  compact: true,
  models: ["ts-demo"],
  model_map: { "ts-demo": "vendor/demo" },
  revision: 7,
  generation: 2,
  health: healthy,
};
const data = {
  configured: true,
  origins: [origin],
  legacy: ["station", "north"],
  routes: [upstream],
};

/** 仅模拟登录身份。意料外的 API 一律拒绝，页面不能带着模拟数据访问本机真实网关。 */
async function profile(page: Page, isAdmin = () => true) {
  await page.route("**/api/**", (route) => route.abort());
  await page.route("**/v1/**", (route) => route.abort());
  await page.route("**/api/public", (route) =>
    route.fulfill({
      json: { settings: { site: "TransferStation" }, prices: [] },
    }),
  );
  await page.route("**/api/me", (route) =>
    route.fulfill({
      json: {
        user: {
          admin: isAdmin(),
          email: "ops@example.test",
          balance: 0,
          held: 0,
        },
        stats: [{ day: "2026-01-01", calls: 0, fee: 0, tokens: 0, cached: 0 }],
      },
    }),
  );
  await page.route("**/api/data/requests?*", (route) =>
    route.fulfill({ json: { items: [], more: false } }),
  );
}

test("目录读取失败可重试，未部署主密钥时只提示环境授权，普通账号不读取线路", async ({
  page,
}) => {
  let admin = true;
  await profile(page, () => admin);
  let loads = 0;
  await page.route("**/api/admin/routes", (route) => {
    loads++;
    if (loads === 1) return route.fulfill({ status: 503, json: {} });
    return route.fulfill({
      json: { ...data, configured: false, origins: [], routes: [] },
    });
  });
  await page.goto("/app/#admin/routes");
  await page.getByRole("button", { name: "线路读取失败，重新加载" }).click();
  await expect(page.getByRole("button", { name: "新增线路" })).toBeDisabled();
  await expect(page.getByRole("alert")).toContainText("UPSTREAM_MASTER_KEY");
  await expect(page.getByText(/仍使用环境授权/)).toContainText(
    "station、north",
  );
  // 只替换身份接口，避免覆盖上面的线路计数器，确保客户深链接不会触发管理请求。
  admin = false;
  await page.reload();
  await expect(
    page.getByRole("heading", { name: "控制台", exact: true }),
  ).toBeVisible();
  await expect(page.getByRole("button", { name: "新增线路" })).toHaveCount(0);
  expect(loads).toBe(2);
});

test("同级分流区分主备、冷却和零样本，停用线路可用键盘核对原始目录", async ({
  page,
}) => {
  await profile(page);
  await page.setViewportSize({ width: 375, height: 812 });
  const alternateOrigin =
    "https://" + "very-long-host-".repeat(3) + "server.example.test";
  const routes = [
    upstream,
    {
      ...upstream,
      id: "north-2",
      weight: 25,
      health: {
        ...healthy,
        cooldown_until: new Date(Date.now() + 60000).toISOString(),
        failures: 3,
        samples: 3,
        success_bps: 0,
        latency_ms: null,
      },
    },
    {
      ...upstream,
      id: "north-backup",
      priority: 20,
      health: { ...healthy, samples: 0, success_bps: null, latency_ms: null },
    },
    {
      ...upstream,
      id: "north-paused",
      active: false,
      origin: alternateOrigin,
    },
    {
      ...upstream,
      id: "north-archived",
      active: false,
      origin: "https://archived.example.test",
      allowed: false,
    },
    { ...upstream, id: "south-1", provider: "south" },
  ];
  await page.route("**/api/admin/routes", (route) =>
    route.fulfill({
      json: { ...data, origins: [origin, alternateOrigin], routes },
    }),
  );
  let probes = 0;
  await page.route("**/api/admin/routes/probe", (route) => {
    const req = route.request();
    expect(req.method()).toBe("POST");
    expect(req.postDataJSON()).toEqual({ id: "north-paused" });
    if (++probes === 1) return route.fulfill({ status: 502, json: {} });
    return route.fulfill({ json: { models: ["vendor/demo"] } });
  });
  await page.goto("/app/#admin/routes");
  await page.getByLabel("筛选线路池").selectOption("north");
  await expect(page.getByRole("article")).toHaveCount(5);
  await expect(page.getByText(/仍使用环境授权/)).not.toContainText("north");
  const primary = page.getByRole("article", { name: "north-1" });
  await expect(primary).toContainText("主用");
  await expect(primary).toContainText("75%");
  await expect(primary).toContainText("98.75% 成功");
  await expect(primary).toContainText("210 ms");
  const cooling = page.getByRole("article", { name: "north-2" });
  await expect(cooling).toContainText("25%");
  await expect(cooling).toContainText("冷却至");
  await expect(cooling).toContainText("0% 成功");
  const backup = page.getByRole("article", { name: "north-backup" });
  await expect(backup).toContainText("备用");
  await expect(backup).toContainText("暂无样本");
  const archived = page.getByRole("article", { name: "north-archived" });
  await expect(archived).toContainText("来源未获准");
  await expect(
    archived.getByRole("button", { name: "核对目录" }),
  ).toBeDisabled();
  await expect(
    archived.getByRole("button", { name: "编辑线路" }),
  ).toBeDisabled();
  const paused = page.getByRole("article", { name: "north-paused" });
  await paused.locator("summary").press("Enter");
  await expect(paused.getByText("ts-demo → vendor/demo")).toBeVisible();
  await paused.getByRole("button", { name: "核对目录" }).press("Enter");
  const modal = page.getByRole("dialog");
  await modal.getByRole("button", { name: "重新核对" }).press("Enter");
  await expect(modal.getByText("vendor/demo", { exact: true })).toBeVisible();
  await modal.getByRole("button", { name: "完成" }).click();
  expect(probes).toBe(2);
  await page.getByRole("button", { name: "切换主题" }).click();
  await expect(page.locator("html")).toHaveAttribute("data-theme", "dark");
  for (const width of [320, 390, 820, 880, 1110, 1280]) {
    await page.setViewportSize({ width, height: 844 });
    expect(
      await page.evaluate(() => document.documentElement.scrollWidth),
    ).toBeLessThanOrEqual(width);
  }
});

test("新增线路提示接管，拒绝越界映射与客户密钥，提交后读取新的服务端快照", async ({
  page,
}) => {
  await profile(page);
  await page.setViewportSize({ width: 320, height: 800 });
  let writes = 0;
  const row = {
    ...upstream,
    id: "standard_1",
    provider: "station",
    priority: 0,
    weight: 1000,
    revision: 1,
    generation: 1,
  };
  await page.route("**/api/admin/routes", (route) => {
    const req = route.request();
    if (req.method() === "GET")
      return route.fulfill({ json: { ...data, routes: writes ? [row] : [] } });
    writes++;
    const { key, ...payload } = req.postDataJSON();
    expect(key === "example-only").toBe(true);
    expect(payload).toEqual({
      id: row.id,
      provider: "station",
      origin,
      protocol: "responses",
      priority: 0,
      weight: 1000,
      compact: true,
      active: true,
      models: ["ts-demo"],
      model_map: row.model_map,
      revision: 0,
    });
    return route.fulfill({ json: { ok: true, revision: 1, generation: 1 } });
  });
  await page.goto("/app/#admin/routes");
  await page.getByRole("button", { name: "新增线路" }).click();
  const modal = page.getByRole("dialog");
  await modal.getByLabel("线路编号").fill(row.id);
  await modal.getByLabel("线路池编号").fill("station");
  await expect(modal.getByRole("alert")).toContainText("不会退回环境授权");
  await modal.getByLabel("上游来源").selectOption(origin);
  await expect(modal.getByLabel("上游协议")).toHaveValue("responses");
  await modal.getByLabel("优先级").fill("0");
  await modal.getByLabel("同级权重").fill("1000");
  await modal.getByLabel("公开模型范围").fill("ts-demo");
  await modal.getByLabel("模型映射").fill("other = vendor/demo");
  await modal.getByLabel("启用线路").check();
  await modal.getByLabel("支持 Compact").check();
  const key = modal.getByLabel("上游密钥");
  const save = modal.getByRole("button", { name: "保存线路" });
  await key.fill("example-only");
  await save.click();
  await expect(modal.getByText(/映射左侧的型号/)).toBeVisible();
  await expect(key).toHaveValue("");
  await modal.getByLabel("模型映射").fill("ts-demo = vendor/demo");
  await key.fill("sk-ts-example");
  await save.click();
  await expect(modal.getByText(/不能使用本站客户密钥/)).toBeVisible();
  await expect(key).toHaveValue("");
  expect(writes).toBe(0);
  expect(await modal.evaluate((e) => e.scrollWidth <= e.clientWidth)).toBe(
    true,
  );
  await key.fill("example-only");
  await save.click();
  await expect(modal).toHaveCount(0);
  await expect(page.getByRole("article", { name: row.id })).toContainText(
    "主用 · 优先级 0",
  );
  await expect(page.getByText(/已接管环境授权/)).toBeVisible();
  expect(writes).toBe(1);
});

test("允许预先登记停用线路，达到启用上限时阻止误开，版本冲突只重新读取", async ({
  page,
}) => {
  await profile(page);
  // 八条主备线路已占满启用名额。第九条停用线路仍可编辑，空模型列表和空映射要保留。
  const routes = Array.from({ length: 9 }, (_, i) => ({
    ...upstream,
    id: "unit-" + i,
    active: i < 8,
    models: [],
    model_map: {},
  }));
  let writes = 0;
  await page.route("**/api/admin/routes", (route) => {
    const req = route.request();
    if (req.method() === "GET")
      return route.fulfill({ json: { ...data, routes } });
    writes++;
    expect(req.postDataJSON()).toEqual({
      id: "unit-8",
      provider: "north",
      origin,
      protocol: "responses",
      priority: 10,
      weight: 35,
      active: false,
      compact: true,
      models: [],
      model_map: {},
      revision: 7,
    });
    routes[8].weight = 41;
    routes[8].revision++;
    return route.fulfill({
      status: 409,
      json: { error: { message: "线路版本已变化，请刷新后重试" } },
    });
  });
  await page.goto("/app/#admin/routes");
  const ninth = page.getByRole("article", { name: "unit-8" });
  await ninth.getByRole("button", { name: "编辑线路" }).click();
  const modal = page.getByRole("dialog");
  const active = modal.getByLabel("启用线路");
  const save = modal.getByRole("button", { name: "保存线路" });
  await active.check();
  await save.click();
  await expect(modal.getByRole("alert")).toContainText("已启用 8 条");
  expect(writes).toBe(0);
  await active.uncheck();
  await modal.getByLabel("同级权重").fill("35");
  await save.click();
  await expect(modal.getByRole("alert")).toContainText("线路版本已变化");
  await modal.getByRole("button", { name: "放弃草稿并重新加载" }).click();
  await expect(ninth).toContainText("权重 41");
  expect(writes).toBe(1);
});

test("普通调整不提交密钥，冲突不重放，轮换凭据不回显并按新版本重新编辑", async ({
  page,
}) => {
  await profile(page);
  let writes = 0;
  await page.route("**/api/admin/routes", (route) => {
    const req = route.request();
    if (req.method() === "GET")
      return route.fulfill({
        json: {
          ...data,
          routes: [
            {
              ...upstream,
              revision: 7 + writes,
              active: writes === 0,
              generation: writes === 3 ? 3 : 2,
            },
          ],
        },
      });
    writes++;
    const { key, ...payload } = req.postDataJSON();
    expect(payload).toEqual({
      id: "north-1",
      provider: "north",
      origin,
      protocol: "responses",
      priority: 10,
      weight: 75,
      active: false,
      compact: true,
      models: upstream.models,
      model_map: upstream.model_map,
      revision: 6 + writes,
    });
    if (writes === 1) expect(key === undefined).toBe(true);
    else expect(key === "rotation-example").toBe(true);
    // 代理发生错误并错误地回显请求值，界面必须只显示固定的安全提示。
    if (writes === 2)
      return route.fulfill({
        status: 409,
        json: { error: { message: "rotation-example" } },
      });
    return route.fulfill({
      json: {
        ok: true,
        revision: 7 + writes,
        generation: writes === 3 ? 3 : 2,
      },
    });
  });
  await page.goto("/app/#admin/routes");
  const row = page.getByRole("article", { name: "north-1" });
  const edit = row.getByRole("button", { name: "编辑线路" });
  const modal = page.getByRole("dialog");
  const rotate = modal.getByLabel("轮换密钥");
  const save = modal.getByRole("button", { name: "保存线路" });
  await edit.click();
  await expect(modal.getByLabel("线路编号")).not.toBeEditable();
  await expect(modal.getByLabel("线路池编号")).not.toBeEditable();
  await expect(modal.getByLabel("上游来源")).toBeDisabled();
  await expect(modal.locator("input[type=password]")).toHaveCount(0);
  await modal.getByLabel("启用线路").uncheck();
  await expect(modal.getByRole("alert")).toContainText("最后一条");
  await save.click();
  await expect(row).toContainText("已停用");
  await edit.click();
  await rotate.check();
  const key = modal.getByLabel("新上游密钥");
  await key.fill("rotation-example");
  await save.click();
  await expect(modal.getByRole("alert")).toContainText("未能确认保存结果");
  await expect(key).toHaveValue("");
  await expect(page.locator("body")).not.toContainText("rotation-example");
  expect(writes).toBe(2);
  await modal.getByRole("button", { name: "放弃草稿并重新加载" }).click();
  await edit.click();
  await expect(modal).toContainText("版本 9");
  await rotate.check();
  await key.fill("rotation-example");
  await modal.getByRole("button", { name: "取消" }).click();
  await edit.click();
  await rotate.check();
  await expect(key).toHaveValue("");
  await key.fill("rotation-example");
  await save.click();
  await expect(modal).toHaveCount(0);
  await edit.click();
  await expect(modal).toContainText("版本 10 · 授权代次 3");
  expect(writes).toBe(3);
  expect(
    await page.evaluate(() =>
      [
        location.href,
        JSON.stringify(localStorage),
        JSON.stringify(sessionStorage),
      ].some((x) => x.includes("rotation-example")),
    ),
  ).toBe(false);
});

test("旧线路沿用 Responses，切换协议时关闭 Compact，重读服务端版本和代次", async ({
  page,
}) => {
  await profile(page);
  await page.setViewportSize({ width: 320, height: 790 });
  const writes: { protocol: string; compact: boolean; revision: number }[] = [];
  const catalog = {
    ...upstream,
    id: "north-messages",
    protocol: "messages",
    compact: false,
  };
  await page.route("**/api/admin/routes", (route) => {
    const request = route.request();
    if (request.method() === "GET") {
      const latest = writes.at(-1);
      const current = latest
        ? {
            ...upstream,
            protocol: latest.protocol,
            compact: latest.compact,
            revision: latest.revision + 1,
            generation: upstream.generation + writes.length,
          }
        : upstream;
      return route.fulfill({ json: { ...data, routes: [current, catalog] } });
    }
    const body = request.postDataJSON();
    // 更换协议不暗示换密钥。浏览器不提交旧授权，也不自行计算下一代次。
    expect("key" in body || "generation" in body).toBe(false);
    const { protocol, compact, revision } = body;
    writes.push({ protocol, compact, revision });
    return route.fulfill({ json: { ok: true } });
  });
  await page.goto("/app/#admin/routes");
  const row = page.getByRole("article", { name: "north-1" });
  const edit = row.getByRole("button", { name: "编辑线路" });
  const modal = page.getByRole("dialog");
  const protocol = modal.getByLabel("上游协议");
  const compact = modal.getByLabel("支持 Compact");
  const save = modal.getByRole("button", { name: "保存线路" });
  // 同池已有另一条 Messages 线路。它不能稀释原生 Responses 的配置占比。
  await expect(row).toContainText("Responses");
  await expect(row).toContainText("100%");
  await expect(row).toContainText("Compact");
  await edit.press("Enter");
  await expect(protocol).toHaveValue("responses");
  await expect(compact).toBeChecked();
  await expect(modal).toContainText("GET /v1/models");
  await expect(modal).toContainText("POST /v1/responses");
  await protocol.selectOption("chat");
  await expect(protocol).toHaveValue("chat");
  await expect(compact).toBeDisabled();
  await expect(compact).not.toBeChecked();
  await expect(modal).toContainText("POST /v1/chat/completions");
  await expect(modal).toContainText("Authorization: Bearer");
  await expect(modal.getByRole("alert")).toContainText("递增授权代次");
  await expect(modal.getByRole("alert")).toContainText("旧会话无法续聊");
  await protocol.press("Home");
  await expect(compact).toBeEnabled();
  await expect(compact).not.toBeChecked();
  await expect(modal.getByRole("alert")).toHaveCount(0);
  await protocol.selectOption("chat");
  await save.click();
  await expect(row).toContainText("Chat Completions");
  await expect(row).not.toContainText("Compact");
  await edit.click();
  await expect(protocol).toHaveValue("chat");
  await expect(modal).toContainText("版本 8 · 授权代次 3");
  await protocol.selectOption("messages");
  await expect(compact).toBeDisabled();
  await expect(modal).toContainText("POST /v1/messages");
  await expect(modal).toContainText("X-Api-Key");
  await expect(modal).toContainText("Anthropic-Version: 2023-06-01");
  await expect(modal).not.toContainText("Authorization: Bearer");
  expect(await modal.evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(
    true,
  );
  await save.press("Enter");
  await expect(row).toContainText("Messages");
  await expect(row).toContainText("50%");
  await edit.click();
  await expect(protocol).toHaveValue("messages");
  await expect(modal).toContainText("版本 9 · 授权代次 4");
  expect(writes).toEqual([
    { protocol: "chat", compact: false, revision: 7 },
    { protocol: "messages", compact: false, revision: 8 },
  ]);
});

test("新协议超出当前管理端支持范围时不误用 Responses，也不允许编辑和核对", async ({
  page,
}) => {
  await profile(page);
  await page.route("**/api/admin/routes", (route) =>
    route.fulfill({
      json: { ...data, routes: [{ ...upstream, protocol: "future" }] },
    }),
  );
  await page.goto("/app/#admin/routes");
  const row = page.getByRole("article", { name: "north-1" });
  await expect(row).toContainText("未知协议");
  await expect(row).not.toContainText("Compact");
  await expect(row.getByRole("button", { name: "编辑线路" })).toBeDisabled();
  await expect(row.getByRole("button", { name: "核对目录" })).toBeDisabled();
});
