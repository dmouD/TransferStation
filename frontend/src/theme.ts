/** 公开页与账户入口共享外观偏好。隐私模式禁用本地存储时，仍允许在当前页面切换主题。 */
import { useSyncExternalStore } from "react";

/** 首屏脚本已还原根元素属性，账户入口可直接采用它，避免先生成一套相反主题的控件样式。 */
function readTheme() {
  return document.documentElement.dataset.theme === "dark";
}

/** 同页点击与其他标签页发来的偏好更新都只改变主题，不重新挂载表单和工作区。 */
function subscribeTheme(notify: () => void) {
  const sync = (event: StorageEvent) => {
    if (event.key !== "theme") return;
    document.documentElement.dataset.theme =
      event.newValue === "dark" ? "dark" : "light";
    notify();
  };
  window.addEventListener("storage", sync);
  window.addEventListener("station-theme", notify);
  return () => {
    window.removeEventListener("storage", sync);
    window.removeEventListener("station-theme", notify);
  };
}

/** 存储被禁用时仍保留本页外观，账户资料和业务输入不参与主题持久化。 */
function flip() {
  const value = readTheme() ? "light" : "dark";
  document.documentElement.dataset.theme = value;
  window.dispatchEvent(new Event("station-theme"));
  try {
    localStorage.setItem("theme", value);
  } catch {
    // 无法持久化不影响当前页面的主题与表单状态。
  }
}

/** 构建和静态 HTML 接管时共用浅色图标快照，独立客户端入口直接读取浏览器快照。 */
export function useTheme() {
  const dark = useSyncExternalStore(subscribeTheme, readTheme, () => false);
  return { dark, flip };
}
