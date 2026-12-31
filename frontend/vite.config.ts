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
  // 开发期将已登记的页面指向同一 TSX 入口；生产预览直接读取独立的 HTML，未知地址返回 404。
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
          if (paths.has(pathname)) req.url = "/index.html";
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
  // 分离更新频率较低的框架与控件库，业务代码发布后浏览器仍可复用它们。
  build: {
    rolldownOptions: {
      output: {
        codeSplitting: {
          groups: [
            {
              name: "react",
              test: /node_modules\/(react-dom|react|scheduler)\//,
              priority: 20,
            },
            {
              name: "controls",
              test: /node_modules\/(@rc-component|rc-|@ant-design)/,
              priority: 10,
            },
            { name: "antd", test: /node_modules\/antd\//, priority: 5 },
          ],
        },
      },
    },
  },
});
