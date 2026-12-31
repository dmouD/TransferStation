// 浏览器回归只连接回环开发环境。测试期间不保存包含临时密钥或兑换码的截图和追踪文件。
import { defineConfig } from "@playwright/test";
export default defineConfig({
  testDir: "./e2e",
  workers: 1,
  timeout: 60000,
  use: {
    baseURL: "http://127.0.0.1:" + (process.env.TS_WEB_PORT || 5321),
    // 无桌面 Chrome 时可用 Playwright 配套的 Chromium，默认保持原有验收环境。
    channel:
      process.env.TS_BROWSER_CHANNEL === "bundled" ? undefined : "chrome",
    screenshot: "off",
    trace: "off",
  },
});
