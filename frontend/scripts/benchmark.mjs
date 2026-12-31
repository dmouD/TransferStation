/** 比较生产构建的账户概览冷启动。在 frontend 运行 node scripts/benchmark.mjs [旧目录] dist。
 * 仅加载本机可信的构建，拦截全部浏览器网络请求，用相同的虚构会话和延迟测量各版本。
 * 每次新建浏览器上下文，不使用开发服务或实际账户。结果用于相对比较，不代表生产延迟。
 */
import { chromium } from "@playwright/test";
import { readdir, readFile } from "node:fs/promises";
import { resolve } from "node:path";
import { setTimeout as delay } from "node:timers/promises";
import { gzipSync } from "node:zlib";

const origin = "https://benchmark.invalid";
const api = new Map([
  ["/api/public", { settings: { site: "TransferStation" }, prices: [] }],
  [
    "/api/me",
    {
      user: {
        id: 1,
        email: "demo@example.test",
        admin: false,
        balance: 0,
        held: 0,
        low_balance: 0,
        rpm: 20,
        concurrency: 2,
      },
      stats: [{ day: "05-01", calls: 0, tokens: 0, fee: 0, cached: 0 }],
    },
  ],
  ["/api/data/requests", { items: [], more: false }],
]);
const types = {
  html: "text/html",
  js: "text/javascript",
  css: "text/css",
  svg: "image/svg+xml",
};

/** 只将工作区 HTML 和静态资源预先读入内存。文件读取和压缩成本不计入浏览器耗时。 */
async function loadBuild(dir) {
  const assets = await readdir(resolve(dir, "assets"));
  const files = new Map();
  for (const name of [
    "app/index.html",
    "mark.svg",
    "theme-init.js",
    ...assets.map((s) => "assets/" + s),
  ]) {
    const kind = name.split(".").at(-1);
    if (!Object.hasOwn(types, kind)) continue;
    const body = await readFile(resolve(dir, name));
    const path = name === "app/index.html" ? "/app/" : "/" + name;
    files.set(path, {
      body,
      contentType: types[kind] + "; charset=utf-8",
      bytes: kind === "js" ? gzipSync(body).length : 0,
    });
  }
  return { dir, files, samples: [] };
}

/** 会话起点和数据卡出现时刻都用导航时钟，避免把自动化脚本的等待间隔算进冷启动。
 * 脚本体积另等调用明细加载结束再统计，防止漏算概览底部的延迟模块。
 */
async function observe(browser, files) {
  const page = await browser.newPage({
    reducedMotion: "reduce",
    serviceWorkers: "block",
  });
  page.setDefaultTimeout(8000);
  let bytes = 0;
  try {
    await page.route("**/*", async (route) => {
      const req = route.request();
      const url = new URL(req.url());
      if (url.origin !== origin || req.method() !== "GET") return route.abort();
      if (api.has(url.pathname)) {
        await delay(100);
        return route.fulfill({ json: api.get(url.pathname) });
      }
      const file = files.get(url.pathname);
      if (!file) return route.abort();
      bytes += file.bytes;
      await delay(25);
      return route.fulfill({ body: file.body, contentType: file.contentType });
    });
    await page.addInitScript(() => {
      const observer = new MutationObserver(() => {
        if (!document.querySelector(".stats")) return;
        observer.disconnect();
        requestAnimationFrame(() => performance.mark("overview"));
      });
      observer.observe(document, { childList: true, subtree: true });
    });
    const detail = page.waitForResponse(
      (res) => new URL(res.url()).pathname === "/api/data/requests",
    );
    await Promise.all([page.goto(origin + "/app/#overview"), detail]);
    await page.waitForFunction(
      () => performance.getEntriesByName("overview").length,
    );
    const [me, ready] = await page.evaluate(() => [
      performance.getEntriesByName(location.origin + "/api/me")[0].startTime,
      performance.getEntriesByName("overview")[0].startTime,
    ]);
    return [me, ready, bytes];
  } finally {
    await page.close();
  }
}

const dirs = process.argv.slice(2);
const builds = await Promise.all(
  (dirs.length ? dirs : ["dist"]).map(loadBuild),
);
const browser = await chromium.launch();
try {
  console.log(
    "Chromium",
    browser.version(),
    "· 静态资源 25 ms · 接口 100 ms · 9 次冷启动中位数",
  );
  // 先各自预热一次浏览器进程，随后轮换版本顺序。每个样本仍对应独立且无缓存的页面。
  for (let i = 0; i <= 9; i++) {
    for (const build of builds) {
      const values = await observe(browser, build.files);
      if (i) build.samples.push(values);
    }
    builds.push(builds.shift());
  }
  for (const { dir, samples } of builds) {
    const medians = samples[0].map((_, n) =>
      Math.round(samples.map((s) => s[n]).sort((a, b) => a - b)[4]),
    );
    console.log(
      dir,
      "· 会话请求开始 (ms) / 数据卡出现 (ms) / 概览 JS (gzip 字节)",
      medians,
    );
  }
} finally {
  await browser.close();
}
