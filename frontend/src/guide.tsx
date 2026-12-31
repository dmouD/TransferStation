/** 公开教程与控制台共用模型选择、示例和复制操作。此模块不依赖首页、广场或账户会话。 */
import { useEffect, useState } from "react";
import {
  Braces,
  CodeXml,
  MessagesSquare,
  PanelsTopLeft,
  SquareTerminal,
  Terminal,
  Workflow,
} from "lucide-react";
import type { PublicInfo } from "./api";
import { CopyControl } from "./copy";
import { guides, type GuideName } from "./pages";
import "./guide.css";

/** 选中模型的上下文与输出上限，单位均为 Token。静态页和未核实的型号不声明上限。 */
interface ModelLimits {
  context: number;
  output: number;
}

/** 客户端示例在构建时以公开域名为基准，浏览器中用当前域名和最新可售模型替换占位值。 */
function example(
  tab: GuideName,
  origin: string,
  selected?: string,
  limit?: ModelLimits,
  legacy = false,
) {
  const url = origin + "/v1",
    model = selected || "MODEL_ID";
  const snippets: Record<GuideName, string> = {
    Codex: [
      'model_provider = "station"',
      'model = "' + model + '"',
      'web_search = "disabled"',
      "",
      "[model_providers.station]",
      'name = "TransferStation"',
      'base_url = "' + url + '"',
      'env_key = "TRANSFERSTATION_API_KEY"',
      'wire_api = "responses"',
      "supports_websockets = false",
      "request_max_retries = 0",
      "stream_max_retries = 0",
    ].join("\n"),
    "Claude Code": [
      'export ANTHROPIC_BASE_URL="' + origin + '"',
      'export ANTHROPIC_AUTH_TOKEN="$TRANSFERSTATION_API_KEY"',
      'export ANTHROPIC_MODEL="' + model + '"',
      "export CLAUDE_CODE_MAX_OUTPUT_TOKENS=" +
        Math.min(4096, limit?.output ?? 4096),
      "export CLAUDE_CODE_MAX_RETRIES=0",
      "export CLAUDE_CODE_DISABLE_EXPERIMENTAL_BETAS=1",
      "export CLAUDE_CODE_DISABLE_THINKING=1",
      "export ENABLE_TOOL_SEARCH=false",
      "claude",
    ].join("\n"),
    OpenCode: JSON.stringify(
      {
        $schema: "https://opencode.ai/config.json",
        model: "station/" + model,
        [legacy ? "provider" : "providers"]: {
          station: {
            name: "TransferStation",
            ...(legacy
              ? {
                  npm: "@ai-sdk/openai-compatible",
                  options: {
                    baseURL: url,
                    apiKey: "{env:TRANSFERSTATION_API_KEY}",
                  },
                }
              : {
                  env: ["TRANSFERSTATION_API_KEY"],
                  package: "@opencode/ai/providers/openai-compatible",
                  settings: { baseURL: url },
                }),
            // 两个版本都读取模型级限制。还没有目录数据时省略该字段，避免写死虚构的型号能力。
            models: { [model]: { name: model, limit } },
          },
        },
      },
      null,
      2,
    ),
    "CC Switch": [
      "客户端    Codex",
      "类型      自定义供应商",
      "API 地址  " + url,
      "协议      Responses",
      "模型      " + model,
      "认证      API Key（填入客户密钥）",
      "WebSocket 关闭",
    ].join("\n"),
    "Python SDK": [
      "import os",
      "from openai import OpenAI",
      "",
      'client = OpenAI(base_url="' +
        url +
        '", api_key=os.environ["TRANSFERSTATION_API_KEY"], max_retries=0)',
      "response = client.responses.create(",
      '    model="' + model + '", input="Hello"',
      ")",
      "print(response.output_text)",
    ].join("\n"),
    curl: [
      "curl " +
        url +
        '/models -H "Authorization: Bearer $TRANSFERSTATION_API_KEY"\n\n' +
        "curl -N " +
        url +
        "/responses",
      '-H "Authorization: Bearer $TRANSFERSTATION_API_KEY"',
      '-H "Content-Type: application/json"',
      "-d '" + JSON.stringify({ model, input: "Hello", stream: true }) + "'",
    ].join(" "),
  };
  return snippets[tab];
}

/** 公开教程的导航图标按六种客户端名称匹配。 */
export const guideIcons = {
  Codex: SquareTerminal,
  "Claude Code": MessagesSquare,
  OpenCode: PanelsTopLeft,
  "CC Switch": Workflow,
  "Python SDK": Braces,
  curl: CodeXml,
};

/** 只接受最新公开目录中的型号，防止把分享链接中的任意参数插入可执行的命令。
 * 指定的模型下架时保留占位符，让用户重新选择，不默默换成另一款计费模型。
 */
export function useGuideModel(info?: PublicInfo, share = false) {
  // null 表示未指定型号。空字符串表示链接里的型号无效，需要用户主动重选。
  const [requested, setRequested] = useState<string | null>(null);
  useEffect(() => {
    if (!share) return;
    const model = new URLSearchParams(location.search).get("model");
    // 与服务端 validName 一致。非法参数不带到新页面，也不能静默改为第一款模型。
    setRequested(
      model && !/^[a-zA-Z0-9][a-zA-Z0-9._:/-]{0,127}$/.test(model) ? "" : model,
    );
  }, [share]);
  const prices = info?.prices ?? [];
  const price =
    requested === null ? prices[0] : prices.find((p) => p.model === requested);
  const selected = price ? String(price.model) : undefined;
  // 跨教程保留请求值，即使目录还没到达或原型号已下架。只有 selected 能用于配置和试调。
  const suffix =
    requested === null ? "" : "?model=" + encodeURIComponent(requested);
  const picker = prices.length ? (
    <label className="guideModel">
      示例模型
      <select
        value={selected || ""}
        onChange={(e) => {
          setRequested(e.target.value);
          if (share) {
            const url = new URL(location.href);
            url.searchParams.set("model", e.target.value);
            history.replaceState(history.state, "", url);
          }
        }}
      >
        {!selected && (
          <option value="" disabled>
            原模型未开放，请重新选择
          </option>
        )}
        {prices.map(({ model }) => (
          <option key={String(model)}>{String(model)}</option>
        ))}
      </select>
    </label>
  ) : null;
  const context = Number(price?.context_limit);
  const output = Number(price?.output_limit);
  const limit =
    Number.isSafeInteger(context) &&
    context > 0 &&
    Number.isSafeInteger(output) &&
    output > 0
      ? { context, output }
      : undefined;
  return { selected, picker, suffix, limit };
}

/** OpenCode 两代配置键不相同。每次切换都用选中的模板重新生成可复制示例。 */
export function ClientExample({
  name,
  origin,
  selected,
  limit,
}: {
  name: GuideName;
  origin: string;
  selected?: string;
  limit?: ModelLimits;
}) {
  const [legacy, setLegacy] = useState(false);
  return (
    <>
      {name === "OpenCode" && (
        <div
          role="group"
          aria-label="OpenCode 版本"
          className="baseSwitch versionSwitch"
        >
          <button
            type="button"
            aria-pressed={!legacy}
            onClick={() => setLegacy(false)}
          >
            OpenCode 2
          </button>
          <button
            type="button"
            aria-pressed={legacy}
            onClick={() => setLegacy(true)}
          >
            OpenCode 1
          </button>
        </div>
      )}
      <Snippet
        name={name}
        text={example(name, origin, selected, limit, legacy)}
      />
    </>
  );
}

/** 复制与展示共用同一字符串。无脚本时保留可读、可选的示例。 */
function Snippet({ text, name }: { text: string; name: GuideName }) {
  return (
    <div className="code">
      <div className="codeHeader">
        <Terminal size={16} />
        {name === "Codex" ? "~/.codex/config.toml" : name}
        <CopyControl key={text} text={text} label="复制示例" />
      </div>
      <pre>
        <code>{text}</code>
      </pre>
    </div>
  );
}

/** 控制台内保留原位切换，公开教程使用真实链接，让每个客户端都有可分享的地址。 */
export function Guide({ info }: { info: PublicInfo }) {
  const [active, setActive] = useState<GuideName>("Codex");
  const { selected, picker, suffix, limit } = useGuideModel(info);
  const guide = guides.find((x) => x.name === active)!;
  return (
    <section id="guide">
      <h2>接入指南</h2>
      <p>
        请先将客户密钥设置为本机环境变量 <code>TRANSFERSTATION_API_KEY</code>。
      </p>
      {picker}
      <div
        className="clientNav"
        role="group"
        aria-label="客户端"
        style={{ "--client": guides.indexOf(guide) } as React.CSSProperties}
      >
        {guides.map((item) => (
          <button
            key={item.name}
            aria-pressed={active === item.name}
            onClick={() => setActive(item.name)}
          >
            {item.name}
          </button>
        ))}
      </div>
      {/* 保留按钮和焦点，只重建选中的示例，避免切换时沿用旧客户端的复制提示。 */}
      <div className="guideExample" key={active}>
        <p>{guide.setup}</p>
        <ClientExample
          name={active}
          origin={location.origin}
          selected={selected}
          limit={limit}
        />
        <p className="note">
          真实测试会消耗余额。<a href={guide.path + suffix}>查看完整教程 →</a>
        </p>
      </div>
    </section>
  );
}
