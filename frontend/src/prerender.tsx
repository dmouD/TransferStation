/** 仅在构建机执行。正文与导航使用浏览器同一组件，元数据通过 React 安全转义。 */
import { renderToStaticMarkup, renderToString } from "react-dom/server";
import { PublicSite } from "./public";
import { pages, type PublicPath } from "./pages";
import { Showcase } from "./showcase";

/** 从静态 HTML 模板生成公开页、不可索引的账户壳及搜索引擎发现文件。 */
export function renderPages(
  templates: { site: string; account: string },
  origin: string,
  site: string,
) {
  const output = new Map<string, string>();
  const urls: string[] = [];
  const titleSlot = "<title>TransferStation</title>";
  const contentSlot = '<div id="root"></div>';
  if (
    Object.values(templates).some(
      (html) => !html.includes(titleSlot) || !html.includes(contentSlot),
    )
  )
    throw new Error("入口 HTML 缺少标题或根节点");
  for (const path of Object.keys(pages) as PublicPath[]) {
    const page = pages[path],
      title = page.title + " | " + site,
      url = origin + path;
    urls.push(url);
    // 结构化数据只描述公开站点、页面和实际导航层次，绝不在构建时固化动态价格与用户数据。
    const type =
      path === "/guide/" || path === "/models/"
        ? "CollectionPage"
        : path.startsWith("/guide/")
          ? "TechArticle"
          : "WebPage";
    const schema = {
      "@context": "https://schema.org",
      "@type": type,
      url,
      name: title,
      headline: page.title,
      inLanguage: "zh-CN",
      description: page.description,
      isPartOf: { "@type": "WebSite", name: site, url: origin + "/" },
      // 教程与可见的“接入指南 → 客户端”导航一致，搜索结果可据此还原上级目录。
      ...(type === "TechArticle" && {
        image: origin + "/share.png",
        mainEntityOfPage: {
          "@type": "WebPage",
          "@id": url,
          breadcrumb: {
            "@type": "BreadcrumbList",
            itemListElement: [
              {
                "@type": "ListItem",
                position: 1,
                name: "接入指南",
                item: origin + "/guide/",
              },
              { "@type": "ListItem", position: 2, name: page.title, item: url },
            ],
          },
        },
      }),
    };
    const head = renderToStaticMarkup(
      <>
        <title>{title}</title>
        <meta name="description" content={page.description} />
        <link rel="canonical" href={url} />
        <meta property="og:title" content={title} />
        <meta property="og:description" content={page.description} />
        <meta property="og:url" content={url} />
        <meta property="og:locale" content="zh_CN" />
        <meta
          property="og:type"
          content={type === "TechArticle" ? "article" : "website"}
        />
        <meta property="og:site_name" content={site} />
        <meta property="og:image" content={origin + "/share.png"} />
        <meta property="og:image:width" content="1200" />
        <meta property="og:image:height" content="630" />
        <meta
          property="og:image:alt"
          content="一个密钥，接入 Codex 和 Responses API"
        />
        <meta name="twitter:card" content="summary_large_image" />
        <meta name="twitter:title" content={title} />
        <meta name="twitter:description" content={page.description} />
        <meta name="twitter:image" content={origin + "/share.png"} />
        <script
          type="application/ld+json"
          dangerouslySetInnerHTML={{
            __html: JSON.stringify(schema).replaceAll("<", "\\u003c"),
          }}
        />
      </>,
    );
    const content = renderToString(
      <PublicSite
        site={site}
        origin={origin}
        path={path}
        Showcase={Showcase}
      />,
    );
    output.set(
      path.slice(1) + "index.html",
      templates.site
        .replace(titleSlot, () => head)
        .replace(contentSlot, () => '<div id="root">' + content + "</div>"),
    );
  }
  output.set(
    "app/index.html",
    templates.account.replace(titleSlot, () =>
      renderToStaticMarkup(<title>{"账户中心 | " + site}</title>),
    ),
  );
  output.set(
    "sitemap.xml",
    '<?xml version="1.0" encoding="UTF-8"?>\n<urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">\n' +
      urls.map((url) => "<url><loc>" + url + "</loc></url>").join("\n") +
      "\n</urlset>\n",
  );
  // 仅精确放行首页和模型广场使用的两种公开查询，继续允许抓取 /app/ 的 noindex 声明。
  // 其他查询参数和路径仍匹配 /api/ 禁止规则，鉴权和用户隔离完全由后端负责。
  output.set(
    "robots.txt",
    "User-agent: *\nAllow: /api/public$\nAllow: /api/public?showcase=1$\nDisallow: /api/\nDisallow: /v1/\nSitemap: " +
      origin +
      "/sitemap.xml\n",
  );
  return output;
}
