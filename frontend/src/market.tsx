/** 工作区商家市场使用同源登录会话。客户只读取公开报价与自己的订阅，
 * 运营端单独查询采购字段和配置状态，目录中不包含上游凭据。 */
import { useEffect, useRef, useState } from "react";
import { Button, Input } from "antd";
import { ArrowUpRight, Check, Search, Store } from "lucide-react";
import { api } from "./api";
import { protocolFor, type Protocol } from "./protocols";
import { AdminMarket } from "./adminMarket";
import { Comparison } from "./comparison";
import {
  MerchantName,
  subscriptionAction,
  type Edit,
  type MarketData,
} from "./merchant";
import "./market.css";

/** 刷新或切换身份时丢弃旧结果。所有写操作交给统一确认框，成功后按新版本号重新读取目录。 */
export function Market({
  admin,
  revision,
  edit,
  requested,
  requestedProtocol,
}: {
  admin: boolean;
  revision: number;
  edit: Edit;
  requested: string;
  requestedProtocol?: string;
}) {
  const [retry, setRetry] = useState(0);
  const [result, setResult] = useState<{ key: string; data?: MarketData }>();
  const path = admin ? "admin/market" : "market";
  const key = [path, revision, retry].join("/");
  useEffect(() => {
    const ctrl = new AbortController();
    api<MarketData>(path, undefined, ctrl.signal)
      .then((data) => {
        if (!ctrl.signal.aborted) setResult({ key, data });
      })
      .catch(() => {
        if (!ctrl.signal.aborted) setResult({ key });
      });
    return () => ctrl.abort();
  }, [path, key]);
  if (!result || (!result.data && result.key !== key))
    return (
      <section className="panel empty" role="status">
        正在读取商家报价…
      </section>
    );
  if (!result.data)
    return (
      <section className="panel empty">
        <Button onClick={() => setRetry((n) => n + 1)}>
          商家目录读取失败，重新加载
        </Button>
      </section>
    );
  // 确认写入后暂时禁止操作，同时保留当前筛选与输出上限。刷新失败则清除旧数据并提供重试。
  return (
    <div
      className="marketContent"
      aria-busy={result.key !== key}
      inert={result.key !== key}
    >
      {admin ? (
        <AdminMarket data={result.data} edit={edit} />
      ) : (
        <CustomerMarket
          data={result.data}
          edit={edit}
          requested={requested}
          initialProtocol={protocolFor(requestedProtocol)}
        />
      )}
    </div>
  );
}

/** 目录为空时仍可提前设置提醒或提交申请。两项都需要客户显式确认，访问链接不会代为订阅。 */
function MarketLinks() {
  return (
    <div className="marketLinks">
      <a href="#alerts">
        设置低价提醒 <ArrowUpRight size={14} />
      </a>
      <a href="#merchant">
        申请商家入驻 <ArrowUpRight size={14} />
      </a>
    </div>
  );
}

/** 只在当前页面保存筛选条件。订阅和退订成功后重新读取服务端状态，不推测操作是否落库。 */
function CustomerMarket({
  data,
  edit,
  requested,
  initialProtocol,
}: {
  data: MarketData;
  edit: Edit;
  requested: string;
  initialProtocol: Protocol;
}) {
  const [q, setQ] = useState(""),
    [only, setOnly] = useState(false);
  const [selected, choose] = useState(requested);
  const picker = useRef<HTMLSelectElement>(null);
  // 首页可展示仅平台上架的型号。若商家已下架或没有报价，不自动切到别的收费型号。
  const model = selected
    ? data.offers.find((p) => p.model === selected)?.model || ""
    : data.offers[0]?.model;
  const query = q.trim().toLowerCase();
  const subscribed = data.providers.filter((v) => v.subscribed).length;
  const cards = data.providers
    .map((v) => ({ v, offers: data.offers.filter((p) => p.provider === v.id) }))
    .filter(
      ({ v, offers }) =>
        (!only || v.subscribed) &&
        [v.name, v.id, ...offers.map((p) => p.model)].some((str) =>
          str.toLowerCase().includes(query),
        ),
    );
  if (!data.providers.length)
    return (
      <section className="panel marketBlank">
        <Store size={30} />
        <h3>暂无可订阅商家</h3>
        <p>
          商家上架后，可以在这里订阅并比较同一模型的报价。现有标准价密钥仍可按原方式使用。
        </p>
        <Button href="#models">查看平台标准价</Button>
        <MarketLinks />
      </section>
    );
  return (
    <>
      {!!data.offers.length && (
        <Comparison
          picker={picker}
          model={model}
          initialProtocol={initialProtocol}
          data={data}
          choose={choose}
          edit={edit}
        />
      )}
      <section className="panel merchants">
        <div className="marketTitle">
          <div>
            <h3>
              商家目录 <small>已订阅 {subscribed} 家</small>
            </h3>
            <p>
              订阅免费，商家选择还会受到密钥路由规则限制。
              <a href="#keys">
                管理已有密钥 <ArrowUpRight size={14} />
              </a>
            </p>
            <MarketLinks />
          </div>
          <div className="merchantSearch">
            <Input
              allowClear
              value={q}
              onChange={(e) => setQ(e.target.value)}
              prefix={<Search size={15} />}
              aria-label="搜索商家或模型"
              placeholder="搜索商家或模型"
            />
            <Button
              type={only ? "primary" : "default"}
              aria-pressed={only}
              onClick={() => setOnly(!only)}
            >
              仅看已订阅
            </Button>
          </div>
        </div>
        {cards.length === 0 ? (
          <div className="empty">没有符合条件的商家</div>
        ) : (
          <div className="merchantCards">
            {cards.map(({ v, offers }) => (
              <article key={v.id} aria-label={v.name}>
                <div className="merchantRow">
                  <MerchantName v={v} />
                  <Button
                    disabled={!v.active && !v.subscribed}
                    type={v.subscribed ? "default" : "primary"}
                    onClick={() => edit(subscriptionAction(v))}
                  >
                    {v.subscribed ? "取消订阅" : "订阅商家"}
                  </Button>
                </div>
                {v.description && <p>{v.description}</p>}
                <div className="merchantRow">
                  <small>
                    {v.active ? offers.length + " 个在售模型" : "已暂停"}
                  </small>
                  {v.subscribed && (
                    <span className="subscribed">
                      <Check size={14} />
                      已订阅
                    </span>
                  )}
                </div>
                {offers.length > 0 && (
                  <div className="merchantModelLinks">
                    {offers.map((p) => (
                      <button
                        key={p.id}
                        type="button"
                        aria-pressed={model === p.model}
                        onClick={() => {
                          choose(p.model);
                          picker.current?.focus({ preventScroll: true });
                          picker.current
                            ?.closest("section")
                            ?.scrollIntoView({ block: "start" });
                        }}
                      >
                        {p.model}
                      </button>
                    ))}
                  </div>
                )}
              </article>
            ))}
          </div>
        )}
      </section>
    </>
  );
}
