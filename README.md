# TransferStation

TransferStation 是面向 Codex 和 Responses SDK 的商业 API 网关。Go 服务负责客户、密钥、预付余额、兑换码、上游调度、计量与风控。React 控制台提供自助服务和运营管理。

**第三阶段支持独立调度。** 平台和各商家可在「上游调度」中登记多条获准商用的 Responses 线路，设置主备、同级权重、型号范围与模型别名，核对目录或轮换凭据。独立部署无需 RouterAPI。原工作空间配置可以按池逐步接管。

客户在「商家市场」订阅商家，用「API 密钥 → 模型权限」选择价格优先、指定顺序或质量优先，按模型限定商家和单价，设置每次预留上限。目录预检可以切换同一商家的备线，跨商家跳过故障需明确开启。网关只发起一次推理，按冻结时的报价版本和实际用量结算。

- [第三阶段对照和待办](docs/功能对照.md) · [架构、选路与源码](docs/仓库架构.md) · [计费与接口](docs/计费与接口.md)
- [独立部署与接管](docs/运维手册.md) · [从 004 升级、后续更新与恢复](docs/更新指南.md)
- [上游调度预览](docs/上游调度预览.png) · [客户路由策略预览](docs/路由策略预览.png)

```mermaid
flowchart LR
  Client[客户与管理员] --> N[Nginx HTTPS]
  N --> Web[React 静态文件]
  N --> Go[Go 商业网关]
  Go --> PG[(PostgreSQL)]
  Go --> Redis[(Redis)]
  Go -->|标准池或订阅商家| Routes[独立线路池]
  Routes -->|选定一条授权| Pool[获准商用的 Responses 上游]
  Go -. 尚未接管的兼容池 .-> Router[可选 RouterAPI]
  Router --> Pool
```

界面预览使用模拟数据，图中价格仅作示例。[首页](docs/首页预览.png) · [模型价格](docs/模型价格预览.png) · [商家市场](docs/商家市场预览.png) · [商家管理](docs/商家管理预览.png) · [上游调度](docs/上游调度预览.png) · [路由策略](docs/路由策略预览.png) · [接入指南](docs/接入指南预览.png) · [在线试调](docs/在线试调预览.png) · [用量分析](docs/用量分析预览.png)

[仓库架构与代码入口](docs/仓库架构.md) · [后续开发、升级与回滚](docs/更新指南.md) · [计费与接口](docs/计费与接口.md)

首页只介绍服务。模型价格、接入指南、各客户端教程和条款使用独立网址，可直接分享和刷新。生产构建为每个公开页面生成带正文的 HTML、独立标题与描述、规范网址、分享卡片和结构化数据，并生成 `/sitemap.xml` 和 `/robots.txt`。登录、客户控制台及管理端统一使用 `/app/`，标记为不收录。

## 本地体验

Linux 环境需要 Go 1.27.5、Node.js 22.23 或更新的兼容版本、Docker、Python 3、OpenSSL 和 curl。先确保当前用户能运行 Docker。项目根目录执行下列命令。

```bash
# 当前工作区已在 .tools/go 中安装校验过的本机工具链。其他环境可使用系统 Go。
if [ -x .tools/go/bin/go ]; then export PATH="$PWD/.tools/go/bin:$PATH"; fi
(cd frontend && npm ci)
tests/integration.sh demo
```

打开 [本地演示](http://127.0.0.1:15321)。可直接访问 [模型价格](http://127.0.0.1:15321/prices/)、[接入指南](http://127.0.0.1:15321/guide/) 和 [使用条款](http://127.0.0.1:15321/terms/)。指南分为 Codex、CC Switch、Python SDK、curl 四篇独立教程。

普通账号用邮箱和密码登录。演示中的注册、重置密码使用本机模拟邮件，邮箱验证码自动填入表单。

管理员登录需要验证器动态码（TOTP）。从启动终端指示的私有临时文件 `admin.txt` 获取演示管理员信息。在 Google Authenticator 或 Microsoft Authenticator 中手动添加 Base32 密钥，选择基于时间的验证码。进入 [登录页](http://127.0.0.1:15321/app/#login)，填写管理员邮箱和密码，展开「管理员登录」，填入验证器当前显示的 6 位数字。动态码每 30 秒更新。请勿将 Base32 密钥填入登录框或分享给他人。停止演示会清理临时数据，重启后需要绑定本轮新密钥。

1. 在管理端「兑换码管理」用唯一的模拟收款凭证生成一张兑换码，立即保存。
2. 注册另一个普通账号，进入「充值中心」兑换，再到「API 密钥」创建客户密钥。
3. 在「模型价格」输入 Token 数试算并排序，选择型号后进入对应教程。控制台还可为单个项目创建指定模型的密钥，已有密钥在「API 密钥 → 模型权限」调整。
4. 在「在线试调」输入刚保存的密钥，或按 curl 示例调用测试模型 `ts-demo`。模拟服务只验证协议与计费。在真实环境点击「发送并计费」会消耗密钥所属账户的余额。
5. 从试调结果查看该请求的「使用记录」，再按模型、密钥或商家查看「用量分析」并核对「账单中心」。模拟用量为输入 100、其中缓存 80、输出 10，平台标准价单笔应扣 ¥0.000060。管理员可核对余额、退款、查询诊断编号并导入合并后的上游每日 CSV。
6. 在[商家市场](http://127.0.0.1:15321/app/#providers)订阅两家演示商家。`ts-demo` 默认价格优先时，输出上限 256 优先 north，4,000 时优先 south。点击「核对可用报价」不会调用推理。用「创建比价密钥」生成项目密钥后，去试调并按商家核对使用记录。
7. 在管理端「上游调度」选择演示回环源，登记两条 `north` 线路，使用两个不同的虚构测试令牌（如 `fixture-north-a`、`fixture-north-b`），优先级都设为 10，权重分别为 3、1。开启线路并核对目录。可再添加优先级 20 的备线。首条保存后该池即接管旧授权。演示结束会清除全部临时数据。

## 正式配置

运行数据库迁移 005、006 后，独立模式需要在所有 API 实例设置单独生成的 `UPSTREAM_MASTER_KEY`（64 位十六进制）和 `UPSTREAM_ALLOWED_ORIGINS`（HTTPS 源的 JSON 数组）。先在后台建立 `station` 标准池，再配置商家池。上游密钥在服务端加密保存，主密钥与数据库备份分开保管。仅用兼容模式可保留原 `ROUTER_URL`、`ROUTER_KEY` 和可选的 `ROUTER_PROVIDER_KEYS`。不要把真实凭据写入仓库。

## 客户端接口

生产基址示例为 `https://api.dcloud9.top/v1`。使用 `Authorization: Bearer sk-ts-...`。客户密钥只展示一次。Codex 的 `wire_api` 设为 `responses`，关闭 WebSocket 和自动重试。完整示例由站点根据域名和上架模型生成。

| 端点 | 能力 |
| --- | --- |
| GET /v1/models | 返回商业目录、密钥授权与上游可用模型的交集 |
| POST /v1/responses | JSON、SSE、文本历史、本地函数和自定义工具、同客户前序响应 |
| POST /v1/responses/compact | 仅对显式启用且上游支持的模型开放非流式压缩 |

不开放 Chat Completions、Claude、Gemini、WebSocket、独立文件存储、后台任务或另外收费的托管工具。Codex 使用本地工具和 Responses 协议，客户端请求托管搜索等功能会收到 400。首发采用人民币人工确认收款、兑换码充值和标准按量价格。支付网关及订阅套餐不在本版范围内。

## 验证

```bash
(cd backend && gofmt -l cmd internal migrations && go vet ./... && go test ./...)
(cd frontend && npm ci && npm run build)
tests/integration.sh go
tests/integration.sh browser
tests/integration.sh soak
TS_ROUTE_SOAK=1 tests/integration.sh soak
deploy/build.sh
tests/deployment.sh
```

- 普通 Go 测试只执行不依赖服务的用例。集成脚本自动创建隔离容器，go 模式开启竞态检查，browser 模式使用 Google Chrome 验证生产构建，soak 模式使用十路并发持续 30 分钟，设置 `TS_ROUTE_SOAK=1` 可验证双商家四条独立线路的 3∶1 加权分流和逐笔核账。可用 `TS_SOAK=10s` 做短测。
- 部署演练额外需要 Docker Compose v2、Nginx、GnuPG 和 rsync，使用本机临时接收者、独立项目和高端口，验证备份解密、PostgreSQL 还原、可选的模拟 RouterAPI SQLite 和纯独立模式密钥包。
- 开发服务器可在 frontend 内运行 `npm run dev`，默认回环端口 5321，代理至本机 8210。自行运行 Go 服务时需要独立的 DATABASE_URL、REDIS_URL 和后文配置。不要把本地邮件模式发布到外网。

## 运维资料

- [单机部署、接入与恢复](docs/运维手册.md)
- [计费、接口和数据流](docs/计费与接口.md)
- [开发与中文注释规范](AGENTS.md)
- [初始架构讨论存档](docs/原始方案.md) 保留了最初的 New API 选型提案。当前实现采用独立 Go 网关。
