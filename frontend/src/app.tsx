/** 账户入口只由 /app/ 动态加载，已登录工作区沿用原有哈希路由。 */
import {
  Fragment,
  useCallback,
  useEffect,
  useLayoutEffect,
  useState,
} from "react";
import { createRoot } from "react-dom/client";
import {
  Alert,
  App,
  Button,
  ConfigProvider,
  Drawer,
  Segmented,
  Spin,
  theme,
} from "antd";
import zhCN from "antd/locale/zh_CN";
import {
  ArrowUpRight,
  ChartPie,
  SquareTerminal,
  Store,
  BookOpen,
  ChartColumn,
  ChevronRight,
  ClipboardList,
  Coins,
  FileText,
  History,
  KeyRound,
  LayoutDashboard,
  LogOut,
  Menu,
  Network,
  Route,
  PanelTop,
  Receipt,
  RefreshCw,
  Settings,
  ShieldCheck,
  SlidersHorizontal,
  Ticket,
  UserRound,
  UsersRound,
  Wallet,
  Webhook,
  type LucideIcon,
} from "lucide-react";
import {
  api,
  money,
  type Profile,
  type PublicInfo,
  type Page,
  type Row,
} from "./api";
import { Guide } from "./public";
import { Prices } from "./prices";
import { Auth } from "./auth";
import { useTheme } from "./theme";
import { Brand, ThemeButton, CopyButton, Stat } from "./common";
import { createKey, Editor, type Action } from "./forms";
import { Records } from "./records";
import { Playground } from "./playground";
import { UsageReport } from "./usage";
import { Market } from "./market";
import { AdminRoutes } from "./adminRoutes";
import "./workspace.css";
import "./function-motion.css";

/** 每组的首项携带组名，侧栏和快捷入口共用同一份路由及图标。 */
type Nav = [path: string, label: string, icon: LucideIcon, group?: string];
const customer: Nav[] = [
  ["overview", "控制台", LayoutDashboard, "个人工作区"],
  ["keys", "API 密钥", KeyRound],
  ["providers", "商家市场", Store],
  ["topups", "充值中心", Wallet],
  ["playground", "在线试调", SquareTerminal],
  ["usage", "用量分析", ChartPie, "用量与账单"],
  ["requests", "使用记录", ChartColumn],
  ["ledger", "账单中心", Receipt],
  ["models", "模型价格", Coins, "接入与设置"],
  ["docs", "接入指南", BookOpen],
  ["profile", "个人设置", UserRound],
];
const operations: Nav[] = [
  ["summary", "运营概览", PanelTop, "运营管理"],
  ["users", "用户管理", UsersRound],
  ["keys", "客户密钥", KeyRound],
  ["codes", "兑换码管理", Ticket],
  ["prices", "模型管理", SlidersHorizontal, "模型与渠道"],
  ["providers", "商家管理", Store],
  ["routes", "上游调度", Route],
  ["versions", "价格历史", History],
  ["channel", "上游渠道", Network],
  ["requests", "请求日志", ChartColumn, "用量与对账"],
  ["ledger", "资金流水", Wallet],
  ["review", "待核账单", ClipboardList],
  ["reconcile", "成本对账", Receipt],
  ["invites", "注册邀请", UsersRound, "注册与安全"],
  ["blocked", "IP 限制", ShieldCheck],
  ["audit", "操作审计", FileText],
  ["settings", "系统设置", Settings],
];
const unauth = ["login", "register", "reset"];

// 柱顶空间有限，较长的数值使用万、亿等简写。悬停提示和读屏文案保留完整计数。
const chartCount = new Intl.NumberFormat("zh-CN", {
  notation: "compact",
  maximumSignificantDigits: 3,
  useGrouping: false,
});

/** 客户首页全部统计来自同一次会话查询，日趋势只使用服务端计数，零用量时不绘制假柱。 */
function Overview({
  profile,
  edit,
}: {
  profile: Profile;
  edit: (a: Action) => void;
}) {
  // 只改变已加载数据的展示维度，沿用每天的 DOM 节点，连续切换时从当前柱高平滑过渡。
  const [metric, setMetric] = useState<"calls" | "tokens">("calls");
  const { stats, user } = profile,
    today = stats.at(-1)!,
    max = Math.max(1, ...stats.map((s) => s[metric])),
    url = location.origin + "/v1";
  return (
    <>
      <div className="stats">
        <Stat
          label="可用余额"
          value={money(user.balance - user.held)}
          hint={"冻结 " + money(user.held)}
        />
        <Stat label="今日消费" value={money(today.fee)} hint="按上海时间统计" />
        <Stat
          label="今日请求"
          value={today.calls.toLocaleString()}
          hint={"同时可用 " + user.concurrency + " 路"}
        />
        <Stat
          label="今日 Token"
          value={today.tokens.toLocaleString()}
          hint={"其中缓存 " + today.cached.toLocaleString()}
        />
      </div>
      <div className="split">
        <section className="panel">
          <div className="trendHead">
            <h3>近七天用量</h3>
            <Segmented<"calls" | "tokens">
              aria-label="用量指标"
              name="metric"
              value={metric}
              onChange={setMetric}
              options={[
                { label: "请求数", value: "calls" },
                { label: "Token", value: "tokens" },
              ]}
            />
          </div>
          <div className="chart">
            {stats.map((s) => {
              const count = s[metric],
                unit = metric === "calls" ? "次请求" : "Token",
                label = `${s.day} · ${count.toLocaleString()} ${unit}`;
              return (
                <div key={s.day} role="img" aria-label={label} title={label}>
                  <b>{count < 10000 ? count : chartCount.format(count)}</b>
                  <span style={{ height: (count / max) * 74 + "%" }} />
                  <small>{s.day}</small>
                </div>
              );
            })}
          </div>
        </section>
        <section className="panel quick">
          <h3>快速接入</h3>
          <p>API Base URL</p>
          <div className="copyUrl">
            <code>{url}</code>
            <CopyButton text={url} />
          </div>
          <div className="actions">
            <Button
              type="primary"
              onClick={() => edit(createKey)}
              icon={<KeyRound size={16} />}
            >
              创建密钥
            </Button>
            <a href="#docs">
              查看配置教程 <ArrowUpRight size={15} />
            </a>
          </div>
        </section>
      </div>
      <Records
        table="requests"
        admin={false}
        revision={today.calls}
        edit={edit}
        heading={<h3>调用明细</h3>}
      />
    </>
  );
}

/** 财务大盘区分收款、未消费余额与使用收入。采购成本根据请求当时汇率估算。 */
function Summary({ revision }: { revision: number }) {
  const [data, setData] = useState<Row>();
  const { message } = App.useApp();
  const [checking, setChecking] = useState(false);
  // 核账只读资金和流水，后台记录执行结果。重复点击不会修正或覆盖资金。
  async function check() {
    setChecking(true);
    try {
      const row = await api("admin/check", {});
      setData((old) => ({ ...old, mismatches: row.mismatches }));
    } catch (e) {
      message.error((e as Error).message);
    } finally {
      setChecking(false);
    }
  }
  useEffect(() => {
    // 切换工作区或刷新后停止旧查询，避免迟到的错误提示打断新页面。核账写请求仍由服务端完成。
    const controller = new AbortController();
    api<Page>("admin/data/summary", undefined, controller.signal)
      .then((x) => setData(x.items[0]))
      .catch((e) => {
        if (!controller.signal.aborted) message.error(e.message);
      });
    return () => controller.abort();
  }, [revision, message]);
  if (!data) return <Spin delay={120} />;
  return (
    <>
      <div className="stats">
        <Stat label="注册账户" value={data.users} />
        <Stat label="今日活跃" value={data.active} />
        <Stat label="待核请求" value={data.review} />
        <Stat label="损耗请求（30 天）" value={data.loss} />
        <Stat label="累计收款" value={money(data.receipts)} />
        <Stat label="客户未消费余额" value={money(data.liability)} />
        <Stat label="使用收入（已扣退款）" value={money(data.fee)} />
        <Stat
          label="估算毛利"
          value={money(Number(data.fee) - Number(data.cost))}
          hint={"估算成本 " + money(data.cost)}
        />
      </div>
      <section className="panel">
        <div className="sectionTop">
          <h3>钱包核对</h3>
          <Button loading={checking} onClick={check}>
            立即核对
          </Button>
        </div>
        <Alert
          type={
            data.mismatches === 0
              ? "success"
              : data.mismatches
                ? "error"
                : "info"
          }
          title={
            data.mismatches === 0
              ? "最近一次核对通过，余额、流水与冻结记录一致。"
              : data.mismatches
                ? "发现 " + data.mismatches + " 个差异钱包，请核查流水。"
                : "等待首次核对。"
          }
        />
      </section>
      <section className="panel">
        <h3>运营入口</h3>
        <div className="links">
          {operations.slice(1).map(([path, name, Icon]) => (
            <a href={"#admin/" + path} key={path}>
              <Icon size={17} />
              {name}
              <ChevronRight size={15} />
            </a>
          ))}
        </div>
      </section>
    </>
  );
}

/** 工作区按路由选定视图。成功操作后重取账户资料和列表，表单不直接修改余额或伪造记录。 */
function Dashboard({
  info,
  profile,
  route,
  buttons,
  update,
  logout,
}: {
  info: PublicInfo;
  profile: Profile;
  route: string;
  buttons: React.ReactNode;
  update: () => Promise<void>;
  logout: () => void;
}) {
  const [action, edit] = useState<Action>(),
    [drawer, open] = useState(false),
    [revision, bump] = useState(0);
  const admin = route.startsWith("admin/") && profile.user.admin,
    items = admin ? operations : customer;
  const [view, query] = route.split("?", 2);
  const params = new URLSearchParams(query);
  const current = view.split("/").at(-1),
    [table, title] = items.find(([path]) => path === current) || items[0];
  // 指示块与选中项共用滚动容器，测量相对位置即可。首次打开深链接、横竖屏切换或从抽屉
  // 返回桌面时，重新把选中项移到可见范围。每个菜单只观察当前项，切换时解除旧项的观察。
  const showCurrent = useCallback((link: HTMLAnchorElement | null) => {
    const nav = link?.parentElement;
    if (!link || !nav) return;
    const align = () => {
      if (!link.offsetHeight) return;
      nav.style.setProperty("--selected-top", link.offsetTop + "px");
      link.scrollIntoView({ block: "nearest" });
    };
    const observer = new ResizeObserver(align);
    observer.observe(nav);
    align();
    return () => observer.disconnect();
  }, []);
  const refresh = () => {
    bump((n) => n + 1);
    void update();
  };
  const { user } = profile;
  const nav = (
    <div className="sidebar">
      <Brand site={info.settings.site} />
      <nav
        className={admin ? "operatorMenu" : undefined}
        aria-label={admin ? "运营管理" : "个人工作区"}
      >
        <span className="navHighlight" aria-hidden="true" />
        {items.map(([path, label, Icon, group]) => (
          <Fragment key={path}>
            {group && <small>{group}</small>}
            <a
              href={"#" + (admin ? "admin/" : "") + path}
              onClick={() => open(false)}
              ref={table === path ? showCurrent : undefined}
              aria-current={table === path ? "page" : undefined}
              className={table === path ? "selected" : ""}
            >
              <Icon size={17} />
              {label}
            </a>
          </Fragment>
        ))}
      </nav>
      <div className="bottom">
        {user.admin && (
          <a
            href={admin ? "#overview" : "#admin/summary"}
            onClick={() => open(false)}
          >
            <Webhook size={16} />
            {admin ? "返回用户端" : "进入管理端"}
          </a>
        )}
        <span title={user.email}>{user.email}</span>
        <Button type="text" icon={<LogOut size={15} />} onClick={logout}>
          退出登录
        </Button>
      </div>
    </div>
  );
  return (
    <div className="dash">
      <aside>{nav}</aside>
      <Drawer
        placement="left"
        open={drawer}
        destroyOnHidden
        onClose={() => open(false)}
        size={240}
        closable={false}
        styles={{ body: { padding: 0 } }}
      >
        {nav}
      </Drawer>
      <div className="work">
        <header className="bar">
          <Button
            className="mobile"
            type="text"
            aria-label="展开菜单"
            aria-expanded={drawer}
            icon={<Menu size={20} />}
            onClick={() => open(true)}
          />
          <h2 aria-live="polite">
            <span key={route}>{title}</span>
          </h2>
          <div className="actions">
            <Button
              type="text"
              aria-label="刷新工作区"
              onClick={refresh}
              icon={<RefreshCw size={16} />}
            />
            {buttons}
            {!admin && (
              <Button type="primary" href="#topups">
                充值
              </Button>
            )}
          </div>
        </header>
        <main key={route}>
          {!admin && info.settings.announcement && (
            <Alert type="info" title={info.settings.announcement} />
          )}
          {table === "overview" ? (
            <Overview profile={profile} edit={edit} />
          ) : table === "summary" ? (
            <Summary revision={revision} />
          ) : admin && table === "routes" ? (
            <AdminRoutes key={revision} />
          ) : table === "providers" ? (
            <Market
              admin={admin}
              revision={revision}
              edit={edit}
              requested={params.get("model") || ""}
            />
          ) : table === "playground" ? (
            <Playground
              prices={info.prices}
              requested={params.get("model") || ""}
            />
          ) : table === "usage" ? (
            <UsageReport revision={revision} />
          ) : table === "models" ? (
            <div className="panel">
              <Prices
                info={info}
                create={(model) => edit({ ...createKey, modelScope: [model] })}
              />
            </div>
          ) : table === "docs" ? (
            <div className="panel">
              <Guide info={info} />
            </div>
          ) : table === "profile" ? (
            <section className="panel">
              <h3>{user.email}</h3>
              <p>
                每分钟最多 {user.rpm} 次请求，最大并发 {user.concurrency}。
              </p>
              <p>
                低余额提醒阈值为 {money(user.low_balance)}，设为 0
                关闭邮件提醒。
              </p>
              <div className="actions">
                <Button
                  onClick={() =>
                    edit({
                      title: "调整提醒",
                      path: "account/preferences",
                      initial: { amount: user.low_balance },
                      fields: [["amount", "提醒阈值（元）", "money"]],
                    })
                  }
                >
                  调整提醒
                </Button>
                <Button
                  onClick={() =>
                    edit({
                      title: "更改密码",
                      path: "account/password",
                      description: "保存后需要重新登录。",
                      fields: [
                        ["old", "当前密码", "password"],
                        ["password", "新密码（至少 10 字节）", "password"],
                      ],
                    })
                  }
                >
                  更改密码
                </Button>
              </div>
            </section>
          ) : (
            <>
              {table === "topups" && (
                <section className="panel">
                  <h3>可用余额 {money(user.balance - user.held)}</h3>
                  <p>{info.settings.purchase || "请联系管理员购买兑换码。"}</p>
                  <Button
                    type="primary"
                    onClick={() =>
                      edit({
                        title: "兑换充值",
                        path: "account/redeem",
                        fields: [["code", "兑换码"]],
                      })
                    }
                  >
                    兑换充值
                  </Button>
                </section>
              )}
              {admin && table === "channel" && (
                <Alert
                  title={
                    <>
                      此开关影响所有模型的新请求。单独管理线路请前往
                      <a href="#admin/routes">上游调度</a>。
                    </>
                  }
                  type="info"
                />
              )}
              {admin && table === "settings" && (
                <Alert
                  title="SMTP 服务器与管理凭据通过部署环境配置，页面不展示秘密。"
                  type="info"
                />
              )}
              <Records
                table={table}
                heading={
                  !admin && table === "keys" ? (
                    <p className="keyHint">
                      在「模型权限」里设置计费方式和路由策略。商家模式只使用
                      <a href="#providers">已订阅商家</a>的报价。
                    </p>
                  ) : undefined
                }
                filter={!admin && table === "requests" ? params : undefined}
                revision={revision}
                admin={admin}
                edit={edit}
              />
            </>
          )}
        </main>
      </div>
      {action && (
        <Editor
          action={action}
          prices={info.prices}
          close={() => edit(undefined)}
          refresh={refresh}
        />
      )}
    </div>
  );
}

/** 启动时并行获取公开信息和个人会话。失效时移除缓存资料，导航到登录页。 */
function Site({ dark, flip }: { dark: boolean; flip: () => void }) {
  const [route, setRoute] = useState(location.hash.slice(1) || "overview"),
    [info, setInfo] = useState<PublicInfo>(),
    [profile, setProfile] = useState<Profile | null>(),
    [failed, setFailed] = useState(false);
  const { message } = App.useApp();
  // 只有站内客户页面能作为登录后的落点，保留从公开价格页带来的试调型号。
  const [destination] = useState(() =>
    customer.some(([name]) => name === route.split("?")[0])
      ? route
      : "overview",
  );
  const update = useCallback(async () => {
    try {
      const [pub, me] = await Promise.all([
        api<PublicInfo>("public"),
        api<Profile>("me").catch(() => null),
      ]);
      setInfo(pub);
      setProfile(me);
      document.title = "账户中心 | " + pub.settings.site;
      setFailed(false);
    } catch {
      setFailed(true);
    }
  }, []);
  useEffect(() => {
    void update();
    const navigate = () => setRoute(location.hash.slice(1) || "overview"),
      expired = () => {
        setProfile(null);
        location.hash = "login";
      };
    addEventListener("hashchange", navigate);
    addEventListener("expired", expired);
    return () => {
      removeEventListener("hashchange", navigate);
      removeEventListener("expired", expired);
    };
  }, [update]);
  // 在新内容绘制前回到工作区顶部，避免先在旧滚动位置播放入场。
  useLayoutEffect(() => {
    window.scrollTo(0, 0);
  }, [route]);
  const logout = async () => {
    try {
      await api("account/logout", {});
      setProfile(null);
      location.assign("/");
    } catch (e) {
      message.error((e as Error).message);
    }
  };
  const buttons = <ThemeButton dark={dark} flip={flip} />;
  if (failed)
    return (
      <div className="empty">
        <Button onClick={update}>连接失败，重新加载</Button>
      </div>
    );
  if (!info || profile === undefined)
    return (
      <div role="status" className="accountLoading">
        <img src="/mark.svg" width="36" height="36" alt="" />
        正在载入账户…
      </div>
    );
  if (profile && !unauth.includes(route))
    return <Dashboard {...{ profile, info, route, buttons, update, logout }} />;
  const mode = unauth.includes(route) ? route : "login";
  return (
    <main className="accountEntry">
      <Auth mode={mode} info={info} done={update} destination={destination} />
    </main>
  );
}

/** 跟随系统动态效果偏好，主题是唯一持久化的本地设置。 */
function Root() {
  // Ant Design 首次禁用动效时会插入 MotionProvider。首次渲染就保留此层，
  // 避免用户中途开启“减少动态效果”时重挂载整个表单或销毁尚未保存的一次性密钥。
  const [motion, setMotion] = useState(false);
  useLayoutEffect(() => {
    const reduced = window.matchMedia("(prefers-reduced-motion: reduce)");
    const sync = () => setMotion(!reduced.matches);
    sync();
    reduced.addEventListener("change", sync);
    return () => reduced.removeEventListener("change", sync);
  }, []);
  const { dark, flip } = useTheme();
  return (
    <ConfigProvider
      button={{ autoInsertSpace: false }}
      locale={zhCN}
      theme={{
        algorithm: dark ? theme.darkAlgorithm : theme.defaultAlgorithm,
        token: {
          motion,
          colorPrimary: dark ? "#a58dff" : "#6142eb",
          borderRadius: 9,
          fontFamily: "inherit",
          controlHeight: 38,
          controlHeightLG: 46,
        },
      }}
    >
      <App>
        <Site dark={dark} flip={flip} />
      </App>
    </ConfigProvider>
  );
}
createRoot(document.getElementById("root")!).render(<Root />);
