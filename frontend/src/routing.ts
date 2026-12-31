/** 客户商家策略在密钥编辑、市场免费核对和调用历史中共用。金额在 API 边界转为整数微元。 */
import { decimal, micros } from "./api";

/** 服务端支持的三种新请求排序方式，历史标准价由 standard 单独标识。 */
export const strategyNames = {
  price: "价格优先",
  priority: "指定顺序",
  quality: "质量优先",
} as const;

/** 已提交的型号规则。商家列表为空表示继承密钥设置，零单价不限制，每百万 Token 计价。 */
interface ModelRule {
  model: string;
  providers: string[];
  max_input: number;
  max_output: number;
}

/** 商家编号数组同时限定范围与优先级。fallback 仅授权在发送推理之前跨商家切换。 */
export interface Routing {
  strategy: keyof typeof strategyNames;
  providers: string[];
  fallback: boolean;
  max_reserve: number;
  rules: ModelRule[];
}

/** 表单中的 null 表示用户明确选择不限制，空数组则是尚未选完的限定范围，提交时必须拒绝。 */
interface DraftRule {
  model: string;
  providers: string[] | null;
  max_input: string;
  max_output: string;
}

/** 保留元字符串和未填完的草稿，编辑过程中不强制舍入，不触发付费请求。 */
export interface RoutingDraft {
  strategy: Routing["strategy"];
  providers: string[] | null;
  fallback: boolean;
  max_reserve: string;
  rules: DraftRule[];
}

/** 老密钥可能没有 routing 字段或返回空对象。解码只认约定字段，不把其他列带回写接口。 */
export function readRouting(raw: unknown): Routing {
  const value = (raw || {}) as Partial<Routing>;
  return {
    strategy: value.strategy || "price",
    providers: value.providers ?? [],
    fallback: value.fallback === true,
    max_reserve: value.max_reserve ?? 0,
    rules: (value.rules ?? []).map((rule) => ({
      model: rule.model,
      providers: rule.providers ?? [],
      max_input: rule.max_input ?? 0,
      max_output: rule.max_output ?? 0,
    })),
  };
}

/** 将持久化策略转换为可独立改动的草稿。留空金额与明确输入 0 都表示不限。 */
export function draftRouting(value = readRouting(null)): RoutingDraft {
  return {
    ...value,
    providers: value.providers.length ? value.providers : null,
    max_reserve: value.max_reserve ? decimal(value.max_reserve) : "",
    rules: value.rules.map((rule) => ({
      ...rule,
      providers: rule.providers.length ? rule.providers : null,
      max_input: rule.max_input ? decimal(rule.max_input) : "",
      max_output: rule.max_output ? decimal(rule.max_output) : "",
    })),
  };
}

/** 只接受可精确往返 JSON 的非负整数微元，禁止用 Number 先解析元再乘一百万。 */
function limit(value: string, name: string) {
  if (!value.trim()) return 0;
  try {
    const result = micros(value);
    if (result >= 0 && result <= 9_000_000_000_000_000) return result;
  } catch {
    // 同时提示字段和单位，方便在多条规则中找到要修改的输入框。
  }
  throw new Error(name + "应为 0 到 90 亿元之间的金额，最多保留六位小数");
}

/** 显式选择限定范围后，不允许因为清空最后一个商家而自动扩大到全部订阅。 */
function checkedProviders(ids: string[] | null, scope: string) {
  if (ids === null) return [];
  if (!ids.length) throw new Error(scope + "请至少选择一家商家");
  if (ids.length > 16 || new Set(ids).size !== ids.length)
    throw new Error(scope + "最多允许 16 家不同商家");
  return ids;
}

/** 免费核对和密钥保存走同一校验。任一条件不完整就停止操作，不能把无效策略降级为默认策略。 */
export function validateRouting(
  draft: RoutingDraft,
): { routing: Routing; error?: never } | { routing?: never; error: string } {
  try {
    const providers = checkedProviders(draft.providers, "指定范围内");
    const max_reserve = limit(draft.max_reserve, "单次预留上限");
    if (draft.rules.length > 100) throw new Error("最多可添加 100 条模型规则");
    const seen = new Set<string>();
    const rules = draft.rules.map((rule) => {
      const { model } = rule;
      if (!model) throw new Error("请选择规则适用的模型");
      if (seen.has(model))
        throw new Error(model + " 已有规则，请合并或移除重复项");
      seen.add(model);
      const ids = checkedProviders(rule.providers, model + " ");
      if (providers.length && ids.some((id) => !providers.includes(id)))
        throw new Error(model + " 的商家须在密钥指定范围内，请调整商家列表");
      const max_input = limit(rule.max_input, model + " 输入单价上限");
      const max_output = limit(rule.max_output, model + " 输出单价上限");
      if (!ids.length && !max_input && !max_output)
        throw new Error(model + " 至少要指定一家商家或设置一项单价上限");
      return { model, providers: ids, max_input, max_output };
    });
    return {
      routing: {
        strategy: draft.strategy,
        providers,
        fallback: draft.fallback,
        max_reserve,
        rules,
      },
    };
  } catch (error) {
    return { error: (error as Error).message };
  }
}

/** 空限制、默认价格排序且禁止故障切换时，保持旧版新建密钥和免费核对的请求结构。 */
export function defaultRouting(route: Routing) {
  return (
    route.strategy === "price" &&
    !route.providers.length &&
    !route.max_reserve &&
    !route.fallback &&
    !route.rules.length
  );
}

/** 试调与账单均显示请求发生时的策略，不根据密钥当前配置反推历史。 */
export function strategyText(strategy: unknown) {
  if (strategy === "standard") return "平台标准价";
  if (strategy === "price" || strategy === "quality" || strategy === "priority")
    return strategyNames[strategy];
  return "未记录";
}

/** 仅把公开原因枚举映射为客户可读文案，内部线路、域名和错误原文不进入提示。 */
export function reasonText(reason: unknown) {
  switch (reason) {
    case "price":
      return "预留金额最低";
    case "priority":
      return "按指定的商家顺序选择";
    case "quality":
      return "按近期成功率和耗时选择";
    case "fallback":
      return "预检后切换线路或商家";
    case "bound":
      return "续聊沿用原商家和原线路";
    case "standard":
      return "使用平台标准价";
    default:
      return "未记录";
  }
}
