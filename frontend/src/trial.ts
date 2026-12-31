/** 控制台试调使用与 SDK 相同的同源付费入口，不携带控制台 Cookie，不记录密钥、输入和输出。 */
interface ResponseBody {
  id?: string;
  status?: string;
  output?: { content?: { type: string; text?: string; refusal?: string }[] }[];
  usage?: {
    input_tokens: number;
    output_tokens: number;
    input_tokens_details?: { cached_tokens?: number };
  };
}

/** 试调结果只保留展示用的文本和可确认用量，最终账单以使用记录为准。 */
export interface TrialResult {
  provider?: string;
  version?: string;
  strategy?: string;
  reason?: string;
  text: string;
  usage?: ResponseBody["usage"];
  status: string;
}

/** 提取 JSON 和 SSE 终态的可见文本。拒答内容也按普通文本显示，不执行富文本、脚本或外部资源。 */
function result(
  body: ResponseBody,
  partial = "",
  status = body.status,
): TrialResult {
  const text = body.output
    ?.flatMap((item) => item.content ?? [])
    .map((part) =>
      part.type === "output_text"
        ? part.text
        : part.type === "refusal"
          ? part.refusal
          : "",
    )
    .join("");
  return {
    text: text || partial,
    usage: body.usage,
    status: status ?? (body.id ? "completed" : "unknown"),
  };
}

/** 按空行切分事件，保留跨 TCP 分片的 UTF-8 和多行 data。HTTP 200 和 [DONE] 都不能单独视为完成。 */
async function readStream(
  stream: ReadableStream<Uint8Array>,
  onText: (text: string) => void,
): Promise<TrialResult> {
  const reader = stream.getReader();
  const decoder = new TextDecoder();
  let pending = "",
    text = "";
  try {
    while (true) {
      const { value, done } = await reader.read();
      pending += decoder.decode(value, { stream: !done });
      const frames = pending.split(/\r?\n\r?\n/);
      pending = done ? "" : frames.pop()!;
      for (const frame of frames) {
        const data = frame
          .split(/\r?\n/)
          .filter((line) => line.startsWith("data:"))
          .map((line) => line.slice(5).trimStart())
          .join("\n");
        if (!data || data === "[DONE]") continue;
        const event = JSON.parse(data);
        if (
          event.type === "response.output_text.delta" &&
          typeof event.delta === "string"
        ) {
          text += event.delta;
          onText(text);
        } else if (event.type === "response.completed" && event.response?.id) {
          return result(event.response, text);
        } else if (
          ["response.failed", "response.incomplete", "error"].includes(
            event.type,
          )
        ) {
          return result(
            event.response ?? {},
            text,
            event.type === "response.incomplete" ? "incomplete" : "failed",
          );
        }
      }
      if (done) return { text, status: "interrupted" };
    }
  } finally {
    await reader.cancel().catch(() => {});
  }
}

/** 查询目录和试调均使用同源客户端接口，密钥只进入 Authorization，禁止重定向和自动重放。 */
async function clientRequest(
  key: string,
  signal: AbortSignal,
  payload?: object,
  onId?: (id: string) => void,
) {
  const response = await fetch(payload ? "/v1/responses" : "/v1/models", {
    method: payload ? "POST" : "GET",
    redirect: "error",
    cache: "no-store",
    credentials: "omit",
    signal,
    headers: {
      Authorization: "Bearer " + key,
      "Content-Type": "application/json",
    },
    body: JSON.stringify(payload),
  });
  onId?.(response.headers.get("X-Request-Id") || "");
  if (!response.ok) {
    const failure = await response.json().catch(() => null);
    throw new TrialError(
      "HTTP " +
        response.status +
        " · " +
        (failure?.error?.message || "请求失败，请检查使用记录"),
    );
  }
  return response;
}

/** 仅在用户要求时读取已授权模型。查询不产生推理费用，结果只用于当前密钥的本次选择。 */
export async function availableModels(key: string, signal: AbortSignal) {
  const response = await clientRequest(key, signal);
  const body: { data: { id: string }[] } = await response.json();
  return {
    ids: new Set(body.data.map((item) => item.id)),
    partial: response.headers.get("X-Station-Catalog") === "partial",
    market: response.headers.get("X-Station-Pricing") === "market",
    strategy: response.headers.get("X-Station-Strategy") || undefined,
  };
}

/** 一个提交只发出一次 POST。断流或取消后不重试，保留网关编号供用户查账。 */
export async function requestTrial(
  key: string,
  payload: {
    model: string;
    input: string;
    max_output_tokens: number;
    stream: boolean;
  },
  signal: AbortSignal,
  onId: (id: string) => void,
  onText: (text: string) => void,
): Promise<TrialResult> {
  const response = await clientRequest(key, signal, payload, onId);
  const pricing = {
    provider: response.headers.get("X-Station-Provider") || undefined,
    version: response.headers.get("X-Station-Price-Id") || undefined,
    strategy: response.headers.get("X-Station-Strategy") || undefined,
    reason: response.headers.get("X-Station-Reason") || undefined,
  };
  if (payload.stream) {
    if (
      !response.body ||
      !response.headers.get("Content-Type")?.startsWith("text/event-stream")
    )
      throw new TrialError("未收到事件流，请核对使用记录");
    return { ...(await readStream(response.body, onText)), ...pricing };
  }
  return { ...result(await response.json()), ...pricing };
}

/** 只向页面传递服务端的公开报错，避免展示解析异常携带的响应原文。 */
export class TrialError extends Error {}
