/** 运营页的全局和商家连接检测共用只读目录请求，结果只存在于发起检测的工作区。 */
import { useLayoutEffect, useRef, useState } from "react";
import { App, Button, Modal } from "antd";
import { api } from "./api";
import type { Provider } from "./merchant";

/** 同一页仅允许一次目录检测。离页或身份变化时同步取消旧请求，弹窗随所属组件一并销毁。
 * checking 为商家编号，空字符串表示检测全局通道，undefined 表示空闲。
 */
export function useUpstreamCheck() {
  const { message } = App.useApp();
  const pending = useRef<AbortController | null>(null);
  const [checking, setChecking] = useState<string>();
  const [result, setResult] = useState<{ title: string; content: string }>();
  useLayoutEffect(() => () => pending.current?.abort(), []);

  /** 提交给控制台的只有可选商家编号，所有线路和凭据均由服务端选择。 */
  async function verify(provider?: Pick<Provider, "id" | "name">) {
    if (pending.current) return;
    const controller = new AbortController();
    pending.current = controller;
    setChecking(provider?.id ?? "");
    try {
      const { models } = await api<{ models: string[] }>(
        "admin/health",
        provider ? { provider: provider.id } : {},
        controller.signal,
      );
      if (controller.signal.aborted) return;
      setResult({
        title: provider ? provider.name + " · 上游可用模型" : "上游连接成功",
        content:
          models.join("、") ||
          (provider
            ? "目录为空，请检查该商家的线路和模型授权。"
            : "暂无可用模型"),
      });
    } catch (e) {
      if (!controller.signal.aborted) message.error((e as Error).message);
    } finally {
      pending.current = null;
      if (!controller.signal.aborted) setChecking(undefined);
    }
  }

  const close = () => setResult(undefined);
  const directory = result && (
    <Modal
      open
      title={result.title}
      onCancel={close}
      footer={
        <Button type="primary" onClick={close}>
          关闭
        </Button>
      }
    >
      {result.content}
    </Modal>
  );
  return { checking, verify, directory };
}
