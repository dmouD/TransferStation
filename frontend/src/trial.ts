/** 控制台试调使用与 SDK 相同的同源付费入口，不携带控制台 Cookie，不记录密钥、输入和输出。 */
import { protocols, type Protocol } from "./protocols";

/** 不在浏览器倒推用量，缺少输入或输出时不显示完整的计数。 */
interface Counts {
  input_tokens?: number;
  output_tokens?: number;
  input_tokens_details?: { cached_tokens?: number };
  cache_read_input_tokens?: number;
  cache_creation_input_tokens?: number;
  prompt_tokens?: number;
  completion_tokens?: number;
  prompt_tokens_details?: { cached_tokens?: number };
}

interface ResponseBody {
  id?: string;
  status?: string;
  output?: { content?: { type: string; text?: string; refusal?: string }[] }[];
  content?: { type: string; text?: string }[];
  choices?: {
    message?: { content?: string; refusal?: string };
    finish_reason?: string;
  }[];
  stop_reason?: string;
  usage?: Counts;
}

/** 仅展示普通文本，缓存计数统一为输入总量的子集。 */
function normalize(p: Protocol, u?: Counts) {
  if (!u) return;
  const cached =
    p === "messages"
      ? u.cache_read_input_tokens
      : p === "chat"
        ? u.prompt_tokens_details?.cached_tokens
        : u.input_tokens_details?.cached_tokens;
  const input = p === "chat" ? u.prompt_tokens : u.input_tokens,
    output = p === "chat" ? u.completion_tokens : u.output_tokens;
  if (
    input == null ||
    output == null ||
    u.cache_creation_input_tokens ||
    ![input, output, cached ?? 0].every(
      (x) => Number.isSafeInteger(x) && x >= 0,
    )
  )
    return;
  const total = input + (p === "messages" ? (cached ?? 0) : 0);
  if ((cached ?? 0) > total) return;
  return {
    input_tokens: total,
    output_tokens: output,
    input_tokens_details: { cached_tokens: cached },
  };
}

/** 试调结果只保留展示用的文本和可确认用量，最终账单以使用记录为准。 */
export interface TrialResult {
  provider?: string;
  version?: string;
  strategy?: string;
  reason?: string;
  text: string;
  usage?: ReturnType<typeof normalize>;
  status: string;
}

/** 按入口区分正常完成、上限截断及真正的中断。只有服务端返回的账单可以作为扣费依据。 */
function completion(reason?: string) {
  if (
    ["stop", "tool_calls", "end_turn", "stop_sequence", "tool_use"].includes(
      reason ?? "",
    )
  )
    return "completed";
  if (
    [
      "length",
      "max_tokens",
      "content_filter",
      "refusal",
      "model_context_window_exceeded",
    ].includes(reason ?? "")
  )
    return "incomplete";
  return "unknown";
}

/** 只展示文本与拒绝原因，不渲染思考签名、工具参数、HTML 或外部资源。 */
function result(
  protocol: Protocol,
  body: ResponseBody,
  partial = "",
  status?: string,
): TrialResult {
  let text = "";
  if (protocol === "responses") {
    text =
      body.output
        ?.flatMap((item) => item.content ?? [])
        .map((part) =>
          part.type === "output_text"
            ? part.text
            : part.type === "refusal"
              ? part.refusal
              : "",
        )
        .join("") ?? "";
    status ??= body.status ?? (body.id ? "completed" : "unknown");
  } else if (protocol === "chat") {
    const choice = body.choices?.[0];
    text = choice?.message?.content || choice?.message?.refusal || "";
    status ??= completion(choice?.finish_reason);
  } else {
    text =
      body.content
        ?.filter((part) => part.type === "text")
        .map((part) => part.text)
        .join("") ?? "";
    status ??= completion(body.stop_reason);
  }
  return {
    text: text || partial,
    status,
    usage: normalize(protocol, body.usage),
  };
}

/** 每个完整 SSE 帧才解码，分片间保留 UTF-8 和多行 data。文字按浏览器帧合并刷新，
 * 避免高速逐 Token 事件让 React 对同一帧重复渲染。结束时调用方用最终文本覆盖。
 * Chat 必须收到结束原因和 [DONE]，Messages 需有 message_stop，累计输出不能逐帧求和。
 */
async function readStream(
  protocol: Protocol,
  stream: ReadableStream<Uint8Array>,
  onText: (text: string) => void,
): Promise<TrialResult> {
  const reader = stream.getReader(),
    decoder = new TextDecoder();
  let pending = "",
    text = "",
    reason = "",
    frameId = 0,
    usage: Counts | undefined,
    started = false;
  function append(delta?: string) {
    if (!delta || typeof delta !== "string") return;
    text += delta;
    if (!frameId)
      frameId = requestAnimationFrame(() => {
        frameId = 0;
        onText(text);
      });
  }
  function terminal(): TrialResult {
    return {
      text,
      status: started && reason ? completion(reason) : "interrupted",
      usage: normalize(protocol, usage),
    };
  }
  try {
    while (true) {
      const { value, done } = await reader.read();
      pending += decoder.decode(value, { stream: !done });
      const frames = pending.split(/\r?\n\r?\n/);
      pending = frames.pop()!;
      for (const frame of frames) {
        const data = frame
          .split(/\r?\n/)
          .filter((line) => line.startsWith("data:"))
          .map((line) => line.slice(5).trimStart())
          .join("\n");
        if (!data) continue;
        if (data === "[DONE]") {
          if (protocol === "chat") return terminal();
          continue;
        }
        const event = JSON.parse(data);
        if (event.error || event.type === "error")
          return { text, status: "failed" };
        if (protocol === "chat") {
          const choice = event.choices?.[0];
          if (choice) {
            started = true;
            append(choice.delta?.content ?? choice.delta?.refusal);
            if (choice.finish_reason) reason = choice.finish_reason;
          } else if (reason && event.choices?.length === 0) usage = event.usage;
        } else if (protocol === "messages") {
          if (event.type === "message_start") {
            started = !!event.message?.id;
            usage = { ...event.message?.usage, output_tokens: undefined };
          }
          if (
            event.type === "content_block_start" &&
            event.content_block?.type === "text"
          )
            append(event.content_block.text);
          if (
            event.type === "content_block_delta" &&
            event.delta?.type === "text_delta"
          )
            append(event.delta.text);
          if (event.type === "message_delta") {
            if (event.delta?.stop_reason) reason = event.delta.stop_reason;
            usage = {
              ...usage,
              ...event.usage,
              output_tokens: event.usage?.output_tokens,
            };
          }
          if (event.type === "message_stop") return terminal();
        } else if (
          ["response.output_text.delta", "response.refusal.delta"].includes(
            event.type,
          )
        )
          append(event.delta);
        else if (event.type === "response.completed" && event.response?.id)
          return result(protocol, event.response, text);
        else if (
          ["response.failed", "response.incomplete"].includes(event.type)
        )
          return result(
            protocol,
            event.response ?? {},
            text,
            event.type === "response.incomplete" ? "incomplete" : "failed",
          );
      }
      if (done) return { text, status: "interrupted" };
    }
  } catch (error) {
    if (error instanceof DOMException && error.name === "AbortError")
      throw error;
    return { text, status: "interrupted" };
  } finally {
    if (frameId) cancelAnimationFrame(frameId);
    await reader.cancel().catch(() => {});
  }
}

/** 查询目录和试调均使用同源客户端接口，只使用本站密钥认证，禁止重定向和自动重放。 */
async function clientRequest(
  key: string,
  signal: AbortSignal,
  payload?: object,
  onId?: (id: string) => void,
  protocol: Protocol = "responses",
) {
  const response = await fetch(
    payload ? protocols[protocol].path : "/v1/models",
    {
      method: payload ? "POST" : "GET",
      redirect: "error",
      cache: "no-store",
      credentials: "omit",
      signal,
      headers: {
        ...(protocol === "messages"
          ? { "x-api-key": key, "anthropic-version": "2023-06-01" }
          : { Authorization: "Bearer " + key }),
        "Content-Type": "application/json",
      },
      body: JSON.stringify(payload),
    },
  );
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
  protocol: Protocol = "responses",
): Promise<TrialResult> {
  const { model, input, stream, max_output_tokens: max } = payload;
  const body =
    protocol === "responses"
      ? payload
      : {
          model,
          stream,
          messages: [{ role: "user", content: input }],
          ...(protocol === "messages"
            ? { max_tokens: max }
            : {
                max_completion_tokens: max,
                ...(stream ? { stream_options: { include_usage: true } } : {}),
              }),
        };
  const response = await clientRequest(key, signal, body, onId, protocol);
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
    return {
      ...(await readStream(protocol, response.body, onText)),
      ...pricing,
    };
  }
  return { ...result(protocol, await response.json()), ...pricing };
}

/** 只向页面传递服务端的公开报错，避免展示解析异常携带的响应原文。 */
export class TrialError extends Error {}
