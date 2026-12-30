# TransferStation

TransferStation 是面向 Codex 和 Responses SDK 的商业 API 网关。Go 服务负责客户、密钥、预付余额、兑换码、计量与风控，React 控制台提供自助服务和运营管理。RouterAPI 独立维护授权的上游、会话调度和诊断。平台只通过标准网关接口访问 RouterAPI。

```mermaid
flowchart LR
  Client[客户与管理员] --> N[Nginx HTTPS]
  N --> Web[React 静态文件]
  N --> Go[Go 商业网关]
  Go --> PG[(PostgreSQL)]
  Go --> Redis[(Redis)]
  Go -->|内部工作空间密钥| Router[RouterAPI]
  Router --> Pool[获授权的 API 渠道]
```

[查看桌面首页预览](docs/首页预览.png)

## 本地体验

Linux 环境需要 Go 1.27.5、Node.js 22.23 或更新的兼容版本、Docker、Python 3、OpenSSL 和 curl。先确保当前用户能运行 Docker。项目根目录执行下列命令。

```bash
# 当前工作区已在 .tools/go 中安装校验过的本机工具链。其他环境可使用系统 Go。
if [ -x .tools/go/bin/go ]; then export PATH="$PWD/.tools/go/bin:$PATH"; fi
(cd frontend && npm ci)
tests/integration.sh demo
```

打开 [本地演示](http://127.0.0.1:15321)。脚本将测试管理员凭据保存在终端指示的私有临时文件中。将其中的 Base32 密钥添加到验证器，使用六位动态码登录。演示只访问本机模拟服务，邮箱验证码自动填入表单。退出时临时数据一并清理。

1. 在管理端「兑换码管理」用唯一的模拟收款凭证生成一张兑换码，立即保存。
2. 注册另一个普通账号，进入「充值中心」兑换，再到「API 密钥」创建客户密钥。
3. 按「接入指南」中的 curl 示例调用测试模型 `ts-demo`。模拟服务仅用于协议与计费验证，不生成真实模型内容。
4. 查看「使用记录」和「账单中心」。模拟用量为输入 100、其中缓存 80、输出 10，单笔应扣 ¥0.000060。管理员可核对余额、退款、查询诊断编号并导入 RouterAPI 的每日 CSV。

## 客户端接口

生产基址示例为 `https://api.dcloud9.top/v1`。使用 `Authorization: Bearer sk-ts-...`。客户密钥只展示一次。Codex 的 `wire_api` 设为 `responses`，关闭 WebSocket 和自动重试。完整示例由站点根据域名和上架模型生成。

| 端点 | 能力 |
| --- | --- |
| GET /v1/models | 返回商业目录与上游可用模型的交集 |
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
deploy/build.sh
tests/deployment.sh
```

- 普通 Go 测试只执行不依赖服务的用例。集成脚本自动创建隔离容器，go 模式开启竞态检查，browser 模式使用 Google Chrome 验证生产构建，soak 模式使用十路并发持续 30 分钟，可用 `TS_SOAK=10s` 做短测。
- 部署演练额外需要 Docker Compose v2、Nginx、GnuPG 和 rsync，使用本机临时接收者、独立项目和高端口，验证备份解密、PostgreSQL 还原、模拟 SQLite 及密钥文件。
- 开发服务器可在 frontend 内运行 `npm run dev`，默认回环端口 5321，代理至本机 8210。自行运行 Go 服务时需要独立的 DATABASE_URL、REDIS_URL 和后文配置。不要把本地邮件模式发布到外网。

## 运维资料

- [单机部署、接入与恢复](docs/运维手册.md)
- [计费、接口和数据流](docs/计费与接口.md)
- [开发与中文注释规范](AGENTS.md)
- [初始架构讨论存档](docs/原始方案.md) 保留了最初的 New API 选型提案。当前实现采用独立 Go 网关。
