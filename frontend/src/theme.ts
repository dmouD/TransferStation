/** 公开页与账户入口共享外观偏好。隐私模式禁用本地存储时，仍允许在当前页面切换主题。 */
import { useEffect, useState } from "react";

/** 首次渲染统一使用浅色图标，挂载后再读取实际主题，确保客户端和静态 HTML 一致。 */
export function useTheme() {
  const [dark, setDark] = useState(false);
  useEffect(
    () => setDark(document.documentElement.dataset.theme === "dark"),
    [],
  );
  function flip() {
    const value = dark ? "light" : "dark";
    document.documentElement.dataset.theme = value;
    setDark(!dark);
    try {
      localStorage.setItem("theme", value);
    } catch {
      // 无法持久化不影响当前页面的主题与表单状态。
    }
  }
  return { dark, flip };
}
