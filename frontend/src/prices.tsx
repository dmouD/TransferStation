/** 公开站与工作区共用的模型价格目录。静态页只含计费说明，单价和模型能力均来自 /api/public。 */
import { useState } from "react";
import { Layers, Search } from "lucide-react";
import { hold, money, type PublicInfo, type Row } from "./api";

/** 筛选只影响本地显示。每次从最新目录重新匹配，保留服务端排序，不缓存单价或发起额外请求。 */
function PriceCatalog({ prices }: { prices: Row[] }) {
  const [query, setQuery] = useState("");
  const [compact, setCompact] = useState(false);
  const search = query.trim().toLowerCase();
  const matches = prices.filter(
    (p) =>
      (!compact || p.compact) && String(p.model).toLowerCase().includes(search),
  );

  return (
    <>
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
                  "最高预留 / 次",
                  "上下文 / 输出上限",
                ].map((x) => (
                  <th key={x}>{x}</th>
                ))}
              </tr>
            </thead>
            {/* 切换能力时只让表体重新入场，输入搜索词时复用仍然匹配的行，避免每次按键闪烁。 */}
            <tbody key={compact ? "compact" : "all"}>
              {matches.map((p) => (
                <tr key={String(p.model)}>
                  <td>
                    <strong>{p.model}</strong>
                    {p.compact && <span className="chip">Compact</span>}
                  </td>
                  <td data-label="未缓存输入">{money(p.input)}</td>
                  <td data-label="缓存输入">{money(p.cached)}</td>
                  <td data-label="输出">{money(p.output)}</td>
                  <td data-label="最高预留 / 次">{money(hold(p))}</td>
                  <td data-label="上下文 / 输出上限">
                    {Number(p.context_limit).toLocaleString()} /{" "}
                    {Number(p.output_limit).toLocaleString()}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        ) : (
          <div className="empty">没有匹配的模型，请调整搜索词或模型能力。</div>
        )}
      </div>
    </>
  );
}

/** 区分目录加载失败、尚未上架模型和筛选无结果。仅在目录可用时提供交互控件。 */
export function Prices({
  info,
  standalone = false,
  failed = false,
}: {
  info?: PublicInfo;
  standalone?: boolean;
  failed?: boolean;
}) {
  const Heading = standalone ? "h1" : "h2";
  return (
    <section className="prices" id="prices">
      <div className="sectionTop">
        <div>
          <Heading>模型价格</Heading>
          <p>
            按实际用量计费，<span>单位为人民币元 / 百万 Token</span>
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
        <PriceCatalog prices={info.prices} />
      ) : (
        <div className="empty">暂未开放模型，请稍后再来。</div>
      )}
      <p className="note">
        请求前按完整上下文和输出上限冻结余额，结算后释放差额。未报告缓存明细时按未缓存输入计费。用量不明时最多待核约
        30 分钟。仅标有 Compact 的模型支持远程压缩。
      </p>
    </section>
  );
}
