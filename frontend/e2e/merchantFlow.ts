/** 复用已建立的两个真实测试会话。客户通过入驻接管既有商家的零售价，
 * 审批和报价均走站点真实接口。仅在临时数据库启用站内提醒，不选择邮件或发起额外推理。
 */
import { expect, type Page } from "@playwright/test";

/** 从运营代管移交自助经营，再验证降价提醒、缓存涨价的审核及待生效期间的撤回。 */
export async function verifyMerchantFlow(admin: Page, customer: Page) {
  const modal = customer.getByRole("dialog");
  const manager = admin.getByRole("dialog");
  const visit = async (name: string) =>
    customer.getByRole("link", { name, exact: true }).click();
  await visit("低价提醒");
  const alerts = customer.getByRole("switch", { name: "站内提醒" });
  await expect(alerts).not.toBeChecked();
  await alerts.click();
  await expect(alerts).toBeChecked();
  await expect(
    customer.getByRole("switch", { name: "邮件摘要" }),
  ).not.toBeChecked();

  await visit("商家中心");
  const access = customer.getByRole("region", { name: "入驻管理" });
  await access.getByLabel("商家名称").fill("北辰算力");
  await access.getByLabel("业务说明").fill("演示商业授权，仅限本次回归");
  await access.getByRole("checkbox", { name: /商业使用授权/ }).check();
  await access.getByRole("button", { name: "提交申请" }).click();
  await modal.getByRole("button", { name: "确认提交" }).click();
  await expect(access).toContainText("待审核");
  await admin
    .getByRole("navigation", { name: "运营管理" })
    .getByRole("link", { name: "商家审核", exact: true })
    .click();
  await admin.getByRole("button", { name: "通过申请", exact: true }).click();
  await manager
    .getByRole("combobox", { name: "商家授权池" })
    .selectOption("north");
  const confirm = manager.getByRole("button", { name: "确认通过" });
  await expect(confirm).toBeDisabled();
  await manager.getByRole("checkbox").check();
  await confirm.click();
  await expect(manager).toHaveCount(0);
  await customer.getByRole("button", { name: "刷新入驻状态" }).click();
  const live = customer.getByRole("region", { name: "当前报价" });
  const pending = customer.getByRole("region", { name: "处理中" });
  await expect(live).toContainText("ts-demo");
  // 降价后最大预留为 ¥0.0132，低于平台与另外一家。预览不产生通知，确认后才可见。
  const edit = live.getByRole("button", { name: "调整报价" });
  await edit.click();
  await modal.getByLabel("未缓存输入售价", { exact: true }).fill("0.5");
  await modal.getByLabel("缓存输入售价", { exact: true }).fill("0.1");
  await modal.getByLabel("输出售价", { exact: true }).fill("0.8");
  const preview = modal.getByRole("button", { name: "预览变更" });
  const submit = modal.getByRole("button", { name: "确认提交" });
  await preview.click();
  await expect(modal).toContainText("立即生效");
  const inbox = async () =>
    (await customer.request.get("/api/price-alerts")).json();
  expect((await inbox()).items).toHaveLength(0);
  await submit.click();
  await expect(live).toContainText("¥0.50");
  await customer.getByRole("button", { name: "刷新工作区" }).click();
  const bell = customer.getByRole("link", { name: "查看未读低价提醒" });
  await bell.click();
  await expect(
    customer.getByRole("listitem").filter({ hasText: "ts-demo" }),
  ).toContainText("北辰算力");
  expect((await inbox()).items).toMatchObject([
    { model: "ts-demo", provider: "north", reserve: 13200 },
  ]);
  await visit("商家中心");
  await expect(bell).toBeVisible();
  await bell.click();
  const mark = customer.getByRole("button", { name: "全部标为已读" });
  await mark.click();
  await expect(mark).toHaveCount(0);
  await visit("商家中心");
  await expect(bell).toHaveCount(0);
  // 只改缓存输入，从 0.10 到 0.13 超过 25%。审核后仍保持旧的有效版本。
  await edit.click();
  await modal.getByLabel("缓存输入售价", { exact: true }).fill("0.13");
  await preview.click();
  await expect(modal).toContainText("延迟 3 小时");
  await submit.click();
  await expect(pending).toContainText("待审核");
  await admin.getByRole("link", { name: "报价审核", exact: true }).click();
  const queue = admin.getByRole("region", { name: "报价审核" });
  await queue.getByRole("button", { name: "通过审核" }).click();
  await expect(manager.getByLabel("采购币种")).toHaveCount(0);
  await manager.getByRole("button", { name: "确认通过审核" }).click();
  await expect(queue).toContainText("暂无申请");
  await customer.getByRole("button", { name: "刷新报价" }).click();
  await expect(pending).toContainText("待生效");
  await expect(live).toContainText("¥0.10");
  await pending.getByRole("button", { name: "撤回申请" }).click();
  await modal.getByRole("button", { name: "确认撤回申请" }).click();
  await expect(
    customer.getByRole("region", { name: "申请历史" }),
  ).toContainText("已撤回");
  // 旧管理页只能维护采购和销售开关。排期与撤回也不得修改之前结算的客户账单。
  await admin.getByRole("link", { name: "商家管理", exact: true }).click();
  await admin.getByRole("button", { name: "采购与销售" }).click();
  await expect(manager.locator("#buyinput")).toHaveValue("0.50");
  await expect(manager.locator("#input")).toHaveCount(0);
  // 通过浏览器历史离开运营页时，旧的采购表单必须卸载。返回审核页再办理重新上架。
  await admin.goBack();
  await expect(manager).toHaveCount(0);
  await expect(queue).toBeVisible();
  await live.getByRole("button", { name: "下架", exact: true }).click();
  await preview.click();
  await submit.click();
  await expect(live).toContainText("已下架");
  expect((await inbox()).items[0].current).toBe(false);
  await live.getByRole("button", { name: "重新上架" }).click();
  await preview.click();
  await expect(modal).toContainText("重新上架");
  await submit.click();
  await expect(pending).toContainText("待审核");
  await queue.getByRole("button", { name: "刷新报价" }).click();
  await queue.getByRole("button", { name: "通过审核" }).click();
  await manager.getByLabel("采购币种").selectOption("CNY");
  await manager.getByLabel("采购输入价").fill("0.3");
  await manager.getByLabel("采购缓存价").fill("0");
  await manager.getByLabel("采购输出价").fill("0.6");
  await manager.getByLabel("Compact 能力").selectOption("no");
  await manager.getByRole("button", { name: "确认通过审核" }).click();
  await expect(queue).toContainText("暂无申请");
  await customer.getByRole("button", { name: "刷新报价" }).click();
  await expect(live).toContainText("在售");
  // 同价重新上架不会制造新低。旧提醒固定指向历史版本，已结账单仍按原价查询。
  expect((await inbox()).items).toHaveLength(1);
  const bills = await (
    await customer.request.get("/api/data/requests?provider=north")
  ).json();
  expect(bills.items[0]).toMatchObject({ fee: 140, price_input: 1000000 });
}
