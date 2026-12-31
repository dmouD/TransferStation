/** 模型广场只读 PublicSite 已获取的公开目录。搜索、比价和展开详情都在本地完成，
 * 不查询客户订阅，不探测上游，也不代用户发送可能扣费的请求。
 */
import { useEffect, useMemo, useRef, useState } from "react";
import {
  ArrowUpRight,
  Box,
  LayoutGrid,
  List,
  Route,
  SlidersHorizontal,
  Calculator,
  ChevronDown,
  ChevronRight,
  Search,
  Store,
  X,
} from "lucide-react";
import { money, type PublicInfo, type Row } from "./api";
import { CopyControl } from "./copy";
import { guides } from "./pages";
import { protocols, type Protocol } from "./protocols";
import "./showcase.css";

/** 只映射公开客户端协议。链接由固定路径和编码后的公开型号组成，不能带入任何账户信息。 */
const clients = (Object.keys(protocols) as Protocol[]).map((id) => ({
  id,
  label: protocols[id].label,
  name: protocols[id].client,
  path: guides.find((item) => item.name === protocols[id].client)!.path,
}));
const batchSize = 6;
const rates = [
  ["input", "未缓存输入"],
  ["cached", "缓存输入"],
  ["output", "输出"],
] as const;

/** 同一来源的三项单价、能力和本地状态必须一起展示，不能组合多家报价。 */
function quote(row: Row) {
  const provider = String(row.provider || "");
  // 早期平台目录没有协议或可用性字段，只能确认已上架。显式空数组表示本地没有可用线路。
  const declared =
    !provider && row.protocols === undefined ? ["responses"] : row.protocols;
  const supported = clients.filter(
    (client) =>
      row.available !== false &&
      Array.isArray(declared) &&
      declared.includes(client.id),
  );
  const name = provider ? String(row.name || provider) : "平台标准价";
  return {
    row,
    provider,
    name,
    supported,
    status: !supported.length
      ? "本地不可用"
      : row.available
        ? "本地可用"
        : "已上架",
    search: (name + " " + provider).toLowerCase(),
  };
}
type Quote = ReturnType<typeof quote>;

/** 商家报价必须归属在售平台型号。按原始 ID 建索引，大小写折叠只影响搜索，不参与归并。 */
function catalog(info: PublicInfo) {
  const models = new Map<string, Quote[]>();
  for (const price of info.prices)
    models.set(String(price.model), [quote(price)]);
  for (const offer of info.offers || [])
    models.get(String(offer.model))?.push(quote(offer));
  return Array.from(models, ([model, quotes]) => ({ model, quotes }));
}
type Listing = ReturnType<typeof catalog>[number];

/** 订单和授权只在控制台维护。这里的来源、规格及可用性条件只控制目录展示。 */
const initialFilters = {
  query: "",
  protocol: "",
  sort: "",
  source: "",
  provider: "",
  context: 0,
  compact: false,
  ready: false,
};
type Filters = typeof initialFilters;

/** 默认展示平台标准价。商家模式仅展示匹配报价，按当前展示项的实际单价排序。
 * 有多家匹配时取该项最低价的完整报价，不能把不同来源按列拼成一笔虚构价格。
 */
function selectModels(models: Listing[], filters: Filters) {
  const { query, protocol, sort, source, provider, context, compact, ready } =
    filters;
  const search = query.trim().toLowerCase();
  const price = rates.some(([key]) => key === sort);
  const matches = models.flatMap((listing) => {
    const byModel = listing.model.toLowerCase().includes(search);
    const candidates = listing.quotes.filter(
      (q) =>
        (byModel || q.search.includes(search)) &&
        (!source || (source === "merchant" ? !!q.provider : !q.provider)) &&
        (!provider || q.provider === provider) &&
        (!protocol || q.supported.some((c) => c.id === protocol)) &&
        (!context || Number(q.row.context_limit) >= context) &&
        (!compact ||
          (q.row.compact === true &&
            q.supported.some((c) => c.id === "responses"))) &&
        (!ready || (q.row.available === true && q.supported.length > 0)),
    );
    const usable = candidates.filter((q) => q.supported.length);
    if (price && source === "merchant") {
      usable.sort((a, b) => Number(a.row[sort]) - Number(b.row[sort]));
    }
    const featured = usable[0] || candidates[0];
    return featured ? [{ ...listing, featured }] : [];
  });
  if (sort === "merchants")
    matches.sort((a, b) => b.quotes.length - a.quotes.length);
  else if (sort === "context_limit")
    matches.sort(
      (a, b) =>
        Number(b.featured.row.context_limit) -
        Number(a.featured.row.context_limit),
    );
  else if (price)
    matches.sort(
      (a, b) => Number(a.featured.row[sort]) - Number(b.featured.row[sort]),
    );
  return matches;
}

/** 上下文与输出上限均为 Token 数，保留整值，避免将非整千的上限近似为 K。 */
function Limits({ row }: { row: Row }) {
  return (
    <div className="showcaseLimits">
      <span>
        上下文 <b>{Number(row.context_limit).toLocaleString("zh-CN")}</b>
      </span>
      <span>
        输出上限 <b>{Number(row.output_limit).toLocaleString("zh-CN")}</b>
      </span>
    </div>
  );
}

/** 只显示当前报价的协议，Compact 还需要该来源同时支持 Responses。 */
function Protocols({ item }: { item: Quote }) {
  return (
    <div className="showcaseProtocols">
      {!item.supported.length && <span>暂无可用协议</span>}
      {item.supported.map((c) => (
        <span key={c.id} title={c.label}>
          {c.id === "chat" ? "Chat" : c.label}
        </span>
      ))}
      {item.row.compact === true &&
        item.supported.some((c) => c.id === "responses") && (
          <span>Compact</span>
        )}
    </div>
  );
}

/** 状态仅反映本站配置和线路冷却结果，旧版目录未报告时不显示可用标识。 */
function Availability({ item }: { item: Quote }) {
  return (
    <small
      className="showcaseStatus"
      data-available={item.row.available === true && item.supported.length > 0}
    >
      {item.status}
    </small>
  );
}

/** 三个字段为每百万 Token 的人民币微元，复用站点精确格式，不将未上报的单价显示为免费。 */
function Rates({ row }: { row: Row }) {
  return (
    <dl className="showcaseRates">
      {rates.map(([key, label]) => (
        <div key={key}>
          <dt>{label}</dt>
          <dd>{row[key] == null ? "—" : money(row[key])}</dd>
        </div>
      ))}
    </dl>
  );
}

/** 展示命中的同一组报价。试调页只预填型号和客户端协议，最终线路、商家和价格由密钥规则决定。 */
function ModelCard({
  listing: { model, quotes, featured },
  protocol,
  open,
}: {
  listing: Listing & { featured: Quote };
  protocol: string;
  open: () => void;
}) {
  const trial = protocol || featured.supported[0]?.id;
  const destination = "/app/#playground?model=" + encodeURIComponent(model);
  return (
    <>
      <div className="showcaseName">
        <Box size={19} aria-hidden="true" />
        <h3>
          <button
            className="modelTitle"
            type="button"
            aria-haspopup="dialog"
            onClick={open}
          >
            {model}
          </button>
        </h3>
        <CopyControl compact text={model} label={"复制模型 ID " + model} />
      </div>
      <Protocols item={featured} />
      <Limits row={featured.row} />
      <div className="showcaseUnit">
        <b>{featured.name}</b>元 / 百万 Token
        <Availability item={featured} />
      </div>
      <Rates row={featured.row} />
      <div className="showcaseActions">
        <span>
          <Store size={15} />
          {quotes.length > 1 ? quotes.length - 1 + " 家商家" : "仅平台"}
        </span>
        {trial && (
          <a href={destination + "&protocol=" + trial}>
            试调
            <ArrowUpRight size={14} />
          </a>
        )}
        <button type="button" aria-haspopup="dialog" onClick={open}>
          报价与接入
          <ChevronRight size={15} />
        </button>
      </div>
    </>
  );
}

/** 原生对话框管理键盘焦点、Esc 关闭和返回原按钮。按需挂载，长目录只渲染当前型号的所有商家。 */
function QuoteDialog({
  listing,
  protocol,
  close,
}: {
  listing: Listing;
  protocol: string;
  close: () => void;
}) {
  const dialog = useRef<HTMLDialogElement>(null);
  useEffect(() => {
    dialog.current?.showModal();
  }, []);
  const { model, quotes } = listing;
  const query = "?model=" + encodeURIComponent(model);
  const guides = clients.filter((c) =>
    quotes.some((q) => q.supported.includes(c)),
  );
  return (
    <dialog
      ref={dialog}
      className="showcaseDialog"
      aria-label={model + " 报价与接入"}
      closedby="any"
      onClose={close}
    >
      <div className="showcaseDialogTitle">
        <h3>{model}</h3>
        <CopyControl
          caption="复制链接"
          text={location.origin + "/models/" + query}
          label="复制详情链接"
        />
        <button
          type="button"
          aria-label="关闭详情"
          onClick={() => dialog.current?.close()}
        >
          <X size={18} />
        </button>
      </div>
      <Limits row={quotes[0].row} />
      {!!guides.length && (
        <div className="showcaseGuides">
          <span>接入教程</span>
          {guides.map((c) => (
            <a key={c.id} href={c.path + query}>
              {c.name} <ArrowUpRight size={14} />
            </a>
          ))}
        </div>
      )}
      <div className="showcaseUnit">
        <b>在售报价</b>元 / 百万 Token
      </div>
      <ul className="showcaseOffers">
        {quotes.map((q) => (
          <li key={q.provider}>
            <div>
              <div className="showcaseVendor">
                <strong>{q.name}</strong>
                {q.provider && q.provider !== q.name && (
                  <code>{q.provider}</code>
                )}
                <Availability item={q} />
              </div>
              <Protocols item={q} />
            </div>
            <Rates row={q.row} />
          </li>
        ))}
      </ul>
      <p>商家报价需订阅并使用比价密钥。实际可用模型以密钥查询结果为准。</p>
      <div className="marketDetailActions">
        {protocol && (
          <a
            className="action primary"
            href={"/app/#playground" + query + "&protocol=" + protocol}
          >
            在线试调
            <ArrowUpRight size={15} />
          </a>
        )}
        <a
          className="action"
          href={
            "/app/#providers" +
            query +
            (protocol ? "&protocol=" + protocol : "")
          }
        >
          <Store size={15} />
          商家市场
          <ArrowUpRight size={15} />
        </a>
      </div>
    </dialog>
  );
}

/** 桌面在左侧比较商家与规格，窄屏将同一批控件折叠，避免两套筛选条件不一致。 */
function FiltersPanel({
  filters,
  change,
  reset,
  vendors,
}: {
  filters: Filters;
  change: (patch: Partial<Filters>) => void;
  reset: () => void;
  vendors: [string, string][];
}) {
  const [expanded, setExpanded] = useState(false);
  const { protocol, source, provider, context, ready, compact } = filters;
  const count = [provider, context, ready, compact].filter(Boolean).length;
  return (
    <aside className="marketFilters" aria-label="模型筛选">
      <div className="marketFilterTitle">
        <SlidersHorizontal size={16} />
        <b>模型筛选</b>
        <button type="button" onClick={reset}>
          重置
        </button>
      </div>
      <div className="marketProtocols" role="group" aria-label="接入协议">
        <b>接入协议</b>
        {[{ id: "", label: "全部协议", name: "" }, ...clients].map((c) => (
          <button
            type="button"
            key={c.id}
            aria-pressed={protocol === c.id}
            aria-label={c.label}
            title={c.name || c.label}
            onClick={() => change({ protocol: c.id })}
          >
            <span className="filterDot" aria-hidden="true" />
            {c.id === "chat" ? (
              <>
                Chat<span className="completeLabel"> Completions</span>
              </>
            ) : (
              c.label
            )}
          </button>
        ))}
      </div>
      <button
        className="filterExpand"
        type="button"
        aria-expanded={expanded}
        aria-controls="model-facets"
        onClick={() => setExpanded(!expanded)}
      >
        <SlidersHorizontal size={14} /> 更多筛选
        {count > 0 ? " (" + count + ")" : ""}
        <ChevronDown size={14} />
      </button>
      <div id="model-facets" className="marketFacets" data-expanded={expanded}>
        <label className="marketSelect">
          <b>商家</b>
          <select
            aria-label="筛选商家"
            value={provider}
            disabled={!vendors.length}
            onChange={(e) =>
              change({
                provider: e.target.value,
                source: e.target.value ? "merchant" : source,
              })
            }
          >
            <option value="">全部商家</option>
            {vendors.map(([id, name]) => (
              <option key={id} value={id}>
                {name}
              </option>
            ))}
          </select>
        </label>
        <label className="marketSelect">
          <b>上下文长度</b>
          <select
            aria-label="上下文长度"
            value={context}
            onChange={(e) => change({ context: Number(e.target.value) })}
          >
            <option value={0}>不限长度</option>
            {[32, 64, 128, 200, 256, 512, 1000].map((n) => (
              <option key={n} value={n * 1000}>
                ≥ {n === 1000 ? "1M" : n + "K"} Token
              </option>
            ))}
          </select>
        </label>
        <div className="marketFlags">
          <label>
            <input
              type="checkbox"
              checked={ready}
              onChange={(e) => change({ ready: e.target.checked })}
            />
            仅本地可用
          </label>
          <label>
            <input
              type="checkbox"
              checked={compact}
              onChange={(e) => change({ compact: e.target.checked })}
            />
            支持 Compact
          </label>
        </div>
        <button className="filterReset" type="button" onClick={reset}>
          重置筛选
        </button>
      </div>
      <a className="marketRouting" href="/app/#providers">
        <Route size={17} />
        <span>
          <b>跨商家自动比价</b>
          <small>管理订阅与路由策略</small>
        </span>
        <ChevronRight size={15} />
      </a>
    </aside>
  );
}

/** 深链只包含已上架型号。浏览器前进、后退与 Esc 都只改变详情，不重取目录或发起推理。
 * 首次载入 URL 则没有由广场创建的上一条记录，直接关窗不能把用户送出本站。
 */
function useModelDetails() {
  const [selected, setSelected] = useState("");
  useEffect(() => {
    function read() {
      setSelected(new URLSearchParams(location.search).get("model") || "");
    }
    read();
    window.addEventListener("popstate", read);
    return () => window.removeEventListener("popstate", read);
  }, []);
  function open(id: string) {
    const path = "/models/?model=" + encodeURIComponent(id);
    if (selected) history.replaceState(history.state, "", path);
    else history.pushState({ marketDetail: true }, "", path);
    setSelected(id);
  }
  function close() {
    if (history.state?.marketDetail) history.back();
    else {
      history.replaceState(null, "", "/models/");
      setSelected("");
    }
  }
  return { selected, open, close };
}

/** 独立广场不依赖账户。页面只接收一次公开快照，搜索、排序、视图及弹窗都在本地工作。 */
export function Showcase({
  info,
  failed,
}: {
  info?: PublicInfo;
  failed: boolean;
}) {
  const [filters, setFilters] = useState(initialFilters);
  const [limit, setLimit] = useState(batchSize);
  const [list, setList] = useState(false);
  const { query, source, protocol, sort } = filters;
  const { selected, open, close } = useModelDetails();
  const search = useRef<HTMLInputElement>(null);
  const nextCard = useRef<HTMLElement>(null);
  const models = useMemo(
    () => (info && !failed ? catalog(info) : []),
    [info, failed],
  );
  const vendors = useMemo(() => {
    const seen = new Map<string, string>();
    for (const item of models)
      for (const q of item.quotes) if (q.provider) seen.set(q.provider, q.name);
    return Array.from(seen).sort((a, b) => a[1].localeCompare(b[1], "zh-CN"));
  }, [models]);
  const matches = useMemo(
    () => selectModels(models, filters),
    [models, filters],
  );
  const active = selected && models.find((m) => m.model === selected);
  const featured =
    active &&
    (matches.find((m) => m.model === selected)?.featured ||
      active.quotes.find((q) => q.supported.length));

  // 追加一组后，把键盘焦点移到首张新卡。筛选回到第一组时保持原控件焦点。
  useEffect(() => {
    if (limit > batchSize) nextCard.current?.focus();
  }, [limit]);
  function change(patch: Partial<Filters>) {
    setFilters((old) => ({ ...old, ...patch }));
    setLimit(batchSize);
  }
  function reset() {
    change(initialFilters);
    search.current?.focus();
  }
  return (
    <section
      id="showcase"
      className="showcase"
      aria-labelledby="showcase-title"
    >
      <div className="showcaseHeading">
        <div>
          <h1 id="showcase-title">模型广场</h1>
          <p>比较各家报价与模型规格，选择适合你的接入方式。</p>
        </div>
        <a href="/prices/">
          <Calculator size={15} />
          价格试算
          <ArrowUpRight size={15} />
        </a>
      </div>
      {!models.length ? (
        <div className="showcaseEmpty" role="status">
          {failed ? (
            <>
              暂时无法读取模型与报价，请刷新后重试。
              <button type="button" onClick={() => location.reload()}>
                重新加载
              </button>
            </>
          ) : info ? (
            "暂未上架模型。"
          ) : (
            <>
              <span>正在读取模型与报价…</span>
              <noscript>
                启用 JavaScript 后可搜索模型、比较报价和选择接入教程。
              </noscript>
            </>
          )}
        </div>
      ) : (
        <>
          <div className="showcaseTools">
            <div className="showcaseFilter" role="group" aria-label="报价来源">
              {[
                ["", "全部来源"],
                ["platform", "平台标准价"],
                ["merchant", "商家报价"],
              ].map(([id, label]) => (
                <button
                  type="button"
                  key={id}
                  aria-pressed={source === id}
                  onClick={() => change({ source: id, provider: "" })}
                >
                  {label}
                </button>
              ))}
            </div>
            <label className="showcaseSearch">
              <Search size={16} aria-hidden="true" />
              <input
                ref={search}
                type="search"
                value={query}
                aria-label="搜索模型或商家"
                placeholder="搜索模型或商家"
                onChange={(e) => change({ query: e.target.value })}
              />
            </label>
          </div>
          {selected && !active && (
            <div className="marketNotice" role="alert">
              该型号未上架或已下架。
              <button type="button" onClick={close}>
                关闭提示
              </button>
            </div>
          )}
          <div className="modelDirectory">
            <FiltersPanel
              filters={filters}
              change={change}
              reset={reset}
              vendors={vendors}
            />
            <div className="marketResults">
              <div className="marketResultsBar">
                <span role="status">共 {matches.length} 个模型</span>
                <select
                  aria-label="模型排序"
                  value={sort}
                  onChange={(e) => change({ sort: e.target.value })}
                >
                  <option value="">默认排序</option>
                  <option value="input">输入价从低到高</option>
                  <option value="cached">缓存价从低到高</option>
                  <option value="output">输出价从低到高</option>
                  <option value="context_limit">上下文从大到小</option>
                  <option value="merchants">商家数从多到少</option>
                </select>
                <div className="marketViews" role="group" aria-label="展示方式">
                  <button
                    type="button"
                    title="卡片视图"
                    aria-label="卡片视图"
                    aria-pressed={!list}
                    onClick={() => setList(false)}
                  >
                    <LayoutGrid size={16} />
                  </button>
                  <button
                    type="button"
                    title="列表视图"
                    aria-label="列表视图"
                    aria-pressed={list}
                    onClick={() => setList(true)}
                  >
                    <List size={17} />
                  </button>
                </div>
              </div>
              {!matches.length ? (
                <div className="showcaseEmpty">
                  没有匹配的模型
                  <button type="button" onClick={reset}>
                    清除筛选
                  </button>
                </div>
              ) : (
                <div
                  className="showcaseGrid"
                  data-view={list ? "list" : "grid"}
                >
                  {matches.slice(0, limit).map((listing, index) => (
                    <article
                      className="showcaseCard"
                      key={listing.model}
                      tabIndex={-1}
                      aria-label={listing.model}
                      ref={index === limit - batchSize ? nextCard : undefined}
                    >
                      <ModelCard
                        listing={listing}
                        protocol={protocol}
                        open={() => open(listing.model)}
                      />
                    </article>
                  ))}
                </div>
              )}
              {limit < matches.length && (
                <button
                  className="showcaseMore"
                  type="button"
                  onClick={() => setLimit(limit + batchSize)}
                >
                  查看更多模型
                  <ChevronDown size={15} />
                </button>
              )}
              {!!matches.length && (
                <p className="showcaseNote">
                  每个型号展示一组完整报价。商家报价按单价排序时展示该项最低的可用报价。实际可用范围以客户密钥查询为准。
                </p>
              )}
            </div>
          </div>
          {active && (
            <QuoteDialog
              key={selected}
              listing={active}
              protocol={
                protocol || (featured && featured.supported[0]?.id) || ""
              }
              close={close}
            />
          )}
        </>
      )}
    </section>
  );
}
