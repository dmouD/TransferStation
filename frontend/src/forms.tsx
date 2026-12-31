/** 业务表单使用字段清单，避免把管理视图里只读的成本、用户身份或历史状态原样提交给后端。 */
import { useState } from "react";
import {
  App,
  Button,
  Form,
  Input,
  InputNumber,
  Modal,
  Radio,
  Select,
  Switch,
} from "antd";
import { api, decimal, micros, type Row } from "./api";
import { Secret } from "./common";
import {
  defaultRouting,
  draftRouting,
  validateRouting,
  type Routing,
} from "./routing";
import { RoutingEditor } from "./routingEditor";

/** 字段顺序也是键盘遍历顺序。金额编辑为十进制字符串，提交时才转换成整数。 */
export type Field = [
  name: string,
  label: string,
  type?: "money" | "int" | "bool" | "text" | "password" | "long" | string[],
  optional?: boolean,
];
/** 表单只能触发固定路由；extra 中的不可编辑项同样会在服务端进行权限和存在性校验。 */
export interface Action {
  title: string;
  path: string;
  fields: Field[];
  initial?: Row;
  extra?: Row;
  description?: string;
  danger?: boolean;
  /** 仅密钥创建和授权编辑使用。空数组允许全部，未设置时不提交授权字段。 */
  modelScope?: string[];
  /** 市场传入正在预览的规则，已有密钥传入服务端快照。切回标准价只暂停这些设置。 */
  routing?: Routing;
}

/** 资金和发码操作禁用重复提交。接口不可用时保留输入，只有确认成功才丢弃敏感数据。 */
export function Editor({
  action,
  close,
  refresh,
  prices,
}: {
  action: Action;
  close: () => void;
  refresh: () => void;
  prices: Row[];
}) {
  const [busy, setBusy] = useState(false),
    [secret, setSecret] = useState("");
  const { message } = App.useApp();
  // “全部”必须显式选择。清空多选框不能把受限密钥意外升级为可调用全部模型。
  const [models, setModels] = useState(action.modelScope ?? []);
  const [limited, setLimited] = useState(models.length > 0);
  const [market, setMarket] = useState(action.initial?.market === true);
  const [draft, setDraft] = useState(() => draftRouting(action.routing));
  const policy =
    market && action.modelScope ? validateRouting(draft) : undefined;
  const live = new Set(prices.map((row) => String(row.model)));
  const available = Array.from(
    new Set([...live, ...(action.modelScope ?? [])]),
  );
  const values: Row = {};
  for (const [name, , kind] of action.fields) {
    const val = action.initial?.[name];
    if (val != null) values[name] = kind === "money" ? decimal(val) : val;
    else if (kind === "bool") values[name] = false;
  }
  const submit = async (form: Row) => {
    if (busy) return;
    setBusy(true);
    try {
      const body: Record<string, unknown> = { ...action.extra };
      if (action.modelScope) {
        if (limited && !models.length) throw new Error("请至少选择一个模型");
        body.models = limited ? models : [];
        // 仅在主动切换计费模式时提交，旧表单或另一窗口调整权限不会重置已选模式。
        if (
          market !== (action.initial?.market === true) ||
          (action.path === "account/create" && market)
        )
          body.market = market;
        // 只改模型或暂时切回标准价都不重写原规则。所有权限编辑均携带当时看到的版本，
        // 由服务端拒绝另一窗口已提交的旧快照。冲突后保留表单，用户可关闭并刷新后重试。
        const revision = action.initial?.routing_revision;
        if (
          action.path === "account/key-models" &&
          typeof revision === "number" &&
          Number.isSafeInteger(revision)
        )
          body.routing_revision = revision;
        if (policy) {
          if (!policy.routing) throw new Error(policy.error);
          const creating = action.path === "account/create";
          const changed = creating
            ? !defaultRouting(policy.routing)
            : JSON.stringify(policy.routing) !== JSON.stringify(action.routing);
          if (changed) {
            body.routing = policy.routing;
            if (!creating && body.routing_revision == null)
              throw new Error("未取得路由版本，请关闭并刷新密钥列表");
          }
        }
      }
      for (const [name, , type] of action.fields) {
        const v = form[name];
        if (v == null || v === "") continue;
        body[name] = type === "money" ? micros(v) : v;
      }
      const res = await api<{ secret?: string; codes?: string[] }>(
        action.path,
        body,
      );
      const text = res.secret || res.codes?.join("\n");
      if (text) setSecret(text);
      else {
        message.success("操作成功");
        close();
      }
      refresh();
    } catch (e) {
      message.error((e as Error).message);
    } finally {
      setBusy(false);
    }
  };
  if (secret)
    return (
      <Secret
        value={secret}
        clear={() => {
          setSecret("");
          close();
        }}
      />
    );
  return (
    <Modal
      open
      className="editorDialog"
      transitionName=""
      title={action.title}
      footer={null}
      onCancel={close}
      mask={{ closable: false }}
      closable={!busy}
      keyboard={!busy}
    >
      {action.description && <p>{action.description}</p>}
      <Form layout="vertical" initialValues={values} onFinish={submit}>
        {action.fields.map(([name, label, kind, optional]) => (
          <Form.Item
            key={name}
            name={name}
            label={label}
            valuePropName={kind === "bool" ? "checked" : "value"}
            rules={[
              {
                required: kind !== "bool" && !optional,
                message: "请填写" + label,
              },
            ]}
          >
            {kind === "int" ? (
              <InputNumber min={0} precision={0} style={{ width: "100%" }} />
            ) : kind === "bool" ? (
              <Switch />
            ) : kind === "password" ? (
              <Input.Password />
            ) : kind === "long" ? (
              <Input.TextArea rows={3} />
            ) : Array.isArray(kind) ? (
              <Select
                options={kind.map((value) => ({
                  value,
                  label:
                    (
                      {
                        invite: "仅限邀请",
                        open: "开放注册",
                        closed: "关闭注册",
                      } as Record<string, string>
                    )[value] || value,
                }))}
              />
            ) : (
              <Input inputMode={kind === "money" ? "decimal" : "text"} />
            )}
          </Form.Item>
        ))}
        {action.modelScope && (
          <>
            <Form.Item
              label="计费方式"
              extra={
                market
                  ? "只使用已订阅商家。没有合格报价时停止调用，续聊沿用原商家和原线路。"
                  : "按模型价格页的标准价结算，商家订阅不会影响此密钥。"
              }
            >
              <Radio.Group
                value={market}
                onChange={(e) => setMarket(e.target.value)}
              >
                <Radio value={false}>平台标准价</Radio>
                <Radio value={true}>跨商家自动比价</Radio>
              </Radio.Group>
            </Form.Item>
            <Form.Item
              label="模型权限"
              extra={
                limited
                  ? "按完整模型 ID 授权，最多 100 个。下架期间无法调用。"
                  : "包含以后新上架的模型。"
              }
            >
              <Radio.Group
                value={limited}
                onChange={(e) => setLimited(e.target.value)}
              >
                <Radio value={false}>全部开放模型</Radio>
                <Radio value={true}>指定模型</Radio>
              </Radio.Group>
            </Form.Item>
            {limited && (
              <Form.Item label="允许调用的模型" required>
                <Select
                  mode="multiple"
                  aria-label="允许调用的模型"
                  value={models}
                  onChange={setModels}
                  maxCount={100}
                  placeholder="搜索并选择模型"
                  notFoundContent="没有可选模型"
                  options={available.map((value) => ({
                    value,
                    label: live.has(value) ? value : value + "（已下架）",
                  }))}
                />
              </Form.Item>
            )}
            {policy && (
              <RoutingEditor
                value={draft}
                onChange={setDraft}
                models={limited ? models : available}
                error={policy.error}
              />
            )}
          </>
        )}
        <div className="end">
          <Button disabled={busy} onClick={close}>
            取消
          </Button>
          <Button
            htmlType="submit"
            loading={busy}
            type="primary"
            danger={action.danger}
          >
            确认{action.title}
          </Button>
        </div>
      </Form>
    </Modal>
  );
}

/** 用户可调密钥配额，零代表只受钱包约束，不改变账户级限流。 */
export const createKey: Action = {
  title: "创建密钥",
  path: "account/create",
  initial: { quota: 0 },
  modelScope: [],
  fields: [
    ["name", "名称"],
    ["quota", "累计消费上限（元，0 为不限）", "money"],
  ],
};
const priceFields: Field[] = [
  ["model", "上游模型 ID"],
  ["active", "公开销售", "bool"],
  ["compact", "开放 Compact", "bool"],
  ["contextlimit", "上下文上限（Token）", "int"],
  ["outputlimit", "最大输出（Token）", "int"],
  ["input", "未缓存输入售价（元）", "money"],
  ["cached", "缓存输入售价（元）", "money"],
  ["output", "输出售价（元）", "money"],
  ["currency", "采购币种", ["CNY", "USD"]],
  ["fx", "1 单位采购币种折合人民币（元）", "money"],
  ["buyinput", "采购输入价", "money"],
  ["buycached", "采购缓存价", "money"],
  ["buyoutput", "采购输出价", "money"],
];

/** modelEditor 总是新增价格版本。停用模型也通过创建新版本完成，已开始的请求保留原价。 */
export function modelEditor(row?: Row): Action {
  return {
    title: row ? "更新模型" : "新增模型",
    path: "admin/price",
    fields: priceFields,
    description:
      "单价均以百万 Token 为单位。确认上游支持对应能力后再开放销售。",
    initial: row
      ? {
          ...row,
          contextlimit: row.context_limit,
          outputlimit: row.output_limit,
          buyinput: row.buy_input,
          buycached: row.buy_cached,
          buyoutput: row.buy_output,
        }
      : { currency: "CNY", fx: 1000000, active: false },
  };
}

/** 商家报价复用标准单价和采购字段。型号上限由服务端从标准版本取得，更新时商家和型号锁定。 */
export function offerEditor(
  provider: string,
  models: string[],
  row?: Row,
): Action {
  const base = modelEditor(row);
  const model: Field[] = row ? [] : [["model", "已发布的模型", models]];
  return {
    ...base,
    title: row ? "更新报价" : "新增报价",
    path: "admin/offer",
    description:
      provider +
      (row ? " · " + row.model : "") +
      "。单价按百万 Token 填写，上限沿用标准型号。关闭销售并保存即可下架。",
    extra: row ? { provider, model: row.model } : { provider },
    fields: [
      ...model,
      ...priceFields.filter(
        ([name]) => !["model", "contextlimit", "outputlimit"].includes(name),
      ),
    ],
    initial: {
      ...base.initial,
      active: row?.offered ?? false,
      ...(!row && models.length === 1 ? { model: models[0] } : {}),
    },
  };
}

/** 管理员按凭证确认收款，一次生成同面额的一批兑换码。 */
export const issue: Action = {
  title: "确认收款并发码",
  path: "admin/issue",
  description:
    "请先核对实际到账金额与总面额。每个收款凭证只能确认一次，兑换码仅显示一次。",
  initial: { quantity: 1 },
  fields: [
    ["reference", "收款凭证号"],
    ["amount", "单张面额（元）", "money"],
    ["quantity", "数量（1–100）", "int"],
  ],
};

/** settingsEditor 只允许修改公开站点设置，SMTP 凭据和上游令牌由部署环境维护。 */
export function settingsEditor(row: Row): Action {
  return {
    title: "保存设置",
    path: "admin/settings",
    initial: {
      ...row,
      keylimit: row.key_limit,
      keyconcurrency: row.key_concurrency,
      alertcount: row.alert_count,
    },
    fields: [
      ["site", "站点名称"],
      ["registration", "注册方式", ["invite", "open", "closed"]],
      ["announcement", "网站公告", "long", true],
      ["purchase", "购买说明与联系方式", "long", true],
      ["capacity", "全站并发", "int"],
      ["keylimit", "每人密钥数", "int"],
      ["keyconcurrency", "单密钥并发", "int"],
      ["alertcount", "告警请求数阈值", "int"],
    ],
  };
}
