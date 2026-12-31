/** 市场本地预览使用公开报价和分接口采样。仅预估先后顺序，不探测上游，也不会为客户发起推理。 */
import { estimate } from "./api";
import type { Offer, OfferEndpoint, Provider } from "./merchant";
import { validateRouting, type Routing, type RoutingDraft } from "./routing";

/** 市场预检与快捷创建共用新密钥的订阅范围。刷新时不删除草稿里已退订的商家，
 * 避免把仅限指定商家变成不限。已有密钥允许保留原限制，因此不对其应用这项检查。 */
export function marketRouting(
  draft: RoutingDraft,
  providers: Provider[],
): ReturnType<typeof validateRouting> {
  const policy = validateRouting(draft);
  if (!policy.routing) return policy;
  const subscribed = new Set(
    providers.filter((v) => v.subscribed).map((v) => v.id),
  );
  const selected = new Set([
    ...policy.routing.providers,
    ...policy.routing.rules.flatMap((rule) => rule.providers),
  ]);
  const stale = [...selected].filter((id) => !subscribed.has(id));
  if (stale.length)
    return {
      error:
        "草稿中的商家 " +
        stale.join("、") +
        " 已退订，请重新订阅或在高级设置中移除。",
    };
  return policy;
}

/** 只比较本次入口的样本和线路状态。缺少某协议的统计时保持未知，不借用 Responses，也不把零成功率当作空值。 */
function stats(p: Offer, endpoint: OfferEndpoint) {
  const prefix = endpoint === "responses" ? "" : (`${endpoint}_` as const);
  const samples = p[`${prefix}samples` as const] ?? 0;
  const success = p[`${prefix}success_bps` as const];
  const state = p[`${prefix}availability` as const];
  const available = p[`${prefix}available` as const];
  // 旧接口只有布尔值。不能把 false 猜成明确缺少型号，以免未经允许在预览中切到更贵的商家。
  const availability =
    state ??
    (available == null ? undefined : available ? "available" : "unavailable");
  return {
    samples,
    success,
    latency: p[`${prefix}latency_ms` as const],
    availability,
    measured: samples >= 5 && success != null,
  };
}

/** 供应方目录预检结果优先于此处的本地线路配置快照。 */
export function availabilityText(availability: Offer["availability"]) {
  switch (availability) {
    case "available":
      return "可调度";
    case "missing":
      return "线路不支持该模型或接口";
    case "unavailable":
      return "暂无可用线路";
    default:
      return "状态待核对";
  }
}

/** 同一型号同一输出上限，先算完整上下文的微元预留，按密钥和模型两层限制标明候选资格。
 * 模型商家列表已在校验时确认为密钥范围的子集。比较表保留不合格报价，方便用户了解差异。 */
export function rankOffers(
  offers: Offer[],
  routing: Routing,
  model: string,
  output: number,
  endpoint: OfferEndpoint,
) {
  const rule = routing.rules.find((item) => item.model === model);
  const ids = rule?.providers.length ? rule.providers : routing.providers;
  const rows = offers
    .filter((p) => endpoint !== "compact" || p.compact)
    .map((p) => {
      const amount = estimate(p, p.context_limit, 0, output);
      const priority = ids.indexOf(p.provider);
      const excluded =
        ids.length && priority < 0
          ? "不在指定范围"
          : routing.max_reserve && amount > BigInt(routing.max_reserve)
            ? "超过预留上限"
            : rule?.max_input && Number(p.input) > rule.max_input
              ? "超过输入单价上限"
              : rule?.max_output && Number(p.output) > rule.max_output
                ? "超过输出单价上限"
                : "";
      return { p, amount, excluded, priority, ...stats(p, endpoint) };
    });
  return rows.sort((a, b) => {
    if (!!a.excluded !== !!b.excluded) return a.excluded ? 1 : -1;
    if (routing.strategy === "priority" && a.priority !== b.priority)
      return a.priority - b.priority;
    if (routing.strategy === "quality") {
      if (a.measured !== b.measured) return a.measured ? -1 : 1;
      if (a.measured && b.measured) {
        if (a.success !== b.success) return b.success! - a.success!;
        // 无完成样本时耗时可能为空。相同成功率下先选择有可比耗时的商家。
        if (a.latency != null && b.latency != null && a.latency !== b.latency)
          return a.latency - b.latency;
        if ((a.latency == null) !== (b.latency == null))
          return a.latency == null ? 1 : -1;
      }
    }
    if (a.amount !== b.amount) return a.amount < b.amount ? -1 : 1;
    return a.p.provider < b.p.provider
      ? -1
      : a.p.provider > b.p.provider
        ? 1
        : 0;
  });
}

/** 预检只展示固定原因，禁止把后台线路诊断或地址作为未入选原因透传到页面。 */
export function skippedText(reason: string) {
  switch (reason) {
    case "limit":
      return "超出规则限制";
    case "unavailable":
      return "暂无可用线路";
    case "missing":
      return "不支持该模型或接口";
    case "protocol":
      return "无法完整保留工具或参数";
    case "error":
      return "目录预检失败";
    default:
      return "已跳过";
  }
}
