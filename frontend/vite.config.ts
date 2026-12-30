// 开发服务器只接受本机连接。隔离测试可切换本机端口，代理主机始终固定。
import { defineConfig } from "vite";
import react from "@vitejs/plugin-react";
const backend = "http://127.0.0.1:" + (process.env.TS_API_PORT || 8210);
export default defineConfig({
  plugins: [react()],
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
