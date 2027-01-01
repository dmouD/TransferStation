/** 商家入驻与运营审核使用独立接口。只从服务端受控字段显示本次申请或授权池，
 * 不收集任何客户或上游密钥。申请说明与审核草稿仅存于当前组件，不写入地址和浏览器存储。
 */
import { useEffect, useRef, useState, type FormEvent } from "react";
import { App, Button, Modal } from "antd";
import {
  BadgeCheck,
  ChevronLeft,
  ChevronRight,
  ClipboardCheck,
  RefreshCw,
  Store,
  Tags,
} from "lucide-react";
import { recordPagination, timedApi } from "./api";
import "./merchantAccess.css";

/** 当前授权以申请编号区分代次。active 只表示商家启用且授权池已登记，不能据此推断推理可用性。 */
export interface MerchantAccessInfo {
  id: number;
  provider: string;
  name: string;
  active: boolean;
}

const states = {
  pending: "待审核",
  approved: "已入驻",
  rejected: "已拒绝",
  withdrawn: "已撤回",
  revoked: "资格已撤销",
};
type Status = keyof typeof states;
interface Application {
  id: number;
  name: string;
  description: string;
  reason: string;
  status: Status;
  provider: string | null;
  created: string;
  reviewed?: string | null;
  withdrawn?: string | null;
  revoked?: string | null;
  // 以下字段仅运营审核使用。由后端会话校验后决定可操作性。
  uid?: number;
  email?: string;
  self?: boolean;
  ineligible?: boolean;
}
interface Pool {
  provider: string;
  name: string | null;
  active: boolean;
  bound: boolean;
}
interface AccessResult {
  applications: Application[];
  access?: MerchantAccessInfo | null;
  can_apply?: boolean;
  more?: boolean;
  pools?: Pool[];
}
interface AccessProps {
  admin: boolean;
  onAccess: (access: MerchantAccessInfo | null) => void;
}
const actions = {
  apply: "提交入驻申请",
  withdraw: "撤回申请",
  approve: "通过申请",
  reject: "拒绝申请",
  revoke: "撤销资格",
};
type Decision =
  | { action: "apply"; name: string; description: string }
  | { action: "withdraw" | "approve" | "reject" | "revoke"; app: Application };
type OpenDecision = (next: Decision) => void;
const time = new Intl.DateTimeFormat("zh-CN", {
  year: "numeric",
  month: "2-digit",
  day: "2-digit",
  hour: "2-digit",
  minute: "2-digit",
  hour12: false,
  timeZone: "Asia/Shanghai",
});

/** 列表日期使用北京时间。展示终态实际发生时间，拒绝和撤销不会混用审核时间。 */
function recordDate(item: Application) {
  const date = new Date(
    item.revoked || item.withdrawn || item.reviewed || item.created,
  );
  return Number.isNaN(date.getTime()) ? "时间未提供" : time.format(date);
}

/** 用文字区分状态。没有递交或审核成功的服务端记录时，不显示「已入驻」。 */
function AccessBadge({ status }: { status: Status }) {
  return (
    <span className="maBadge" data-state={status}>
      {states[status]}
    </span>
  );
}

/** 申请前显示授权边界。由后台选择授权池，申请人无法指定商家编号或继承同名商家的资料。 */
function ApplicationForm({
  open,
  reapply,
}: {
  open: OpenDecision;
  reapply: boolean;
}) {
  const [name, setName] = useState("");
  const [description, setDescription] = useState("");
  const [confirmed, confirm] = useState(false);
  const [problem, setProblem] = useState("");
  function submit(e: FormEvent) {
    e.preventDefault();
    if (!name.trim() || !description.trim()) {
      setProblem("请填写商家名称和业务说明，不能只输入空格。");
      return;
    }
    if (!confirmed) {
      setProblem("提交前请确认商业授权。");
      return;
    }
    setProblem("");
    open({
      action: "apply",
      name: name.trim(),
      description: description.trim(),
    });
  }
  return (
    <div className="maFormGrid">
      <form
        className="maStack"
        onSubmit={submit}
        onChange={() => setProblem("")}
      >
        <label className="maField">
          商家名称
          <input
            autoComplete="off"
            placeholder="填写对外使用的商家名称"
            value={name}
            onChange={(e) => setName(e.target.value)}
            maxLength={48}
            required
          />
        </label>
        <label className="maField">
          业务说明
          <textarea
            placeholder="简述提供的模型、服务范围和商业授权来源"
            aria-describedby="ma-privacy"
            value={description}
            onChange={(e) => setDescription(e.target.value)}
            rows={4}
            maxLength={300}
            required
          />
        </label>
        <div className="maHint" id="ma-privacy">
          <span>仅供审核。请勿填写密钥、密码或其他凭据。</span>
          <span>{description.length} / 300</span>
        </div>
        <label className="maCheck">
          <input
            type="checkbox"
            checked={confirmed}
            onChange={(e) => confirm(e.target.checked)}
            required
          />
          我确认有权为该商家申请入驻，所提供的上游服务已获商业使用授权。
        </label>
        {problem && (
          <div role="alert" className="maWarning">
            {problem}
          </div>
        )}
        <div>
          <Button htmlType="submit" type="primary">
            {reapply ? "重新申请" : "提交申请"}
          </Button>
        </div>
      </form>
      <div role="group" className="maSteps" aria-label="入驻流程">
        <h4>入驻流程</h4>
        <div>
          <Store size={17} />
          <div>
            <b>提交资料</b>
            <p>填写商家信息并确认商业授权。</p>
          </div>
        </div>
        <div>
          <ClipboardCheck size={17} />
          <div>
            <b>运营审核</b>
            <p>运营核验资料，关联已登记的商家授权池。</p>
          </div>
        </div>
        <div>
          <Tags size={17} />
          <div>
            <b>提交报价</b>
            <p>通过后可在这里提交模型报价。入驻本身不会产生费用。</p>
          </div>
        </div>
      </div>
    </div>
  );
}

/** 获批后仅展示当前主体；报价管理由外层按本次申请代次加载。历史记录不能恢复旧权限。 */
function CustomerApplications({
  data,
  open,
  refresh,
}: {
  data: AccessResult;
  open: OpenDecision;
  refresh: () => void;
}) {
  const { access, applications } = data;
  const [latest, ...history] = applications;
  const reload = (
    <Button
      type="text"
      title="刷新入驻状态"
      aria-label="刷新入驻状态"
      icon={<RefreshCw size={15} />}
      onClick={refresh}
    />
  );
  if (access)
    return (
      <div className="maRow">
        <div className="maIdentity">
          <BadgeCheck size={20} />
          <h3>{access.name}</h3>
          <code>{access.provider}</code>
          <AccessBadge status="approved" />
          {!access.active && (
            <span className="maWarning">商家已暂停或授权池不可用</span>
          )}
        </div>
        {reload}
      </div>
    );
  if (!data.can_apply && !latest)
    return (
      <p>
        请使用普通客户账号申请入驻。管理员可前往{" "}
        <a href="#admin/merchants">商家审核</a> 处理申请。
      </p>
    );
  return (
    <>
      <div className="maRow">
        <h3>{latest?.status === "pending" ? "入驻申请" : "申请商家入驻"}</h3>
        {reload}
      </div>
      {latest && (
        <div className="maLatest">
          <div className="maRow">
            <div className="maIdentity">
              <b>{latest.name}</b>
              <AccessBadge status={latest.status} />
              <small>{recordDate(latest)}</small>
            </div>
            {latest.status === "pending" && (
              <Button onClick={() => open({ action: "withdraw", app: latest })}>
                撤回申请
              </Button>
            )}
          </div>
          {latest.status === "pending" && (
            <>
              <p className="maText">{latest.description}</p>
              <p>运营核实资料后会更新状态。若需修改，请先撤回申请。</p>
            </>
          )}
          {latest.reason && <p className="maText">运营意见　{latest.reason}</p>}
        </div>
      )}
      {data.can_apply && <ApplicationForm open={open} reapply={!!latest} />}
      {history.length > 0 && (
        <details className="maHistory">
          <summary>过往申请（{history.length}）</summary>
          {history.map((item) => (
            <div key={item.id} className="maHistoryItem">
              <div className="maIdentity">
                <AccessBadge status={item.status} />
                <b>{item.name}</b>
                <small>{recordDate(item)}</small>
              </div>
              {item.reason && <p className="maText">{item.reason}</p>}
            </div>
          ))}
        </details>
      )}
    </>
  );
}

/** 审核列表只加载选中状态的一页。已绑定的池在候选中禁用，实际归属以提交时的数据库锁为准。 */
function ReviewQueue({
  data,
  status,
  page,
  change,
  refresh,
  open,
}: {
  data: AccessResult;
  status: Status;
  page: number;
  change: (s: Status, page: number) => void;
  refresh: () => void;
  open: OpenDecision;
}) {
  const pools = data.pools ?? [];
  const available = pools.some((pool) => !pool.bound);
  const paging = recordPagination(page, data.more);
  return (
    <>
      <div className="maRow">
        <h3>入驻申请</h3>
        <div className="maButtons">
          <select
            aria-label="申请状态"
            value={status}
            onChange={(e) => change(e.target.value as Status, 1)}
          >
            {Object.entries(states).map(([value, title]) => (
              <option key={value} value={value}>
                {title}
              </option>
            ))}
          </select>
          <Button
            title="刷新申请"
            aria-label="刷新申请"
            icon={<RefreshCw size={15} />}
            onClick={refresh}
          />
        </div>
      </div>
      {status === "pending" && data.applications.length > 0 && !available && (
        <p className="maWarning">
          尚无可绑定的授权池。请先到 <a href="#admin/routes">上游调度</a>{" "}
          登记商家线路。
        </p>
      )}
      {data.applications.map((item) => {
        const pool = pools.find((p) => p.provider === item.provider);
        return (
          <article className="maApplication" key={item.id}>
            <div className="maRow">
              <div className="maIdentity">
                <b>{item.name}</b>
                <AccessBadge status={item.status} />
                <small>申请 #{item.id}</small>
              </div>
              <small>{recordDate(item)}</small>
            </div>
            <p>
              {item.email} · 账号 #{item.uid} · 已确认商业授权
            </p>
            <p className="maText">{item.description}</p>
            {item.provider && (
              <p>
                关联商家　{item.status === "approved" && pool?.name}{" "}
                <code>{item.provider}</code>
              </p>
            )}
            {item.reason && <p className="maText">运营意见　{item.reason}</p>}
            {(item.status === "pending" || item.status === "approved") &&
              (item.self ? (
                <p className="maWarning">
                  无法审核本人的申请，请由其他管理员处理。
                </p>
              ) : (
                <div className="maDecision">
                  {item.status === "pending" ? (
                    <>
                      {item.ineligible && (
                        <span className="maWarning">
                          账号已停用或不再是普通客户
                        </span>
                      )}
                      <Button
                        onClick={() => open({ action: "reject", app: item })}
                      >
                        拒绝申请
                      </Button>
                      <Button
                        type="primary"
                        disabled={item.ineligible || !available}
                        onClick={() => open({ action: "approve", app: item })}
                      >
                        通过申请
                      </Button>
                    </>
                  ) : (
                    <Button
                      danger
                      onClick={() => open({ action: "revoke", app: item })}
                    >
                      撤销资格
                    </Button>
                  )}
                </div>
              ))}
          </article>
        );
      })}
      {!data.applications.length && (
        <div className="maEmpty" role="status">
          {page === 1 ? "暂无此状态的申请" : "本页已无申请，请返回上一页。"}
        </div>
      )}
      {(page > 1 || data.more) && (
        <div className="maPager">
          <Button
            disabled={page < 2}
            onClick={() => change(status, page - 1)}
            aria-label="上一页申请"
            icon={<ChevronLeft size={16} />}
          />
          第 {page} 页
          <Button
            disabled={!paging.canAdvance}
            onClick={() => change(status, page + 1)}
            aria-label="下一页申请"
            icon={<ChevronRight size={16} />}
          />
        </div>
      )}
      {paging.notice && (
        <p role="status" className="maWarning">
          {paging.notice}
        </p>
      )}
    </>
  );
}
/** 提交时只传递操作所需字段，确认既有主体时同时回传管理员看到的名称。
 * 网络中断后不能推断是否已写入。等待重新读取服务器状态，不自动重试或放宽绑定要求。
 */
function AccessDialog({
  decision,
  pools,
  close,
  refresh,
}: {
  decision: Decision;
  pools: Pool[];
  close: () => void;
  refresh: () => void;
}) {
  const { action } = decision;
  const { message } = App.useApp();
  const [provider, choose] = useState("");
  const [reason, setReason] = useState("");
  const [confirmed, setConfirmed] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [limited, setLimited] = useState(false);
  // 每次确认只能有一个写请求在途。离页取消浏览器等待，迟到的 401 不应影响新会话。
  // 取消等待不能证明服务端未提交。超时、冲突或回执异常时只提供重新读取入口。
  const submitted = useRef<AbortController | null>(null);
  useEffect(() => () => submitted.current?.abort(), []);
  const selected = pools.find(
    (pool) => pool.provider === provider && !pool.bound,
  );
  const existing = !!selected?.name;
  const needsReason = action === "reject" || action === "revoke";
  const disabled =
    action === "approve"
      ? !selected || (existing && !confirmed)
      : needsReason && !reason.trim();
  async function submit(e: FormEvent) {
    e.preventDefault();
    if (submitted.current || disabled || error) return;
    const controller = new AbortController();
    submitted.current = controller;
    setLimited(false);
    setBusy(true);
    let body: object;
    if (action === "apply") {
      body = {
        name: decision.name,
        description: decision.description,
        authorized: true,
      };
    } else {
      const id = decision.app.id;
      body =
        action === "approve"
          ? {
              id,
              provider,
              ...(existing
                ? { confirm_existing: true, expected_name: selected?.name }
                : {}),
            }
          : needsReason
            ? { id, reason: reason.trim() }
            : { id };
    }
    try {
      const result = await timedApi<{ ok?: boolean }>(
        (action === "apply" || action === "withdraw" ? "" : "admin/") +
          "merchant/" +
          action,
        body,
        controller.signal,
      );
      if (controller.signal.aborted) return;
      if (result.ok !== true) throw new Error("操作结果待确认");
      message.success(actions[action] + "成功");
      refresh();
    } catch (err) {
      if (controller.signal.aborted) return;
      setBusy(false);
      const status = (err as { status?: number }).status;
      // 仅明确限流时解除提交锁，保留本页确认信息，让用户稍后自行重试。
      if (status === 429) {
        submitted.current = null;
        setLimited(true);
        return;
      }
      setError(
        status && status >= 400 && status < 500 && err instanceof Error
          ? err.message
          : "操作结果待确认，请勿重复提交",
      );
    }
  }
  return (
    <Modal
      open
      className="editorDialog maDialog"
      transitionName=""
      width={490}
      title={actions[action]}
      onCancel={error ? refresh : close}
      mask={{ closable: false }}
      keyboard={!busy}
      closable={!busy}
      footer={null}
    >
      <form onSubmit={submit}>
        <fieldset className="maStack" disabled={busy || !!error}>
          {action === "apply" ? (
            <>
              <b>{decision.name}</b>
              <div className="maText">{decision.description}</div>
              <p>已确认商业授权。提交后由运营审核，可在审核前撤回。</p>
            </>
          ) : (
            <>
              <div className="maText">
                <b>{decision.app.name}</b>
                {decision.app.provider && (
                  <>
                    {" "}
                    · <code>{decision.app.provider}</code>
                  </>
                )}
                <p>
                  申请 #{decision.app.id} {decision.app.email}
                </p>
              </div>
              {action === "withdraw" && (
                <p>撤回后运营将无法通过本次申请。你可以修改资料后重新申请。</p>
              )}
              {action === "revoke" && (
                <p className="maWarning">
                  将同时取消这次入驻下待审核和待发布的报价。已生效的报价仍在售，历史账单不变。如需停止销售，请在商家管理中单独停用。
                </p>
              )}
              {action === "approve" && (
                <>
                  <label className="maField">
                    商家授权池
                    <select
                      value={provider}
                      required
                      onChange={(e) => {
                        choose(e.target.value);
                        setConfirmed(false);
                      }}
                    >
                      <option value="" disabled>
                        请选择已配置的商家授权池
                      </option>
                      {pools.map((pool) => (
                        <option
                          key={pool.provider}
                          value={pool.provider}
                          disabled={pool.bound}
                        >
                          {pool.provider} · {pool.name || "未登记主体"}
                          {pool.bound ? "（已绑定）" : ""}
                        </option>
                      ))}
                    </select>
                  </label>
                  {selected &&
                    (existing ? (
                      <label className="maCheck maExisting">
                        <input
                          type="checkbox"
                          checked={confirmed}
                          onChange={(e) => setConfirmed(e.target.checked)}
                          required
                        />
                        我已核对该账号的经营授权，确认绑定已有商家「
                        {selected.name}」（{selected.provider}
                        ）。将保留原资料、历史和
                        {selected.active ? "启用" : "暂停"}状态。
                      </label>
                    ) : (
                      <p>
                        将登记并启用商家「{decision.app.name}」（
                        {selected.provider}）。业务说明不会公开。
                      </p>
                    ))}
                  <p>
                    绑定后，零售价由商家提交。运营负责审核报价和管理上游授权。
                  </p>
                </>
              )}
              {needsReason && (
                <label className="maField">
                  {action === "reject" ? "拒绝原因" : "撤销原因"}
                  <textarea
                    rows={3}
                    value={reason}
                    onChange={(e) => setReason(e.target.value)}
                    required
                    maxLength={300}
                    placeholder="向申请人说明原因，请勿填写内部凭据"
                  />
                </label>
              )}
            </>
          )}
        </fieldset>
        {limited && (
          <p role="alert" className="maWarning">
            操作过于频繁，当前内容已保留，请稍后手动重试。
          </p>
        )}
        {error && (
          <p role="alert" className="maWarning">
            {error}。请重新读取入驻状态。
          </p>
        )}
        <div className="maDecision">
          {error ? (
            <Button type="primary" onClick={refresh}>
              重新读取
            </Button>
          ) : (
            <>
              <Button disabled={busy} onClick={close}>
                取消
              </Button>
              <Button
                htmlType="submit"
                type="primary"
                disabled={disabled}
                loading={busy}
                danger={needsReason || action === "withdraw"}
              >
                {action === "apply"
                  ? "确认提交"
                  : action === "approve"
                    ? "确认通过"
                    : action === "withdraw"
                      ? "确认撤回"
                      : action === "reject"
                        ? "确认拒绝"
                        : "确认撤销"}
              </Button>
            </>
          )}
        </div>
      </form>
    </Modal>
  );
}

/** 管理员列表与客户视图各自维护一次可取消的 GET。状态变更、翻页及重试一律放弃旧响应，
 * 未能确认资格时通知外层收起报价操作；提交后的权威结果必须重新从服务端读取。
 */
function AccessPanel({ admin, onAccess }: AccessProps) {
  const [status, setStatus] = useState<Status>("pending");
  const [page, setPage] = useState(1);
  const [attempt, retry] = useState(0);
  const [result, setResult] = useState<{ id: string; data?: AccessResult }>();
  const [decision, setDecision] = useState<Decision>();
  const path = admin
    ? "admin/merchant/access?status=" + status + "&page=" + page
    : "merchant/access";
  const id = path + "#" + attempt;
  const notify = useRef(onAccess);
  useEffect(() => {
    notify.current = onAccess;
  }, [onAccess]);
  useEffect(() => {
    const controller = new AbortController();
    if (!admin) notify.current(null);
    timedApi<AccessResult>(path, undefined, controller.signal)
      .then((data) => {
        if (controller.signal.aborted) return;
        if (!Array.isArray(data.applications)) {
          setResult({ id });
          return;
        }
        setResult({ id, data });
        if (!admin) notify.current(data.access ?? null);
      })
      .catch(() => {
        if (!controller.signal.aborted) setResult({ id });
      });
    return () => controller.abort();
  }, [path, id, admin]);
  function refresh() {
    setDecision(undefined);
    retry((n) => n + 1);
  }
  if (result?.id !== id)
    return (
      <div className="panel maEmpty" role="status">
        正在读取入驻状态…
      </div>
    );
  if (!result.data)
    return (
      <div className="panel maEmpty" role="alert">
        无法读取入驻状态。<Button onClick={refresh}>重新加载</Button>
      </div>
    );
  const data = result.data;
  return (
    <section className="panel maPanel" aria-label="入驻管理">
      {admin ? (
        <ReviewQueue
          data={data}
          status={status}
          page={page}
          change={(s, p) => {
            setStatus(s);
            setPage(p);
          }}
          refresh={refresh}
          open={setDecision}
        />
      ) : (
        <CustomerApplications
          data={data}
          open={setDecision}
          refresh={refresh}
        />
      )}
      {decision && (
        <AccessDialog
          decision={decision}
          pools={data.pools || []}
          close={() => setDecision(undefined)}
          refresh={refresh}
        />
      )}
    </section>
  );
}

/** 账户工作区的商家入驻入口。切换角色必须销毁原来的草稿、审批对话框和列表。 */
export function MerchantAccess(props: AccessProps) {
  return <AccessPanel key={props.admin ? "admin" : "customer"} {...props} />;
}
