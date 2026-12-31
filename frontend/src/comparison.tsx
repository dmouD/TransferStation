/** 商家报价与路由策略共用预览。用户可免费核对可用目录或试算特定用量下的费用。 */
import { useLayoutEffect, useMemo, useRef, useState } from "react";
import { Button, Switch } from "antd";
import { Calculator, Check, KeyRound, ListChecks } from "lucide-react";
import { api, money } from "./api";
import { EstimateBox, useEstimator } from "./estimator";
import { createKey } from "./forms";
import {
  subscriptionAction,
  type Edit,
  type MarketData,
  type OfferEndpoint,
} from "./merchant";
import { protocolFor, protocols, type Protocol } from "./protocols";
import {
  defaultRouting,
  draftRouting,
  readRouting,
  reasonText,
  strategyText,
  type Routing,
} from "./routing";
import { RoutingEditor } from "./routingEditor";
import {
  availabilityText,
  marketRouting,
  rankOffers,
  skippedText,
} from "./routePreview";

interface CheckedOffer {
  provider: string;
  price_id: number;
  maximum: number;
  strategy?: string;
  reason?: string;
  skipped?: { provider: string; reason: string }[];
}

/** 只在用户点按核对时预检订阅商家。切换参数、修改规则、订阅变更或页面卸载会作废旧结果。 */
function useOfferCheck(
  data: MarketData,
  model: string,
  output: number,
  endpoint: OfferEndpoint,
  routing?: Routing,
) {
  const [checked, setChecked] = useState<{
    offer?: CheckedOffer;
    error?: string;
    pending?: boolean;
  }>({});
  const ref = useRef<AbortController | null>(null);
  // 在下一次绘制前撤销旧接口的核对标记和请求，避免切换协议后沿用旧商家或延迟返回的旧金额。
  useLayoutEffect(() => {
    setChecked({});
    return () => {
      ref.current?.abort();
      ref.current = null;
    };
  }, [data, model, output, endpoint, routing]);
  async function verify() {
    if (ref.current || !routing) return;
    const ctrl = new AbortController();
    ref.current = ctrl;
    setChecked({ pending: true });
    try {
      const offer = await api<CheckedOffer>(
        "market/compare",
        {
          model,
          output,
          compact: endpoint === "compact",
          // 旧版参数默认 Responses。Compact 只改变该协议的路径，不作为独立协议发给服务端。
          protocol:
            endpoint === "compact" || endpoint === "responses"
              ? undefined
              : endpoint,
          routing: defaultRouting(routing) ? undefined : routing,
        },
        ctrl.signal,
      );
      if (ctrl.signal.aborted) return;
      const provider = data.providers.find(
        (v) => v.id === offer.provider && v.subscribed,
      );
      if (
        !provider ||
        !data.offers.some(
          (p) =>
            p.model === model &&
            p.id === offer.price_id &&
            p.provider === provider.id,
        )
      ) {
        setChecked({ error: "报价或订阅已变化，请刷新工作区再核对。" });
      } else setChecked({ offer });
    } catch (e) {
      if (!ctrl.signal.aborted) setChecked({ error: (e as Error).message });
    } finally {
      if (ref.current === ctrl) ref.current = null;
    }
  }
  return { checked, verify };
}

/** 市场创建的密钥仅授权当前型号。各型号的规则草稿独立保留，预检和创建都只带当前型号。
 * 本地预览与免费核对都不保价，正式请求仍需网关重新检查权限、订阅、可用线路和预留。 */
export function Comparison({
  data,
  model,
  initialProtocol,
  choose,
  picker,
  edit,
}: {
  data: MarketData;
  model: string;
  initialProtocol: Protocol;
  choose: (model: string) => void;
  picker: React.RefObject<HTMLSelectElement | null>;
  edit: Edit;
}) {
  const [limit, setLimit] = useState("");
  // 首次进入与浏览器前进、后退由工作区按完整路由重新挂载。页内切换只改预览，保留策略草稿。
  const [endpoint, setEndpoint] = useState<OfferEndpoint>(initialProtocol);
  const compact = endpoint === "compact";
  const protocol = compact ? "responses" : endpoint;
  const interfaceName = compact
    ? "Responses Compact"
    : protocols[protocol].label;
  const [simulate, setSimulate] = useState(false);
  const [draft, setDraft] = useState(() => draftRouting());
  const scoped = useMemo(
    () => ({
      ...draft,
      rules: draft.rules.filter((rule) => rule.model === model),
    }),
    [draft, model],
  );
  const policy = useMemo(
    () => marketRouting(scoped, data.providers),
    [scoped, data.providers],
  );
  const estimator = useEstimator();
  // 切换型号后重置请求上限与能力过滤，保留试算用量和选择框的键盘焦点。
  useLayoutEffect(() => {
    setLimit("");
    setEndpoint((current) => (current === "compact" ? "responses" : current));
  }, [model]);
  const merchants = new Map(data.providers.map((v) => [v.id, v]));
  const choices = Array.from(new Set(data.offers.map((row) => row.model)));
  const offers = data.offers.filter(
    (p) => p.model === model && merchants.get(p.provider)?.active,
  );
  const max = offers[0]?.output_limit || 0;
  const requested = compact || limit === "" ? max : Number(limit);
  const valid =
    Number.isSafeInteger(requested) && requested > 0 && requested <= max;
  const ranked = rankOffers(
    offers,
    policy.routing ?? readRouting(null),
    model,
    valid ? requested : 0,
    endpoint,
  ).map((item) => ({
    ...item,
    v: merchants.get(item.p.provider)!,
    cost: simulate && valid ? estimator.cost(item.p, requested) : null,
  }));
  const cheapest = ranked.reduce<bigint | null>(
    (best, { cost }) =>
      cost !== null && (best === null || cost < best) ? cost : best,
    null,
  );
  const { checked, verify } = useOfferCheck(
    data,
    model,
    requested,
    endpoint,
    policy.routing,
  );
  const subscribed = ranked.filter((item) => item.v.subscribed);
  const eligible =
    policy.routing && valid ? subscribed.filter((item) => !item.excluded) : [];
  // 网关始终跳过不支持该模型或接口的商家。线路停用或冷却时只有显式启用故障切换
  // 才能改选下一家。实时核对有可能发现配置已恢复，仍允许从所有符合限价的报价中核实结果。
  const supported = eligible.filter((item) => item.availability !== "missing");
  const candidate = policy.routing?.fallback
    ? supported.find((item) => item.availability !== "unavailable")
    : supported[0]?.availability === "unavailable"
      ? undefined
      : supported[0];
  const first = checked.offer
    ? eligible.find((item) => item.p.id === checked.offer?.price_id)
    : candidate;
  const previewReason =
    first && first !== eligible[0]
      ? "fallback"
      : policy.routing?.strategy === "quality" && first?.measured
        ? "quality"
        : policy.routing?.strategy === "priority" &&
            first &&
            first.priority >= 0
          ? "priority"
          : "price";
  const skipped = new Map(
    checked.offer?.skipped?.map((item) => [
      item.provider,
      skippedText(item.reason),
    ]),
  );
  /** 先解释客户可自行调整的输入，再区分没有报价、明确缺少能力与线路暂不可用。 */
  function noOfferMessage() {
    if (!model) return "该模型暂无商家报价，请重新选择";
    if (!valid) return `请输入 1 至 ${max} 的整数`;
    if (policy.error) return "请先完善路由规则";
    if (!ranked.length) return "暂无可用报价";
    if (!subscribed.length) return "请先订阅支持此模型的商家";
    if (!eligible.length) return "没有符合规则的报价";
    if (!supported.length) return "没有线路支持当前模型或接口";
    return policy.routing?.fallback
      ? "当前没有可用线路"
      : "首选商家暂无可用线路，未允许切换";
  }
  return (
    <section className="panel comparison">
      <div className="marketTitle">
        <div>
          <h3>跨商家报价与路由</h3>
          <p>按模型和入口协议核对商家。密钥的路由规则对各协议生效。</p>
        </div>
        <div className="compareActions">
          <Button
            disabled={!eligible.length}
            loading={checked.pending}
            onClick={verify}
            icon={<ListChecks size={16} />}
          >
            核对可用报价
          </Button>
          <Button
            type="primary"
            icon={<KeyRound size={16} />}
            disabled={!first || !!checked.pending}
            onClick={() =>
              edit({
                ...createKey,
                initial: { quota: 0, market: true },
                modelScope: [model],
                routing: policy.routing,
              })
            }
          >
            创建比价密钥
          </Button>
        </div>
      </div>
      {model && (
        <RoutingEditor
          value={scoped}
          providers={data.providers}
          models={[model]}
          error={policy.error}
          onChange={(change) =>
            setDraft({
              ...change,
              rules: [
                ...draft.rules.filter((rule) => rule.model !== model),
                ...change.rules,
              ],
            })
          }
        />
      )}
      <div className="comparisonControls">
        <label>
          模型
          <select
            ref={picker}
            value={model}
            onChange={(e) => choose(e.target.value)}
          >
            {!model && (
              <option disabled value="">
                请选择在售模型
              </option>
            )}
            {choices.map((id) => (
              <option key={id} value={id}>
                {id}
              </option>
            ))}
          </select>
        </label>
        <label>
          入口协议
          <select
            value={protocol}
            onChange={(e) => setEndpoint(protocolFor(e.target.value))}
          >
            {Object.entries(protocols).map(([id, { label }]) => (
              <option key={id} value={id}>
                {label}
              </option>
            ))}
          </select>
        </label>
        <label>
          最大输出 Token
          <input
            type="number"
            min={1}
            max={max}
            step={1}
            aria-invalid={!!model && !valid}
            value={compact ? max : limit}
            placeholder={model ? String(max) : "—"}
            disabled={compact || !model}
            onChange={(e) => setLimit(e.target.value)}
          />
        </label>
        <label className="compactOnly">
          <Switch
            size="small"
            aria-label="仅比较 Compact"
            checked={compact}
            disabled={!model || protocol !== "responses"}
            onChange={(enabled) =>
              setEndpoint(enabled ? "compact" : "responses")
            }
          />
          <span>
            Compact{protocol !== "responses" && <small>仅 Responses</small>}
          </span>
        </label>
        <div className="winner" aria-live="polite">
          <small>
            {checked.offer
              ? "核对时可用 · " + reasonText(checked.offer.reason || "price")
              : first
                ? "预览 · " + reasonText(previewReason)
                : "比价预览"}
          </small>
          {first ? (
            <strong>
              {first.v.name}
              <b>{money(checked.offer?.maximum ?? first.amount)}</b>
            </strong>
          ) : (
            <strong>{noOfferMessage()}</strong>
          )}
        </div>
      </div>
      {checked.error && (
        <p className="compareNotice" role="alert">
          {checked.error} 下方仅为在售报价。
        </p>
      )}
      {checked.offer && (
        <p className="compareNotice checked" role="status">
          {interfaceName} 已按
          {strategyText(checked.offer.strategy || policy.routing?.strategy)}
          核对商家目录，未发送推理或扣费。实际调用会重新选路并核对权限和额度。
          {!!skipped.size && (
            <span className="routeSkips">
              {Array.from(skipped, ([id, reason]) => (
                <span key={id}>
                  {merchants.get(id)?.name ?? id} · {reason}
                </span>
              ))}
            </span>
          )}
        </p>
      )}
      {ranked.length > 0 && (
        <div className="marketEstimate">
          <button
            type="button"
            aria-expanded={simulate}
            onClick={() => setSimulate((v) => !v)}
          >
            <Calculator size={15} />
            {simulate ? "收起用量试算" : "按预计用量比较费用"}
          </button>
          {simulate && (
            <>
              <p>
                比较表内所有商家的预计费用，包含尚未订阅的商家。试算不会改变路由结果。
              </p>
              <EstimateBox
                estimator={estimator}
                best={cheapest}
                label="表内商家最低估价"
              />
            </>
          )}
        </div>
      )}
      {ranked.length > 0 && (
        <div className="tableWrap">
          <table className="customerTable compareTable" aria-label="商家报价">
            <thead>
              <tr>
                {[
                  "商家",
                  "近 1 小时质量",
                  "未缓存输入",
                  "缓存输入",
                  "输出",
                  "最高预留 / 次",
                  ...(simulate ? ["预计费用 / 次"] : []),
                  "订阅状态",
                ].map((title) => (
                  <th key={title}>{title}</th>
                ))}
              </tr>
            </thead>
            <tbody>
              {ranked.map(
                ({
                  p,
                  v,
                  amount,
                  cost,
                  samples,
                  success,
                  latency,
                  availability,
                  excluded,
                }) => (
                  <tr key={p.id} className={first?.p === p ? "preferred" : ""}>
                    <td data-label="商家">
                      <strong>{v.name}</strong>
                      <small> 报价 #{p.id}</small>
                      <small className="routeStatus">
                        {checked.offer?.price_id === p.id
                          ? "核对时可用"
                          : skipped.get(p.provider) ||
                            excluded ||
                            availabilityText(availability)}
                      </small>
                    </td>
                    <td data-label="近 1 小时质量">
                      <div className="routeStats">
                        {samples ? (
                          <>
                            <span>
                              {success == null ? "—" : success / 100 + "%"} ·{" "}
                              {latency == null ? "—" : latency + " ms"}
                            </span>
                            <small>
                              {samples} 次请求{samples < 5 && " · 样本不足"}
                            </small>
                          </>
                        ) : (
                          "暂无样本"
                        )}
                      </div>
                    </td>
                    <td data-label="未缓存输入">{money(p.input)}</td>
                    <td data-label="缓存输入">{money(p.cached)}</td>
                    <td data-label="输出">{money(p.output)}</td>
                    <td data-label="最高预留 / 次">
                      <strong>{valid ? money(amount) : "—"}</strong>
                    </td>
                    {simulate && (
                      <td
                        data-label="预计费用 / 次"
                        className={
                          cost !== null && cost === cheapest
                            ? "estimatedBest"
                            : undefined
                        }
                      >
                        {estimator.error || !valid
                          ? "—"
                          : cost === null
                            ? "超出上限"
                            : money(cost)}
                      </td>
                    )}
                    <td data-label="订阅状态">
                      {v.subscribed ? (
                        <span className="subscribed">
                          <Check size={15} />
                          已订阅
                        </span>
                      ) : (
                        <Button
                          size="small"
                          onClick={() => edit(subscriptionAction(v))}
                        >
                          订阅
                        </Button>
                      )}
                    </td>
                  </tr>
                ),
              )}
            </tbody>
          </table>
        </div>
      )}
      {!!ranked.length && (
        <p className="note">
          单价为元 / 百万 Token。预留按{" "}
          {offers[0]?.context_limit.toLocaleString("zh-CN")} 个未缓存输入 Token
          和最大输出计算，留空按 {max.toLocaleString("zh-CN")}{" "}
          个输出计算。质量展示 {interfaceName}{" "}
          的成功率和整次响应耗时中位数，未上报时显示「—」。
          可调度仅表示有启用且未冷却的线路。正式调用会重新核对目录和报价，续聊沿用原商家和原线路。
        </p>
      )}
    </section>
  );
}
