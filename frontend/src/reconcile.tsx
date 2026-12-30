/** RouterAPI 导出的 CSV 含账号、IP 等内部信息。原文件只在管理员浏览器内解析，不发往控制台服务。 */
import { useState } from "react";
import { App, Button, Modal } from "antd";
import type { Action } from "./forms";

/** 对账只接受上海时间的完整日数据。引导操作者核对时区、过滤条件和实际到账成本。 */
export function reconciliation(day?: string, tokens?: number): Action {
  return {
    title: "登记对账",
    path: "admin/reconcile",
    description:
      "按上海时间核算，请确认导出覆盖完整自然日。相同日期会更新已登记的账单。",
    initial: day ? { day, routertokens: tokens ?? 0 } : {},
    fields: [
      ["day", "账期（YYYY-MM-DD）"],
      ["amount", "供应商实际成本（元）", "money"],
      ["routertokens", "RouterAPI 总 Token", "int"],
      ["reason", "差异说明", "long", true],
    ],
  };
}

/** 按 CSV 的原始日历日期分组，不由浏览器二次转换时区。拒绝丢行、非整数、过大文件及缺失列。 */
async function aggregate(file: File) {
  if (file.size > 16 * 1024 * 1024) throw new Error("请选择小于 16 MiB 的文件");
  const { default: Papa } = await import("papaparse");
  const result = Papa.parse<Record<string, string>>(await file.text(), {
    header: true,
    skipEmptyLines: "greedy",
  });
  if (result.errors.length || !result.data.length)
    throw new Error("文件为空或 CSV 格式有误");
  const days = new Map<string, number>();
  for (const row of result.data) {
    const match = /^(\d{4})[-/](\d{1,2})[-/](\d{1,2})(?:\s|$)/.exec(
      row["时间"] || "",
    );
    if (!match || !/^\d+$/.test(row.TOKEN))
      throw new Error(
        "请在 RouterAPI 导出时勾选「时间」和「TOKEN」列，并检查每行数据",
      );
    const day = [
      match[1],
      match[2].padStart(2, "0"),
      match[3].padStart(2, "0"),
    ].join("-");
    const sum = (days.get(day) || 0) + Number(row.TOKEN);
    if (!Number.isSafeInteger(sum)) throw new Error("汇总超出处理范围");
    days.set(day, sum);
  }
  return [...days].sort(([a], [b]) => b.localeCompare(a));
}

/** 导入后必须逐日确认采购成本；不将 CSV 中可能缺失的估算费用直接当作供应商账单。 */
export function CSVImport({ edit }: { edit: (a: Action) => void }) {
  const { message } = App.useApp();
  const [days, setDays] = useState<[string, number][]>([]);
  return (
    <>
      <label className="csv">
        导入 RouterAPI CSV
        <input
          type="file"
          accept=".csv,text/csv"
          onChange={async (e) => {
            const file = e.target.files?.[0];
            e.target.value = "";
            if (file)
              try {
                setDays(await aggregate(file));
              } catch (err) {
                message.error((err as Error).message);
              }
          }}
        />
      </label>
      <Modal
        title="核对每日用量"
        open={!!days.length}
        footer={null}
        onCancel={() => setDays([])}
      >
        <p>按文件内的日期汇总所有行。导出时请使用上海时区并筛选商业渠道。</p>
        {days.map(([day, n]) => (
          <div key={day} className="toolbar">
            <b>{day}</b>
            <span>{n.toLocaleString()} Token</span>
            <Button
              onClick={() => {
                setDays([]);
                edit(reconciliation(day, n));
              }}
            >
              核对
            </Button>
          </div>
        ))}
      </Modal>
    </>
  );
}
