/** 业务表单使用字段清单，避免把管理视图里只读的成本、用户身份或历史状态原样提交给后端。 */
import { useRef, useState } from "react";
import {
  Alert,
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
import { CopyButton } from "./common";
import { newPasswordRules } from "./password";
import { defaultRouting, draftRouting, validateRouting } from "./routing";
import { RoutingEditor } from "./routingEditor";

import type { Action } from "./forms";

/** 一次性凭证只保存在当前工作区的内存中。复制可能失败，必须由用户主动确认后才清除。
 * 禁止遮罩、Esc 和右上角关闭，保留只读文本框、复制和键盘可操作的保存确认。
 */
function Secret({
  value,
  codes,
  clear,
}: {
  value: string;
  codes: boolean;
  clear: () => void;
}) {
  return (
    <Modal
      className="editorDialog"
      transitionName=""
      open={!!value}
      mask={{ closable: false }}
      keyboard={false}
      closable={false}
      title="请立即保存"
      destroyOnHidden
      footer={
        <Button type="primary" onClick={clear}>
          我已保存
        </Button>
      }
    >
      <p>以下内容仅展示一次。请在确认、刷新或离开页面前妥善保存。</p>
      <Input.TextArea
        readOnly
        aria-label={codes ? "本批兑换码" : "新建 API 密钥"}
        autoSize={{ minRows: 2, maxRows: 10 }}
        value={value}
      />
      <CopyButton text={value} />
      <p className="note">
        {codes
          ? "若有遗失，请按收款凭证核对兑换记录并作废遗失的未兑换码，不要重复确认收款。"
          : "若密钥遗失，请在 API 密钥页停用旧密钥，再创建新密钥。"}
      </p>
    </Modal>
  );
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
  const [stale, setStale] = useState(false);
  // 表单完成校验后可能在同一次渲染前再次提交。成功后保持锁定直到关闭，避免重复发码或建钥。
  const submitting = useRef(false);
  const { message } = App.useApp();
  const [editor] = Form.useForm<Row>();
  const pricing =
    action.path === "admin/offer" || action.path === "admin/price";
  const currency =
    Form.useWatch("currency", editor) ?? action.initial?.currency;
  // 只响应运营主动切换币种。打开已有报价时保留原汇率和三项采购价，
  // 切回原币种也必须重新填写，不能用 resetFields 恢复旧金额或误填零成本。
  const changeCurrency = (changed: Partial<Row>) => {
    if (!pricing || !changed.currency || changed.currency === currency) return;
    editor.setFieldsValue({
      fx: changed.currency === "CNY" ? "1.00" : "",
      buyinput: "",
      buycached: "",
      buyoutput: "",
    });
  };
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
    if (submitting.current) return;
    submitting.current = true;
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
      if (pricing) {
        // 采购金额以所选币种的百万分之一提交。区分漏填和明确的零成本，
        // 避免缺失字段在服务端被整数默认值替代。
        for (const key of ["buyinput", "buycached", "buyoutput"]) {
          const value = body[key];
          if (typeof value !== "number" || value < 0)
            throw new Error("请完整填写三项非负采购价");
        }
        if (
          (body.currency !== "CNY" && body.currency !== "USD") ||
          typeof body.fx !== "number" ||
          body.fx <= 0 ||
          (body.currency === "CNY" && body.fx !== 1000000)
        )
          throw new Error("请核对采购币种和汇率");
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
      const conflict = (e as { status?: number }).status === 409;
      // 409 后只重读工作区，不替换草稿里的版本号。旧版权限、报价或仅靠确认的操作
      // 必须从最新列表重新打开，回车也不能重放。兑换码等可纠正的输入仍允许用户手动修改。
      const reopen =
        conflict &&
        (action.path === "account/key-models" ||
          action.path === "admin/offer" ||
          (!action.fields.length && !action.modelScope));
      submitting.current = reopen;
      setStale(reopen);
      if (conflict) refresh();
      message.error((e as Error).message);
    } finally {
      setBusy(false);
    }
  };
  if (secret)
    return (
      <Secret
        value={secret}
        codes={action.path === "admin/issue"}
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
      {stale && (
        <Alert
          type="warning"
          title="已请求刷新列表，当前草稿仅供核对。请关闭后从最新记录重新打开。"
        />
      )}
      <Form
        form={editor}
        layout="vertical"
        initialValues={values}
        onValuesChange={changeCurrency}
        onFinish={submit}
      >
        {action.fields.map(([name, label, kind, optional]) => (
          <Form.Item
            key={name}
            name={name}
            label={label}
            extra={
              pricing && name === "currency"
                ? "切换币种会清空三项采购价。人民币汇率固定为 1，美元汇率需重新填写。"
                : undefined
            }
            valuePropName={kind === "bool" ? "checked" : "value"}
            rules={
              action.path === "account/password" && name === "password"
                ? newPasswordRules
                : [
                    {
                      required: kind !== "bool" && !optional,
                      ...(pricing && kind === "money" && { whitespace: true }),
                      message: "请填写" + label,
                    },
                  ]
            }
          >
            {kind === "int" ? (
              <InputNumber min={0} precision={0} style={{ width: "100%" }} />
            ) : kind === "bool" ? (
              <Switch />
            ) : kind === "password" ? (
              <Input.Password
                autoComplete={
                  name === "old" ? "current-password" : "new-password"
                }
              />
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
              <Input
                inputMode={kind === "money" ? "decimal" : "text"}
                readOnly={pricing && name === "fx" && currency === "CNY"}
              />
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
            disabled={stale}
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
