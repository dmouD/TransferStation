/** 首屏绘制前恢复主题，跨文档导航时避免先显示浅色页面。独立同源脚本兼容部署时的 CSP。 */
try {
  if (localStorage.getItem("theme") === "dark")
    document.documentElement.dataset.theme = "dark";
} catch {
  // 浏览器禁用本地存储时保持默认主题，页面内仍可手动切换。
}
