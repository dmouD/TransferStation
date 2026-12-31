/** 运营端管理平台和商家的独立上游。只展示服务端返回的线路元数据，
 * 密钥从无名称的密码框直接交给同源接口，不加入 React 状态或浏览器存储。 */
import { useEffect, useRef, useState, type FormEvent } from "react";
import { App, Button, Modal } from "antd";
import { Layers, Plus, RadioTower, ShieldCheck } from "lucide-react";
import { api } from "./api";
import { protocolFor, protocols, type Protocol } from "./protocols";
import "./adminRoutes.css";

/** 单条线路的健康统计来自近一小时。成功率单位为万分比，整次成功请求的中位耗时单位为毫秒。
 * null 代表没有可统计的样本，不能展示成 0% 成功或 0 毫秒。 */
interface Upstream {
  id: string;
  provider: string;
  origin: string;
  /** 旧版数据未声明协议时沿用 Responses。显式的未知协议不可当作默认协议覆盖。 */
  protocol?: Protocol;
  /** 停用后已撤出部署清单的源仅供查阅，后台恢复授权后才能重新核对或启用。 */
  allowed: boolean;
  priority: number;
  weight: number;
  active: boolean;
  compact: boolean;
  models: string[];
  model_map: Record<string, string>;
  revision: number;
  generation: number;
  health: {
    failures: number;
    cooldown_until: string | null;
    samples: number;
    success_bps: number | null;
    latency_ms: number | null;
  };
}

/** legacy 只列出环境授权的池编号。存在同池数据库记录时，旧授权不会再参与调度。 */
interface RouteData {
  configured: boolean;
  origins: string[];
  legacy: string[];
  routes: Upstream[];
}

const identifier = "[a-z][a-z0-9_\\-]{0,31}";
const modelID = /^[a-zA-Z0-9][a-zA-Z0-9._:/-]{0,127}$/;
const maxActive = 8,
  maxRegistered = 32;
const poolLabel = (id: string) =>
  id === "station" ? "平台标准池" : "商家 " + id;
const percent = new Intl.NumberFormat("zh-CN", {
  style: "percent",
  maximumFractionDigits: 2,
});

/** 仅兼容旧清单缺少协议字段的情形。未知协议的线路只展示元数据，待管理端升级后再编辑。 */
function routeProtocol(route: Upstream) {
  return route.protocol === undefined ? "responses" : route.protocol;
}

/** 模型限制和映射分开提交。空范围允许全部公开型号，非空时禁止给范围外的型号设置别名。
 * 用完整 ID 做精确匹配，保留上游前缀；重复的映射源不能被后一行静默覆盖。 */
function modelRules(fields: FormData) {
  const models = String(fields.get("models"))
    .split(/[\s,，]+/)
    .filter(Boolean);
  if (
    models.length > 100 ||
    models.some((m) => !modelID.test(m)) ||
    new Set(models).size !== models.length
  )
    throw new Error("请填写最多 100 个有效且不重复的公开模型 ID。");
  const map = new Map<string, string>();
  for (const line of String(fields.get("aliases")).split("\n")) {
    if (!line.trim()) continue;
    const pair = line.split("=").map((x) => x.trim());
    if (pair.length !== 2 || !pair.every((x) => modelID.test(x)))
      throw new Error("每行映射请填写「公开模型 ID = 完整上游 ID」。");
    const [from, to] = pair;
    if (map.has(from)) throw new Error("同一公开模型只能设置一个映射。");
    if (map.size >= 100) throw new Error("每条线路最多设置 100 组模型映射。");
    if (models.length && !models.includes(from))
      throw new Error("映射左侧的型号必须在公开模型范围内。");
    map.set(from, to);
  }
  return { models, model_map: Object.fromEntries(map) };
}

/** 通过已保存的线路编号核对实际目录。停用线路也能在启用前检查授权，
 * 只读上游型号与销售用的公开型号分开显示，关窗后不再接收迟到的结果。 */
function Probe({ route, close }: { route: Upstream; close: () => void }) {
  const [models, setModels] = useState<string[] | null>();
  const [attempt, retry] = useState(0);
  useEffect(() => {
    const controller = new AbortController();
    api<{ models: string[] }>(
      "admin/routes/probe",
      { id: route.id },
      controller.signal,
    )
      .then((data) => {
        if (!controller.signal.aborted) setModels(data.models);
      })
      .catch(() => {
        if (!controller.signal.aborted) setModels(null);
      });
    return () => controller.abort();
  }, [route.id, attempt]);
  return (
    <Modal
      open
      title={route.id + " · 上游目录"}
      className="editorDialog routeDialog"
      transitionName=""
      footer={<Button onClick={close}>完成</Button>}
      onCancel={close}
    >
      <p>
        通过 <code>GET /v1/models</code> 查询{" "}
        {protocols[routeProtocol(route)].label} 线路的原始上游
        ID，不发起推理、不计费。
      </p>
      {models === undefined ? (
        <p role="status">正在核对目录…</p>
      ) : models === null ? (
        <div role="alert" className="routeProblem">
          未能读取目录，请检查来源和授权。
          <Button
            onClick={() => {
              setModels(undefined);
              retry(attempt + 1);
            }}
          >
            重新核对
          </Button>
        </div>
      ) : models.length ? (
        <ul className="routeCatalog">
          {models.map((m) => (
            <li key={m}>
              <code>{m}</code>
            </li>
          ))}
        </ul>
      ) : (
        <p>当前授权的上游目录为空。</p>
      )}
    </Modal>
  );
}

/** 版本号随表单打开时的快照一起提交。发生冲突不自动换用新版本，以免覆盖其他人的配置。
 * 换密钥需显式勾选，防止密码管理器自动填入登录密码，普通编辑永不提交旧凭据。 */
function RouteEditor({
  data,
  route,
  close,
  refresh,
}: {
  data: RouteData;
  route?: Upstream;
  close: () => void;
  refresh: () => void;
}) {
  const { message } = App.useApp();
  const [provider, setProvider] = useState(route?.provider ?? "");
  const [active, setActive] = useState(route?.active ?? false);
  const originalProtocol = route ? routeProtocol(route) : "responses";
  const [protocol, setProtocol] = useState<Protocol>(originalProtocol);
  const [compact, setCompact] = useState(
    originalProtocol === "responses" && !!route?.compact,
  );
  const protocolChanged = !!route && protocol !== originalProtocol;
  const [rotate, setRotate] = useState(false);
  const [problem, setProblem] = useState("");
  const [busy, setBusy] = useState(false);
  const keyInput = useRef<HTMLInputElement>(null);
  const pending = useRef<AbortController | null>(null);
  const poolIDs = new Set([
    "station",
    ...data.legacy,
    ...data.routes.map((r) => r.provider),
  ]);
  const pool = data.routes.filter((r) => r.provider === provider);
  const takeover = !pool.length && data.legacy.includes(provider);
  const stopping =
    !active &&
    route?.active &&
    !pool.some((r) => r.active && r.id !== route.id);
  const origins = route ? [route.origin] : data.origins;
  const oldAliases = Object.entries(route?.model_map ?? {})
    .map(([from, to]) => from + " = " + to)
    .join("\n");
  useEffect(() => () => pending.current?.abort(), []);

  function cancel() {
    if (pending.current) return;
    if (keyInput.current) keyInput.current.value = "";
    close();
  }

  // 浏览器只收集非敏感字段。提交时立即移除密码框内容；失败时重新输入，禁止重放写请求。
  async function save(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (pending.current) return;
    const fields = new FormData(event.currentTarget);
    const id = String(fields.get("id"));
    let rules;
    try {
      if (id === "station")
        throw new Error("station 是平台池编号，请用其他线路编号。");
      if (!route && data.routes.some((r) => r.id === id))
        throw new Error("线路编号已存在，请更换编号。");
      if (!poolIDs.has(provider) && poolIDs.size >= 17)
        throw new Error("已配置 16 家商家，请使用已有商家编号。");
      if (!route && pool.length >= maxRegistered)
        throw new Error("该池已登记 32 条线路，请编辑现有线路。");
      if (
        active &&
        pool.filter((r) => r.active && r.id !== id).length >= maxActive
      )
        throw new Error("该池已启用 8 条线路，请先停用其他线路。");
      rules = modelRules(fields);
      if (
        keyInput.current &&
        (keyInput.current.value.length > 2048 ||
          !/^[A-Za-z0-9._~+/-]+=*$/.test(keyInput.current.value) ||
          keyInput.current.value.startsWith("sk-ts-"))
      )
        throw new Error(
          "请填写不超过 2048 个字符的上游授权，不能使用本站客户密钥或含空格的值。",
        );
    } catch (e) {
      if (keyInput.current) keyInput.current.value = "";
      setProblem((e as Error).message);
      return;
    }
    const controller = new AbortController();
    pending.current = controller;
    setBusy(true);
    setProblem("");
    try {
      const request = api(
        "admin/routes",
        {
          id,
          provider,
          origin: route?.origin ?? fields.get("origin"),
          protocol,
          priority: Number(fields.get("priority")),
          weight: Number(fields.get("weight")),
          active,
          // 即使浏览器恢复了旧表单的勾选状态，也不能为其他协议提交压缩能力。
          compact: protocol === "responses" && compact,
          ...rules,
          revision: route?.revision ?? 0,
          ...(keyInput.current ? { key: keyInput.current.value } : {}),
        },
        controller.signal,
      );
      if (keyInput.current) keyInput.current.value = "";
      await request;
      if (!controller.signal.aborted) {
        message.success("线路已保存");
        refresh();
      }
    } catch (e) {
      // 服务端可能已写入但响应丢失，提示重新读取；不把含凭据的上游或代理错误回显到界面。
      if (!controller.signal.aborted)
        setProblem(
          e instanceof Error && e.message.includes("版本已变化")
            ? "线路版本已变化，请重新加载并核对其他管理员的调整。"
            : "未能确认保存结果，请重新加载并核对版本、来源及密钥是否重复。",
        );
    } finally {
      pending.current = null;
      if (!controller.signal.aborted) setBusy(false);
    }
  }
  return (
    <Modal
      open
      title={route ? "编辑线路 · " + route.id : "新增线路"}
      width={660}
      className="editorDialog routeDialog"
      transitionName=""
      footer={null}
      onCancel={cancel}
      mask={{ closable: false }}
      closable={!busy}
      keyboard={!busy}
    >
      <p>
        {route
          ? "编号、所属池与来源不可更改。需要迁移时请另建线路。"
          : "仅接入获准商用的上游。平台池使用 station，商家池使用独立编号，最多 16 家。"}
      </p>
      <form onSubmit={save} autoComplete="off">
        <fieldset className="routeFields" disabled={busy}>
          <label>
            线路编号
            <input
              name="id"
              autoCapitalize="off"
              spellCheck={false}
              required
              readOnly={!!route}
              defaultValue={route?.id}
              pattern={identifier}
              maxLength={32}
              title="小写字母开头，允许小写字母、数字、下划线和连字符"
              placeholder="例如 north-01"
            />
          </label>
          <label>
            线路池编号
            <input
              required
              readOnly={!!route}
              list="routePools"
              autoCapitalize="off"
              spellCheck={false}
              value={provider}
              onChange={(e) => setProvider(e.target.value)}
              pattern={identifier}
              maxLength={32}
              title="小写字母开头，允许小写字母、数字、下划线和连字符"
              placeholder="商家编号或 station"
            />
            <datalist id="routePools">
              {[...poolIDs].map((id) => (
                <option key={id} value={id}>
                  {poolLabel(id)}
                </option>
              ))}
            </datalist>
          </label>
          <label>
            上游来源
            <select
              name="origin"
              disabled={!!route}
              required
              defaultValue={route?.origin ?? ""}
            >
              <option value="" disabled>
                选择部署允许的来源
              </option>
              {origins.map((url) => (
                <option key={url} value={url}>
                  {url}
                </option>
              ))}
            </select>
          </label>
          <label>
            上游协议
            <select
              name="protocol"
              value={protocol}
              aria-describedby="routeProtocolHint"
              onChange={(event) => {
                const next = event.currentTarget.value;
                if (!Object.hasOwn(protocols, next)) return;
                setProtocol(protocolFor(next));
                // 切换后即使再选回 Responses，也必须主动确认这条线路支持 Compact。
                if (next !== "responses") setCompact(false);
              }}
            >
              {Object.entries(protocols).map(([id, item]) => (
                <option key={id} value={id}>
                  {item.label}
                </option>
              ))}
            </select>
          </label>
          <div
            className="routeWide routeProtocolHint"
            id="routeProtocolHint"
            role="status"
          >
            <span>
              来源不含 <code>/v1</code>，目录通过 <code>GET /v1/models</code>{" "}
              核对。
            </span>
            <span>
              推理使用 <code>POST {protocols[protocol].path}</code>，服务端
              {protocol === "messages" ? (
                <>
                  设置 <code>X-Api-Key</code> 和{" "}
                  <code>Anthropic-Version: 2023-06-01</code>。
                </>
              ) : (
                <>
                  使用 <code>Authorization: Bearer</code> 认证。
                </>
              )}
            </span>
          </div>
          <label>
            优先级（0–100，数值小的优先）
            <input
              type="number"
              name="priority"
              required
              min="0"
              max="100"
              defaultValue={route?.priority ?? 10}
            />
          </label>
          <label>
            同级权重（1–1,000）
            <input
              type="number"
              name="weight"
              required
              min="1"
              max="1000"
              defaultValue={route?.weight ?? 100}
            />
          </label>
          <label>
            公开模型范围
            <textarea
              name="models"
              rows={3}
              spellCheck={false}
              defaultValue={route?.models.join("\n")}
              placeholder={"ts-demo\nts-pro"}
            />
            <small>每行一个，最多 100 个。留空允许所有公开型号。</small>
          </label>
          <label>
            模型映射
            <textarea
              name="aliases"
              rows={3}
              spellCheck={false}
              defaultValue={oldAliases}
              placeholder="ts-demo = vendor/ts-demo"
            />
            <small>每行一组「公开 ID = 上游 ID」，未填则沿用原名。</small>
          </label>
          <div className="routeWide routeChecks">
            <label>
              <input
                type="checkbox"
                checked={active}
                onChange={(e) => setActive(e.target.checked)}
              />
              启用线路
            </label>
            <label>
              <input
                type="checkbox"
                name="compact"
                checked={compact}
                disabled={protocol !== "responses"}
                onChange={(event) => setCompact(event.currentTarget.checked)}
              />
              支持 Compact
            </label>
            {protocol !== "responses" && <small>仅 Responses 可开启</small>}
            {route && (
              <label>
                <input
                  type="checkbox"
                  checked={rotate}
                  onChange={(e) => setRotate(e.target.checked)}
                />
                轮换密钥
              </label>
            )}
          </div>
          {(!route || rotate) && (
            <label className="routeWide">
              {route ? "新上游密钥" : "上游密钥"}
              <input
                type="password"
                ref={keyInput}
                autoComplete="new-password"
                required
                placeholder="仅填写密钥，服务端加密保存"
              />
            </label>
          )}
        </fieldset>
        {route && (
          <p
            role={protocolChanged ? "alert" : undefined}
            className={protocolChanged ? "routeProblem" : undefined}
          >
            版本 {route.revision} · 授权代次 {route.generation}。
            {protocolChanged
              ? "更换协议将递增授权代次，旧会话无法续聊。请确认当前授权适用，必要时同时轮换密钥。"
              : "修改协议、模型映射或轮换密钥会递增授权代次，旧会话无法续聊。"}
          </p>
        )}
        {takeover && (
          <div role="alert" className="routeProblem">
            首条线路保存后立即接管{poolLabel(provider)}
            ，旧授权下的会话无法续聊。即使全部停用，也不会退回环境授权。
            {!active && "当前未启用，此池将无法发起新请求。"}
          </div>
        )}
        {stopping && (
          <div role="alert" className="routeProblem">
            这是池内最后一条启用的线路。停用后此池无法发起新请求。
          </div>
        )}
        {provider && provider !== "station" && (route || takeover) && (
          <p>
            如果商家失去某个型号的全部授权线路，或可用的 Compact
            能力发生变化，该型号待审和待生效的报价需重新提交。
          </p>
        )}
        {problem && (
          <div className="routeProblem" role="alert">
            {problem}
            <Button onClick={refresh} size="small">
              放弃草稿并重新加载
            </Button>
          </div>
        )}
        <div className="end">
          <Button onClick={cancel} disabled={busy}>
            取消
          </Button>
          <Button
            type="primary"
            htmlType="submit"
            loading={busy}
            danger={takeover || stopping || rotate || protocolChanged}
          >
            保存线路
          </Button>
        </div>
      </form>
    </Modal>
  );
}

/** 按同池同级且协议相同的已启用线路计算原生请求的配置占比。按请求协议决定的转换候选集合
 * 还受工具、型号和健康状态限制，不能把此处的比例视作全部流量的实际分配结果。
 * 冷却时间来自服务端，页面到期后停止显示冷却，恢复是否成功以服务端下一次请求为准。 */
function RouteRow({
  route: r,
  pool,
  enabled,
  edit,
  probe,
}: {
  route: Upstream;
  pool: Upstream[];
  enabled: boolean;
  edit: () => void;
  probe: () => void;
}) {
  const h = r.health;
  const protocol = routeProtocol(r);
  const supported = Object.hasOwn(protocols, protocol);
  const until = h.cooldown_until ? new Date(h.cooldown_until) : undefined;
  const [now, setNow] = useState(Date.now);
  const delay = (until?.getTime() ?? 0) - now;
  useEffect(() => {
    if (delay <= 0) return;
    const timer = window.setTimeout(() => setNow(Date.now()), delay + 10);
    return () => clearTimeout(timer);
  }, [delay]);
  const share = pool
    .filter(
      (other) =>
        other.active &&
        other.priority === r.priority &&
        routeProtocol(other) === protocol,
    )
    .reduce((sum, other) => sum + other.weight, 0);
  const backup = pool.some(
    (other) => other.active && other.priority < r.priority,
  );
  return (
    <article className="routeRow" aria-label={r.id}>
      <div className="routeIdentity">
        <div>
          <strong>{r.id}</strong>
          <span className="routeProtocolName">
            {supported ? protocols[protocol].label : "未知协议"}
          </span>
          {!r.active ? (
            <span>已停用</span>
          ) : delay > 0 ? (
            <span className="routeCooling">
              冷却至 {until?.toLocaleTimeString("zh-CN", { hour12: false })}
            </span>
          ) : (
            <span className="routeLive">已启用</span>
          )}
        </div>
        <small>{r.origin}</small>
        {!supported && (
          <small className="routeCooling">
            请更新管理端后再操作此协议的线路。
          </small>
        )}
        {!enabled && (
          <small className="routeCooling">
            来源未获准。请先恢复服务端允许清单。
          </small>
        )}
        <details>
          <summary>
            {r.models.length ? r.models.length + " 个公开型号" : "全部公开型号"}
            {protocol === "responses" && r.compact && " · Compact"}
          </summary>
          {r.models.length ? (
            <p>{r.models.join("、")}</p>
          ) : (
            <p>适用所有已授权并在售的公开型号。</p>
          )}
          {Object.entries(r.model_map).map(([from, to]) => (
            <code key={from}>
              {from} → {to}
            </code>
          ))}
          <small>
            版本 {r.revision} · 授权代次 {r.generation}
          </small>
        </details>
      </div>
      <div className="routeShare">
        <strong>
          {r.active && (backup ? "备用 · " : "主用 · ")}优先级 {r.priority}
        </strong>
        <small>
          权重 {r.weight}
          {r.active &&
            supported &&
            " · 原生 " + percent.format(r.weight / share)}
        </small>
        {r.active && supported && (
          <div aria-hidden className="routeBar">
            <i style={{ width: (100 * r.weight) / share + "%" }} />
          </div>
        )}
      </div>
      <div className="routeQuality">
        <strong>
          {h.success_bps === null
            ? "暂无样本"
            : percent.format(h.success_bps / 10000) + " 成功"}
        </strong>
        <small>
          {h.samples} 次 ·{" "}
          {h.latency_ms === null ? "暂无耗时" : "中位 " + h.latency_ms + " ms"}
        </small>
        {h.failures > 0 && (!until || delay > 0) && (
          <small className="routeCooling">连续失败 {h.failures} 次</small>
        )}
      </div>
      <div className="routeButtons">
        <Button disabled={!enabled || !supported} onClick={probe}>
          核对目录
        </Button>
        <Button disabled={!enabled || !supported} onClick={edit}>
          编辑线路
        </Button>
      </div>
    </article>
  );
}

/** 运营端独立读取线路清单。即使已停用也保留池归属，避免把旧环境凭据误展示为可用备用。
 * 保存完成重新请求服务端，失败不复用原清单。导航和外层工作区刷新会卸载组件并取消读取。 */
export function AdminRoutes() {
  const [data, setData] = useState<RouteData | null>();
  const [revision, reload] = useState(0);
  const [draft, setDraft] = useState<Upstream | "create">();
  const [probe, setProbe] = useState<Upstream>();
  const [filter, setFilter] = useState("");
  useEffect(() => {
    const controller = new AbortController();
    api<RouteData>("admin/routes", undefined, controller.signal)
      .then((data) => {
        if (!controller.signal.aborted) setData(data);
      })
      .catch(() => {
        if (!controller.signal.aborted) setData(null);
      });
    return () => controller.abort();
  }, [revision]);
  function refresh() {
    setDraft(undefined);
    setData(undefined);
    reload((n) => n + 1);
  }
  if (data === undefined)
    return (
      <section className="panel empty" role="status">
        正在读取线路…
      </section>
    );
  if (!data)
    return (
      <section className="panel empty">
        <Button onClick={refresh}>线路读取失败，重新加载</Button>
      </section>
    );

  const groups = [...new Set(data.routes.map((r) => r.provider))].sort(
    (a, b) => (a === "station" ? -1 : b === "station" ? 1 : a.localeCompare(b)),
  );
  const legacy = data.legacy.filter((id) => !groups.includes(id));
  const selected = groups.includes(filter) ? filter : "";
  const enabled = data.configured && data.origins.length > 0;
  return (
    <>
      <section className="panel adminRouteSummary">
        <div className="routeHead">
          <h3>
            线路池{" "}
            <small>
              {groups.length} 个池 ·{" "}
              {data.routes.filter((r) => r.active).length} /{" "}
              {data.routes.length} 条启用
            </small>
          </h3>
          <div className="routeButtons">
            {groups.length > 1 && (
              <select
                aria-label="筛选线路池"
                value={selected}
                onChange={(e) => setFilter(e.target.value)}
              >
                <option value="">全部线路池</option>
                {groups.map((id) => (
                  <option key={id} value={id}>
                    {poolLabel(id)}
                  </option>
                ))}
              </select>
            )}
            <Button
              type="primary"
              icon={<Plus size={16} />}
              disabled={!enabled}
              onClick={() => setDraft("create")}
            >
              新增线路
            </Button>
          </div>
        </div>
        <p>
          同池先选优先级数字小的线路。同级优先原生协议，再尝试兼容转换，组内按权重分流。
          原生占比按同级、同协议的启用线路估算，实际分配还受型号、健康和会话绑定限制。
        </p>
        <p>
          统计近 1
          小时成功率和成功请求的完整响应中位耗时。目录查询或推理各自连续失败 3
          次后冷却 60 秒。
        </p>
        {!enabled && (
          <div className="routeProblem" role="alert">
            尚未开启线路管理。请在服务端配置 UPSTREAM_MASTER_KEY 和
            UPSTREAM_ALLOWED_ORIGINS 并重启 API。
          </div>
        )}
        {legacy.length > 0 && (
          <div className="routeLegacy">
            <ShieldCheck size={17} aria-hidden />
            <span>
              仍使用环境授权的池有 {legacy.join("、")}
              。首条线路保存后会完全接管对应池。
            </span>
          </div>
        )}
      </section>
      {!data.routes.length && (
        <section className="panel marketBlank">
          <RadioTower size={28} aria-hidden />
          <h3>尚无托管线路</h3>
          <p>
            使用 station
            配置平台标准池，或填写商家编号建立独立池。仅接入获准商用的上游。
          </p>
        </section>
      )}
      {groups
        .filter((id) => !selected || id === selected)
        .map((id) => {
          const pool = data.routes
            .filter((r) => r.provider === id)
            .sort(
              (a, b) => a.priority - b.priority || a.id.localeCompare(b.id),
            );
          return (
            <section
              key={id}
              className="panel routePool"
              aria-label={poolLabel(id)}
            >
              <div className="routeHead">
                <h3>
                  <Layers size={18} aria-hidden />
                  {poolLabel(id)}
                  {id === "station" && <small>station</small>}
                </h3>
                <small>
                  {data.legacy.includes(id) && "已接管环境授权 · "}
                  启用 {pool.filter((r) => r.active).length} / {maxActive} ·
                  登记 {pool.length} / {maxRegistered}
                </small>
              </div>
              {!pool.some((r) => r.active) && (
                <p className="routeCooling">
                  全部线路已停用，此池不接收新请求。
                </p>
              )}
              {pool.map((r) => (
                <RouteRow
                  key={r.id}
                  route={r}
                  pool={pool}
                  enabled={
                    enabled &&
                    r.allowed !== false &&
                    data.origins.includes(r.origin)
                  }
                  edit={() => setDraft(r)}
                  probe={() => setProbe(r)}
                />
              ))}
            </section>
          );
        })}
      {draft && (
        <RouteEditor
          data={data}
          route={draft === "create" ? undefined : draft}
          close={() => setDraft(undefined)}
          refresh={() => {
            if (draft === "create") setFilter("");
            refresh();
          }}
        />
      )}
      {probe && <Probe route={probe} close={() => setProbe(undefined)} />}
    </>
  );
}
