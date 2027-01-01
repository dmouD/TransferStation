/** 公共 UI。复制按钮只在用户操作时才写剪贴板，敏感值由父组件控制生命周期。 */
import { useLayoutEffect, useRef, useState, type ReactNode } from "react";
import { App, Button } from "antd";
import { Check, Copy, Moon, Sun } from "lucide-react";

export { Brand } from "./brand";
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
  const attempt = useRef(0);
  const timer = useRef<number | undefined>(undefined);
  // 剪贴板写入不能取消。切换文本或关闭一次性凭证后，迟到的结果和旧计时器都应失效。
  useLayoutEffect(() => {
    setDone(false);
    return () => {
      attempt.current++;
      window.clearTimeout(timer.current);
    };
  }, [text]);
  return (
    <Button
      type="text"
      aria-label="复制"
      onClick={async () => {
        const id = ++attempt.current;
        window.clearTimeout(timer.current);
        setDone(false);
        try {
          await navigator.clipboard.writeText(text);
          if (id !== attempt.current) return;
          setDone(true);
          timer.current = window.setTimeout(() => setDone(false), 1500);
        } catch {
          if (id === attempt.current) message.info("请选择内容手动复制");
        }
      }}
      icon={done ? <Check size={16} /> : <Copy size={16} />}
    />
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
