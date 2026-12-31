/** 公开地址的单一清单。新增页面时，导航、静态 HTML 和站点地图使用相同的标准路径。 */
export const pages = {
  "/": {
    title: "多协议 API 网关与模型接入",
    description:
      "使用同一把密钥接入 Codex、Claude Code 和 OpenCode。获取 API 地址、预览在售模型的标准价，按实际用量付费。",
  },
  "/models/": {
    title: "模型广场与商家报价",
    description:
      "搜索模型和商家，按客户端协议筛选，比较输入、缓存与输出单价，查看上下文和输出上限，选择接入教程或在线试调。",
  },
  "/prices/": {
    title: "模型价格与 Token 计费说明",
    description:
      "查询在售模型的未缓存输入、缓存输入和输出单价，了解请求前的余额预留、实际扣费和异常账单处理。",
  },
  "/guide/": {
    title: "多协议 API 接入指南",
    description:
      "从创建 API 密钥开始，选择 Codex、Claude Code、OpenCode、CC Switch、Python SDK 或 curl，配置协议和接口地址，验证第一次调用。",
  },
  "/guide/codex/": {
    title: "Codex CLI 配置教程",
    description:
      "在 Codex 的 config.toml 中配置模型、API 地址与环境变量，使用 Responses 协议和 SSE 流式输出，检查会话和工具调用。",
  },
  "/guide/claude-code/": {
    title: "Claude Code 的 Messages 接入教程",
    description:
      "为 Claude Code 配置网关根地址和独立客户密钥，指定模型、限制输出并检查 Messages 的流式调用和用量。",
  },
  "/guide/opencode/": {
    title: "OpenCode 自定义供应商配置教程",
    description:
      "使用 OpenCode 的 OpenAI 兼容供应商配置 Chat Completions 地址、模型与密钥环境变量，验证工具调用和计费。",
  },
  "/guide/cc-switch/": {
    title: "用 CC Switch 接入 Codex",
    description:
      "在 CC Switch 中添加自定义 Codex 供应商，选择 Responses 协议，填写模型与 API 密钥，切换配置并验证生效。",
  },
  "/guide/python/": {
    title: "Python SDK 调用 Responses API",
    description:
      "使用 OpenAI Python SDK 配置 base_url、读取环境变量并发起 Responses 请求，获取输出和定位密钥、模型错误。",
  },
  "/guide/curl/": {
    title: "curl 测试 SSE 流式响应",
    description:
      "用 curl 校验可用模型与 Responses 接口的 SSE 事件流，识别完成事件，排查 HTTP 200 后断流及并发限流。",
  },
  "/terms/": {
    title: "使用条款与隐私政策",
    description:
      "了解服务使用范围、计费与退款、请求明细保留期限、账户安全及隐私申诉方式。",
  },
} as const;

/** 仅清单内的公开路径允许生成可索引 HTML，账户入口与业务 API 不在其中。 */
export type PublicPath = keyof typeof pages;

/** 教程内容随客户端分开，页面标题和链接文字保持一致。 */
export const guides = [
  {
    name: "Codex",
    path: "/guide/codex/",
    blurb: "设置本地配置文件，接入命令行开发环境。",
    setup:
      "将下方配置合并到 ~/.codex/config.toml。保留原有项目设置，已有同名配置项时更新对应值，避免重复声明。",
    check:
      "重启 Codex 并新建会话。先发送一条简短消息，再验证本地工具调用。遇到托管搜索功能报错时，请关闭需要单独计费的上游工具。",
  },
  {
    name: "Claude Code",
    path: "/guide/claude-code/",
    blurb: "使用 Messages 接口，地址填写站点根域名。",
    setup:
      "在 Bash 中执行以下配置。Claude Code 会自行追加 /v1/messages。请在新终端中只配置一种身份凭据。示例限制自动重试和实验性扩展，方便跨协议使用。",
    check:
      "启动 Claude Code 后发送一条简短消息，检查使用记录中的 /v1/messages。切换上游时请新建会话。已有签名思考内容需要原生 Messages 线路。",
  },
  {
    name: "OpenCode",
    path: "/guide/opencode/",
    blurb: "用 OpenAI 兼容供应商接入 Chat Completions。",
    setup:
      "选择已安装的主版本，把示例合并到 opencode.json。保留其他供应商配置，模型名区分大小写。",
    check:
      "重新启动 OpenCode，在 /models 中选择 TransferStation 下的目标模型。先验证流式文本，再尝试本地工具。自动生成标题等辅助功能也可能发起计费请求，可在使用记录中逐笔核对。",
  },
  {
    name: "CC Switch",
    path: "/guide/cc-switch/",
    blurb: "通过图形界面管理、切换 Codex 供应商。",
    setup:
      "打开 CC Switch，选择 Codex 客户端，添加自定义供应商。将下列参数分别填入对应字段，密钥栏使用你在控制台创建的 API 密钥。",
    check:
      "保存并切换到新供应商，重启 Codex。若地址重复出现 /v1，请检查客户端是否已经自动追加该路径。",
  },
  {
    name: "Python SDK",
    path: "/guide/python/",
    blurb: "用 OpenAI Python SDK 发送第一条请求。",
    setup:
      "在 Python 虚拟环境中运行 python -m pip install -U openai。SDK 会从环境变量读取密钥，代码中无需写入明文。",
    check:
      "运行脚本并查看 response.output_text。401 时检查环境变量是否传入当前进程，404 时核对模型名与 base_url。",
  },
  {
    name: "curl",
    path: "/guide/curl/",
    blurb: "在终端验证 API 连通性与流式事件。",
    setup:
      "在 Bash 或兼容终端中先运行第一条命令，确认返回的模型列表包含目标模型。再执行第二条命令，-N 会关闭 curl 输出缓冲，便于观察增量文本和结束事件。",
    check:
      "确认收到 response.completed。HTTP 200 只代表流已建立，若收到 error 或缺少终止事件，请先按请求编号核查使用记录。遇到 429 请等待后再试。",
  },
] as const satisfies readonly {
  name: string;
  path: PublicPath;
  blurb: string;
  setup: string;
  check: string;
}[];

/** 示例配置按客户端名称匹配，缺失客户端时由类型检查提示补齐。 */
export type GuideName = (typeof guides)[number]["name"];
