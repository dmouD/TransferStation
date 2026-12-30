/** 应用入口。公开页和已认证工作区共享同源 API，哈希路由便于静态文件部署并保留浏览器前进后退。 */
import { useCallback, useEffect, useState } from "react";
import { createRoot } from "react-dom/client";
import { Alert, App, Button, ConfigProvider, Drawer, Spin, theme } from "antd";
import zhCN from "antd/locale/zh_CN";
import {
  ArrowUpRight,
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
import { Home, Auth, Guide, Prices, Terms } from "./public";
import { Brand, ThemeButton, CopyButton, Stat } from "./common";
import { createKey, Editor, type Action } from "./forms";
import { Records } from "./records";
import "./styles.css";

type Nav = [string, string, LucideIcon];
const customer: Nav[] = [
  ["overview", "控制台", LayoutDashboard],
  ["keys", "API 密钥", KeyRound],
  ["topups", "充值中心", Wallet],
  ["requests", "使用记录", ChartColumn],
  ["ledger", "账单中心", Receipt],
  ["models", "模型价格", Coins],
  ["docs", "接入指南", BookOpen],
  ["profile", "个人设置", UserRound],
];
const operations: Nav[] = [
  ["summary", "运营概览", PanelTop],
  ["users", "用户管理", UsersRound],
  ["keys", "客户密钥", KeyRound],
  ["codes", "兑换码管理", Ticket],
  ["prices", "模型管理", SlidersHorizontal],
  ["versions", "价格历史", History],
  ["channel", "上游渠道", Network],
  ["requests", "请求日志", ChartColumn],
  ["ledger", "资金流水", Wallet],
  ["review", "待核账单", ClipboardList],
  ["reconcile", "成本对账", Receipt],
  ["invites", "注册邀请", UsersRound],
  ["blocked", "IP 限制", ShieldCheck],
  ["audit", "操作审计", FileText],
  ["settings", "系统设置", Settings],
];
const unauth = [
  "home",
  "guide",
  "prices",
  "terms",
  "login",
  "register",
  "reset",
];

/** 客户首页全部统计来自同一次会话查询，日趋势使用真实请求量，空数据时不绘制假柱。 */
function Overview({
  profile,
  edit,
}: {
  profile: Profile;
  edit: (a: Action) => void;
}) {
  const { stats, user } = profile,
    today = stats.at(-1)!,
    max = Math.max(1, ...stats.map((s) => s.calls)),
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
          <h3>近七天请求</h3>
          <div className="chart">
            {stats.map((s) => (
              <div key={s.day}>
                <b>{s.calls}</b>
                <span style={{ height: (s.calls / max) * 78 + "%" }} />
                <small>{s.day}</small>
              </div>
            ))}
          </div>
        </section>
        <section className="panel quick">
          <h3>快速接入</h3>
          <p>API Base URL</p>
          <div className="copyUrl">
            <code>{url}</code>
            <CopyButton text={url} />
          </div>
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
    api<Page>("admin/data/summary")
      .then((x) => setData(x.items[0]))
      .catch((e) => message.error(e.message));
  }, [revision, message]);
  if (!data) return <Spin />;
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
  const [table, title] =
    items.find(([x]) => x === route.split("/").at(-1)) || items[0];
  const refresh = () => {
    bump((n) => n + 1);
    void update();
  };
  const { user } = profile;
  const nav = (
    <div className="sidebar">
      <Brand site={info.settings.site} />
      <small>{admin ? "运营管理" : "个人工作区"}</small>
      <nav>
        {items.map(([path, label, Icon]) => (
          <a
            key={path}
            href={"#" + (admin ? "admin/" : "") + path}
            onClick={() => open(false)}
            className={table === path ? "selected" : ""}
          >
            <Icon size={17} />
            {label}
          </a>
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
            icon={<Menu size={20} />}
            onClick={() => open(true)}
          />
          <h2>{title}</h2>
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
          ) : table === "models" ? (
            <div className="panel">
              <Prices info={info} />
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
                  title="网关只连接部署时指定的 RouterAPI。请在 RouterAPI 中管理主备渠道、模型和账号。"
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
          close={() => edit(undefined)}
          refresh={refresh}
        />
      )}
    </div>
  );
}

/** 启动时并行获取公开信息和个人会话。失效时移除缓存资料，导航到登录页。 */
function Site({ dark, flip }: { dark: boolean; flip: () => void }) {
  const [route, setRoute] = useState(location.hash.slice(1) || "home"),
    [info, setInfo] = useState<PublicInfo>(),
    [profile, setProfile] = useState<Profile | null>(),
    [failed, setFailed] = useState(false);
  const { message } = App.useApp();
  const update = useCallback(async () => {
    try {
      const [pub, me] = await Promise.all([
        api<PublicInfo>("public"),
        api<Profile>("me").catch(() => null),
      ]);
      setInfo(pub);
      setProfile(me);
      document.title = pub.settings.site;
      setFailed(false);
    } catch {
      setFailed(true);
    }
  }, []);
  useEffect(() => {
    void update();
    const navigate = () => setRoute(location.hash.slice(1) || "home"),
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
  useEffect(() => {
    if (!info) return;
    if (["prices", "guide"].includes(route))
      document.getElementById(route)?.scrollIntoView();
    else window.scrollTo(0, 0);
  }, [route, !!info]);
  const logout = async () => {
    try {
      await api("account/logout", {});
      setProfile(null);
      location.hash = "home";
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
  if (!info || profile === undefined) return <Spin fullscreen />;
  if (profile && !unauth.includes(route))
    return <Dashboard {...{ profile, info, route, buttons, update, logout }} />;
  const mode = unauth.includes(route) ? route : "login";
  return (
    <>
      <header className="header">
        <div className="site">
          <Brand site={info.settings.site} />
          <nav>
            <a href="#home">首页</a>
            <a href="#prices">模型价格</a>
            <a href="#guide">接入指南</a>
          </nav>
          <div className="actions">
            {buttons}
            {profile ? (
              <Button type="primary" href="#overview">
                控制台
              </Button>
            ) : (
              <>
                <Button type="text" href="#login">
                  登录
                </Button>
                <Button type="primary" href="#register">
                  注册
                </Button>
              </>
            )}
          </div>
        </div>
      </header>
      {route === "terms" ? (
        <Terms info={info} />
      ) : (
        <Home info={info} logged={!!profile} />
      )}
      {["register", "reset", "login"].includes(mode) && (
        <Auth key={mode} mode={mode} info={info} done={update} />
      )}
    </>
  );
}

/** 主题是唯一持久化的本地偏好，不存储用户资料。 */
function Root() {
  const [dark, setDark] = useState(localStorage.getItem("theme") === "dark");
  const flip = () => {
    localStorage.setItem("theme", dark ? "light" : "dark");
    setDark(!dark);
  };
  useEffect(() => {
    document.documentElement.dataset.theme = dark ? "dark" : "light";
  }, [dark]);
  return (
    <ConfigProvider
      button={{ autoInsertSpace: false }}
      locale={zhCN}
      theme={{
        algorithm: dark ? theme.darkAlgorithm : theme.defaultAlgorithm,
        token: {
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
