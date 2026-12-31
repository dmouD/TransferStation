/** 公开页面使用轻量复制控件，文档和目录无需加载工作区控件库。 */
import { useEffect, useState } from "react";
import { Check, Copy } from "lucide-react";
/** 复制按钮仅用于公开地址和示例。内容变化时用 key 重新挂载，旧的异步结果不能误报新内容已复制。 */
export function CopyControl({
  text,
  label,
  compact = false,
  caption = "复制",
}: {
  text: string;
  label: string;
  compact?: boolean;
  caption?: string;
}) {
  const [status, setStatus] = useState("");
  useEffect(() => {
    if (!status) return;
    const timer = window.setTimeout(() => setStatus(""), 1800);
    return () => clearTimeout(timer);
  }, [status]);
  async function copy() {
    try {
      await navigator.clipboard.writeText(text);
      setStatus("已复制");
    } catch {
      setStatus("请手动复制");
    }
  }
  return (
    <button
      type="button"
      onClick={copy}
      aria-label={label}
      title={status || label}
      className="copyCode"
    >
      {status === "已复制" ? <Check size={15} /> : <Copy size={15} />}
      <span aria-live="polite">{status || (compact ? "" : caption)}</span>
    </button>
  );
}
