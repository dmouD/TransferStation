/** 商家市场和密钥表单复用的路由编辑器。只操作账户已订阅的商家编号，不接收线路或凭据。 */
import { useEffect, useId, useState } from "react";
import { Button, Radio, Switch } from "antd";
import { ArrowDown, ArrowUp, ChevronDown, Plus, Trash2, X } from "lucide-react";
import { api } from "./api";
import type { MarketData, Provider } from "./merchant";
import { strategyNames, type RoutingDraft } from "./routing";
import "./routing.css";

/** 在密钥表单首次展开时才查订阅。市场已有权威目录时不重复请求，关闭或离开时取消未完成的查询。 */
function useSubscriptions(open: boolean, supplied?: Provider[]) {
  const [loaded, setLoaded] = useState<Provider[]>();
  const [failed, setFailed] = useState(false);
  const [retry, setRetry] = useState(0);
  useEffect(() => {
    if (supplied || !open) return;
    const ctrl = new AbortController();
    setFailed(false);
    setLoaded(undefined);
    api<MarketData>("market", undefined, ctrl.signal)
      .then((data) => {
        if (!ctrl.signal.aborted) setLoaded(data.providers);
      })
      .catch(() => {
        if (!ctrl.signal.aborted) setFailed(true);
      });
    return () => ctrl.abort();
  }, [open, supplied, retry]);
  return {
    list: supplied ?? loaded,
    failed,
    reload: () => setRetry((n) => n + 1),
  };
}

/** 显式区分继承与限定。已退订或暂停的旧条件依然展示，不能随目录刷新自动移除并扩大权限。 */
function ProviderScope({
  value,
  onChange,
  list,
  model,
  allowed,
  ordered,
}: {
  value: string[] | null;
  onChange: (ids: string[] | null) => void;
  list?: Provider[];
  model?: string;
  allowed?: string[] | null;
  ordered: boolean;
}) {
  const choices = list?.filter(
    (v) =>
      v.subscribed &&
      (!allowed || allowed.includes(v.id)) &&
      !value?.includes(v.id),
  );
  const scope = model ? model + " " : "";
  function move(index: number, direction: -1 | 1) {
    if (!value) return;
    const next = value.slice();
    const target = index + direction;
    [next[index], next[target]] = [next[target], next[index]];
    onChange(next);
  }
  return (
    <div className="routeScope">
      <div className="routeHeading">
        <span>{model ? "适用商家" : "商家范围"}</span>
        <Radio.Group
          aria-label={scope + "商家范围"}
          value={value !== null}
          onChange={(e) => onChange(e.target.value ? [] : null)}
        >
          <Radio value={false}>{model ? "沿用密钥" : "全部已订阅"}</Radio>
          <Radio value={true}>指定商家</Radio>
        </Radio.Group>
      </div>
      {value && (
        <>
          <ol className="routeChoices" aria-label={scope + "指定商家列表"}>
            {value.map((id, index) => {
              const merchant = list?.find((v) => v.id === id);
              const warning =
                allowed && !allowed.includes(id)
                  ? "超出密钥范围"
                  : list && !merchant?.subscribed
                    ? "已退订"
                    : merchant && !merchant.active
                      ? "已暂停"
                      : "";
              return (
                <li key={id}>
                  <span className="routeOrdinal">{index + 1}</span>
                  <span className="routeChoiceName">
                    {merchant ? merchant.name + " · " + id : id}
                    {warning && <small>（{warning}）</small>}
                  </span>
                  {ordered && (
                    <>
                      <Button
                        type="text"
                        aria-label={scope + "上移 " + id}
                        icon={<ArrowUp size={15} />}
                        disabled={index === 0}
                        onClick={() => move(index, -1)}
                      />
                      <Button
                        type="text"
                        aria-label={scope + "下移 " + id}
                        icon={<ArrowDown size={15} />}
                        disabled={index + 1 === value.length}
                        onClick={() => move(index, 1)}
                      />
                    </>
                  )}
                  <Button
                    type="text"
                    aria-label={scope + "移除 " + id}
                    icon={<X size={16} />}
                    onClick={() =>
                      onChange(value.filter((item) => item !== id))
                    }
                  />
                </li>
              );
            })}
          </ol>
          <select
            aria-label={scope + "添加商家"}
            value=""
            disabled={!choices?.length || value.length >= 16}
            onChange={(e) => onChange([...value, e.target.value])}
          >
            <option value="" disabled>
              {!list
                ? "等待读取订阅"
                : value.length >= 16
                  ? "已选择 16 家商家"
                  : choices?.length
                    ? "添加已订阅商家"
                    : "没有其他可选商家"}
            </option>
            {choices?.map((v) => (
              <option key={v.id} value={v.id}>
                {v.name} · {v.id}
                {!v.active && "（已暂停）"}
              </option>
            ))}
          </select>
          <small>
            {value.length === 1
              ? "只允许这一家，不会切换到其他商家。"
              : ordered
                ? "从上到下按顺序核对，可用箭头调整。"
                : "仅在列表内按当前策略选择。"}
            {model && ordered && " 该顺序优先于密钥设置。"}
          </small>
        </>
      )}
    </div>
  );
}

/** 高级规则的折叠摘要只展示当前草稿，核对及创建必须通过同一份微元精度校验。 */
function draftSummary(value: RoutingDraft) {
  const parts = [
    value.providers !== null && "限定 " + value.providers.length + " 家",
    /[1-9]/.test(value.max_reserve) && "预留 ≤ ¥" + value.max_reserve,
    value.rules.length > 0 && value.rules.length + " 条模型规则",
    value.fallback && "允许故障切换",
  ].filter(Boolean);
  return parts.join(" · ");
}

/** 修改策略不自动清空商家限制。价格、顺序和质量模式共享同样的商家范围、单价与预留上限。 */
export function RoutingEditor({
  value,
  onChange,
  models,
  providers,
  error,
}: {
  value: RoutingDraft;
  onChange: (draft: RoutingDraft) => void;
  models: string[];
  providers?: Provider[];
  error?: string;
}) {
  const [open, expand] = useState(false);
  const group = useId();
  const { list, failed, reload } = useSubscriptions(open, providers);
  const ordered = value.strategy === "priority";
  const summary = draftSummary(value);
  const remaining = models.filter(
    (id) => !value.rules.some((rule) => rule.model === id),
  );
  const update = (fields: Partial<RoutingDraft>) =>
    onChange({ ...value, ...fields });
  function patchRule(
    index: number,
    fields: Partial<RoutingDraft["rules"][number]>,
  ) {
    update({
      rules: value.rules.map((rule, i) =>
        i === index ? { ...rule, ...fields } : rule,
      ),
    });
  }
  return (
    <div className="routeSettings">
      <div className="routeHeading">
        <span>路由策略</span>
        <Radio.Group
          aria-label="路由策略"
          value={value.strategy}
          buttonStyle="solid"
          optionType="button"
          options={Object.entries(strategyNames).map(([value, label]) => ({
            value,
            label,
          }))}
          onChange={(e) => {
            update({ strategy: e.target.value });
            if (e.target.value === "priority") expand(true);
          }}
        />
        <button
          type="button"
          className="routeToggle"
          aria-expanded={open}
          aria-controls={group}
          onClick={() => expand(!open)}
        >
          {open ? "收起高级设置" : "高级设置"} <ChevronDown size={15} />
        </button>
      </div>
      <p className="routeLead">
        {ordered
          ? "按商家列表从上到下选择。没有指定顺序时按价格选择。"
          : value.strategy === "quality"
            ? "按同一模型和接口近一小时的成功率、整次耗时中位数、最高预留依次排序。优先比较满 5 次的商家，都不足时按价格选择。"
            : "优先选择所需预留金额最少的商家，同价按商家编号排序。"}
      </p>
      {!open && summary && <p className="routeSummary">{summary}</p>}
      <div id={group} hidden={!open}>
        {open && (
          <div className="routeAdvanced">
            {failed && (
              <button type="button" className="routeToggle" onClick={reload}>
                读取订阅失败，重新加载
              </button>
            )}
            <ProviderScope
              value={value.providers}
              list={list}
              ordered={ordered}
              onChange={(providers) => update({ providers })}
            />
            {list && !list.some((provider) => provider.subscribed) && (
              <small>尚未订阅商家。请先前往商家市场完成订阅。</small>
            )}
            <label className="routeAmount">
              单次预留上限（元）
              <input
                inputMode="decimal"
                placeholder="0 为不限"
                value={value.max_reserve}
                onChange={(e) => update({ max_reserve: e.target.value })}
              />
            </label>
            <div>
              <div className="routeHeading">
                <span>预检故障时切换商家</span>
                <Switch
                  size="small"
                  aria-label="预检故障时切换商家"
                  checked={value.fallback}
                  onChange={(fallback) => update({ fallback })}
                />
              </div>
              <small className={value.fallback ? "routeWarning" : ""}>
                明确不支持当前模型或接口的商家会自动跳过。启用后，目录异常或线路全部停用、冷却时也可在限制内改用其他商家，预留和实际费用都可能更高。推理发出后不重试。
              </small>
            </div>
            <div className="routeHeading routeRuleTitle">
              <span>模型规则</span>
              <Button
                size="small"
                icon={<Plus size={14} />}
                disabled={!remaining.length || value.rules.length >= 100}
                onClick={() =>
                  update({
                    rules: [
                      ...value.rules,
                      {
                        model: remaining[0],
                        providers: null,
                        max_input: "",
                        max_output: "",
                      },
                    ],
                  })
                }
              >
                添加模型规则
              </Button>
            </div>
            <small>
              模型规则可进一步缩小商家范围。单价按元 / 百万 Token 计算，0
              或留空表示不限。
            </small>
            {value.rules.map((rule, index) => (
              <fieldset className="routeRule" key={rule.model}>
                <div className="routeHeading">
                  <select
                    aria-label="规则模型"
                    value={rule.model}
                    onChange={(e) =>
                      patchRule(index, { model: e.target.value })
                    }
                  >
                    <option value={rule.model}>{rule.model}</option>
                    {remaining.map((id) => (
                      <option key={id} value={id}>
                        {id}
                      </option>
                    ))}
                  </select>
                  <Button
                    type="text"
                    aria-label={"移除模型规则 " + rule.model}
                    icon={<Trash2 size={16} />}
                    onClick={() =>
                      update({
                        rules: value.rules.filter((_, i) => i !== index),
                      })
                    }
                  />
                </div>
                {/* 缩小模型权限不删除已有的商家限制，以后重新授权时仍按原规则生效。 */}
                {!models.includes(rule.model) && (
                  <small className="routeWarning">
                    该模型暂未授权或已下架。保留规则不会授予模型权限。
                  </small>
                )}
                <ProviderScope
                  value={rule.providers}
                  model={rule.model}
                  list={list}
                  allowed={value.providers}
                  ordered={ordered}
                  onChange={(providers) => patchRule(index, { providers })}
                />
                <div className="routeRates">
                  <label className="routeAmount">
                    输入单价上限
                    <input
                      inputMode="decimal"
                      value={rule.max_input}
                      placeholder="0 为不限"
                      onChange={(e) =>
                        patchRule(index, { max_input: e.target.value })
                      }
                    />
                  </label>
                  <label className="routeAmount">
                    输出单价上限
                    <input
                      inputMode="decimal"
                      value={rule.max_output}
                      placeholder="0 为不限"
                      onChange={(e) =>
                        patchRule(index, { max_output: e.target.value })
                      }
                    />
                  </label>
                </div>
              </fieldset>
            ))}
          </div>
        )}
      </div>
      {error && (
        <p className="routeWarning" role="alert">
          {error}
        </p>
      )}
    </div>
  );
}
