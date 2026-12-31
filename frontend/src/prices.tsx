/** 公开站与工作区共用模型目录。静态页只含计费说明，调用能力和售价均取自 /api/public。 */
import { useState } from "react";
import { Layers, Search, ArrowUpRight } from "lucide-react";
import { EstimateBox, useEstimator } from "./estimator";
import { hold, money, type PublicInfo, type Row } from "./api";
import { CopyControl } from "./copy";

/** 试算按单次标准档结算，超过型号单项上限时不提供报价。数值预留为空时把该行放在价格排序末尾。 */
function PriceCatalog({
  prices,
  create,
}: {
  prices: Row[];
  create?: (model: string) => void;
}) {
  const [query, setQuery] = useState(""),
    [compact, setCompact] = useState(false);
  const estimator = useEstimator();
  const { error } = estimator;
  const [sort, setSort] = useState("default");
  const search = query.trim().toLowerCase();
  const matches = prices
    .filter(
      (p) =>
        (!compact || p.compact) &&
        String(p.model).toLowerCase().includes(search),
    )
    .map((p) => ({
      p,
      cost: estimator.cost(p),
    }));
  if (sort === "cost")
    matches.sort((a, b) =>
      a.cost === b.cost
        ? 0
        : a.cost === null
          ? 1
          : b.cost === null
            ? -1
            : a.cost < b.cost
              ? -1
              : 1,
    );
  else if (sort === "context_limit")
    matches.sort(
      (a, b) => Number(b.p.context_limit) - Number(a.p.context_limit),
    );
  else if (sort !== "default")
    matches.sort((a, b) => Number(a.p[sort]) - Number(b.p[sort]));
  const best = matches.reduce<bigint | null>(
    (low, { cost }) =>
      cost !== null && (low === null || cost < low) ? cost : low,
    null,
  );

  return (
    <>
      <EstimateBox estimator={estimator} best={best} />
      <div className="priceTools">
        <div className="priceModes" role="group" aria-label="模型能力">
          <button
            type="button"
            aria-pressed={!compact}
            onClick={() => setCompact(false)}
          >
            全部
          </button>
          <button
            type="button"
            aria-pressed={compact}
            onClick={() => setCompact(true)}
          >
            支持 Compact
          </button>
        </div>
        <span role="status">
          <span key={matches.length}>共 {matches.length} 个模型</span>
        </span>
        <select
          aria-label="模型排序"
          value={sort}
          onChange={(e) => setSort(e.target.value)}
        >
          <option value="default">默认排序</option>
          <option value="cost">试算费用从低到高</option>
          <option value="input">输入单价从低到高</option>
          <option value="cached">缓存单价从低到高</option>
          <option value="output">输出单价从低到高</option>
          <option value="context_limit">上下文从大到小</option>
        </select>
        <label className="priceSearch">
          <Search size={16} aria-hidden="true" />
          <input
            type="search"
            aria-label="搜索模型"
            placeholder="搜索模型名称"
            value={query}
            onChange={(e) => setQuery(e.target.value)}
          />
        </label>
      </div>
      <div className="tableWrap">
        {matches.length ? (
          <table aria-label="模型价格">
            <thead>
              <tr>
                {[
                  "模型",
                  "未缓存输入",
                  "缓存输入",
                  "输出",
                  "上下文 / 输出上限",
                  "最高预留 / 次",
                  "试算 / 次",
                  "接入",
                ].map((x) => (
                  <th key={x}>{x}</th>
                ))}
              </tr>
            </thead>
            <tbody key={compact ? "compact" : "all"}>
              {matches.map(({ p, cost }) => {
                const model = String(p.model),
                  query = "?model=" + encodeURIComponent(model);
                return (
                  <tr key={model}>
                    <td>
                      <div className="modelName">
                        <strong>{model}</strong>
                        <CopyControl
                          compact
                          text={model}
                          label={"复制模型 ID " + model}
                        />
                      </div>
                      {p.compact && <span className="chip">Compact</span>}
                    </td>
                    <td data-label="未缓存输入">{money(p.input)}</td>
                    <td data-label="缓存输入">{money(p.cached)}</td>
                    <td data-label="输出">{money(p.output)}</td>
                    <td data-label="上下文 / 输出上限">
                      {Number(p.context_limit).toLocaleString()} /{" "}
                      {Number(p.output_limit).toLocaleString()}
                    </td>
                    <td data-label="最高预留 / 次">{money(hold(p))}</td>
                    <td data-label="试算 / 次">
                      <strong
                        className={
                          cost !== null && cost === best ? "bestPrice" : ""
                        }
                      >
                        {error ? "—" : cost === null ? "超出上限" : money(cost)}
                      </strong>
                    </td>
                    <td data-label="接入">
                      <div className="modelLinks">
                        <a href={"/guide/codex/" + query}>
                          配置
                          <ArrowUpRight size={13} />
                        </a>
                        <a href={"/app/#playground" + query}>试调</a>
                        {create && (
                          <button type="button" onClick={() => create(model)}>
                            创建密钥
                          </button>
                        )}
                      </div>
                    </td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        ) : (
          <div className="empty">没有匹配的模型，请调整搜索词或模型能力。</div>
        )}
      </div>
    </>
  );
}

/** 加载失败、尚未上架及筛选为空分别展示。控制台可从当前型号直接创建受限密钥。 */
export function Prices({
  info,
  standalone = false,
  failed = false,
  create,
}: {
  info?: PublicInfo;
  standalone?: boolean;
  failed?: boolean;
  create?: (model: string) => void;
}) {
  const Heading = standalone ? "h1" : "h2";
  return (
    <section className="prices" id="prices">
      <div className="sectionTop">
        <div>
          <Heading>模型价格</Heading>
          <p>
            按实际用量计费，<span>单价为人民币元 / 百万 Token</span>
          </p>
        </div>
        <span className="capsule">
          <Layers size={14} />
          标准档
        </span>
      </div>
      {!info ? (
        <p className="catalogNotice" role="status">
          {failed ? (
            "暂时无法读取实时价格，请刷新后重试。"
          ) : (
            <>
              <span>正在读取最新模型和价格…</span>
              <noscript>
                启用 JavaScript 后可查看当前开放模型、单价和最高预留金额。
              </noscript>
            </>
          )}
        </p>
      ) : info.prices.length ? (
        <PriceCatalog prices={info.prices} create={create} />
      ) : (
        <div className="empty">暂未开放模型，请稍后再来。</div>
      )}
      <p className="note">
        试算仅供比较。请求前按完整上下文和输出上限冻结余额，结算后释放差额。未报告缓存明细时按未缓存输入计费。用量不明时最多待核约
        30 分钟。仅标有 Compact 的模型支持远程压缩。
        自动比价密钥使用已订阅商家的独立报价，可在
        <a href={create ? "#providers" : "/app/#providers"}>商家市场</a>比较。
      </p>
    </section>
  );
}
