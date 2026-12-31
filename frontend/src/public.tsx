/** 对公开页面进行静态渲染并在浏览器补充实时信息。构建过程不读取用户、价格快照和工作空间密钥。 */
import { useEffect, useState } from "react";
import {
  ArrowRight,
  ArrowUpRight,
  BookOpen,
  Box,
  Terminal,
  Sun,
  Moon,
  ChevronRight,
  Globe,
  KeyRound,
  Zap,
} from "lucide-react";
import { api, money, type PublicInfo } from "./api";
import { protocols, type Protocol } from "./protocols";
import { CopyControl } from "./copy";
import { ClientExample, guideIcons, useGuideModel } from "./guide";
import { Prices } from "./prices";
import "./home.css";
import { StackArt } from "./art";
import { Brand } from "./brand";
import { useTheme } from "./theme";
import { pages, guides, type GuideName, type PublicPath } from "./pages";

/** 首页与接入指南共用公开基址，静态文档使用构建域名，接管后与示例一起使用当前域名。 */
function Endpoint({ origin }: { origin: string }) {
  const [claude, setClaude] = useState(false);
  const url = claude ? origin : origin + "/v1";
  return (
    <div className="endpoint">
      <Globe size={18} />
      <div>
        <div className="baseSwitch" role="group" aria-label="切换客户端基址">
          <button
            type="button"
            aria-pressed={!claude}
            onClick={() => setClaude(false)}
          >
            Codex / OpenCode
          </button>
          <button
            type="button"
            aria-pressed={claude}
            onClick={() => setClaude(true)}
          >
            Claude Code
          </button>
        </div>
        <code>{url}</code>
      </div>
      <CopyControl key={url} text={url} label="复制 API 地址" />
    </div>
  );
}

/** 首页只预览标准目录的前三项，不查询商家报价。静态页面与接口失败时仍保留广场入口。 */
function ModelPreview({
  info,
  failed,
}: {
  info?: PublicInfo;
  failed: boolean;
}) {
  const prices = info?.prices.slice(0, 3);
  return (
    <section className="modelPreview" aria-labelledby="previewTitle">
      <div className="previewHeader">
        <h2 id="previewTitle">模型预览</h2>
        <a href="/models/">
          浏览全部模型 <ArrowRight size={15} aria-hidden="true" />
        </a>
      </div>
      {prices?.length ? (
        <>
          <p>平台标准价 · 元 / 百万 Token</p>
          <ul>
            {prices.map((price) => {
              const model = String(price.model);
              return (
                <li key={model}>
                  <a href={"/models/?model=" + encodeURIComponent(model)}>
                    <span className="previewModel">
                      <Box size={17} aria-hidden="true" />
                      <strong title={model}>{model}</strong>
                      <ArrowUpRight size={16} aria-hidden="true" />
                    </span>
                    <span className="previewRates">
                      <span>
                        未缓存输入 <b>{money(price.input)}</b>
                      </span>
                      <span>
                        输出 <b>{money(price.output)}</b>
                      </span>
                    </span>
                  </a>
                </li>
              );
            })}
          </ul>
        </>
      ) : (
        <p role="status">
          {failed
            ? "暂时无法读取模型，请稍后重试。"
            : info
              ? "暂未开放模型。"
              : "在模型广场按协议筛选型号，比较商家报价和上下文上限。"}
        </p>
      )}
    </section>
  );
}

/** 首页提供基址、教程和型号入口。搜索、筛选、商家比价均在独立的模型广场中进行。 */
function Home({
  info,
  logged,
  failed,
  origin,
}: {
  info?: PublicInfo;
  logged: boolean;
  failed: boolean;
  origin: string;
}) {
  return (
    <main className="site home">
      {info?.settings.announcement && (
        <p className="notice">{info.settings.announcement}</p>
      )}
      <div className="hero">
        <div className="intro">
          <div className="eyebrow">
            <Terminal size={15} /> RESPONSES · MESSAGES · CHAT
          </div>
          <h1>
            一个密钥，<em>接入多种模型</em>
          </h1>
          <p>
            在 Codex、Claude Code 和 OpenCode 中切换模型。
            <br />
            按报价和可用性选择商家，按实际用量付费。
          </p>
          <Endpoint origin={origin} />
          <div className="actions">
            <a
              className="action primary"
              href={logged ? "/app/#overview" : "/app/#register"}
            >
              {logged ? "进入控制台" : "开始使用"}
              <ArrowRight size={17} />
            </a>
            <a className="action" href="/guide/">
              <BookOpen size={17} />
              接入指南
            </a>
          </div>
        </div>
        <StackArt />
      </div>
      <ModelPreview info={info} failed={failed} />
    </main>
  );
}

/** 服务规则同时告知用户异常扣费窗口、信息保留边界及争议处理所需的最小信息。 */
function Terms({ info }: { info?: PublicInfo }) {
  return (
    <main className="site terms">
      <h1>使用条款与隐私</h1>
      <h2>服务范围</h2>
      <p>
        本服务提供按量计费的开发工具接口。仅限合法、获得授权的用途。禁止欺诈、恶意自动化、侵权或滥用资源。异常请求可能被限流或暂停服务。
      </p>
      <h2>计费与退款</h2>
      <p>
        预付余额经兑换码入账，按请求发出时的价目表和上游报告用量扣费。断线、失败或取消仍可能计费。无法核实用量时，冻结金额在约
        30 分钟后释放。账单有误请在 30
        日内提供请求编号申请核查，核实后按原消费金额退回余额。
      </p>
      <p>
        商家订阅免费。开启自动比价后，新请求只使用已订阅且符合密钥规则的商家。默认优先选择预留金额最低的报价，也可按指定顺序或质量选路。跨商家故障切换需单独开启。实际扣费以中选报价和用量为准，退订不取消已预留的请求。
      </p>
      <h2>信息处理</h2>
      <p>
        请求内容经服务和上游供应商处理，请勿提交未获授权的敏感信息。本站默认不保存对话正文。账号、账务、审计数据用于履约与核查，请求明细保存
        30 天。会话使用必要 Cookie。请妥善保管 API 密钥。
      </p>
      <h2>购买、申诉与隐私联系</h2>
      <p>{info?.settings.purchase || "请联系向您发放兑换码的管理员。"}</p>
      <a className="action" href="/">
        返回首页
      </a>
    </main>
  );
}

/** 只有三个预先声明的协议会形成试调链接，教程和线上请求共用固定端点。 */
function clientProtocol(name: GuideName): Protocol {
  return name === "Claude Code"
    ? "messages"
    : name === "OpenCode"
      ? "chat"
      : "responses";
}

/** 使用固定的目录顺序，在独立的静态教程间也能识别当前客户端。窄屏下目录排列到正文上方。 */
function GuidePage({
  path,
  info,
  origin,
}: {
  path: PublicPath;
  info?: PublicInfo;
  origin: string;
}) {
  const current = guides.find((item) => item.path === path);
  const { selected, picker, suffix, limit } = useGuideModel(info, true);
  const links = [
    { path: "/guide/", name: "快速开始", icon: Zap },
    ...guides.map((item) => ({ ...item, icon: guideIcons[item.name] })),
  ];
  return (
    <main className="site docs">
      <div className="docsHeader">
        <BookOpen size={20} />
        <strong>接入指南</strong>
        <a href="/app/#keys" className="action">
          <KeyRound size={16} />
          管理密钥
        </a>
      </div>
      <div className="docsLayout">
        <nav className="docsNav" aria-label="客户端教程">
          {links.map(({ path: url, name, icon: Icon }) => (
            <a
              key={url}
              href={url + suffix}
              aria-current={path === url ? "page" : undefined}
            >
              {path === url && (
                <span className="docsMarker" aria-hidden="true" />
              )}
              <Icon size={17} />
              {name}
            </a>
          ))}
        </nav>
        {current ? (
          <article className="subpage tutorial">
            <div className="crumbs">
              <a className="crumb" href={"/guide/" + suffix}>
                接入指南
              </a>
              <ChevronRight size={14} />
              {current.name}
            </div>
            <h1>{pages[path].title}</h1>
            <p>
              {current.blurb}{" "}
              <code>POST {protocols[clientProtocol(current.name)].path}</code>
            </p>
            <h2>1. 准备密钥和模型</h2>
            <p>
              在 <a href="/app/#keys">控制台</a> 创建 API 密钥。
              {current.name !== "CC Switch" && (
                <>
                  把它设置为本机环境变量 <code>TRANSFERSTATION_API_KEY</code>。
                </>
              )}
              请从 <a href="/prices/">模型价格</a>{" "}
              页面选择已开放的模型，替换示例中的模型名。使用自动比价密钥时，请先在
              <a href="/app/#providers">商家市场</a>
              订阅支持相应模型的商家。实际调用将消耗余额。
            </p>
            <h2>2. 配置 {current.name}</h2>
            <p>{current.setup}</p>
            {picker}
            <ClientExample
              name={current.name}
              origin={origin}
              selected={selected}
              limit={limit}
            />
            <h2>3. 验证调用</h2>
            <p>{current.check}</p>
            <a className="action" href="/app/#requests">
              查看使用记录
              <ArrowRight size={16} />
            </a>
            {selected && (
              <a
                className="action"
                href={
                  "/app/#playground?model=" +
                  encodeURIComponent(selected) +
                  "&protocol=" +
                  clientProtocol(current.name)
                }
              >
                在线试调 <ArrowRight size={16} />
              </a>
            )}
          </article>
        ) : (
          <article className="subpage startGuide">
            <h1>快速开始</h1>
            <p>选择你的客户端，按对应教程配置 API 地址、密钥和模型。</p>
            <Endpoint origin={origin} />
            {picker}
            <h2>开始前的准备</h2>
            <ol className="steps">
              <li>
                <a href="/app/#register">注册账号</a>{" "}
                并验证邮箱，在充值中心兑换余额。
              </li>
              <li>
                在 <a href="/app/#keys">API 密钥</a>{" "}
                中创建客户密钥并立即保存。不要将密钥提交到代码仓库。
              </li>
              <li>
                查看 <a href="/prices/">模型价格</a>
                ，选用已开放的模型。需要自动比价时，先前往
                <a href="/app/#providers">商家市场</a>
                订阅可信商家，再到密钥的「模型权限」开启跨商家自动比价。可按模型限定商家和单价，并为密钥设置单次预留上限。
              </li>
            </ol>
            <h2>可用接口</h2>
            <p>
              使用 <code>Authorization: Bearer $TRANSFERSTATION_API_KEY</code>
              。Messages 和模型目录也可单独使用 <code>x-api-key</code>
              ，请勿同时提交两种凭据。
            </p>
            <dl className="endpoints">
              <div>
                <dt>GET /v1/models</dt>
                <dd>查询当前可用模型</dd>
              </div>
              <div>
                <dt>POST /v1/responses</dt>
                <dd>普通响应、流式输出和本地工具调用</dd>
              </div>
              <div>
                <dt>POST /v1/messages</dt>
                <dd>Claude Code、Anthropic SDK</dd>
              </div>
              <div>
                <dt>POST /v1/chat/completions</dt>
                <dd>OpenCode 与 OpenAI 兼容客户端</dd>
              </div>
              <div>
                <dt>POST /v1/responses/compact</dt>
                <dd>远程压缩，仅支持标有 Compact 的模型</dd>
              </div>
            </dl>
            <p>
              三种入口都可使用文本、流式输出和本地函数工具。续聊编号、签名思考等专有状态需要相应原生线路。无法完整转换的请求会在预扣前拒绝。
            </p>
          </article>
        )}
      </div>
    </main>
  );
}

/** 价目表来自公开接口，静态示例只使用 Token 数演示算法，避免硬编码或虚构售价。 */
function Pricing({ info, failed }: { info?: PublicInfo; failed: boolean }) {
  return (
    <main className="site subpage">
      <Prices standalone info={info} failed={failed} />
      <div className="explain">
        <h2>一次请求怎么算钱？</h2>
        <p>
          输入总量已经包含缓存命中的部分。先从输入中扣除命中量，再分别计算未缓存输入、缓存输入和输出费用。
        </p>
        <p>
          例如，输入 1,000 个 Token，其中 800 个命中缓存，输出 100
          个。本次费用按以下方式计算。
        </p>
        <div className="formula">
          （200 × 未缓存输入单价 + 800 × 缓存输入单价 + 100 × 输出单价）÷
          1,000,000
        </div>
        <p>
          每次请求只在合计后向上取整至 0.000001
          元。断线或主动取消时，如已收到可信用量，仍按实结算。
        </p>
        <a className="action primary" href="/guide/">
          查看接入指南
          <ArrowRight size={16} />
        </a>
      </div>
    </main>
  );
}

const nav = [
  ["/", "首页"],
  ["/models/", "模型广场"],
  ["/prices/", "模型价格"],
  ["/guide/", "接入指南"],
] as const;
const services: Record<string, string> = {
  recent: "过去 15 分钟有成功调用",
  unknown: "近 15 分钟暂无成功记录",
  paused: "服务暂停",
  unlisted: "模型暂未开放",
};

/** 浏览器在等待广场脚本前并行读取目录和登录状态。立刻接住网络错误，避免脚本较慢时遗漏拒绝。
 * 只有广场需要商家零售价和本地线路状态。登录查询结果只保留布尔值，不传递用户资料。
 */
export function preparePublic(path: PublicPath) {
  const controller = new AbortController();
  const { signal } = controller;
  const catalog = api<PublicInfo>(
    path === "/models/" ? "public?showcase=1" : "public",
    undefined,
    signal,
  ).catch(() => undefined);
  const logged = api("me", undefined, signal).then(
    () => true,
    () => false,
  );
  return { controller, catalog, logged };
}

/** 静态 HTML 和浏览器首次渲染都不包含实时报价。挂载后接收本次页面请求，卸载后丢弃迟到的结果。 */
export function PublicSite({
  path,
  site,
  origin,
  request,
  Showcase,
}: {
  path: PublicPath;
  site: string;
  origin: string;
  request?: ReturnType<typeof preparePublic>;
  Showcase?: typeof import("./showcase").Showcase;
}) {
  const [info, setInfo] = useState<PublicInfo>();
  const [logged, setLogged] = useState(false),
    [failed, setFailed] = useState(false);
  const { dark, flip } = useTheme();
  const [base, setBase] = useState(origin);
  useEffect(() => {
    if (!request) return;
    const { controller, catalog, logged } = request;
    setBase(location.origin);
    catalog.then((pub) => {
      if (controller.signal.aborted) return;
      if (!pub) return setFailed(true);
      setInfo(pub);
      document.title = pages[path].title + " | " + pub.settings.site;
    });
    logged.then((active) => {
      if (!controller.signal.aborted) setLogged(active);
    });
    return () => controller.abort();
  }, [path, request]);
  return (
    <div className="publicSite">
      <header className="header">
        <div className="site">
          <Brand site={info?.settings.site || site} />
          <nav aria-label="主导航">
            {nav.map(([url, title]) => {
              const active =
                url === path || (url === "/guide/" && path.startsWith(url));
              return (
                <a
                  key={url}
                  href={url}
                  aria-current={active ? "page" : undefined}
                >
                  {active && <span className="navMarker" aria-hidden="true" />}
                  {title}
                </a>
              );
            })}
          </nav>
          <div className="actions">
            <button
              className="plain"
              type="button"
              aria-label="切换主题"
              onClick={flip}
            >
              {dark ? <Sun size={18} /> : <Moon size={18} />}
            </button>
            {logged ? (
              <a href="/app/#overview" className="action primary">
                控制台
              </a>
            ) : (
              <>
                <a className="plain" href="/app/#login">
                  登录
                </a>
                <a className="action primary" href="/app/#register">
                  注册
                </a>
              </>
            )}
          </div>
        </div>
      </header>
      {path === "/" ? (
        <Home info={info} logged={logged} origin={base} failed={failed} />
      ) : path === "/models/" ? (
        <main className="site modelMarket">
          {Showcase ? (
            <Showcase info={info} failed={failed} />
          ) : (
            <section className="subpage">
              <h1>模型广场</h1>
              <p role="alert">未能加载模型广场，请检查网络后重试。</p>
              <button
                className="action"
                type="button"
                onClick={() => location.reload()}
              >
                重新加载
              </button>
            </section>
          )}
        </main>
      ) : path === "/terms/" ? (
        <Terms info={info} />
      ) : path === "/prices/" ? (
        <Pricing info={info} failed={failed} />
      ) : (
        <GuidePage path={path} origin={base} info={info} />
      )}
      <footer className="site">
        <b>{info?.settings.site || site}</b>
        <span>{info && services[info.settings.service]}</span>
        <a href="/terms/">
          使用条款与隐私 <ChevronRight size={14} />
        </a>
      </footer>
    </div>
  );
}
