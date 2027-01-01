/** 控制台共享接口与金额转换。只依赖同源 Cookie，浏览器存储中不保留客户密钥和登录态。 */
export type Row = Record<string, string | number | boolean | string[] | null>;
/** 后台表格每页最多 50 行，more 表示还有记录，不保证能继续翻页。 */
export interface Page {
  items: Row[];
  more: boolean;
}
/** 通用表格、报价和入驻审核共用 1000 页的上限。不同页面可用的筛选条件不同，
 * 已按单一状态筛选或没有搜索入口的列表只说明查看范围，不引导用户执行不存在的操作。
 */
export function recordPagination(
  page: number,
  more = false,
  narrowBy?: "search" | "status",
) {
  const limit = 1000;
  const hint =
    narrowBy === "search"
      ? "请缩小搜索范围后重试。"
      : narrowBy === "status"
        ? "可按报价状态筛选。"
        : "";
  return {
    canAdvance: more && page < limit,
    notice:
      more && page >= limit
        ? `还有更多记录，本次查询最多可查看前 ${limit} 页。` + hint
        : "",
  };
}
/** 公开目录不含采购成本或上游凭据。 */
export interface PublicInfo {
  settings: {
    service: string;
    site: string;
    registration: string;
    purchase: string;
    announcement: string;
  };
  prices: Row[];
  /** 仅模型广场显式请求。只列出已上架的商家零售价和本地可用协议，不能用于结算。 */
  offers?: Row[];
}
/** 当前登录者和最近七个自然日的消费汇总，余额单位为微元。 */
export interface Profile {
  user: {
    id: number;
    admin: boolean;
    email: string;
    balance: number;
    held: number;
    low_balance: number;
    /** 仅表示是否需要显示未读提示，收件内容由客户进入提醒页时读取。 */
    alerts_enabled?: boolean;
    alerts_unread?: boolean;
    rpm: number;
    concurrency: number;
  };
  stats: {
    day: string;
    calls: number;
    fee: number;
    tokens: number;
    cached: number;
  }[];
}
/** 只有显式传入数据才执行写请求。禁止自动重放资金操作，失败由页面提示并重新读取权威数据。 */
export async function api<T = Row>(
  path: string,
  body?: object,
  signal?: AbortSignal,
): Promise<T> {
  const r = await fetch("/api/" + path, {
    method: body ? "POST" : "GET",
    headers: { "Content-Type": "application/json", "X-Station": "1" },
    body: body ? JSON.stringify(body) : undefined,
    signal,
  });
  const data = await r.json().catch(() => null);
  if (!r.ok || !data) {
    // 公开目录的 401 可能来自代理，不能据此取消并行的首次账户读取。/me 由账户入口判断，
    // 已取消的旧查询也不能让新登录的用户退出。
    const endpoint = path.split("?")[0];
    if (
      r.status === 401 &&
      !signal?.aborted &&
      !endpoint.startsWith("auth/") &&
      !["me", "public"].includes(endpoint)
    )
      window.dispatchEvent(new Event("expired"));
    // 会话失效才能卸载个人资料。短暂网络故障保留正在编辑的表单和一次性密钥。
    throw Object.assign(new Error(data?.error?.message || "暂时无法连接服务"), {
      status: r.status,
    });
  }
  return data;
}
/** 精确拆分十进制字符串，避免用浮点乘法换算人民币。只接受后端可精确往返的整数微元。 */
export function micros(value: unknown): number {
  const str = String(value ?? "").trim();
  if (!/^-?\d{1,10}(\.\d{1,6})?$/.test(str))
    throw new Error("金额最多保留六位小数");
  const [n, d = ""] = str.replace("-", "").split(".");
  const result = Number(n + d.padEnd(6, "0")) * (str.startsWith("-") ? -1 : 1);
  if (!Number.isSafeInteger(result)) throw new Error("金额超出范围");
  return result;
}
/** 表单编辑沿用原微元精度，零值保留两位。 */
export function decimal(value: unknown) {
  const n = BigInt(String(value ?? 0)),
    abs = n < 0n ? -n : n;
  const fraction = String(abs % 1000000n)
    .padStart(6, "0")
    .replace(/0+$/, "")
    .padEnd(2, "0");
  return (n < 0n ? "-" : "") + String(abs / 1000000n) + "." + fraction;
}
/** 仅展示金额时添加人民币符号。 */
export const money = (n: unknown) => "¥" + decimal(n);
/** 按标准档对单次请求试算，缓存已包含在输入中。与服务端相同，只在合计后向上舍入到整数微元。 */
export function estimate(
  p: Row,
  input: number,
  cached: number,
  output: number,
) {
  const base =
    BigInt(input - cached) * BigInt(String(p.input)) +
    BigInt(cached) * BigInt(String(p.cached)) +
    BigInt(output) * BigInt(String(p.output));
  return (base + 999999n) / 1000000n;
}
/** 模型首发倍率为 1，预留额按全窗口输入加最大输出计算，向上取整到微元。 */
export const hold = (p: Row) =>
  estimate(p, Number(p.context_limit), 0, Number(p.output_limit));

/** 供入驻、报价、提醒等短请求使用。网络长时间无应答时结束等待，避免确认框一直锁住。
 * 组件卸载由外部信号取消并忽略结果，30 秒超时则必须让调用方显示核对入口，写请求不会自动重发。
 */
export async function timedApi<T = Row>(
  path: string,
  body: object | undefined,
  signal: AbortSignal,
) {
  const pending = new AbortController();
  const abort = () => pending.abort();
  if (signal.aborted) abort();
  else signal.addEventListener("abort", abort);
  const timeout = window.setTimeout(abort, 30_000);
  try {
    return await api<T>(path, body, pending.signal);
  } finally {
    window.clearTimeout(timeout);
    signal.removeEventListener("abort", abort);
  }
}
