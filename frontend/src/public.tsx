/** 对公开页面进行静态渲染并在浏览器补充实时信息。构建过程不读取用户、价格快照和工作空间密钥。 */
import { useEffect, useState } from "react";
import {
  ArrowRight,
  BookOpen,
  Terminal,
  ShieldCheck,
  Activity,
  Sun,
  Moon,
  ChevronRight,
  CodeXml,
  SquareTerminal,
  Workflow,
  Globe,
  KeyRound,
  Zap,
  Braces,
} from "lucide-react";
import { api, type PublicInfo } from "./api";
import { CopyControl } from "./copy";
import { Prices } from "./prices";
import { StackArt } from "./art";
import { Brand } from "./brand";
import { useTheme } from "./theme";
import { pages, guides, type GuideName, type PublicPath } from "./pages";

/** 首页与接入指南共用公开基址，静态文档使用构建域名，接管后与示例一起使用当前域名。 */
function Endpoint({ origin }: { origin: string }) {
  const url = origin + "/v1";
  return (
    <div className="endpoint">
      <Globe size={18} />
      <div>
        <small>API Base URL</small>
        <code>{url}</code>
      </div>
      <CopyControl key={url} text={url} label="复制 API 地址" />
    </div>
  );
}

/** 首页只介绍服务，价格与具体教程通过普通链接访问。 */
function Home({
  info,
  logged,
  origin,
}: {
  info?: PublicInfo;
  logged: boolean;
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
            <Terminal size={16} /> CODEX · RESPONSES API
          </div>
          <h1>
            一个密钥，
            <br />
            接入 <em>Codex</em>
          </h1>
          <p>
            为开发者提供统一的 Responses API 入口。
            <br />
            按量付费，每次调用的用量和费用清晰可查。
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
      <div className="features">
        {[
          [Terminal, "原生 Responses", "流式输出与本地工具调用"],
          [Activity, "透明计费", "区分输入、缓存和输出用量"],
          [ShieldCheck, "额度可控", "独立设置每把密钥的消费上限"],
        ].map(([Icon, x, y]) => {
          const Item = Icon as typeof Terminal;
          return (
            <div key={String(x)}>
              <i>
                <Item size={21} />
              </i>
              <div>
                <b>{String(x)}</b>
                <small>{String(y)}</small>
              </div>
            </div>
          );
        })}
      </div>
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

/** 客户端示例在构建时以公开域名为基准，浏览器中用当前域名和最新可售模型替换占位值。 */
function example(tab: GuideName, origin: string, selected?: string) {
  const url = origin + "/v1",
    model = selected || "MODEL_ID";
  const snippets: Record<GuideName, string> = {
    Codex: [
      'model_provider = "station"',
      'model = "' + model + '"',
      "",
      "[model_providers.station]",
      'name = "TransferStation"',
      'base_url = "' + url + '"',
      'env_key = "OPENAI_API_KEY"',
      'wire_api = "responses"',
      "supports_websockets = false",
      "request_max_retries = 0",
      "stream_max_retries = 0",
    ].join("\n"),
    "CC Switch": [
      "客户端    Codex",
      "类型      自定义供应商",
      "API 地址  " + url,
      "协议      Responses",
      "模型      " + model,
      "认证      API Key（填入客户密钥）",
      "WebSocket 关闭",
    ].join("\n"),
    "Python SDK": [
      "from openai import OpenAI",
      "",
      'client = OpenAI(base_url="' + url + '", max_retries=0)',
      "response = client.responses.create(",
      '    model="' + model + '", input="Hello"',
      ")",
      "print(response.output_text)",
    ].join("\n"),
    curl: [
      "curl " +
        url +
        '/models -H "Authorization: Bearer $OPENAI_API_KEY"\n\n' +
        "curl -N " +
        url +
        "/responses",
      '-H "Authorization: Bearer $OPENAI_API_KEY"',
      '-H "Content-Type: application/json"',
      "-d '" + JSON.stringify({ model, input: "Hello", stream: true }) + "'",
    ].join(" "),
  };
  return snippets[tab];
}

const icons = {
  Codex: SquareTerminal,
  "CC Switch": Workflow,
  "Python SDK": Braces,
  curl: CodeXml,
};

/** 只接受最新公开目录中的型号，防止把分享链接中的任意参数插入可执行的命令。
 * 指定的模型下架时保留占位符，让用户重新选择，不默默换成另一款计费模型。
 */
function useGuideModel(info?: PublicInfo, share = false) {
  const [requested, setRequested] = useState("");
  useEffect(() => {
    if (share)
      setRequested(new URLSearchParams(location.search).get("model") || "");
  }, [share]);
  const models = info?.prices.map((p) => String(p.model)) ?? [];
  const selected = requested ? models.find((m) => m === requested) : models[0];
  const suffix =
    requested && selected ? "?model=" + encodeURIComponent(selected) : "";
  const picker = models.length ? (
    <label className="guideModel">
      示例模型
      <select
        value={selected || ""}
        onChange={(e) => {
          setRequested(e.target.value);
          if (share) {
            const url = new URL(location.href);
            url.searchParams.set("model", e.target.value);
            history.replaceState(history.state, "", url);
          }
        }}
      >
        {!selected && (
          <option value="" disabled>
            原模型未开放，请重新选择
          </option>
        )}
        {models.map((model) => (
          <option key={model}>{model}</option>
        ))}
      </select>
    </label>
  ) : null;
  return { selected, picker, suffix };
}

/** 复制与展示共用同一字符串。无脚本时保留可读、可选的示例。 */
function Snippet({ text, name }: { text: string; name: GuideName }) {
  return (
    <div className="code">
      <div className="codeHeader">
        <Terminal size={16} />
        {name === "Codex" ? "~/.codex/config.toml" : name}
        <CopyControl key={text} text={text} label="复制示例" />
      </div>
      <pre>
        <code>{text}</code>
      </pre>
    </div>
  );
}

/** 控制台内保留原位切换，公开教程使用真实链接，让每个客户端都有可分享的地址。 */
export function Guide({ info }: { info: PublicInfo }) {
  const [active, setActive] = useState<GuideName>("Codex");
  const { selected, picker, suffix } = useGuideModel(info);
  const guide = guides.find((x) => x.name === active)!;
  return (
    <section id="guide">
      <h2>接入指南</h2>
      <p>
        请先将客户密钥设置为本机环境变量 <code>OPENAI_API_KEY</code>。
      </p>
      {picker}
      <div
        className="clientNav"
        role="group"
        aria-label="客户端"
        style={{ "--client": guides.indexOf(guide) } as React.CSSProperties}
      >
        {guides.map((item) => (
          <button
            key={item.name}
            aria-pressed={active === item.name}
            onClick={() => setActive(item.name)}
          >
            {item.name}
          </button>
        ))}
      </div>
      {/* 保留按钮和焦点，只重建选中的示例，避免切换时沿用旧客户端的复制提示。 */}
      <div className="guideExample" key={active}>
        <p>{guide.setup}</p>
        <Snippet
          name={active}
          text={example(active, location.origin, selected)}
        />
        <p className="note">
          真实测试会消耗余额。<a href={guide.path + suffix}>查看完整教程 →</a>
        </p>
      </div>
    </section>
  );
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
  const { selected, picker, suffix } = useGuideModel(info, true);
  const links = [
    { path: "/guide/", name: "快速开始", icon: Zap },
    ...guides.map((item) => ({ ...item, icon: icons[item.name] })),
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
            <p>{current.blurb}</p>
            <h2>1. 准备密钥和模型</h2>
            <p>
              在 <a href="/app/#keys">控制台</a> 创建 API 密钥。
              {current.name !== "CC Switch" && (
                <>
                  把它设置为本机环境变量 <code>OPENAI_API_KEY</code>。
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
            <Snippet
              name={current.name}
              text={example(current.name, origin, selected)}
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
                href={"/app/#playground?model=" + encodeURIComponent(selected)}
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
              请求头使用 <code>Authorization: Bearer $OPENAI_API_KEY</code>。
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
                <dt>POST /v1/responses/compact</dt>
                <dd>远程压缩，仅支持标有 Compact 的模型</dd>
              </div>
            </dl>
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
  ["/prices/", "模型价格"],
  ["/guide/", "接入指南"],
] as const;
const services: Record<string, string> = {
  recent: "过去 15 分钟有成功调用",
  unknown: "近 15 分钟暂无成功记录",
  paused: "服务暂停",
  unlisted: "模型暂未开放",
};

/** 静态 HTML 与首次浏览器渲染共用页面。当接口离线时保留导航与教程，后台数据只在挂载后获取。 */
export function PublicSite({
  path,
  site,
  origin,
}: {
  path: PublicPath;
  site: string;
  origin: string;
}) {
  const [info, setInfo] = useState<PublicInfo>();
  const [logged, setLogged] = useState(false),
    [failed, setFailed] = useState(false);
  const { dark, flip } = useTheme();
  const [base, setBase] = useState(origin);
  useEffect(() => {
    const controller = new AbortController();
    setBase(location.origin);
    api<PublicInfo>("public", undefined, controller.signal)
      .then((pub) => {
        setInfo(pub);
        document.title = pages[path].title + " | " + pub.settings.site;
      })
      .catch(() => {
        if (!controller.signal.aborted) setFailed(true);
      });
    api("me", undefined, controller.signal)
      .then(() => setLogged(true))
      .catch(() => setLogged(false));
    return () => controller.abort();
  }, [path]);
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
        <Home info={info} logged={logged} origin={base} />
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
