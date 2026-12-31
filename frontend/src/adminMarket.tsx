/** 运营市场从管理员接口读取配置信息和报价版本，只通过已有的工作区表单发布新版本。 */
import { useEffect, useRef, useState } from "react";
import { App, Button } from "antd";
import { Plus, Store, Tags } from "lucide-react";
import { api, money } from "./api";
import { offerEditor, type Action } from "./forms";
import {
  MerchantName,
  type Edit,
  type MarketData,
  type Provider,
} from "./merchant";

/** 编辑商家时只修改元数据和启停状态。新商家从服务端已配置的线路池中选择。 */
function providerEditor(ids: string[], v?: Provider): Action {
  const identity: Action["fields"] = v
    ? []
    : [["provider", "已配置的商家编号", ids]];
  return {
    title: v ? "编辑商家" : "登记商家",
    path: "admin/provider",
    description: v
      ? `商家编号 ${v.id}。暂停会停止销售并保留已有订阅，恢复后订阅继续生效。${v.managed ? "待审和待生效的报价将失效，需要商家重新提交。" : ""}`
      : "请确认该编号下的所有线路均已获准商用，且只归属于这家商家。",
    fields: [
      ...identity,
      ["name", "商家名称"],
      ["description", "商家简介", "long", true],
      ["active", "开放订阅", "bool"],
    ],
    initial: v
      ? { name: v.name, description: v.description, active: v.active }
      : { provider: ids[0], active: false },
    extra: v ? { provider: v.id } : undefined,
  };
}

/** 管理视图只做商家资料、报价和只读目录核对。线路与凭据由独立的上游调度页管理。 */
export function AdminMarket({ data, edit }: { data: MarketData; edit: Edit }) {
  const { modal, message } = App.useApp();
  const [checking, setChecking] = useState("");
  const [filter, setFilter] = useState("");
  const available = (data.configured ?? []).filter(
    (id) => !data.providers.some((v) => v.id === id),
  );
  const offers = data.offers.filter((p) => !filter || p.provider === filter);
  const managed = new Map(
    data.providers
      .filter((v) => v.managed)
      .map((v) => [v.id, v.application_id]),
  );
  // 切离运营端时中止查询，避免在客户工作区显示内部工作空间的模型清单。
  const pending = useRef<AbortController | null>(null);
  const directory = useRef<ReturnType<typeof modal.info> | null>(null);
  useEffect(
    () => () => {
      pending.current?.abort();
      directory.current?.destroy();
    },
    [],
  );
  async function verify(v: Provider) {
    if (pending.current) return;
    const controller = new AbortController();
    pending.current = controller;
    setChecking(v.id);
    try {
      const result = await api<{ models: string[] }>(
        "admin/health",
        {
          provider: v.id,
        },
        controller.signal,
      );
      if (controller.signal.aborted) return;
      directory.current?.destroy();
      directory.current = modal.info({
        title: v.name + " · 上游可用模型",
        content:
          result.models.join("、") ||
          "目录为空，请检查该商家的线路和模型授权。",
      });
    } catch (e) {
      if (!controller.signal.aborted) message.error((e as Error).message);
    } finally {
      pending.current = null;
      if (!controller.signal.aborted) setChecking("");
    }
  }
  return (
    <>
      <section className="panel merchants">
        <div className="marketTitle">
          <div>
            <h3>商家与订阅</h3>
            <p>
              先在<a href="#admin/routes">上游调度</a>
              配置商家专用线路，再到<a href="#admin/merchants">商家审核</a>
              绑定申请人，或由运营直接登记未入驻的商家。
            </p>
          </div>
          <Button
            type="primary"
            icon={<Plus size={16} />}
            disabled={!available.length}
            onClick={() => edit(providerEditor(available))}
          >
            登记商家
          </Button>
        </div>
        {!data.providers.length ? (
          <div className="marketBlank">
            <Store size={28} />
            <h3>{available.length ? "待登记商家" : "尚未配置商家"}</h3>
            <p>
              {available.length
                ? "可登记编号 " + available.join("、")
                : "在上游调度新增商家线路后，可在这里登记相应的商家编号。"}
            </p>
          </div>
        ) : (
          <div className="merchantCards">
            {data.providers.map((v) => {
              const models = (data.models ?? [])
                .filter(
                  (m) =>
                    m.active &&
                    !data.offers.some(
                      (p) => p.provider === v.id && p.model === m.model,
                    ),
                )
                .map((m) => m.model);
              return (
                <article key={v.id} aria-label={v.name}>
                  <div className="merchantRow">
                    <MerchantName v={v} />
                    <Button
                      size="small"
                      onClick={() => edit(providerEditor(available, v))}
                    >
                      编辑商家
                    </Button>
                  </div>
                  <div className="merchantRow">
                    <span
                      className={
                        v.active && v.configured ? "subscribed" : "muted"
                      }
                    >
                      {!v.configured
                        ? "缺少配置"
                        : v.active
                          ? "开放订阅"
                          : "已暂停"}
                    </span>
                    <small>
                      {v.subscribers} 人订阅 ·{" "}
                      {
                        data.offers.filter(
                          (p) => p.provider === v.id && p.available,
                        ).length
                      }{" "}
                      个在售模型
                    </small>
                  </div>
                  <div className="merchantTools">
                    <Button
                      loading={checking === v.id}
                      disabled={!v.configured || !!checking}
                      onClick={() => verify(v)}
                    >
                      核对目录
                    </Button>
                    {v.managed ? (
                      <Button href="#admin/merchants?tab=listings">
                        审核报价
                      </Button>
                    ) : (
                      <Button
                        icon={<Tags size={15} />}
                        disabled={!models.length || !v.configured}
                        onClick={() => edit(offerEditor(v.id, models))}
                      >
                        新增报价
                      </Button>
                    )}
                  </div>
                </article>
              );
            })}
          </div>
        )}
      </section>
      <section className="panel comparison">
        <div className="marketTitle">
          <div>
            <h3>最新商家报价</h3>
            <p>
              先在<a href="#admin/prices">模型管理</a>
              发布标准型号。修改型号上限后，需确认并重新发布商家报价。
              <a href="#admin/versions">查看历史版本</a>
            </p>
          </div>
          <select
            aria-label="筛选商家"
            value={filter}
            onChange={(e) => setFilter(e.target.value)}
          >
            <option value="">全部商家</option>
            {data.providers.map((v) => (
              <option key={v.id} value={v.id}>
                {v.name}
              </option>
            ))}
          </select>
        </div>
        {offers.length ? (
          <div className="tableWrap">
            <table
              className="customerTable compareTable"
              aria-label="商家报价管理"
            >
              <thead>
                <tr>
                  {[
                    "商家 / 版本",
                    "模型",
                    "输入",
                    "缓存",
                    "输出",
                    "销售状态",
                    "操作",
                  ].map((label) => (
                    <th key={label}>{label}</th>
                  ))}
                </tr>
              </thead>
              <tbody>
                {offers.map((p) => (
                  <tr key={p.id}>
                    <td data-label="商家 / 版本">
                      {p.provider} <small>#{p.id}</small>
                    </td>
                    <td data-label="模型">
                      {p.model}
                      {p.compact && <small> · Compact</small>}
                    </td>
                    <td data-label="输入">{money(p.input)}</td>
                    <td data-label="缓存">{money(p.cached)}</td>
                    <td data-label="输出">{money(p.output)}</td>
                    <td data-label="销售状态">
                      {p.relist_required && managed.has(p.provider)
                        ? p.available
                          ? "在售 · 调价需重新上架"
                          : "需重新上架"
                        : p.available
                          ? "在售"
                          : !p.offered
                            ? "已下架"
                            : "暂不可用"}
                    </td>
                    <td>
                      <Button
                        size="small"
                        disabled={
                          managed.has(p.provider) && !managed.get(p.provider)
                        }
                        onClick={() =>
                          edit(
                            offerEditor(
                              p.provider,
                              [],
                              p,
                              managed.has(p.provider),
                              managed.get(p.provider),
                            ),
                          )
                        }
                      >
                        {managed.has(p.provider) ? "采购与销售" : "更新报价"}
                      </Button>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        ) : (
          <div className="empty">暂无商家报价</div>
        )}
        <p className="note">
          单价为元 / 百万
          Token。暂不可用时请核对商家状态、密钥配置、模型上限及通道开关。
        </p>
      </section>
    </>
  );
}
