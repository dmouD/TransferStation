/** 公共 UI。复制按钮只在用户操作时才写剪贴板，敏感值由父组件控制生命周期。 */
import { useState, type ReactNode } from "react";
import { App, Button, Input, Modal } from "antd";
import { Check, Copy, Moon, Sun } from "lucide-react";

/** 品牌链接始终返回公开首页。 */
export function Brand({ site }: { site: string }) {
  return (
    <a className="brand" href="#home">
      <img width="35" height="35" alt="" src="/mark.svg" />
      {site}
    </a>
  );
}
/** 切换主题不影响请求或表单输入。 */
export function ThemeButton({
  dark,
  flip,
}: {
  dark: boolean;
  flip: () => void;
}) {
  return (
    <Button
      type="text"
      aria-label="切换主题"
      onClick={flip}
      icon={dark ? <Sun size={18} /> : <Moon size={18} />}
    />
  );
}
/** 仅完成复制时显示确认标记，非安全上下文下提示手动复制。 */
export function CopyButton({ text }: { text: string }) {
  const { message } = App.useApp();
  const [done, setDone] = useState(false);
  return (
    <Button
      type="text"
      aria-label="复制"
      onClick={async () => {
        try {
          await navigator.clipboard.writeText(text);
          setDone(true);
          setTimeout(() => setDone(false), 1500);
        } catch {
          message.info("请选择内容手动复制");
        }
      }}
      icon={done ? <Check size={16} /> : <Copy size={16} />}
    />
  );
}
/** 一次性凭证不写入 URL 或 Web Storage。关闭时主动清除父组件中的明文。 */
export function Secret({ value, clear }: { value: string; clear: () => void }) {
  return (
    <Modal
      open={!!value}
      onCancel={clear}
      title="请立即保存"
      destroyOnHidden
      footer={
        <Button type="primary" onClick={clear}>
          我已保存
        </Button>
      }
    >
      <p>以下内容仅展示一次。关闭后无法再次查看，请妥善保管。</p>
      <Input.TextArea
        readOnly
        autoSize={{ minRows: 2, maxRows: 10 }}
        value={value}
      />
      <CopyButton text={value} />
    </Modal>
  );
}
/** 用于统计卡片，数字采用等宽排列，便于多次刷新后比较。 */
export function Stat({
  label,
  value,
  hint,
}: {
  label: string;
  value: ReactNode;
  hint?: ReactNode;
}) {
  return (
    <article className="stat">
      <span>{label}</span>
      <strong>{value}</strong>
      {hint && <small>{hint}</small>}
    </article>
  );
}
