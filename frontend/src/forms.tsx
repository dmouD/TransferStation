/** 业务表单使用字段清单，避免把管理视图里只读的成本、用户身份或历史状态原样提交给后端。 */
import { useState } from "react";
import {
  App,
  Button,
  Form,
  Input,
  InputNumber,
  Modal,
  Select,
  Switch,
} from "antd";
import { api, decimal, micros, type Row } from "./api";
import { Secret } from "./common";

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
}

/** 资金和发码操作禁用重复提交。接口不可用时保留输入，只有确认成功才丢弃敏感数据。 */
export function Editor({
  action,
  close,
  refresh,
}: {
  action: Action;
  close: () => void;
  refresh: () => void;
}) {
  const [busy, setBusy] = useState(false),
    [secret, setSecret] = useState("");
  const { message } = App.useApp();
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
      const body: Row = { ...action.extra };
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
