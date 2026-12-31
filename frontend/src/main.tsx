/** 公开页面复用构建期 HTML。账户功能独立加载，公开访问不下载运营后台和表单依赖。 */
import { createRoot, hydrateRoot } from "react-dom/client";
import { PublicSite } from "./public";
import { pages, type PublicPath } from "./pages";
import { initTheme } from "./theme";
import "./styles.css";

const root = document.getElementById("root")!;
const path = location.pathname.replace(/(?:\/index\.html|\/+)?$/, "/");

/** 旧版使用首页哈希路由。仅识别项目内已知名称，未知片段仍由浏览器作普通页内定位。 */
function legacy() {
  const hash = location.hash.slice(1);
  if (!hash) return false;
  const destinations: Record<string, string> = {
    home: "/",
    guide: "/guide/",
    prices: "/prices/",
    terms: "/terms/",
  };
  if (Object.hasOwn(destinations, hash)) {
    location.replace(destinations[hash]);
    return true;
  }
  if (
    /^((login|register|reset|overview|keys|topups|requests|ledger|models|docs|profile)|admin\/[a-z]+)$/.test(
      hash,
    )
  ) {
    location.replace("/app/#" + hash);
    return true;
  }
  return false;
}

initTheme();
if (path === "/app/") {
  void import("./app");
} else if (!legacy()) {
  window.addEventListener("hashchange", legacy);
  if (Object.hasOwn(pages, path)) {
    const canonical = document.querySelector<HTMLLinkElement>(
      'link[rel="canonical"]',
    );
    const site =
      document.querySelector<HTMLMetaElement>('meta[property="og:site_name"]')
        ?.content || "TransferStation";
    const view = (
      <PublicSite
        path={path as PublicPath}
        origin={canonical ? new URL(canonical.href).origin : location.origin}
        site={site}
      />
    );
    if (
      root.hasChildNodes() &&
      canonical &&
      new URL(canonical.href).pathname === path
    )
      hydrateRoot(root, view);
    else createRoot(root).render(view);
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
