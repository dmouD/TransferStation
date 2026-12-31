/** 在线试调仅在客户工作区加载。主动点击才发出付费请求，切换页面即销毁输入、响应和临时密钥。 */
import { useEffect, useRef, useState } from "react";
import { Button, Switch, Segmented } from "antd";
import { ArrowUpRight, Square, Send, Terminal } from "lucide-react";
import { money, estimate, type Row } from "./api";
import { protocols, protocolFor, type Protocol } from "./protocols";
import { CopyButton } from "./common";
import { reasonText, strategyText } from "./routing";
import {
  availableModels,
  requestTrial,
  TrialError,
  type TrialResult,
} from "./trial";

const states: Record<string, string> = {
  completed: "已完成",
  incomplete: "生成未完成",
  failed: "响应失败",
  interrupted: "连接中断，未收到完成事件",
};

/** 手工输入的密钥用于可选目录查询和一次试调，发送推理后立即清空。计费归密钥所属钱包。 */
export function Playground({
  prices,
  requested,
  requestedProtocol,
}: {
  prices: Row[];
  requested: string;
  requestedProtocol?: string;
}) {
  const [protocol, setProtocol] = useState<Protocol>(() =>
    protocolFor(requestedProtocol),
  );
  const [sentProtocol, setSentProtocol] = useState<Protocol>();
  const [chosen, choose] = useState(
    requested || String(prices[0]?.model ?? ""),
  );
  const [allowed, setAllowed] = useState<Set<string>>(),
    [checking, setChecking] = useState(false);
  const [notice, setNotice] = useState("");
  const [market, setMarket] = useState(false);
  const [strategy, setStrategy] = useState<string>();
  const options = allowed
    ? prices.filter((p) => allowed.has(String(p.model)))
    : prices;
  const price = options.find((p) => p.model === chosen);
  const [limit, setLimit] = useState(
    String(Math.min(256, Number(price?.output_limit ?? 256))),
  );
  const [stream, setStream] = useState(true),
    [input, setInput] = useState("");
  const [busy, setBusy] = useState(false),
    [id, setId] = useState(""),
    [error, setError] = useState("");
  const [text, setText] = useState(""),
    [answer, setAnswer] = useState<TrialResult>();
  const key = useRef<HTMLInputElement>(null),
    current = useRef<AbortController | null>(null);
  const valid =
    price &&
    /^\d+$/.test(limit) &&
    Number(limit) >= 1 &&
    Number(limit) <= Number(price.output_limit);
  useEffect(
    () => () => {
      current.current?.abort();
      current.current = null;
    },
    [],
  );
  // 目录读取只缩小当前选项，不能自动替用户更换付费模型。改动密钥时撤销上次查询结果。
  async function check() {
    if (current.current) return;
    const secret = readKey();
    if (!secret) return;
    const controller = new AbortController();
    current.current = controller;
    setChecking(true);
    setNotice("");
    try {
      const data = await availableModels(secret, controller.signal);
      if (current.current === controller) {
        setAllowed(data.ids);
        setMarket(data.market);
        setStrategy(data.strategy);
        if (data.partial) {
          setNotice(
            "部分上游目录暂时无法核对，仅列出已确认可用的模型。可稍后重新查询。",
          );
        }
      }
    } catch (e) {
      if (current.current !== controller) return;
      setAllowed(new Set());
      setMarket(false);
      setStrategy(undefined);
      setNotice(e instanceof TrialError ? e.message : "查询失败，请重新查询。");
    } finally {
      if (current.current === controller) {
        current.current = null;
        setChecking(false);
      }
    }
  }
  function readKey() {
    const secret = key.current!.value.trim();
    if (!/^sk-ts-[\w-]+$/.test(secret)) {
      setNotice("请填写本人保存的完整客户 API 密钥");
      key.current!.focus();
      return;
    }
    return secret;
  }
  async function send() {
    if (current.current || !valid || !input.trim()) return;
    const secret = readKey();
    if (!secret) return;
    key.current!.value = "";
    setAllowed(undefined);
    setNotice("");
    const controller = new AbortController();
    current.current = controller;
    setAnswer(undefined);
    setSentProtocol(protocol);
    setBusy(true);
    setId("");
    setText("");
    setError("");
    try {
      const response = await requestTrial(
        secret,
        { model: chosen, input, stream, max_output_tokens: Number(limit) },
        controller.signal,
        setId,
        setText,
        protocol,
      );
      if (current.current !== controller) return;
      setAnswer(response);
      setText(response.text);
    } catch (e) {
      if (current.current !== controller) return;
      setError(
        controller.signal.aborted
          ? "已停止接收，仍可能产生费用，请核对使用记录。"
          : e instanceof TrialError
            ? e.message
            : "连接中断或响应无效，请核对使用记录。",
      );
    } finally {
      if (current.current === controller) {
        current.current = null;
        setBusy(false);
      }
    }
  }
  const usage = answer?.usage;
  return (
    <div className="trialGrid">
      <section className="panel trialForm">
        <div className="sectionTop">
          <h3>发送请求</h3>
          <a href="#keys">
            管理密钥 <ArrowUpRight size={14} />
          </a>
        </div>
        <label>
          模型
          <select
            disabled={busy || checking}
            value={price ? chosen : ""}
            onChange={(e) => {
              choose(e.target.value);
              const next = prices.find((p) => p.model === e.target.value)!;
              setLimit(String(Math.min(256, Number(next.output_limit))));
            }}
          >
            {!price && (
              <option value="" disabled>
                {options.length ? "请选择可用模型" : "暂无可用模型"}
              </option>
            )}
            {options.map((p) => (
              <option key={String(p.model)} value={String(p.model)}>
                {p.model}
              </option>
            ))}
          </select>
        </label>
        <div className="trialProtocol">
          <span>客户端协议</span>
          <Segmented<Protocol>
            block
            aria-label="客户端协议"
            name="client-protocol"
            disabled={busy || checking}
            options={(Object.keys(protocols) as Protocol[]).map((value) => ({
              value,
              label: protocols[value].client,
            }))}
            value={protocol}
            onChange={setProtocol}
          />
          <small>
            {protocols[protocol].label} · {protocols[protocol].path}
          </small>
        </div>
        <div className="trialKey">
          <label>
            客户 API 密钥
            <input
              type="password"
              placeholder="sk-ts-…  试调发送后清空"
              ref={key}
              disabled={busy || checking}
              autoComplete="off"
              spellCheck={false}
              onChange={() => {
                setAllowed(undefined);
                setMarket(false);
                setStrategy(undefined);
                setNotice("");
              }}
            />
          </label>
          <Button
            size="small"
            type="link"
            onClick={check}
            loading={checking}
            disabled={busy}
          >
            查询可用模型
          </Button>
        </div>
        {(notice || allowed) && (
          <p aria-live="polite" className="modelNotice">
            {notice ||
              (options.length
                ? "此密钥当前可用 " +
                  options.length +
                  " 个模型" +
                  (price ? "。" : "，请重新选择。")
                : "当前没有可用模型，请检查授权或刷新目录。")}
          </p>
        )}
        <label>
          输入内容
          <textarea
            placeholder="输入一条测试消息"
            disabled={busy}
            value={input}
            onChange={(e) => setInput(e.target.value)}
            rows={5}
            maxLength={100000}
          />
        </label>
        <div className="sectionTop">
          <label>
            最大输出 Token
            <input
              type="number"
              min={1}
              max={price ? Number(price.output_limit) : undefined}
              value={limit}
              disabled={busy}
              onChange={(e) => setLimit(e.target.value)}
            />
          </label>
          <div>
            流式响应{" "}
            <Switch
              aria-label="流式响应"
              checked={stream}
              disabled={busy}
              onChange={setStream}
            />
          </div>
        </div>
        {price && (
          <p className="note">
            {valid
              ? market
                ? "自动比价密钥按本次输出上限计算预留，" +
                  (strategy
                    ? "使用" + strategyText(strategy) + "策略"
                    : "按密钥规则选择商家") +
                  "。取消仍可能计费。"
                : "标准价最高预留 " +
                  money(
                    estimate(
                      price,
                      Number(price.context_limit),
                      0,
                      Number(limit),
                    ),
                  ) +
                  "。自动比价密钥按商家报价结算，取消仍可能计费。"
              : "请设置 1 至 " + price.output_limit + " 之间的整数。"}{" "}
            <a
              href={
                "#providers?model=" +
                encodeURIComponent(chosen) +
                "&protocol=" +
                protocol
              }
            >
              查看商家报价
            </a>
          </p>
        )}
        <div className="actions">
          {busy ? (
            <Button
              icon={<Square size={15} />}
              onClick={() => current.current?.abort()}
            >
              停止接收
            </Button>
          ) : (
            <Button
              disabled={checking || !valid || !input.trim()}
              type="primary"
              icon={<Send size={16} />}
              onClick={send}
            >
              发送并计费
            </Button>
          )}
          <Button
            disabled={busy || checking}
            onClick={() => {
              setInput("");
              setText("");
              setError("");
              setId("");
              setSentProtocol(undefined);
              setAnswer(undefined);
              setAllowed(undefined);
              setMarket(false);
              setStrategy(undefined);
              setNotice("");
              key.current!.value = "";
            }}
          >
            清空
          </Button>
        </div>
      </section>
      <section className="panel trialResult">
        <div className="sectionTop">
          <h3>响应</h3>
          <code>
            <Terminal size={15} /> POST{" "}
            {protocols[sentProtocol ?? protocol].path}
          </code>
        </div>
        <p role="status">
          {busy
            ? "正在接收…"
            : error ||
              (answer ? states[answer.status] || "未确认完成" : "等待发送")}
        </p>
        <pre>{text || (!busy && answer ? "未返回可展示的文本" : "")}</pre>
        {answer?.provider && (
          <p>
            商家 {answer.provider} · 报价版本 #{answer.version}
          </p>
        )}
        {answer && (answer.strategy || answer.reason) && (
          <p>
            {strategyText(answer.strategy)} · {reasonText(answer.reason)}
          </p>
        )}
        {answer && !usage && (
          <p className="note">本次未收到完整用量，请凭请求编号核对账单。</p>
        )}
        {usage && (
          <div className="trialMetrics">
            <span>输入 {usage.input_tokens ?? "—"}</span>
            <span>缓存 {usage.input_tokens_details?.cached_tokens ?? "—"}</span>
            <span>输出 {usage.output_tokens ?? "—"}</span>
          </div>
        )}
        {id && (
          <div className="trialId">
            <code>{id}</code>
            <CopyButton text={id} />
          </div>
        )}
        <a href={id ? "#requests?q=" + encodeURIComponent(id) : "#requests"}>
          查看使用记录 <ArrowUpRight size={14} />
        </a>
      </section>
    </div>
  );
}
