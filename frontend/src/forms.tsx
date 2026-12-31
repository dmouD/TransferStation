/** 轻量的操作定义供工作区、列表和商家市场共享。用户打开表单时再加载控件和路由编辑器。 */
import { useLayoutEffect, useRef } from "react";
import type { Row } from "./api";
import type { Routing } from "./routing";
import { deferredView } from "./deferred";

/** 低速网络下由原生弹窗临时管理焦点，避免用户重复打开其他操作。
 * 下载完成或主动取消时先恢复触发按钮的焦点，迟到的模块不会再弹出表单。
 */
function EditorLoading({ close }: { close: () => void }) {
  const dialog = useRef<HTMLDialogElement>(null);
  useLayoutEffect(() => {
    const element = dialog.current!;
    element.showModal();
    return () => element.close();
  }, []);
  return (
    <dialog
      ref={dialog}
      className="editorLoading"
      aria-label="加载表单"
      onCancel={close}
    >
      <span role="status">正在载入表单…</span>
      <button type="button" onClick={close}>
        取消
      </button>
    </dialog>
  );
}

/** 仅在用户选择操作后挂载编辑器。模块下载不提交表单，也不保存用户输入。 */
export const Editor = deferredView(
  async () => (await import("./editor")).Editor,
  EditorLoading,
);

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
  managed = false,
  applicationId?: number | null,
): Action {
  const base = modelEditor(row);
  // 已绑定的商家自行提报零售价，运营只调整采购条件、Compact 和紧急下架。
  // 当前版本与三项原价送回服务端复核，过期的运营表单不能覆盖商家刚发布的新版本。
  if (managed && row)
    return {
      ...base,
      title: "采购与销售",
      path: "admin/offer",
      description:
        provider +
        " · " +
        row.model +
        "。运营维护采购与能力，可紧急下架。零售价与重新上架由商家申请。本次保存将使该型号待审或已排期的报价失效。",
      extra: {
        provider,
        model: row.model,
        application_id: applicationId ?? null,
        id: row.id,
        input: row.input,
        cached: row.cached,
        output: row.output,
      },
      fields: priceFields.filter(
        ([name]) =>
          [
            "currency",
            "fx",
            "buyinput",
            "buycached",
            "buyoutput",
            "compact",
          ].includes(name) ||
          (name === "active" && !!row.offered),
      ),
      initial: { ...base.initial, active: row.offered },
    };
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
