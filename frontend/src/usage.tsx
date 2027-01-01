/** 客户用量按模型、商家或密钥汇总，查询由后端按会话隔离。通过链接进入同一时间范围的逐笔记录。 */
import { useEffect, useState } from "react";
import { Button, Segmented } from "antd";
import { ArrowRight } from "lucide-react";
import { api, money } from "./api";

/** 完成与截断是不同的输出结果，两者都可能因计量未能核实而计入 unresolved。 */
interface Usage {
  label: string;
  value: string;
  calls: number;
  completed: number;
  limited: number;
  unresolved: number;
  average_ms: number | null;
  input: string | null;
  cached: string | null;
  output: string | null;
  fee: string;
}

/** 缺失计量显示占位符，零 Token 保留为零。计数按整数文本接收以兼容长周期汇总。 */
function count(value: string | null) {
  return value === null ? "—" : BigInt(value).toLocaleString("zh-CN");
}

/** 旧请求随条件变化取消；新查询未返回时不沿用上一次的数据或跳转条件。 */
export function UsageReport({ revision }: { revision: number }) {
  const [days, setDays] = useState(7),
    [group, setGroup] = useState<"model" | "key" | "provider">("model");
  const [result, setResult] = useState<{ id: string; items?: Usage[] }>(),
    [retry, reload] = useState(0);
  const groupLabel = { model: "模型", key: "密钥", provider: "商家" }[group];
  const path = "usage?group=" + group + "&days=" + days;
  const id = [path, revision, retry].join(":");
  useEffect(() => {
    const controller = new AbortController();
    api<{ items: Usage[] }>(path, undefined, controller.signal)
      .then((data) => {
        if (!controller.signal.aborted) setResult({ id, items: data.items });
      })
      .catch(() => {
        if (!controller.signal.aborted) setResult({ id });
      });
    return () => controller.abort();
  }, [id, path]);
  const items = result?.id === id ? result.items : undefined;
  const fee = items?.reduce((total, row) => total + BigInt(row.fee), 0n);
  const calls = items?.reduce((total, row) => total + row.calls, 0);
  const unresolved = items?.reduce((total, row) => total + row.unresolved, 0);
  return (
    <section className="panel usageReport">
      <div className="trendHead">
        <Segmented<"model" | "key" | "provider">
          aria-label="汇总方式"
          options={[
            { label: "按模型", value: "model" },
            { label: "按密钥", value: "key" },
            { label: "按商家", value: "provider" },
          ]}
          value={group}
          onChange={setGroup}
        />
        <Segmented<number>
          aria-label="统计周期"
          options={[
            { label: "今天", value: 1 },
            { label: "近 7 天", value: 7 },
            { label: "近 30 天", value: 30 },
          ]}
          value={days}
          onChange={setDays}
        />
      </div>
      {result?.id !== id ? (
        <div role="status" className="empty">
          查询中…
        </div>
      ) : !items ? (
        <div className="empty">
          <Button onClick={() => reload((x) => x + 1)}>
            查询失败，重新加载
          </Button>
        </div>
      ) : !items.length ? (
        <div className="empty">所选时间内暂无请求</div>
      ) : (
        <>
          <div className="usageTotals">
            <span>
              已结算消费 <b>{money(fee)}</b>
            </span>
            <span>
              请求总数 <b>{calls?.toLocaleString()}</b>
            </span>
            <span>
              处理中或待核 <b>{unresolved?.toLocaleString()}</b>
            </span>
          </div>
          <div className="tableWrap">
            <table aria-label="用量分析" className="customerTable">
              <thead>
                <tr>
                  {[
                    groupLabel,
                    "消费金额",
                    "已完成 / 请求",
                    "平均耗时",
                    "输入",
                    "其中缓存",
                    "输出",
                    "明细",
                  ].map((label) => (
                    <th key={label}>{label}</th>
                  ))}
                </tr>
              </thead>
              <tbody>
                {items.map((item) => (
                  <tr key={item.value}>
                    <td data-label={groupLabel}>
                      {item.label}
                      {group === "provider" && item.value !== "station" && (
                        <small> {item.value}</small>
                      )}
                      {group === "key" && <small> #{item.value}</small>}
                    </td>
                    <td data-label="消费金额">
                      <b>{money(item.fee)}</b>
                      <div className="usageBar">
                        <i
                          style={{
                            width: fee
                              ? Number((BigInt(item.fee) * 10000n) / fee) /
                                  100 +
                                "%"
                              : "0%",
                          }}
                        />
                      </div>
                    </td>
                    <td data-label="已完成 / 请求">
                      {item.completed} / {item.calls}
                      {item.limited > 0 && (
                        <div className="muted">已截断 {item.limited} 次</div>
                      )}
                    </td>
                    <td data-label="平均耗时">
                      {item.average_ms === null ? "—" : item.average_ms + " ms"}
                    </td>
                    <td data-label="输入">{count(item.input)}</td>
                    <td data-label="其中缓存">{count(item.cached)}</td>
                    <td data-label="输出">{count(item.output)}</td>
                    <td>
                      <a
                        href={
                          "#requests?days=" +
                          days +
                          "&" +
                          group +
                          "=" +
                          encodeURIComponent(item.value)
                        }
                      >
                        查看记录 <ArrowRight size={14} />
                      </a>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </>
      )}
      <p className="note">
        按上海自然日、请求发起时间统计。已完成和平均耗时只统计完整响应。
        达到输出上限或触发内容过滤时单列为已截断。两种结果都可能待核。 Token
        和消费取自已结算记录，退款另见账单中心。
      </p>
    </section>
  );
}
