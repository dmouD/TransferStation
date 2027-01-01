/** 账户入口只由 /app/ 动态加载，已登录工作区沿用原有哈希路由。 */
import {
  Fragment,
  useCallback,
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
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
  Bell,
  BadgeCheck,
  Building2,
  ChartPie,
  SquareTerminal,
  Store,
  BookOpen,
  Box,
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
  PanelLeftClose,
  PanelLeftOpen,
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
  X,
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
import type { prepareAccount } from "./accountSession";
import { AccountLoading, deferredView } from "./deferred";
import { useAlertBadge } from "./alertBadge";
import { useTheme } from "./theme";
import { Brand, ThemeButton, CopyButton, Stat } from "./common";
import { createKey, Editor, type Action } from "./forms";
import "./workspace.css";
import "./function-motion.css";

// 组件类型在模块级别保持稳定，更新账户资料和切换主题不会重置尚未提交的表单。
const Auth = deferredView(
  async () => (await import("./auth")).Auth,
  AccountLoading,
);
const Records = deferredView(
  async () => (await import("./records")).Records,
  () => <PageLoading label="记录" />,
);
const Playground = deferredView(
  async () => (await import("./playground")).Playground,
  () => <PageLoading label="在线试调" />,
);
const UsageReport = deferredView(
  async () => (await import("./usage")).UsageReport,
  () => <PageLoading label="用量分析" />,
);
const Market = deferredView(
  async () => (await import("./market")).Market,
  () => <PageLoading label="商家" />,
);
const MerchantHub = deferredView(
  async () => (await import("./merchantHub")).MerchantHub,
  () => <PageLoading label="商家工作区" />,
);
const PriceAlerts = deferredView(
  async () => (await import("./priceAlerts")).PriceAlerts,
  () => <PageLoading label="低价提醒" />,
);
const AdminRoutes = deferredView(
  async () => (await import("./adminRoutes")).AdminRoutes,
  () => <PageLoading label="上游调度" />,
);
const Prices = deferredView(
  async () => (await import("./prices")).Prices,
  () => <PageLoading label="模型价格" />,
);
const Guide = deferredView(
  async () => (await import("./guide")).Guide,
  () => <PageLoading label="接入指南" />,
);

/** 只为实际指向的菜单项加载代码。预热阶段不挂载组件，也不会发送接口请求。 */
function warmPage(path: string) {
  if (path === "providers") Market.preload();
  else if (path === "merchant" || path === "merchants") MerchantHub.preload();
  else if (path === "alerts") PriceAlerts.preload();
  else if (path === "playground") Playground.preload();
  else if (path === "usage") UsageReport.preload();
  else if (path === "routes") AdminRoutes.preload();
  else if (path === "models") Prices.preload();
  else if (path === "docs") Guide.preload();
  else if (!["summary", "profile"].includes(path)) Records.preload();
}

/** 路由等待时保留侧栏和标题，旧页面及其中的敏感输入同步卸载。 */
function PageLoading({ label }: { label: string }) {
  return (
    <div className="pageLoading" role="status">
      正在载入{label}…
    </div>
  );
}

/** 每组的首项携带组名，侧栏和快捷入口共用同一份路由及图标。 */
type Nav = [path: string, label: string, icon: LucideIcon, group?: string];
const customer: Nav[] = [
  ["overview", "控制台", LayoutDashboard, "个人工作区"],
  ["keys", "API 密钥", KeyRound],
  ["providers", "商家市场", Store],
  ["alerts", "低价提醒", Bell],
  ["topups", "充值中心", Wallet],
  ["playground", "在线试调", SquareTerminal],
  ["usage", "用量分析", ChartPie, "用量与账单"],
  ["requests", "使用记录", ChartColumn],
  ["ledger", "账单中心", Receipt],
  ["models", "模型价格", Coins, "接入与设置"],
  ["docs", "接入指南", BookOpen],
  ["merchant", "商家中心", Building2],
  ["profile", "个人设置", UserRound],
];
const operations: Nav[] = [
  ["summary", "运营概览", PanelTop, "运营管理"],
  ["users", "用户管理", UsersRound],
  ["keys", "客户密钥", KeyRound],
  ["codes", "兑换码管理", Ticket],
  ["prices", "模型管理", SlidersHorizontal, "模型与渠道"],
  ["providers", "商家管理", Store],
  ["merchants", "商家审核", BadgeCheck],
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

/** 登录只可返回站内客户页，保留当前型号、协议和筛选条件。管理页和未知地址统一回到账户概览。 */
function loginDestination(route: string) {
  const path = route.split("?")[0];
  return customer.some(([name]) => name === path) ? route : "overview";
}

// 柱顶空间有限，较长的数值使用万、亿等简写。悬停提示和读屏文案保留完整计数。
const chartCount = new Intl.NumberFormat("zh-CN", {
  notation: "compact",
  maximumSignificantDigits: 3,
  useGrouping: false,
});

/** 客户首页统计来自同一次会话查询。结算和退款并不增加请求数，明细跟随工作区刷新序号重读。 */
function Overview({
  profile,
  edit,
  revision,
}: {
  profile: Profile;
  edit: (a: Action) => void;
  revision: number;
}) {
  // 图表只切换已加载的展示维度。柱体与数值共享 0 到 1 的比例，
  // 只动画缩放与平移，切换指标时不逐帧改变图表高度或挤动下方明细。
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
                  <div className="columnTrack">
                    <b
                      style={{
                        transform: `translateY(-${(count / max) * 100}%)`,
                      }}
                    >
                      {count < 10000 ? count : chartCount.format(count)}
                    </b>
                    <span style={{ transform: `scaleY(${count / max})` }} />
                  </div>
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
        revision={revision}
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
  const pending = useRef(false);
  const active = useRef(true);
  useLayoutEffect(() => {
    active.current = true;
    return () => {
      active.current = false;
    };
  }, []);
  // 核账只读资金和流水，后台会写入核对结果。同步挡住重复提交，离页时只丢弃回执，不重放核对。
  async function check() {
    if (!active.current || pending.current) return;
    pending.current = true;
    setChecking(true);
    try {
      const row = await api("admin/check", {});
      if (active.current)
        setData((old) => ({ ...old, mismatches: row.mismatches }));
    } catch (e) {
      if (active.current) message.error((e as Error).message);
    } finally {
      pending.current = false;
      if (active.current) setChecking(false);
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
  refreshing,
  failed,
  update,
  logout,
}: {
  info: PublicInfo;
  profile: Profile;
  route: string;
  buttons: React.ReactNode;
  refreshing: boolean;
  failed: boolean;
  update: () => Promise<void>;
  logout: () => void;
}) {
  const [action, edit] = useState<Action>(),
    [drawer, open] = useState(false),
    [collapsed, collapse] = useState(false),
    [revision, bump] = useState(0);
  // 浏览器后退或切换工作区时关闭运营采购和商家表单，避免离页后继续展示旧成本。
  // 一次性密钥、兑换码等结果不在此处清空，仍由原流程负责交付。
  useLayoutEffect(() => {
    edit((current) =>
      current &&
      ["admin/price", "admin/offer", "admin/provider"].includes(current.path)
        ? undefined
        : current,
    );
  }, [route]);
  const admin = route.startsWith("admin/") && profile.user.admin,
    items = admin ? operations : customer;
  const [view, query] = route.split("?", 2);
  const params = new URLSearchParams(query);
  const current = view.split("/").at(-1),
    [table, title] = items.find(([path]) => path === current) || items[0];
  const group = items
    .slice(0, items.findIndex(([path]) => path === table) + 1)
    .reverse()
    .find((item) => item[3])?.[3];
  // 指示块与选中项共用滚动容器，测量相对位置即可。首次打开深链接、横竖屏切换或从抽屉
  // 返回桌面时，重新把选中项移到可见范围。每个菜单只观察当前项，切换时解除旧项的观察。
  const showCurrent = useCallback((link: HTMLAnchorElement | null) => {
    const nav = link?.parentElement;
    if (!link || !nav) return;
    const align = () => {
      const height = link.offsetHeight;
      if (!height) return;
      const top = link.offsetTop;
      const bottom = top + height;
      const viewport = nav.clientHeight;
      const scroll = nav.scrollTop;
      nav.style.setProperty("--selected-top", top + "px");
      // 只滚动菜单，抽屉或收起侧栏时不把用户正在阅读的正文拉回顶部。
      if (top < scroll) nav.scrollTop = top;
      else if (bottom > scroll + viewport) nav.scrollTop = bottom - viewport;
    };
    const observer = new ResizeObserver(align);
    observer.observe(nav);
    observer.observe(link);
    align();
    return () => observer.disconnect();
  }, []);
  const refresh = () => {
    bump((n) => n + 1);
    void update();
  };
  const { user } = profile;
  const [unreadAlerts, setAlertStatus] = useAlertBadge(
    user,
    !admin && table !== "alerts",
  );
  const nav = (
    <div className="sidebar">
      <div className="railHead">
        <Brand site={info.settings.site} />
        <button
          className="drawerClose"
          type="button"
          aria-label="关闭菜单"
          onClick={() => open(false)}
        >
          <X size={18} />
        </button>
      </div>
      <nav
        className={admin ? "operatorMenu" : undefined}
        aria-label={admin ? "运营管理" : "个人工作区"}
      >
        <span className="navHighlight" aria-hidden="true" />
        {items.map(([path, label, Icon, group]) => (
          <Fragment key={path}>
            {group && <small>{group}</small>}
            {/* 广场使用公开的独立地址。另开标签页保留用户正在填写的试调内容和当前工作区。 */}
            {path === "models" && (
              <a
                href="/models/"
                target="_blank"
                rel="noopener noreferrer"
                title="在新标签页打开模型广场"
                onClick={() => open(false)}
              >
                <Box size={17} aria-hidden="true" />
                <span>模型广场</span>
                <span className="navExternal" aria-hidden="true">
                  <ArrowUpRight size={13} />
                </span>
              </a>
            )}
            <a
              href={"#" + (admin ? "admin/" : "") + path}
              onClick={() => open(false)}
              onPointerEnter={(event) => {
                if (event.pointerType === "mouse") warmPage(path);
              }}
              onFocus={() => warmPage(path)}
              title={collapsed ? label : undefined}
              ref={table === path ? showCurrent : undefined}
              aria-current={table === path ? "page" : undefined}
              className={table === path ? "selected" : ""}
            >
              <Icon size={17} aria-hidden="true" />
              <span>{label}</span>
            </a>
          </Fragment>
        ))}
      </nav>
      <div className="bottom">
        {user.admin && (
          <a
            href={admin ? "#overview" : "#admin/summary"}
            title={admin ? "返回用户端" : "进入管理端"}
            onClick={() => open(false)}
          >
            <Webhook size={16} />
            <span>{admin ? "返回用户端" : "进入管理端"}</span>
          </a>
        )}
        <span className="accountEmail" title={user.email}>
          {user.email}
        </span>
        <Button
          type="text"
          title="退出登录"
          icon={<LogOut size={16} />}
          onClick={logout}
        >
          退出登录
        </Button>
      </div>
    </div>
  );
  return (
    <div className="dash" data-collapsed={collapsed}>
      <button
        type="button"
        className="skipNav"
        onClick={() => document.getElementById("workspace")?.focus()}
      >
        跳到主要内容
      </button>
      <aside id="desktopNav">{nav}</aside>
      <Drawer
        aria-label="工作区菜单"
        placement="left"
        open={drawer}
        destroyOnHidden
        onClose={() => open(false)}
        size={256}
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
          <Button
            className="railToggle"
            type="text"
            aria-label={collapsed ? "展开侧栏" : "收起侧栏"}
            aria-expanded={!collapsed}
            aria-controls="desktopNav"
            icon={
              collapsed ? (
                <PanelLeftOpen size={18} />
              ) : (
                <PanelLeftClose size={18} />
              )
            }
            onClick={() => collapse(!collapsed)}
          />
          <span className="workGroup" aria-hidden="true">
            {group}
            <ChevronRight size={14} />
          </span>
          <h2 aria-live="polite">
            <span key={route}>{title}</span>
          </h2>
          <div className="actions">
            {!admin && table !== "alerts" && unreadAlerts && (
              <Button
                type="text"
                className="unreadBell"
                href="#alerts"
                aria-label="查看未读低价提醒"
                title="有未读低价提醒"
                icon={<Bell size={17} />}
              />
            )}
            <Button
              type="text"
              aria-label="刷新工作区"
              aria-busy={refreshing}
              disabled={refreshing}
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
        <main key={route} id="workspace" tabIndex={-1} aria-label={title}>
          {failed && (
            <Alert
              type="warning"
              title="账户资料刷新失败，当前显示上次读取的资料。请刷新工作区重试。"
            />
          )}
          {!admin && info.settings.announcement && (
            <Alert type="info" title={info.settings.announcement} />
          )}
          {table === "overview" ? (
            <Overview profile={profile} edit={edit} revision={revision} />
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
              requestedProtocol={params.get("protocol") || ""}
            />
          ) : table === "merchant" || table === "merchants" ? (
            <MerchantHub
              key={revision}
              admin={admin}
              listings={params.get("tab") === "listings"}
            />
          ) : table === "alerts" ? (
            <PriceAlerts key={revision} onStatus={setAlertStatus} />
          ) : table === "playground" ? (
            <Playground
              prices={info.prices}
              requested={params.get("model") || ""}
              requestedProtocol={params.get("protocol") || ""}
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
                        [
                          "password",
                          "新密码（10 至 72 字节，按 UTF-8 计算）",
                          "password",
                        ],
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
                  description="全局暂停期间保留待审核提案和已审核排期，冻结发布。恢复后按原定时间重新核对，符合条件且已到期的报价会发布。代运营报价恢复可售后才与上次实际可售的同规格报价比较，同一版本只提醒一次。"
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

/** 接收入口已启动的首次查询。后续刷新使用新请求，会话过期时立即卸载工作区。 */
function Site({
  dark,
  flip,
  request,
}: {
  dark: boolean;
  flip: () => void;
  request: ReturnType<typeof prepareAccount>;
}) {
  const [route, setRoute] = useState(location.hash.slice(1) || "overview"),
    [info, setInfo] = useState<PublicInfo>(),
    [profile, setProfile] = useState<Profile | null>(),
    [failed, setFailed] = useState(false),
    [refreshing, setRefreshing] = useState(false);
  const active = useRef<AbortController | null>(null);
  const { message } = App.useApp();
  const [destination, setDestination] = useState(() => loginDestination(route));
  const update = useCallback(async () => {
    // 主动刷新和表单完成可能重叠，只有最后一次完整查询可以替换界面。
    // 这里只取消读取，不中断已经开始的资金操作和推理请求。
    active.current?.abort();
    const { controller, result } = request();
    active.current = controller;
    setRefreshing(true);
    const [pub, me] = await result;
    if (controller.signal.aborted) return;
    setRefreshing(false);
    if (pub && me !== undefined) {
      setInfo(pub);
      setProfile(me);
      document.title = "账户中心 | " + pub.settings.site;
      setFailed(false);
    } else {
      // 目录故障时仍须尊重已核实的退出、换号及角色变更，不能保留其他身份的表单或余额。
      // 只有会话读取失败或确认身份未变化，才允许在本页继续查看尚未保存的一次性密钥。
      if (me !== undefined)
        setProfile((old) =>
          me &&
          old &&
          old.user.id === me.user.id &&
          old.user.admin === me.user.admin
            ? old
            : null,
        );
      setFailed(true);
    }
  }, [request]);
  useEffect(() => {
    void update();
    const navigate = () => {
        const next = location.hash.slice(1) || "overview";
        setRoute(next);
        // 跟随每次切页，避免会话过期后回到旧型号。登录、注册和重置密码之间切换时保留原落点。
        if (!unauth.includes(next.split("?")[0]))
          setDestination(loginDestination(next));
      },
      expired = () => {
        active.current?.abort();
        setRefreshing(false);
        setFailed(false);
        setProfile(null);
        location.hash = "login";
      };
    addEventListener("hashchange", navigate);
    addEventListener("expired", expired);
    return () => {
      active.current?.abort();
      removeEventListener("hashchange", navigate);
      removeEventListener("expired", expired);
    };
  }, [update]);
  // 在新内容绘制前回到工作区顶部，避免先在旧滚动位置播放入场。
  useLayoutEffect(() => {
    window.scrollTo(0, 0);
  }, [route]);
  // 顶栏和抽屉共用同一退出请求。失败后允许重试，成功后保持锁定直到离开账户页。
  const loggingOut = useRef(false);
  const logout = async () => {
    if (loggingOut.current) return;
    loggingOut.current = true;
    try {
      await api("account/logout", {});
      active.current?.abort();
      setProfile(null);
      location.assign("/");
    } catch (e) {
      loggingOut.current = false;
      message.error((e as Error).message);
    }
  };
  const buttons = <ThemeButton dark={dark} flip={flip} />;
  if (failed && !profile)
    return (
      <div className="empty">
        <Button onClick={update} disabled={refreshing}>
          连接失败，重新加载
        </Button>
      </div>
    );
  if (!info || profile === undefined) return <AccountLoading />;
  const path = route.split("?")[0];
  if (profile && !unauth.includes(path))
    return (
      <Dashboard
        key={[profile.user.id, profile.user.admin].join("/")}
        {...{
          profile,
          info,
          route,
          buttons,
          update,
          logout,
          refreshing,
          failed,
        }}
      />
    );
  const mode = unauth.includes(path) ? path : "login";
  return (
    <main className="accountEntry">
      <Auth mode={mode} info={info} done={update} destination={destination} />
    </main>
  );
}

/** 账户入口跟随系统动态效果偏好，主题是唯一持久化的本地设置。 */
export function Account({
  request,
}: {
  request: ReturnType<typeof prepareAccount>;
}) {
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
          colorPrimary: dark ? "#abb1ff" : "#5059bd",
          colorLink: dark ? "#abb1ff" : "#5059bd",
          colorBgContainer: dark ? "#1a1b20" : "#ffffff",
          colorBgElevated: dark ? "#1a1b20" : "#ffffff",
          colorBorder: dark ? "#44464f" : "#d5d6de",
          colorText: dark ? "#ebecf1" : "#202126",
          borderRadius: 7,
          fontFamily: "inherit",
          controlHeight: 36,
          controlHeightLG: 44,
        },
        components: {
          Button: {
            primaryShadow: "none",
            primaryColor: dark ? "#12131a" : "#ffffff",
          },
        },
      }}
    >
      <App>
        <Site dark={dark} flip={flip} request={request} />
      </App>
    </ConfigProvider>
  );
}
