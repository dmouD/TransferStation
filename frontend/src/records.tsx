/** 客户与管理视图共用分页组件。每次切换视图清除旧结果，服务端负责租户隔离和管理鉴权。 */
import {
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
  type ReactNode,
} from "react";
import { App, Button, Input, Spin } from "antd";
import { useUpstreamCheck } from "./upstreamCheck";
import { ChevronLeft, ChevronRight, Plus, RefreshCw } from "lucide-react";
import {
  api,
  decimal,
  money,
  recordPagination,
  type Page,
  type Row,
} from "./api";
import { CSVImport, reconciliation } from "./reconcile";
import { CopyButton } from "./common";
import { readRouting, reasonText, strategyText } from "./routing";
import {
  createKey,
  issue,
  modelEditor,
  settingsEditor,
  type Action,
} from "./forms";

const labels: Record<string, string> = {
  refunds: "已退款",
  token_delta: "Token 差额",
  id: "编号",
  uid: "用户 ID",
  name: "名称",
  prefix: "密钥前缀",
  allowed_models: "模型权限",
  market: "自动比价",
  routing: "商家规则",
  routing_revision: "规则版本",
  route_id: "线路编号",
  route_generation: "凭据代次",
  route_revision: "线路版本",
  route_strategy: "路由策略",
  route_reason: "选择原因",
  route_switched: "预检切换",
  route_ok: "上游完成",
  provider: "商家",
  offered: "报价在售",
  quota: "消费上限",
  spent: "累计消费",
  held: "冻结金额",
  active: "启用",
  created: "创建时间",
  last_used: "最后使用",
  kind: "类型",
  amount: "变动金额",
  balance: "余额",
  reference: "关联编号",
  reason: "说明",
  model: "模型",
  key_id: "密钥 ID",
  state: "结算状态",
  status: "响应状态",
  input: "输入",
  cached: "缓存",
  output: "输出",
  fee: "消费金额",
  elapsed: "耗时 / ms",
  redeemed: "兑换时间",
  email: "邮箱",
  admin: "管理员",
  banned: "已封禁",
  concurrency: "并发上限",
  rpm: "每分钟请求",
  deleted: "已删除",
  price_id: "价格版本",
  multiplier: "倍率万分比",
  endpoint: "请求端点",
  upstream_protocol: "上游协议",
  upstream_id: "上游请求编号",
  cost: "估算成本",
  frozen: "预留金额",
  void: "已作废",
  buy_input: "采购输入",
  buy_cached: "采购缓存",
  buy_output: "采购输出",
  currency: "采购币种",
  fx: "折算汇率",
  context_limit: "上下文上限",
  output_limit: "输出上限",
  compact: "支持压缩",
  actor: "管理员",
  action: "操作",
  target: "对象",
  registration: "注册方式",
  announcement: "公告",
  purchase: "购买与联系",
  site: "站点名",
  capacity: "全站并发",
  key_limit: "密钥数量",
  key_concurrency: "密钥并发",
  alert_count: "告警阈值",
  ip: "IP 地址",
  day: "账期",
  actual: "实付成本",
  tokens: "结算 Token",
  router_tokens: "上游 Token",
  margin: "毛利",
  note: "备注",
};
const states: Record<string, string> = {
  hold: "预留",
  settled: "已结算",
  pending: "处理中",
  review: "待核",
  released: "已释放",
  loss: "平台损耗",
  redeem: "兑换充值",
  adjust: "余额调整",
  refund: "退款",
  open: "开放",
  invite: "邀请制",
  closed: "关闭",
};
const moneyColumns = [
  "refunds",
  "amount",
  "balance",
  "held",
  "fee",
  "cost",
  "spent",
  "quota",
  "frozen",
  "margin",
  "actual",
  "low_balance",
];

/** 表格中的预测成本、未知用量与真实零值分开显示，时间统一按上海时区展示。 */
function cell(key: string, value: Row[string], table: string) {
  if (key === "route_strategy") return strategyText(value);
  if (key === "route_reason") return reasonText(value);
  if (key === "routing") return strategyText(readRouting(value).strategy);
  if (key === "provider" && !value) return "平台标准价";
  if (key === "offered" && table === "prices") return "—";
  if (value == null || value === "") return "—";
  if (Array.isArray(value))
    return value.length ? (
      <span className="scopeList" title={value.join("、")}>
        {value.join("、")}
      </span>
    ) : key === "allowed_models" ? (
      "全部开放模型"
    ) : (
      "—"
    );
  if (typeof value === "boolean")
    return (
      <span className={value ? "on" : "muted"}>{value ? "是" : "否"}</span>
    );
  if (["kind", "state", "registration"].includes(key))
    return (
      <span className={"badge " + String(value)}>{states[value] || value}</span>
    );
  if (["created", "redeemed", "last_used"].includes(key))
    return new Date(value).toLocaleString("zh-CN", {
      timeZone: "Asia/Shanghai",
      hour12: false,
    });
  if (key === "day")
    return new Date(value).toLocaleDateString("sv-SE", {
      timeZone: "Asia/Shanghai",
    });
  if (key === "quota" && value === 0) return "不限";
  if (moneyColumns.includes(key)) return money(value);
  if (
    ["versions", "prices"].includes(table) &&
    [
      "input",
      "cached",
      "output",
      "fx",
      "buy_input",
      "buy_output",
      "buy_cached",
    ].includes(key)
  )
    return decimal(value);
  // 系统设置是单条详情，站点公告应保留全文。
  if (
    table !== "settings" &&
    typeof value === "string" &&
    value.length > 21 &&
    key !== "email"
  )
    return (
      <span className="clip" title={value}>
        {value.slice(0, 15)}…<CopyButton text={value} />
      </span>
    );
  return value;
}

/** 列表级操作入口。按天核账的 Token 由上游导出汇总，供应商实际成本单独填写。 */
function tools(table: string, admin: boolean): Action[] {
  if (!admin) return table === "keys" ? [createKey] : [];
  switch (table) {
    case "codes":
      return [issue];
    case "prices":
      return [modelEditor()];
    case "invites":
      return [
        {
          title: "邀请用户",
          path: "admin/invite",
          extra: { active: true },
          fields: [["email", "邮箱"]],
        },
      ];
    case "blocked":
      return [
        {
          title: "限制 IP",
          path: "admin/block",
          extra: { active: true },
          fields: [["ip", "IP 地址"]],
        },
      ];
    case "reconcile":
      return [reconciliation()];
    default:
      return [];
  }
}

/** 行操作显式绑定原编号。与资金相关的确认对话框回显用户、金额或关联请求，避免误操作。 */
function actions(table: string, admin: boolean, r: Row): Action[] {
  const id = r.id,
    extra = { id };
  if (!admin) {
    if (table !== "keys") return [];
    const key = { ...extra, quota: r.quota, active: r.active };
    return [
      ...(Array.isArray(r.allowed_models)
        ? [
            {
              title: "模型权限",
              path: "account/key-models",
              description: String(r.name),
              modelScope: r.allowed_models,
              routing: readRouting(r.routing),
              initial: r,
              extra,
              fields: [],
            },
          ]
        : []),
      {
        title: "改限额",
        path: "account/key",
        initial: r,
        extra: key,
        fields: [["quota", "消费上限（元，0 为不限）", "money"]],
      },
      {
        title: r.active ? "禁用" : "启用",
        path: "account/key",
        description: String(r.name),
        extra: { ...key, active: !r.active },
        fields: [],
      },
      {
        title: "删除",
        path: "account/key",
        description: "删除后无法再次使用 " + r.name,
        extra: { ...key, deleted: true },
        fields: [],
        danger: true,
      },
    ];
  }
  switch (table) {
    case "users":
      return [
        {
          title: "管理用户",
          description:
            r.email +
            "。若用户为商家，封禁会使其待审和待生效的报价失效。已上架报价需到商家管理单独停售。",
          path: "admin/user",
          initial: r,
          extra,
          fields: [
            ["banned", "封禁用户", "bool"],
            ["concurrency", "最大并发", "int"],
            ["rpm", "每分钟请求上限", "int"],
          ],
        },
        {
          title: "调整余额",
          description: r.email + " · 当前余额 " + money(r.balance),
          path: "admin/adjust",
          extra,
          danger: true,
          fields: [
            ["amount", "变动金额（元，负值扣减）", "money"],
            ["reference", "唯一业务号"],
            ["reason", "调整原因"],
          ],
        },
      ];
    case "requests":
      return r.state === "settled" && Number(r.fee) > 0
        ? [
            {
              title: "退款",
              path: "admin/refund",
              description:
                "将 " +
                money(r.fee) +
                " 退给用户 " +
                r.uid +
                "，原请求 " +
                r.id,
              extra: { id: r.uid, reference: r.id, amount: r.fee },
              fields: [["reason", "退款原因"]],
            },
          ]
        : [];
    case "review":
      return r.state === "review"
        ? [
            {
              title: "按实结算",
              path: "admin/resolve",
              description: "仅填写供应商已核实用量，输入包含缓存。请求 " + id,
              extra: { reference: id },
              fields: [
                ["input", "输入 Token", "int"],
                ["cached", "缓存 Token", "int"],
                ["output", "输出 Token", "int"],
              ],
            },
            {
              title: "释放",
              path: "admin/resolve",
              description: "确认本次未发生费用，退还冻结的 " + money(r.frozen),
              extra: { reference: id, release: true },
              fields: [],
            },
          ]
        : [];
    case "codes":
      return !r.void && !r.uid
        ? [
            {
              title: "作废",
              path: "admin/void",
              danger: true,
              description: "作废未兑换的第 " + id + " 号码",
              extra,
              fields: [],
            },
          ]
        : [];
    case "prices":
      return [modelEditor(r)];
    case "settings":
      return [settingsEditor(r)];
    case "invites":
      return [
        {
          title: "取消邀请",
          path: "admin/invite",
          extra: { email: r.email, active: false },
          fields: [],
        },
      ];
    case "blocked":
      return [
        {
          title: "解除限制",
          path: "admin/block",
          extra: { ip: r.ip, active: false },
          fields: [],
        },
      ];
    case "channel":
      return [
        {
          title: r.active ? "暂停服务" : "恢复服务",
          path: "admin/channel",
          description: r.active
            ? "暂停所有模型的新请求和报价发布，保留待审核提案和已审核排期。恢复后按原定时间重新核对。"
            : "恢复所有模型的新请求。已有排期按原定时间重新核对，已到期且仍符合条件的报价将发布。暂停期间录入的代运营报价恢复可售后才会参与低价提醒。",
          extra: { active: !r.active },
          fields: [],
        },
      ];
    default:
      return [];
  }
}

// 将密钥身份、额度和时间分别放在同一列。常用信息优先于操作，避免客户先横向滚动才能找到密钥名称。
const keyColumns = ["name", "active", "allowed_models", "quota", "last_used"];
const requestColumns = [
  "created",
  "model",
  "provider",
  "fee",
  "state",
  "input",
  "cached",
  "output",
  "elapsed",
  "key_id",
  "id",
  "status",
];
// 运营日志与待核账单只展示已知的编号、状态和计量列。即使管理 API 扩展字段，
// 也不能自动把未知的线路配置、地址或凭据渲染为表格列。
const adminRequestColumns = [
  "created",
  "model",
  "provider",
  "route_id",
  "route_strategy",
  "route_reason",
  "route_switched",
  "route_ok",
  "status",
  "state",
  "elapsed",
  "id",
  "uid",
  "key_id",
  "upstream_id",
  "endpoint",
  "upstream_protocol",
  "route_generation",
  "route_revision",
  "price_id",
  "multiplier",
  "input",
  "cached",
  "output",
  "frozen",
  "fee",
  "cost",
];

/** 按服务端确认的终态展示截断，避免把已结算或 HTTP 200 解读为完整输出。
 * 旧记录未保存截断证据，保留原状态码。独立显示取消状态，末帧交付失败仍可能按实结算。
 */
function responseStatus(row: Row) {
  if (row.status === 200 && row.limited === true) return "200 · 已截断";
  if (row.status === 499) return "499 · 交付中断";
  return cell("status", row.status, "requests");
}

/** 仅合并客户密钥的显示字段，编辑和停用始终传递原始行的 ID 和整数微元。 */
function keyCell(column: string, row: Row) {
  const value = cell(column, row[column], "keys");
  switch (column) {
    case "allowed_models": {
      const routing = readRouting(row.routing);
      return (
        <div className="keySummary">
          <span>{value}</span>
          <small>
            {row.market ? strategyText(routing.strategy) : "平台标准价"}
            {row.market && routing.providers.length === 1
              ? " · 固定 " + routing.providers[0]
              : row.market && routing.providers.length > 1
                ? " · 限定 " + routing.providers.length + " 家"
                : ""}
            {row.market && routing.rules.length > 0
              ? " · " + routing.rules.length + " 条规则"
              : ""}
          </small>
        </div>
      );
    }
    case "name":
      return (
        <div className="keySummary">
          <b>{value}</b>
          <small>
            #{row.id} · {row.prefix}
          </small>
        </div>
      );
    case "quota":
      return (
        <div className="keySummary">
          <b>{value}</b>
          <small>
            已用 {money(row.spent)} · 冻结 {money(row.held)}
          </small>
        </div>
      );
    case "last_used":
      return (
        <div className="keySummary">
          {value}
          <small>创建于 {cell("created", row.created, "keys")}</small>
        </div>
      );
    default:
      return value;
  }
}

/** 连接检测只读取上游目录。弹窗归当前管理员页面所有，离页、换号或刷新时一并销毁。 */
function ChannelCheck() {
  const { checking, verify, directory } = useUpstreamCheck();
  return (
    <>
      <Button onClick={() => verify()} loading={checking !== undefined}>
        测试上游连接
      </Button>
      {directory}
    </>
  );
}

/** Records 在组件卸载时取消旧查询，禁止较慢的上一页请求覆盖当前页。 */
export function Records({
  table,
  admin,
  edit,
  revision,
  heading,
  filter,
}: {
  table: string;
  admin: boolean;
  edit: (a: Action) => void;
  revision: number;
  heading?: ReactNode;
  filter?: URLSearchParams;
}) {
  // 从用量分析进入只允许固定的精确条件，试调页只预填网关生成的请求编号。
  const exact = new URLSearchParams();
  for (const name of ["days", "model", "key", "provider"]) {
    const value = filter?.get(name);
    if (value) exact.set(name, value);
  }
  const requestId = filter?.get("q") ?? "";
  const [page, setPage] = useState(1),
    [query, setQuery] = useState(
      /^req_[\w-]{1,100}$/.test(requestId) ? requestId : "",
    ),
    [result, setResult] = useState<{
      path: string;
      version: string;
      data?: Page;
    }>(),
    [tick, setTick] = useState(0);
  const { message, modal } = App.useApp();
  const results = useRef<HTMLDivElement>(null);
  // 报价详情也属于当前身份和当前记录，刷新或离页时主动销毁全局弹窗。
  const pricing = useRef<ReturnType<typeof modal.info> | null>(null);
  useLayoutEffect(
    () => () => {
      pricing.current?.destroy();
      pricing.current = null;
    },
    [revision, tick],
  );

  /** 翻页与搜索在发起查询前记下可见高度。仅在等待期间用于占位，避免分页按钮随旧表格消失而跳动。 */
  function changePage(nextPage: number, search = query) {
    const box = results.current;
    if (box) box.style.setProperty("--records-height", box.offsetHeight + "px");
    setPage(nextPage);
    setQuery(search);
    // 连续搜索后返回同一条件也属于新查询，旧结果不能在重新读取期间恢复可操作状态。
    setTick((n) => n + 1);
  }
  // 换页或搜索立即移除旧结果。同一查询刷新时保留表格尺寸，暂停行操作，
  // 避免加载指示延迟出现的间隙仍能提交旧行的额度、退款等操作。
  const path = `${admin ? "admin/" : ""}data/${table}?page=${page}${exact.size ? "&" + exact : ""}&q=${encodeURIComponent(query)}`;
  const version = revision + "/" + tick;
  const data = result?.path === path ? result.data : undefined;
  const busy = result?.path !== path || result.version !== version;
  const paging = recordPagination(page, data?.more, "search");
  useEffect(() => {
    const controller = new AbortController();
    api<Page>(path, undefined, controller.signal)
      .then((data) => {
        if (!controller.signal.aborted) setResult({ path, version, data });
      })
      .catch((e) => {
        if (controller.signal.aborted) return;
        setResult({ path, version });
        message.error(e.message);
      });
    return () => controller.abort();
  }, [path, version, message]);
  const customerKeys = !admin && table === "keys",
    customerRequests = !admin && table === "requests";
  const rows = data?.items || [],
    cols = customerKeys
      ? keyColumns
      : customerRequests
        ? requestColumns
        : admin && (table === "requests" || table === "review")
          ? adminRequestColumns.filter((column) => rows[0] && column in rows[0])
          : Object.keys(rows[0] || {}),
    hasActions = rows.some((r) => actions(table, admin, r).length);
  /** 展示服务端已保存的价格快照。冻结金额是发起请求时的预留，
   * 待核或中断请求不应按零消费解释，也不能用当前目录重新估价。 */
  function showPricing(row: Row) {
    const counted = row.state === "settled";
    const lines = [
      ["模型", row.model],
      ...(row.endpoint ? [["请求端点", row.endpoint]] : []),
      ["商家", row.provider || "平台标准价"],
      ["路由策略", strategyText(row.route_strategy)],
      ["选择原因", reasonText(row.route_reason)],
      ...(row.route_strategy && typeof row.route_switched === "boolean"
        ? [["预检切换", row.route_switched ? "是" : "否"]]
        : []),
      ["未缓存输入单价", money(row.price_input)],
      ["缓存输入单价", money(row.price_cached)],
      ["输出单价", money(row.price_output)],
      ["计费倍率", String(Number(row.multiplier) / 10000) + " ×"],
      ["原始预留", money(row.reserved)],
      ["响应状态", responseStatus(row)],
      ["结算状态", states[String(row.state)] || row.state],
      ["已结算消费", counted ? money(row.fee) : "—"],
    ];
    pricing.current?.destroy();
    pricing.current = modal.info({
      title: "报价版本 #" + row.price_id,
      okText: "关闭",
      content: (
        <div className="quoteDetails">
          <p>单价为人民币元 / 百万 Token，按本次调用保存的版本展示。</p>
          <dl>
            {lines.map(([label, value]) => (
              <div key={String(label)}>
                <dt>{label}</dt>
                <dd>{value}</dd>
              </div>
            ))}
          </dl>
          {counted && (
            <p>
              输入 {row.input}，其中缓存 {row.cached}，输出 {row.output}
              。退款另见账单中心。
            </p>
          )}
        </div>
      ),
    });
  }
  const single = ["settings", "channel"].includes(table);
  return (
    <section className="panel">
      {heading}
      {exact.size > 0 && (
        <div className="requestFilters">
          {exact.has("days") && <span>近 {exact.get("days")} 天</span>}
          {exact.has("key") && <span>密钥 #{exact.get("key")}</span>}
          {exact.has("model") && <span>模型 {exact.get("model")}</span>}
          {exact.has("provider") && (
            <span>
              商家{" "}
              {exact.get("provider") === "station"
                ? "平台标准价"
                : exact.get("provider")}
            </span>
          )}
          <a href="#requests">清除筛选</a>
        </div>
      )}
      <div className="toolbar">
        {!single && (
          <Input.Search
            allowClear
            defaultValue={query}
            placeholder="搜索当前记录"
            onSearch={(s) => changePage(1, s)}
          />
        )}
        <Button
          aria-label="刷新数据"
          icon={<RefreshCw size={15} />}
          onClick={() => setTick((n) => n + 1)}
        />
        {table === "reconcile" && <CSVImport edit={edit} />}
        {admin && table === "channel" && <ChannelCheck key={version} />}
        {tools(table, admin).map((a) => (
          <Button
            icon={<Plus size={15} />}
            type="primary"
            key={a.title}
            onClick={() => edit(a)}
          >
            {a.title}
          </Button>
        ))}
      </div>
      <Spin spinning={busy} delay={110} aria-busy={busy}>
        <div
          className="recordResults"
          ref={results}
          aria-busy={busy}
          inert={busy && !!data}
        >
          {!rows.length ? (
            <div className="empty" role="status">
              {busy ? "查询中…" : data ? "暂无记录" : "查询失败，请刷新数据"}
            </div>
          ) : single ? (
            <>
              <dl>
                {cols
                  .filter((c) => c !== "id" || table === "channel")
                  .map((c) => (
                    <div key={c}>
                      <dt>{labels[c]}</dt>
                      <dd>{cell(c, rows[0][c], table)}</dd>
                    </div>
                  ))}
              </dl>
              {actions(table, admin, rows[0]).map((a) => (
                <Button key={a.title} type="primary" onClick={() => edit(a)}>
                  {a.title}
                </Button>
              ))}
            </>
          ) : (
            <div className="tableWrap">
              <table
                className={
                  customerKeys || customerRequests ? "customerTable" : undefined
                }
              >
                <thead>
                  <tr>
                    {cols.map((c) => (
                      <th key={c}>{labels[c] || c}</th>
                    ))}
                    {hasActions && <th className="sticky">操作</th>}
                  </tr>
                </thead>
                <tbody>
                  {rows.map((r, i) => (
                    <tr key={i}>
                      {cols.map((c) => (
                        <td key={c} data-label={labels[c] || c}>
                          {customerKeys ? (
                            keyCell(c, r)
                          ) : c === "status" &&
                            (table === "requests" || table === "review") ? (
                            responseStatus(r)
                          ) : customerRequests &&
                            c === "provider" &&
                            r.price_id != null ? (
                            <div className="quoteLink">
                              <span>{r.provider || "平台标准价"}</span>
                              {r.route_strategy && (
                                <small>{strategyText(r.route_strategy)}</small>
                              )}
                              <Button
                                size="small"
                                type="link"
                                onClick={() => showPricing(r)}
                              >
                                报价 #{r.price_id}
                              </Button>
                            </div>
                          ) : (
                            cell(c, r[c], table)
                          )}
                        </td>
                      ))}
                      {hasActions && (
                        <td className="sticky">
                          {actions(table, admin, r).map((a) => (
                            <Button
                              key={a.title}
                              type="link"
                              size="small"
                              danger={a.danger}
                              onClick={() => edit(a)}
                            >
                              {a.title}
                            </Button>
                          ))}
                        </td>
                      )}
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
        </div>
      </Spin>
      {!single && (
        <div className="pager">
          <Button
            aria-label="上一页"
            disabled={busy || page <= 1}
            onClick={() => changePage(page - 1)}
            icon={<ChevronLeft size={15} />}
          />
          第 {page} 页
          <Button
            aria-label="下一页"
            disabled={busy || !paging.canAdvance}
            onClick={() => changePage(page + 1)}
            icon={<ChevronRight size={15} />}
          />
        </div>
      )}
      {!single && paging.notice && (
        <p className="note" role="status">
          {paging.notice}
        </p>
      )}
    </section>
  );
}
