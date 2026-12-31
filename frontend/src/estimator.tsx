/** 模型目录和商家市场共用的本地试算。预计用量不会参与预扣、改变自动比价顺序或发送到服务端。 */
import { useState } from "react";
import { Calculator, RotateCcw } from "lucide-react";
import { estimate, money, type Row } from "./api";
const sample = ["1000", "800", "100"];
const labels = ["输入总量", "其中缓存命中", "输出量"];

/** 允许用户暂时留空输入框。缓存量计入总输入，超出型号上限时不展示推测费用。 */
export function useEstimator() {
  const [tokens, setTokens] = useState(sample);
  const [input, cached, output] = tokens.map(Number);
  const error = tokens.some((v) => !/^\d{1,8}$/.test(v) || Number(v) > 10000000)
    ? "每项请填写 0 至 10,000,000 的整数。"
    : cached > input
      ? "缓存命中量不能超过输入总量。"
      : "";

  function cost(p: Row, outputLimit = Number(p.output_limit)) {
    return error || input > Number(p.context_limit) || output > outputLimit
      ? null
      : estimate(p, input, cached, output);
  }
  return { tokens, setTokens, error, cost };
}

/** 估价显示经过整数微元舍入的最低值。由调用方确定当前比较的模型或商家集合。 */
export function EstimateBox({
  estimator,
  best,
  label = "匹配模型最低估价",
}: {
  estimator: ReturnType<typeof useEstimator>;
  best: bigint | null;
  label?: string;
}) {
  const { tokens, setTokens, error } = estimator;
  return (
    <div className="estimateBox" role="group" aria-label="单次费用试算">
      <div className="estimateLabel">
        <b>
          <Calculator size={17} />
          费用试算
        </b>
        <small>单位为 Token</small>
      </div>
      {labels.map((label, i) => (
        <label key={label}>
          {label}
          <input
            value={tokens[i]}
            inputMode="numeric"
            maxLength={8}
            aria-invalid={!!error}
            onChange={(e) =>
              setTokens(tokens.map((t, j) => (i === j ? e.target.value : t)))
            }
          />
        </label>
      ))}
      <div className="estimateBest" aria-live="polite">
        <small>{label}</small>
        <strong>{best === null ? "—" : money(best)}</strong>
      </div>
      <button
        type="button"
        className="plain"
        aria-label="恢复试算示例"
        title="恢复示例"
        onClick={() => setTokens(sample)}
      >
        <RotateCcw size={16} />
      </button>
      {error && <div role="alert">{error}</div>}
    </div>
  );
}
