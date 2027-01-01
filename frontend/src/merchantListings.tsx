/** 商家只编辑自家零售报价，先用服务器计算的生效规则预览，确认后才提交。
 * 运营审核使用独立端点和字段白名单。两种身份均不读取线路、凭据或采购历史。
 */
import {
  useEffect,
  useRef,
  useState,
  type FormEvent,
  type ReactNode,
} from "react";
import { Button, Modal } from "antd";
import {
  ArrowRight,
  ChevronLeft,
  ChevronRight,
  Clock3,
  Plus,
  RefreshCw,
  Search,
  Tags,
} from "lucide-react";
import { decimal, micros, money, recordPagination, timedApi } from "./api";
import "./merchantListings.css";

// 单价为人民币微元 / 百万 Token。每次预览与提交一起携带平台价和商家价版本。
// 只有首次上架没有 current_id，当前已下架时仍需使用该版本，不能绕过重上架审核。
interface Rates {
  input: number;
  cached: number;
  output: number;
}
interface Model extends Rates {
  model: string;
  base_id: number;
  compact: boolean;
  context_limit: number;
  output_limit: number;
  available: boolean;
}
interface Offer extends Rates {
  model: string;
  base_id: number;
  id: number;
  offered: boolean;
  available: boolean;
  relist_required: boolean;
  compact: boolean;
  created: string;
}
const statuses = {
  pending: "待审核",
  scheduled: "待生效",
  published: "已生效",
  rejected: "已驳回",
  withdrawn: "已撤回",
  cancelled: "已取消",
  stale: "已失效",
} as const;
const kinds = {
  listing: "首次上架",
  relist: "重新上架",
  decrease: "降价",
  increase: "涨价",
  delist: "下架",
} as const;
interface Proposal extends Rates {
  id: number;
  application_id: number;
  provider: string;
  name: string;
  model: string;
  base_id: number;
  current_id: number;
  kind: keyof typeof kinds;
  status: keyof typeof statuses | "preview";
  old_input: number;
  old_cached: number;
  old_output: number;
  requires_review: boolean;
  delay_hours: 0 | 3;
  base_compact: boolean;
  context_limit: number;
  output_limit: number;
  created: string;
  reviewed_at?: string | null;
  effective_at: string | null;
  published_at: string | null;
  reason: string;
  price_id: number | null;
}
interface MerchantData {
  application_id: number;
  provider: string;
  name: string;
  active: boolean;
  // 全局通道独立于商家开关。旧接口没有该字段时仍由服务端在提交时判定。
  channel_active?: boolean;
  models: Model[];
  offers: Offer[];
  pending: Proposal[];
  history: Proposal[];
  more: boolean;
}
interface ReviewData {
  items: Proposal[];
  more: boolean;
  channel_active?: boolean;
}
interface Props {
  admin: boolean;
  provider?: string;
  applicationId?: number;
}
type Decision = "approve" | "reject" | "cancel" | "withdraw";
type Selection =
  | { mode: "price" | "delist"; data: MerchantData; offer?: Offer }
  | { mode: Decision; proposal: Proposal };
type Choose = (action: Selection) => void;
const decisions = {
  approve: "通过审核",
  reject: "驳回",
  cancel: "取消排期",
  withdraw: "撤回申请",
};
const rateFields = [
  ["input", "未缓存输入"],
  ["cached", "缓存输入"],
  ["output", "输出"],
] as const;
const zone = new Intl.DateTimeFormat("zh-CN", {
  timeZone: "Asia/Shanghai",
  year: "numeric",
  month: "2-digit",
  day: "2-digit",
  hour: "2-digit",
  minute: "2-digit",
  second: "2-digit",
  hourCycle: "h23",
});

/** 所有时间来自服务端。到达排期时刻后也不在浏览器中自行将状态改为已生效。 */
function stamp(value: string | null) {
  return value && Number.isFinite(Date.parse(value))
    ? zone.format(new Date(value))
    : "待确认";
}

/** 预览和审核使用后端对所有价格项合并判断的规则，混合涨跌或重新上架不能按单列推断。 */
function timing(p: Proposal) {
  if (p.status === "scheduled")
    return "计划生效 " + stamp(p.effective_at) + "，实际状态以刷新结果为准。";
  if (p.status === "published")
    return (
      "生效于 " +
      stamp(p.published_at) +
      (p.price_id ? " · 报价版本 #" + p.price_id : "")
    );
  if (p.status === "stale") return "该申请已失效，请按最新版本重新核对报价。";
  if (p.status !== "preview" && p.status !== "pending") return "";
  if (p.kind === "delist")
    return "提交后立即下架，已预扣的请求仍按原报价结算。";
  // 审核条件和状态以接口为准。只展示触发原因，不在客户端二次决定审批流程。
  const reason =
    p.kind === "increase" && p.requires_review
      ? p.old_cached === 0 && p.cached > 0
        ? "缓存输入从零涨价，"
        : "单项涨幅超过 25%，"
      : "";
  const event = p.requires_review ? "运营审核通过" : "提交";
  return p.delay_hours
    ? reason +
        event +
        "后延迟 " +
        p.delay_hours +
        " 小时生效，届时由服务端复核。"
    : event + "后立即生效。";
}

/** 每一列始终来自同一版本的整组价格。首次上架不虚构零价，下架不呈现新售价。 */
function RateStrip({ rates, old }: { rates: Rates; old?: Rates }) {
  return (
    <dl className="listingRates">
      {rateFields.map(([key, label]) => {
        const was = old?.[key],
          next = rates[key];
        return (
          <div key={key}>
            <dt>{label}</dt>
            <dd>
              {was !== undefined && was !== next && (
                <>
                  <span className="listingWas">{money(was)}</span>
                  <ArrowRight aria-label="改为" size={13} />
                </>
              )}
              <strong
                data-change={
                  was === undefined || was === next
                    ? undefined
                    : next > was
                      ? "up"
                      : "down"
                }
              >
                {money(next)}
              </strong>
            </dd>
          </div>
        );
      })}
    </dl>
  );
}

/** 仅展示公开型号、商家编号和本次版本差异。历史申请中的原价不一定是当前售价。 */
function ProposalSummary({ p, admin }: { p: Proposal; admin: boolean }) {
  const before = {
    input: p.old_input,
    cached: p.old_cached,
    output: p.old_output,
  };
  const rule = timing(p);
  return (
    <>
      <div className="listingHead">
        <div className="listingIdentity">
          {admin && (
            <small>
              {p.name} · {p.provider}
            </small>
          )}
          <strong>{p.model}</strong>
        </div>
        <div className="listingActions">
          <span>{kinds[p.kind]}</span>
          {p.status !== "preview" && (
            <span className="listingBadge" data-state={p.status}>
              {statuses[p.status]}
            </span>
          )}
        </div>
      </div>
      <div className="listingMeta">
        {p.status !== "preview" && (
          <span>
            申请 #{p.id} · 提交于 {stamp(p.created)}
          </span>
        )}
        {p.reviewed_at && <span>通过于 {stamp(p.reviewed_at)}</span>}
        <span>
          平台版本 #{p.base_id}
          {p.current_id > 0 && " · 原报价 #" + p.current_id}
        </span>
      </div>
      <RateStrip
        rates={p.kind === "delist" ? before : p}
        old={p.kind === "listing" ? undefined : before}
      />
      {rule && (
        <p className="listingRule">
          <Clock3 size={14} aria-hidden />
          {rule}
        </p>
      )}
      {p.reason && <p className="listingReason">处理说明　{p.reason}</p>}
    </>
  );
}

/** 待审核和已排期的动作不同。取消排期、驳回、撤回均在独立确认框完成。 */
function ProposalList({
  items,
  admin,
  choose,
  paused = false,
}: {
  items: Proposal[];
  admin: boolean;
  choose: Choose;
  paused?: boolean;
}) {
  return (
    <div className="listingGrid">
      {items.map((p) => {
        const actions: Decision[] =
          p.status === "pending"
            ? admin
              ? ["reject", "approve"]
              : ["withdraw"]
            : p.status === "scheduled"
              ? admin
                ? ["cancel"]
                : ["withdraw"]
              : [];
        return (
          <article key={p.id} aria-label={p.model + " 申请 " + p.id}>
            <ProposalSummary p={p} admin={admin} />
            {!!actions.length && (
              <div className="listingActions listingEnd">
                {actions.map((mode) => (
                  <Button
                    key={mode}
                    type={mode === "approve" ? "primary" : "default"}
                    disabled={paused && mode === "approve"}
                    onClick={() => choose({ mode, proposal: p })}
                  >
                    {decisions[mode]}
                  </Button>
                ))}
              </div>
            )}
          </article>
        );
      })}
    </div>
  );
}

/** 客户端不按价格推测是否在售。平台停用后也保留下架入口，自动处理中的型号须先撤回。 */
function CurrentOffers({
  data,
  choose,
  search,
  setSearch,
}: {
  data: MerchantData;
  choose: Choose;
  search: string;
  setSearch: (v: string) => void;
}) {
  const models = new Map(data.models.map((m) => [m.model, m]));
  const waiting = new Set(data.pending.map((p) => p.model));
  const paused = data.channel_active === false;
  const current = new Set(data.offers.map((o) => o.model));
  const creatable = data.models.some(
    (m) => m.available && !current.has(m.model) && !waiting.has(m.model),
  );
  const offers = data.offers.filter((o) =>
    o.model.toLowerCase().includes(search.trim().toLowerCase()),
  );
  return (
    <>
      <div className="listingToolbar">
        <div>
          <h3>
            当前报价 <small>{data.offers.length}</small>
          </h3>
          {!paused && (
            <p>
              仅降价时立即生效。任一项涨价延后 3 小时，涨幅超过 25%
              或从零涨价时须先审核。首次及重新上架均须审核。
            </p>
          )}
        </div>
        <Button
          type="primary"
          icon={<Plus size={16} />}
          disabled={paused || !data.active || !creatable}
          onClick={() => choose({ mode: "price", data })}
        >
          上架模型
        </Button>
      </div>
      {!data.active && (
        <p className="listingReason">商家已暂停，暂不可新增或调整售价。</p>
      )}
      {!!data.offers.length && (
        <label className="listingSearch">
          <Search size={15} aria-hidden />
          <input
            type="search"
            aria-label="搜索当前报价"
            placeholder="搜索型号"
            value={search}
            onChange={(e) => setSearch(e.target.value)}
          />
        </label>
      )}
      {offers.length ? (
        <div className="listingOffers">
          {offers.map((offer) => {
            const processing = waiting.has(offer.model);
            const available = !paused && offer.available;
            return (
              <article key={offer.id} aria-label={offer.model + " 当前报价"}>
                <div className="listingIdentity">
                  <strong>{offer.model}</strong>
                  <div className="listingMeta">
                    <span
                      className="listingBadge"
                      data-state={offer.offered && available ? "published" : ""}
                    >
                      {offer.relist_required
                        ? available
                          ? "在售 · 调价需重新上架"
                          : "需重新上架"
                        : !offer.offered
                          ? "已下架"
                          : available
                            ? "在售"
                            : "暂不可用"}
                    </span>
                    {offer.compact && <span>Compact</span>}
                    <span>#{offer.id}</span>
                  </div>
                  <small>{stamp(offer.created)}</small>
                </div>
                <RateStrip rates={offer} />
                <div className="listingActions listingEnd">
                  {processing ? (
                    <span className="listingBadge">申请处理中</span>
                  ) : (
                    <>
                      {offer.offered && (
                        <Button
                          onClick={() =>
                            choose({ mode: "delist", data, offer })
                          }
                        >
                          下架
                        </Button>
                      )}
                      <Button
                        disabled={
                          paused ||
                          !data.active ||
                          !models.get(offer.model)?.available
                        }
                        onClick={() => choose({ mode: "price", data, offer })}
                      >
                        {offer.offered && !offer.relist_required
                          ? "调整报价"
                          : "重新上架"}
                      </Button>
                    </>
                  )}
                </div>
              </article>
            );
          })}
        </div>
      ) : (
        <p className="listingEmpty">
          {search
            ? "未找到匹配的报价"
            : paused || !data.active
              ? "暂无报价"
              : creatable
                ? "暂无报价，选择可上架的型号后填写零售价。"
                : "暂无可上架的新型号"}
        </p>
      )}
    </>
  );
}

// 零售与采购表单共享字段顺序，币种与数值含义由对应弹窗明确给出。
const buyFields = [
  ["buy_input", "采购输入价"],
  ["buy_cached", "采购缓存价"],
  ["buy_output", "采购输出价"],
] as const;
type Change = Extract<Selection, { data: MerchantData }>;
type Review = Extract<Selection, { proposal: Proposal }>;

/** 数值从十进制文本直接转为整数。空白不是零，采购成本为零时也必须由运营明确填写。 */
function amount(
  fields: FormData,
  key: string,
  label: string,
  allowZero = false,
) {
  let value: number;
  try {
    value = micros(fields.get(key));
  } catch (e) {
    throw new Error(label + "填写有误，" + (e as Error).message);
  }
  if (value < 0 || (!allowZero && value === 0))
    throw new Error(label + (allowZero ? "不能为负数" : "必须大于零"));
  if (value > 9_000_000_000_000_000) throw new Error(label + "超出范围");
  return value;
}

/** 型号与版本号由已核实的目录确定，忽略额外表单字段。下架不传价格，平台停售时仍可操作。 */
function retailBody(change: Change, model: string, fields: FormData) {
  const { data, offer } = change;
  const standard = data.models.find((m) => m.model === model);
  const delist = change.mode === "delist";
  const baseId = standard?.base_id ?? offer?.base_id;
  if (
    !model ||
    !baseId ||
    (offer && model !== offer.model) ||
    (delist ? !offer?.offered : !data.active || !standard?.available)
  )
    throw new Error("请选择可操作的型号");
  const ids = {
    application_id: data.application_id,
    model,
    base_id: baseId,
    current_id: offer?.id ?? 0,
  };
  if (delist) return { ...ids, active: false as const };
  const input = amount(fields, "input", "未缓存输入价");
  const cached = amount(fields, "cached", "缓存输入价", true);
  const output = amount(fields, "output", "输出价");
  if (cached > input) throw new Error("缓存输入价不能超过未缓存输入价");
  // 只有服务端可决定能力。把目录中的能力按原值带回，防止预览后线路改动让审批规则改变。
  return {
    ...ids,
    active: true as const,
    base_compact: standard?.compact,
    input,
    cached,
    output,
  };
}
type QuoteDraft = ReturnType<typeof retailBody>;

/** 商家不能通过表单选择采购信息或指定 Compact。新型号必须明确选择，不根据目录首项报价。 */
function RetailFields({
  change,
  model,
  select,
}: {
  change: Change;
  model: string;
  select: (v: string) => void;
}) {
  const { data, offer } = change;
  const excluded = new Set(
    [...data.offers, ...data.pending].map((o) => o.model),
  );
  const standard = data.models.find((m) => m.model === model);
  return (
    <>
      {offer ? (
        <div className="listingIdentity">
          <strong>{offer.model}</strong>
          <small>
            {offer.offered ? "当前报价" : "下架前报价"} #{offer.id}
          </small>
          <RateStrip rates={offer} />
        </div>
      ) : (
        <label>
          上架型号
          <select
            value={model}
            onChange={(e) => select(e.target.value)}
            required
          >
            <option value="" disabled>
              选择型号
            </option>
            {data.models
              .filter((m) => !excluded.has(m.model))
              .map((m) => (
                <option key={m.model} value={m.model} disabled={!m.available}>
                  {m.model}
                  {m.available ? "" : " · 暂不可上架"}
                </option>
              ))}
          </select>
        </label>
      )}
      {change.mode === "delist" ? (
        <p className="listingReason">
          下架将立即停止该报价的新请求。需要重新上架时，须再次提交审核。
        </p>
      ) : (
        <>
          {offer?.relist_required && (
            <p className="listingReason">
              平台规格或 Compact
              能力已变化。请核对新规格，即使原价不变也要重新审核。
            </p>
          )}
          {standard && (
            <div className="listingReference">
              <span>
                平台标准价 #{standard.base_id} · 上下文{" "}
                {standard.context_limit.toLocaleString("zh-CN")} · 输出上限{" "}
                {standard.output_limit.toLocaleString("zh-CN")}
              </span>
              <RateStrip rates={standard} />
            </div>
          )}
          <div className="listingFields" key={model}>
            {rateFields.map(([key, label]) => (
              <label key={key}>
                {label}售价
                <input
                  type="text"
                  inputMode="decimal"
                  name={key}
                  required
                  disabled={!model}
                  placeholder="0.00"
                  defaultValue={offer ? decimal(offer[key]) : ""}
                />
              </label>
            ))}
          </div>
          <p>
            填写人民币零售价，单位为元 / 百万
            Token，最多六位小数。预览不会发布报价。
          </p>
        </>
      )}
    </>
  );
}

/** 只有首发与重上架的审批才需要运营配置采购快照，其他操作绝不携带采购信息。 */
function needsCost({ mode, proposal: p }: Review) {
  return mode === "approve" && (p.kind === "listing" || p.kind === "relist");
}

/** 采购币种由运营选择，人民币汇率固定为 1。切换币种后清空旧币种下的成本，避免误用。 */
function ProcurementFields({ compact }: { compact: boolean }) {
  const [currency, setCurrency] = useState("");
  return (
    <>
      <div className="listingFields">
        <label>
          采购币种
          <select
            name="currency"
            required
            value={currency}
            onChange={(e) => setCurrency(e.target.value)}
          >
            <option value="" disabled>
              选择币种
            </option>
            <option value="CNY">人民币 CNY</option>
            <option value="USD">美元 USD</option>
          </select>
        </label>
        <label>
          汇率（人民币）
          <input
            key={currency}
            name="fx"
            type="text"
            inputMode="decimal"
            required
            disabled={!currency}
            readOnly={currency === "CNY"}
            defaultValue={currency === "CNY" ? "1.00" : ""}
            placeholder="每单位兑人民币"
          />
        </label>
        <label>
          Compact 能力
          <select name="compact" required defaultValue="">
            <option value="" disabled>
              请选择
            </option>
            <option value="no">关闭</option>
            {compact && <option value="yes">开启</option>}
          </select>
        </label>
      </div>
      <div className="listingFields" key={currency}>
        {buyFields.map(([key, label]) => (
          <label key={key}>
            {label}
            <input
              type="text"
              name={key}
              required
              disabled={!currency}
              inputMode="decimal"
              placeholder="0.00"
            />
          </label>
        ))}
      </div>
      <p>
        采购价按所选币种 / 百万 Token 填写，零成本也须填写
        0。汇率为每单位采购币种折合的人民币金额。
      </p>
    </>
  );
}

/** 明确按动作构造请求。申请编号在服务器端核验归属与状态，不能用用户输入的商家或型号替代。 */
function decisionBody(review: Review, fields: FormData) {
  const { mode, proposal } = review;
  const { id } = proposal;
  if (mode === "withdraw") return { id };
  if (mode !== "approve") {
    const reason = String(fields.get("reason") || "").trim();
    if (!reason) throw new Error("请填写处理理由");
    if (Array.from(reason).length > 500)
      throw new Error("处理理由不能超过 500 个字符");
    return { id, action: mode, reason };
  }
  if (!needsCost(review)) return { id, action: mode };
  const currency = fields.get("currency");
  const compact = fields.get("compact");
  if (currency !== "CNY" && currency !== "USD")
    throw new Error("请选择采购币种");
  if (compact !== "no" && (compact !== "yes" || !proposal.base_compact))
    throw new Error("请核对 Compact 能力");
  const fx = amount(fields, "fx", "汇率");
  if (currency === "CNY" && fx !== 1_000_000)
    throw new Error("人民币汇率必须为 1");
  return {
    id,
    action: mode,
    procurement: {
      currency,
      fx,
      compact: compact === "yes",
      buy_input: amount(fields, "buy_input", "采购输入价", true),
      buy_cached: amount(fields, "buy_cached", "采购缓存价", true),
      buy_output: amount(fields, "buy_output", "采购输出价", true),
    },
  };
}

/** 运营只审核已提交的申请。拒绝和取消须说明理由，撤回后需要重新发起申请。 */
function DecisionFields({ review }: { review: Review }) {
  const { mode, proposal } = review;
  return (
    <>
      <ProposalSummary p={proposal} admin={mode !== "withdraw"} />
      {needsCost(review) && (
        <ProcurementFields compact={proposal.base_compact} />
      )}
      {(mode === "reject" || mode === "cancel") && (
        <label>
          处理理由
          <textarea
            name="reason"
            rows={3}
            required
            placeholder="填写商家可见的理由，最多 500 字"
          />
        </label>
      )}
      {mode === "withdraw" && (
        <p>撤回后将终止本次申请。如仍需改动，请重新提交。</p>
      )}
    </>
  );
}

/** 排期时间来自提交事务，不按浏览器时间推算。只读预览不能充当写入回执。 */
function receipt(p: Proposal) {
  if (p.status === "preview") return "";
  return (
    statuses[p.status] +
    (p.status === "scheduled" ? "，计划生效 " + stamp(p.effective_at) : "")
  );
}

/** 操作回执必须匹配目标及预期状态。撤回只返回成功标记，其余操作须核对服务端返回的申请。 */
function decisionReceipt(
  { mode, proposal }: Review,
  result: { ok?: boolean; proposal?: Proposal },
) {
  if (mode === "withdraw") return result.ok === true ? "已撤回" : "";
  const p = result.proposal;
  if (
    !p ||
    p.id !== proposal.id ||
    p.provider !== proposal.provider ||
    p.application_id !== proposal.application_id ||
    p.model !== proposal.model
  )
    return "";
  const expected = {
    approve: proposal.delay_hours ? "scheduled" : "published",
    reject: "rejected",
    cancel: "cancelled",
  };
  return p.status === expected[mode] ? receipt(p) : "";
}

/** 只读预览不占用报价版本。确认按钮仅提交已预览的请求快照，返回编辑后必须重新预览。
 * 只允许单次写入。断网或冲突时先重新查询真实状态，不能据客户端超时推定未提交。
 */
function ListingDialog({
  selection,
  close,
  refresh,
}: {
  selection: Selection;
  close: () => void;
  refresh: (message: string) => void;
}) {
  const change = "data" in selection ? selection : null;
  const review = "proposal" in selection ? selection : null;
  const [model, select] = useState(change?.offer?.model || "");
  const [preview, setPreview] = useState<{
    body: QuoteDraft;
    proposal: Proposal;
  }>();
  const [busy, setBusy] = useState<"preview" | "write">();
  const [problem, setProblem] = useState("");
  const [blocked, setBlocked] = useState(false);
  const active = useRef<AbortController | null>(null);
  const summary = useRef<HTMLDivElement>(null);
  useEffect(() => () => active.current?.abort(), []);
  useEffect(() => {
    if (preview) summary.current?.focus();
  }, [preview]);
  const title = review
    ? decisions[review.mode]
    : preview
      ? "核对报价变更"
      : change?.mode === "delist"
        ? "下架报价"
        : !change?.offer
          ? "上架模型"
          : change.offer.offered && !change.offer.relist_required
            ? "调整报价"
            : "重新上架";
  function dismiss() {
    if (busy === "write") return;
    if (blocked) refresh("请核对刷新后的申请状态。");
    else close();
  }
  async function submit(e: FormEvent<HTMLFormElement>) {
    e.preventDefault();
    if (active.current || blocked) return;
    const fields = new FormData(e.currentTarget);
    const reading = !!change && !preview;
    const controller = new AbortController();
    active.current = controller;
    setProblem("");
    setBusy(reading ? "preview" : "write");
    let sent = false;
    try {
      if (change) {
        const body = preview?.body ?? retailBody(change, model, fields);
        sent = true;
        const { proposal: p } = await timedApi<{ proposal: Proposal }>(
          "merchant/listings/" + (reading ? "preview" : "submit"),
          body,
          controller.signal,
        );
        if (controller.signal.aborted) return;
        if (
          p.application_id !== body.application_id ||
          p.provider !== change.data.provider ||
          p.model !== body.model ||
          p.base_id !== body.base_id ||
          p.current_id !== body.current_id ||
          (body.active
            ? p.kind === "delist" ||
              p.base_compact !== body.base_compact ||
              rateFields.some(([key]) => p[key] !== body[key])
            : p.kind !== "delist") ||
          (reading ? p.status !== "preview" : p.status === "preview")
        ) {
          setBlocked(true);
          setProblem("响应和提交内容不一致，请刷新后重新核对。");
          return;
        }
        if (reading) setPreview({ body, proposal: p });
        else refresh(p.model + " · " + kinds[p.kind] + " · " + receipt(p));
      } else if (review) {
        const body = decisionBody(review, fields);
        const withdraw = review.mode === "withdraw";
        sent = true;
        const result = await timedApi<{
          ok?: boolean;
          proposal?: Proposal;
        }>(
          withdraw ? "merchant/listings/withdraw" : "admin/listings/review",
          body,
          controller.signal,
        );
        if (controller.signal.aborted) return;
        const message = decisionReceipt(review, result);
        if (!message) {
          setBlocked(true);
          setProblem("未能确认处理结果，请刷新后核对。");
          return;
        }
        refresh("申请 #" + review.proposal.id + " · " + message);
      }
    } catch (error) {
      if (controller.signal.aborted) return;
      const status = (error as { status?: number }).status;
      // 429 在写入事务前返回。保留输入或只读预览，等待用户自行重试，不能自动重放提交。
      if (status === 429) {
        setProblem("操作过于频繁，当前内容已保留，请稍后手动重试。");
      } else if (status === 409 || status === 403 || status === 404) {
        setBlocked(true);
        setProblem(
          status === 409 &&
            error instanceof Error &&
            error.message.startsWith("全局通道已暂停")
            ? "全局通道已暂停，已有提案和排期会保留。请刷新核对，恢复后再操作。"
            : "报价、权限或申请状态已变化，请刷新后重新核对。",
        );
      } else if (!sent || status === 400 || status === 422)
        setProblem((error as Error).message);
      else if (reading) setProblem("暂时无法预览，请稍后重试。尚未提交报价。");
      else {
        setBlocked(true);
        setProblem(
          "未能确认提交结果，操作可能已完成。请刷新核对，不要重复提交。",
        );
      }
    } finally {
      active.current = null;
      if (!controller.signal.aborted) setBusy(undefined);
    }
  }
  return (
    <Modal
      open
      title={title}
      width={660}
      className="editorDialog listingDialog"
      transitionName=""
      footer={null}
      onCancel={dismiss}
      closable={busy !== "write"}
      keyboard={busy !== "write"}
      mask={{ closable: false }}
    >
      <form onSubmit={submit} autoComplete="off" aria-busy={!!busy}>
        <p>零售价单位为元 / 百万 Token，时间均为北京时间。</p>
        {change && (
          <fieldset
            disabled={!!busy || !!preview || blocked}
            hidden={!!preview}
          >
            <RetailFields change={change} model={model} select={select} />
          </fieldset>
        )}
        {preview && (
          <div
            className="listingSummary"
            ref={summary}
            tabIndex={-1}
            role="group"
            aria-label="只读报价预览"
          >
            <ProposalSummary p={preview.proposal} admin={false} />
            <small>本次仅预览，确认提交后才会生效或进入处理流程。</small>
          </div>
        )}
        {review && (
          <fieldset disabled={!!busy || blocked}>
            <DecisionFields review={review} />
          </fieldset>
        )}
        {problem && (
          <p role="alert" className="listingReason">
            {problem}
          </p>
        )}
        <div className="listingActions listingEnd">
          {blocked ? (
            <Button type="primary" onClick={dismiss}>
              刷新并核对
            </Button>
          ) : (
            <>
              <Button disabled={busy === "write"} onClick={dismiss}>
                取消
              </Button>
              {preview && (
                <Button
                  disabled={!!busy}
                  onClick={() => {
                    setPreview(undefined);
                    setProblem("");
                  }}
                >
                  返回修改
                </Button>
              )}
              <Button
                type="primary"
                htmlType="submit"
                loading={!!busy}
                danger={
                  change?.mode === "delist" ||
                  (!!review && review.mode !== "approve")
                }
                disabled={!!change && !model}
              >
                {review
                  ? "确认" + decisions[review.mode]
                  : preview
                    ? "确认提交"
                    : "预览变更"}
              </Button>
            </>
          )}
        </div>
      </form>
    </Modal>
  );
}

/** 服务端 more 表示仍有记录，超过查看范围后不能继续翻页。处理申请后重新读第一页。 */
function Pager({
  page,
  more,
  allStatuses,
  move,
}: {
  page: number;
  more: boolean;
  allStatuses: boolean;
  move: (page: number) => void;
}) {
  if (!more && page === 1) return null;
  const paging = recordPagination(
    page,
    more,
    allStatuses ? "status" : undefined,
  );
  return (
    <>
      <div className="listingActions listingPager">
        <Button
          aria-label="上一页"
          icon={<ChevronLeft size={16} />}
          disabled={page === 1}
          onClick={() => move(page - 1)}
        />
        <span>第 {page} 页</span>
        <Button
          aria-label="下一页"
          icon={<ChevronRight size={16} />}
          disabled={!paging.canAdvance}
          onClick={() => move(page + 1)}
        />
      </div>
      {paging.notice && (
        <p role="status" className="listingReason">
          {paging.notice}
        </p>
      )}
    </>
  );
}

/** 账号、身份或入驻申请变化时整块重新挂载，老的审批表单和只读快照不能串到另一个商家。 */
export function MerchantListings(props: Props) {
  if (!props.admin && (!props.provider || !props.applicationId)) return null;
  return (
    <ListingBoard
      key={props.admin ? "admin" : props.provider + "/" + props.applicationId}
      {...props}
    />
  );
}

/** 商家列表始终包含完整处理中申请，翻页只影响历史。取消旧 GET 并按请求键显示数据，
 * 防止迟到的筛选结果、写入前的快照或读取失败时残留的旧报价导致错误审批。
 */
function ListingBoard({ admin, provider, applicationId }: Props) {
  const [page, move] = useState(1);
  const [status, filter] = useState("pending");
  const [revision, bump] = useState(0);
  const [search, setSearch] = useState("");
  const [selection, choose] = useState<Selection>();
  const [notice, setNotice] = useState("");
  const path = admin
    ? "admin/listings?status=" + status + "&page=" + page
    : "merchant/listings?page=" + page;
  const key = path + "#" + revision;
  const [snapshot, setSnapshot] = useState<{
    key: string;
    data?: ReviewData | MerchantData;
    error?: string;
  }>();
  useEffect(() => {
    const controller = new AbortController();
    timedApi<MerchantData | ReviewData>(path, undefined, controller.signal)
      .then((data) => {
        if (controller.signal.aborted) return;
        if (
          admin
            ? !("items" in data) || !Array.isArray(data.items)
            : "items" in data ||
              !("offers" in data) ||
              !Array.isArray(data.models) ||
              !Array.isArray(data.offers) ||
              !Array.isArray(data.pending) ||
              !Array.isArray(data.history) ||
              data.provider !== provider ||
              data.application_id !== applicationId ||
              [...data.pending, ...data.history].some(
                (p) =>
                  p.provider !== provider || p.application_id !== applicationId,
              )
        ) {
          setSnapshot({
            key,
            error: "当前商家或权限已变化，请刷新工作区后重新核对。",
          });
          return;
        }
        setSnapshot({ key, data });
      })
      .catch((e) => {
        if (!controller.signal.aborted)
          setSnapshot({
            key,
            error:
              e?.status === 403
                ? "当前账号无法读取报价，请刷新工作区核对商家资格。"
                : "报价读取失败，请重新加载。",
          });
      });
    return () => controller.abort();
  }, [admin, path, key, provider, applicationId]);
  function refresh(message = "") {
    choose(undefined);
    setNotice(message);
    if (message) move(1);
    bump((n) => n + 1);
  }
  const ready = snapshot?.key === key ? snapshot : undefined;
  const data = ready?.data;
  const pager = data ? (
    <Pager
      page={page}
      more={data.more}
      allStatuses={admin && status === "all"}
      move={(next) => {
        refresh();
        move(next);
      }}
    />
  ) : null;
  return (
    <section
      className="panel merchantListings"
      aria-label={admin ? "报价审核" : "商家报价"}
    >
      <div className="listingHeader">
        <div className="listingIdentity">
          <h3>
            <Tags size={18} aria-hidden />
            {admin ? "报价审核" : "我的报价"}
          </h3>
          <p>
            元 / 百万 Token · <span className="listingZone">北京时间</span>
          </p>
        </div>
        <div className="listingActions">
          {admin && (
            <select
              aria-label="报价审核状态"
              value={status}
              onChange={(e) => {
                filter(e.target.value);
                move(1);
                refresh();
              }}
            >
              {Object.entries(statuses).map(([value, label]) => (
                <option value={value} key={value}>
                  {label}
                </option>
              ))}
              <option value="all">全部状态</option>
            </select>
          )}
          <Button
            icon={<RefreshCw size={15} />}
            disabled={!ready}
            onClick={() => refresh()}
          >
            刷新报价
          </Button>
        </div>
      </div>
      {notice && (
        <p role="status" className="listingNotice">
          {notice}
        </p>
      )}
      {data?.channel_active === false && (
        <p role="status" className="listingReason">
          全局通道已暂停，待审核提案和已审核排期保留。恢复后按原定时间重新核对，已到期且符合条件的报价会发布。
          {admin
            ? "暂停期间不能通过审核，仍可驳回申请或取消排期。"
            : "暂停期间不能上架或调价，仍可撤回和下架。下架前请先撤回同型号的待审或已排期申请。"}
        </p>
      )}
      {!ready ? (
        <p role="status" className="listingEmpty">
          正在读取报价…
        </p>
      ) : !data ? (
        <div role="alert" className="listingEmpty">
          <p>{ready.error}</p>
          <Button onClick={() => refresh()}>重新加载报价</Button>
        </div>
      ) : "items" in data ? (
        <>
          {data.items.length ? (
            <ProposalList
              items={data.items}
              admin
              choose={choose}
              paused={data.channel_active === false}
            />
          ) : (
            <p className="listingEmpty">此状态下暂无申请</p>
          )}
          {pager}
        </>
      ) : (
        <>
          {!!data.pending.length && (
            <section className="listingGroup" aria-label="处理中">
              <h3>
                处理中 <small>{data.pending.length}</small>
              </h3>
              <ProposalList
                items={data.pending}
                admin={false}
                choose={choose}
              />
            </section>
          )}
          <section className="listingGroup" aria-label="当前报价">
            <CurrentOffers
              data={data}
              choose={choose}
              search={search}
              setSearch={setSearch}
            />
          </section>
          <section className="listingGroup" aria-label="申请历史">
            <h3>申请历史</h3>
            {data.history.length ? (
              <ProposalList
                items={data.history}
                admin={false}
                choose={choose}
              />
            ) : (
              <p className="listingEmpty">暂无历史申请</p>
            )}
            {pager}
          </section>
        </>
      )}
      {selection && (
        <ListingDialog
          selection={selection}
          close={() => choose(undefined)}
          refresh={refresh}
        />
      )}
    </section>
  );
}
