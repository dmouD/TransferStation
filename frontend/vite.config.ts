// 开发服务器只接受本机连接。隔离测试可切换本机端口，代理主机始终固定。
import { defineConfig, type Connect } from "vite";
import react from "@vitejs/plugin-react";
import { pages } from "./src/pages.ts";
const backend = "http://127.0.0.1:" + (process.env.TS_API_PORT || 8210);
const paths = new Set([...Object.keys(pages), "/app/"]);

/** 开发和预览只为已知页面补斜杠，保留查询串。其余请求由 Vite 正常代理或返回 404。 */
const redirectPages: Connect.NextHandleFunction = (req, res, next) => {
  const url = req.url || "/";
  const path = url.split("?")[0];
  if (path && paths.has(path + "/")) {
    res.writeHead(308, { Location: path + "/" + url.slice(path.length) });
    res.end();
    return;
  }
  next();
};
export default defineConfig({
  appType: "mpa",
  // 开发期公开页面共用首页模板，账户中心保留独立入口。生产预览直接读取各页 HTML。
  plugins: [
    react(),
    {
      name: "station-public-pages",
      configurePreviewServer(server) {
        server.middlewares.use(redirectPages);
      },
      configureServer(server) {
        server.middlewares.use(redirectPages);
        server.middlewares.use((req, _res, next) => {
          const pathname = (req.url || "/").split("?")[0];
          if (paths.has(pathname) && pathname !== "/app/")
            req.url = "/index.html";
          next();
        });
      },
    },
  ],
  server: {
    host: "127.0.0.1",
    port: Number(process.env.TS_WEB_PORT || 5321),
    strictPort: true,
    proxy: { "/api": backend, "/v1": backend },
  },
  // 由路由的实际依赖拆分 Ant Design 及底层控件，避免登录、查看余额时下载完整的表单。
  build: {
    rolldownOptions: {
      // 交给 Vite 分别生成预加载清单。已登录工作区不需要执行公开首页和模型广场代码。
      input: { site: "index.html", account: "app/index.html" },
      output: {
        codeSplitting: {
          groups: [
            {
              name: "react",
              test: /node_modules\/(react-dom|react|scheduler)\//,
              priority: 20,
            },
            // 多个页面共用的图标、主题与复制控件合并一次，避免每个小图标独占一个网络请求。
            {
              name: "ui",
              test: /node_modules\/lucide-react\/|\/src\/(?:theme|brand|copy|protocols)\.tsx?$/,
              minShareCount: 2,
              includeDependenciesRecursively: false,
            },
            // 公开页直接加载配置教程和价目表。工作区仅在进入相应页面或预热菜单时读取，
            // 试算器由商家市场共用，不能反过来带入全部教程。
            {
              name: "catalog",
              test: /\/src\/(?:prices|guide|pages)\.tsx?$/,
              includeDependenciesRecursively: false,
            },
          ],
        },
      },
    },
  },
});
