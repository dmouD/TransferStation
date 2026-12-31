/** 按需加载账户页面。预热只下载静态模块，读取业务数据必须等用户真正进入页面。 */
import { useEffect, useState, type ComponentType } from "react";

/** 版本切换或离线时允许手动刷新当前地址。禁止自动刷新或重放表单提交。 */
function LoadError() {
  return (
    <div className="loadError" role="alert">
      页面资源未能加载
      <button type="button" onClick={() => location.reload()}>
        重新加载
      </button>
    </div>
  );
}

/** 导航悬停、键盘聚焦及实际渲染共享同一次模块加载。只缓存组件类型，无组件实例或表单数据。
 * 模块就绪后直接渲染，避免连续的 Suspense 边界各自延迟一次内容切换。
 */
export function deferredView<Props extends object>(
  load: () => Promise<ComponentType<Props>>,
  Loading: ComponentType<Props>,
) {
  let ready: ComponentType<Props> | undefined;
  let pending: Promise<void> | undefined;
  /** 预热失败时释放等待中的任务，让真正进入页面时仍有机会加载。 */
  function preload() {
    return (pending ??= load().then(
      (view) => {
        ready = view;
      },
      () => {
        pending = undefined;
      },
    ));
  }
  /** 首次就绪后保持组件标识稳定，避免外观或账户资料变化时重建页面状态。 */
  function Deferred(props: Props) {
    const [View, show] = useState(() => ready);
    useEffect(() => {
      if (View) return;
      let active = true;
      // 动态导入不能中断。切页后只保留静态代码，不能回到旧页面或触发旧页面的查询。
      void preload().then(() => {
        if (active) show(() => ready ?? LoadError);
      });
      return () => {
        active = false;
      };
    }, [View]);
    return View ? <View {...props} /> : <Loading {...props} />;
  }
  return Object.assign(Deferred, { preload });
}

/** 入口和登录表单都可独立加载。两次等待复用同一提示，避免空白页。 */
export function AccountLoading() {
  return (
    <div role="status" className="accountLoading">
      <img src="/mark.svg" width="36" height="36" alt="" />
      正在载入账户…
    </div>
  );
}
