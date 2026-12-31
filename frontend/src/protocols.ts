/** 只定义本站公开的三种入口。运营配置与试调可以共用名称和固定路径，
 * 不能从查询参数直接拼接请求路径、上游源或任何认证信息。
 */
export const protocols = {
  responses: { label: "Responses", path: "/v1/responses", client: "Codex" },
  messages: { label: "Messages", path: "/v1/messages", client: "Claude Code" },
  chat: {
    label: "Chat Completions",
    path: "/v1/chat/completions",
    client: "OpenCode",
  },
} as const;

/** 持久化与公开分享链接约定的短协议编号。 */
export type Protocol = keyof typeof protocols;

/** 未带协议的旧书签、旧线路和未知的分享参数均沿用 Responses。 */
export function protocolFor(value: unknown): Protocol {
  return value === "chat" || value === "messages" ? value : "responses";
}
