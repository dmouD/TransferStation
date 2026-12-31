/** 账户壳加载时并行读取公开目录和同源会话。仅在 /app/ 入口调用，不预取任何写操作。 */
import { api, type Profile, type PublicInfo } from "./api";

/** 登录前 /me 正常返回 401。网络错误或服务故障不能据此判断登录已失效，
 * 否则创建密钥后紧接着的刷新可能销毁正在显示的一次性明文。
 */
function readAccount() {
  const controller = new AbortController();
  const { signal } = controller;
  const profile = api<Profile>("me", undefined, signal).catch((error) =>
    error?.status === 401 ? null : undefined,
  );
  // 在下载组件前就接住失败，避免较慢的脚本到达前先触发未处理的 Promise 拒绝。
  const result = Promise.all([
    api<PublicInfo>("public", undefined, signal).catch(() => undefined),
    profile,
  ]);
  return { controller, result };
}

/** 首次读取只交接给账户组件一次。之后每次刷新都重新发起 GET，
 * 不在模块全局、浏览器存储或已注销的会话里保留旧的个人资料。
 */
export function prepareAccount() {
  let pending: ReturnType<typeof readAccount> | undefined = readAccount();
  return () => {
    const current = pending ?? readAccount();
    pending = undefined;
    return current;
  };
}
