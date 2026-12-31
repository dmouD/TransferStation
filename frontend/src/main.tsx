/** 公开页面复用构建期 HTML。历史账户书签转交独立的 /app/ 入口，保留完整哈希参数。 */
import { createRoot, hydrateRoot } from "react-dom/client";
import { preparePublic, PublicSite } from "./public";
import { pages, type PublicPath } from "./pages";
import "./styles.css";
import "./prices.css";
import "./motion.css";
// 即使脚本未到达，预渲染的广场标题、导航和无脚本提示也应保持原有布局。
import "./showcase.css";

const root = document.getElementById("root")!;
const path = location.pathname.replace(/(?:\/index\.html|\/+)?$/, "/");

/** 旧版使用首页哈希路由。仅识别项目内已知名称，未知片段仍由浏览器作普通页内定位。 */
function legacy() {
  const hash = location.hash.slice(1);
  if (!hash) return false;
  const destinations: Record<string, string> = {
    home: "/",
    showcase: "/models/",
    guide: "/guide/",
    prices: "/prices/",
    terms: "/terms/",
  };
  if (Object.hasOwn(destinations, hash)) {
    location.replace(destinations[hash]);
    return true;
  }
  if (
    /^(login|register|reset|overview|keys|providers|merchant|alerts|topups|playground|usage|requests|ledger|models|docs|profile|admin\/[a-z]+)$/.test(
      hash.split("?")[0],
    )
  ) {
    location.replace("/app/#" + hash);
    return true;
  }
  return false;
}

/** 已登记的页面才初始化目录与会话请求。广场模块单独加载，首页和教程无需执行筛选逻辑。 */
async function mountPublicPage(path: PublicPath) {
  const canonical = document.querySelector<HTMLLinkElement>(
    'link[rel="canonical"]',
  );
  const site =
    document.querySelector<HTMLMetaElement>('meta[property="og:site_name"]')
      ?.content || "TransferStation";
  // 先发起目录读取。广场脚本到达前保留真实静态页，避免用加载占位替换首屏。
  const request = preparePublic(path);
  const Showcase =
    path === "/models/"
      ? await import("./showcase").then(
          (module) => module.Showcase,
          () => undefined,
        )
      : undefined;
  const view = (
    <PublicSite
      path={path}
      origin={canonical ? new URL(canonical.href).origin : location.origin}
      site={site}
      request={request}
      Showcase={Showcase}
    />
  );
  // 资源加载失败时改用可重试错误页，不能用不同的内容接管预渲染正文。
  if (
    (path !== "/models/" || Showcase) &&
    root.hasChildNodes() &&
    canonical &&
    new URL(canonical.href).pathname === path
  )
    hydrateRoot(root, view);
  else createRoot(root).render(view);
}

if (!legacy()) {
  window.addEventListener("hashchange", legacy);
  if (Object.hasOwn(pages, path)) {
    void mountPublicPage(path as PublicPath);
  } else {
    document.title = "页面不存在";
    createRoot(root).render(
      <main className="site terms">
        <h1>页面不存在</h1>
        <a href="/">返回首页</a>
      </main>,
    );
  }
}
