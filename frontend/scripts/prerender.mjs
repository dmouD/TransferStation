// 从构建环境或项目根目录配置读取公开站点信息，禁止把完整环境对象注入浏览器。
import { mkdir, readFile, writeFile } from "node:fs/promises";
import { dirname, join } from "node:path";
import { createServer, loadEnv } from "vite";
const env = loadEnv("production", "..", ["PUBLIC_ORIGIN", "PUBLIC_SITE_NAME"]);
const base = new URL(env.PUBLIC_ORIGIN || "https://api.dcloud9.top");
if (
  (base.protocol !== "https:" &&
    !(
      base.protocol === "http:" &&
      ["localhost", "127.0.0.1"].includes(base.hostname)
    )) ||
  base.username ||
  base.password ||
  base.search ||
  base.hash ||
  base.pathname !== "/"
) {
  throw new Error(
    "PUBLIC_ORIGIN 应为 HTTPS 站点源或本机开发地址，不可包含用户、路径或查询参数",
  );
}
const site = env.PUBLIC_SITE_NAME?.trim() || "TransferStation";
// Vite 的服务端模块加载器直接复用 TSX，无需启动 HTTP 监听或运行真实浏览器。
const loader = await createServer({
  configFile: false,
  appType: "custom",
  server: { middlewareMode: true, hmr: false, watch: null },
  optimizeDeps: { noDiscovery: true },
});
try {
  const { renderPages } = await loader.ssrLoadModule("/src/prerender.tsx");
  // 两个入口都由 Vite 注入对应的脚本、样式和预加载链接，不能从公开模板复制账户壳。
  const templates = {
    site: await readFile("dist/index.html", "utf8"),
    account: await readFile("dist/app/index.html", "utf8"),
  };
  for (const [name, html] of renderPages(templates, base.origin, site)) {
    const path = join("dist", name);
    await mkdir(dirname(path), { recursive: true });
    await writeFile(path, html);
  }
} finally {
  await loader.close();
}
