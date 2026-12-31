/** 未读标记随会话一起到达。只有已开启站内提醒的客户，才在可见页面轻量复查。
 * 提醒页直接使用收件箱回执，避免轮询把刚保存的状态改回旧值。未显示报价内容时不加载收件箱模块。
 */
import { useEffect, useState } from "react";
import { timedApi, type Profile } from "./api";

/** 后端只返回当前会话的开关与未读标记，不包含通知正文。 */
export interface AlertStatus {
  alerts_enabled: boolean;
  alerts_unread: boolean;
}

/** 会话刷新会重新核对标记。定时读取失败保留上次状态，销毁后取消请求并移除定时器。 */
export function useAlertBadge(user: Profile["user"], watch: boolean) {
  const [state, setState] = useState<AlertStatus>({
    alerts_enabled: !!user.alerts_enabled,
    alerts_unread: !!user.alerts_unread,
  });
  useEffect(() => {
    setState({
      alerts_enabled: !!user.alerts_enabled,
      alerts_unread: !!user.alerts_unread,
    });
  }, [user]);
  useEffect(() => {
    if (!state.alerts_enabled || !watch) return;
    const controller = new AbortController();
    const timer = window.setInterval(async () => {
      if (document.visibilityState !== "visible") return;
      try {
        const flags = await timedApi<AlertStatus>(
          "price-alerts/status",
          undefined,
          controller.signal,
        );
        if (
          !controller.signal.aborted &&
          typeof flags.alerts_enabled === "boolean" &&
          typeof flags.alerts_unread === "boolean"
        )
          setState(flags);
      } catch {
        // 被动复查不打断用户当前操作。下一次定时读取或手动刷新重新核对。
      }
    }, 60_000);
    return () => {
      window.clearInterval(timer);
      controller.abort();
    };
  }, [state.alerts_enabled, watch]);
  return [state.alerts_enabled && state.alerts_unread, setState] as const;
}
