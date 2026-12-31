/** 商家比价预览对齐网关的预留算法，用户可另行核对可用目录或试算某种用量下的费用。 */
import { useEffect, useRef, useState } from "react";
import { Button, Switch } from "antd";
import { Calculator, Check, KeyRound, ListChecks } from "lucide-react";
import { api, estimate, money } from "./api";
import { EstimateBox, useEstimator } from "./estimator";
import { createKey } from "./forms";
import { subscriptionAction, type Edit, type MarketData } from "./merchant";

interface CheckedOffer {
  provider: string;
  price_id: number;
  maximum: number;
}

/** 只在用户点按核对时查询 RouterAPI。切换参数、订阅变更或页面卸载会中止查询并作废旧结果。 */
function useOfferCheck(
  data: MarketData,
  model: string,
  output: number,
  compact: boolean,
) {
  const [checked, setChecked] = useState<{
    offer?: CheckedOffer;
    error?: string;
    pending?: boolean;
  }>({});
  const ref = useRef<AbortController | null>(null);
  useEffect(() => {
    setChecked({});
    return () => {
      ref.current?.abort();
      ref.current = null;
    };
  }, [data, model, output, compact]);
  async function verify() {
    if (ref.current) return;
    const ctrl = new AbortController();
    ref.current = ctrl;
    setChecked({ pending: true });
    try {
      const offer = await api<CheckedOffer>(
        "market/compare",
        { model, output, compact },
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

/** 浏览器只预览本地在售报价，真正发起请求时由网关再次核验目录、订阅和预扣资格。
 * 按完整上下文和本次输出上限用 BigInt 计算，微元同价按 ASCII 编号排序，与 Go 一致。 */
export function Comparison({
  data,
  model,
  choose,
  picker,
  edit,
}: {
  data: MarketData;
  model: string;
  choose: (model: string) => void;
  picker: React.RefObject<HTMLSelectElement | null>;
  edit: Edit;
}) {
  const [limit, setLimit] = useState("");
  const [compact, setCompact] = useState(false);
  const [simulate, setSimulate] = useState(false);
  const estimator = useEstimator();
  // 切换型号后重置请求上限与能力过滤，保留试算用量和选择框的键盘焦点。
  useEffect(() => {
    setLimit("");
    setCompact(false);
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
  const ranked = offers
    .filter((p) => !compact || p.compact)
    .map((p) => ({
      p,
      v: merchants.get(p.provider)!,
      cost: simulate && valid ? estimator.cost(p, requested) : null,
      amount: valid ? estimate(p, p.context_limit, 0, requested) : 0n,
    }))
    .sort((a, b) =>
      a.amount !== b.amount
        ? a.amount < b.amount
          ? -1
          : 1
        : a.p.provider < b.p.provider
          ? -1
          : 1,
    );
  const cheapest = ranked.reduce<bigint | null>(
    (best, { cost }) =>
      cost !== null && (best === null || cost < best) ? cost : best,
    null,
  );
  const { checked, verify } = useOfferCheck(data, model, requested, compact);
  const lowest = valid ? ranked.find((item) => item.v.subscribed) : undefined;
  const first = checked.offer
    ? ranked.find((item) => item.p.id === checked.offer?.price_id)
    : lowest;
  return (
    <section className="panel comparison">
      <div className="marketTitle">
        <div>
          <h3>跨商家自动比价</h3>
          <p>
            按相同型号和输出上限比较最高预留，实际费用取决于用量和缓存命中。
          </p>
        </div>
        <div className="compareActions">
          <Button
            disabled={!lowest}
            loading={checked.pending}
            onClick={verify}
            icon={<ListChecks size={16} />}
          >
            核对可用报价
          </Button>
          <Button
            type="primary"
            icon={<KeyRound size={16} />}
            disabled={!first}
            onClick={() =>
              edit({
                ...createKey,
                initial: { quota: 0, market: true },
                modelScope: [model],
              })
            }
          >
            创建比价密钥
          </Button>
        </div>
      </div>
      <div className="comparisonControls">
        <label>
          模型
          <select
            ref={picker}
            value={model}
            onChange={(e) => choose(e.target.value)}
          >
            {choices.map((id) => (
              <option key={id} value={id}>
                {id}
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
            aria-invalid={!valid}
            value={compact ? max : limit}
            placeholder={String(max)}
            disabled={compact}
            onChange={(e) => setLimit(e.target.value)}
          />
        </label>
        <label className="compactOnly">
          <Switch
            size="small"
            aria-label="仅比较 Compact"
            checked={compact}
            onChange={setCompact}
          />
          Compact
        </label>
        <div className="winner" aria-live="polite">
          <small>
            {checked.offer
              ? "核对时可用 · 预留最低"
              : first
                ? "已订阅商家中预留最低"
                : "比价预览"}
          </small>
          {first ? (
            <strong>
              {first.v.name}
              <b>{money(checked.offer?.maximum ?? first.amount)}</b>
            </strong>
          ) : (
            <strong>
              {!valid
                ? `请输入 1 至 ${max} 的整数`
                : ranked.length
                  ? "请先订阅支持此模型的商家"
                  : "暂无可用报价"}
            </strong>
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
          已核对 RouterAPI
          目录，未发送推理或扣费。结果按当前订阅计算，实际调用仍需满足密钥权限与额度。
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
                比较表内所有商家的预计费用，包含尚未订阅的商家。试算不会改变按最高预留选择的结果。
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
              {ranked.map(({ p, v, amount, cost }) => (
                <tr key={p.id} className={first?.p === p ? "preferred" : ""}>
                  <td data-label="商家">
                    <strong>{v.name}</strong>
                    <small> 报价 #{p.id}</small>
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
              ))}
            </tbody>
          </table>
        </div>
      )}
      <p className="note">
        单价为元 / 百万 Token。预留按{" "}
        {offers[0]?.context_limit.toLocaleString("zh-CN")} 个未缓存输入 Token
        和最大输出计算，留空按 {max.toLocaleString("zh-CN")}{" "}
        个输出计算。同价按商家编号排序。发送前会核对 RouterAPI
        可用目录，引用前序响应时沿用原商家。
      </p>
    </section>
  );
}
