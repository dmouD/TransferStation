# TransferStation

TransferStation 是面向 Codex、Claude Code、OpenCode 和兼容 SDK 的商业 API 网关。Go 服务负责客户、密钥、预付余额、兑换码、上游调度、计量与风控。React 控制台提供自助服务和运营管理。

**第五阶段开放商家入驻和自助报价。** 客户在「商家中心」申请，运营审核并绑定授权池。商家只维护自家模型的零售价，线路、密钥和采购条件由运营管理。首发审核，纯降价立即生效，有涨价就等 3 小时。任一单价较上一版上涨超过 25% 时，先审核，通过后再计时。客户可单独开启站内低价提醒和邮件摘要，两项默认关闭。全平台维护时保留审核与排期，恢复后按原时间复核。代运营报价首次可售时才比较，收件箱由后台分批写入。

[商家入驻与报价操作指南](docs/商家入驻与报价.md) · [商家中心](docs/商家中心预览.png) · [报价审核](docs/报价审核预览.png) · [低价提醒](docs/低价提醒预览.png)

**模型发现与接入。** 从首页预览进入「模型广场」搜索模型，查看平台和商家的整组报价，选好客户端后进入教程或试调。运营可以为平台和每家商户的各条线路指定 Responses、Messages 或 Chat Completions。网关在预扣前检查请求能否转换，按配置独立选路。RouterAPI 可继续为尚未接管的池服务。

[模型广场预览](docs/模型广场预览.png) · [窄屏](docs/模型广场窄屏预览.png) · [报价详情](docs/报价详情预览.png) · [三款客户端接入与支持范围](docs/客户端与协议.md)

客户在「商家市场」订阅商家，用「API 密钥 → 模型权限」选择价格优先、指定顺序或质量优先，按模型限定商家和单价，设置每次预留上限。目录预检可以切换同一商家的备线，跨商家跳过故障需明确开启。网关只发起一次推理，按冻结时的报价版本和实际用量结算。

- [第五阶段对照和待办](docs/功能对照.md) · [架构、选路与源码](docs/仓库架构.md) · [计费与接口](docs/计费与接口.md)
- [独立部署与接管](docs/运维手册.md) · [升级至 012、后续更新与恢复](docs/更新指南.md)
- [上游调度预览](docs/上游调度预览.png) · [客户路由策略预览](docs/路由策略预览.png)

```mermaid
flowchart LR
  Client[客户与管理员] --> N[Nginx HTTPS]
  N --> Web[React 静态文件]
  N --> Go[Go 商业网关]
  Go --> PG[(PostgreSQL)]
  Go --> Redis[(Redis)]
  Go -->|标准池或订阅商家| Routes[独立线路池]
  Routes -->|选定一条授权| Pool[获准商用的三种协议上游]
  Go -. 尚未接管的兼容池 .-> Router[可选 RouterAPI]
  Router --> Pool
```

界面预览使用模拟数据，图中价格仅作示例。[首页](docs/首页预览.png) · [模型价格](docs/模型价格预览.png) · [商家市场](docs/商家市场预览.png) · [商家管理](docs/商家管理预览.png) · [上游调度](docs/上游调度预览.png) · [路由策略](docs/路由策略预览.png) · [接入指南](docs/接入指南预览.png) · [在线试调](docs/在线试调预览.png) · [用量分析](docs/用量分析预览.png)

[仓库架构与代码入口](docs/仓库架构.md) · [后续开发、升级与回滚](docs/更新指南.md) · [计费与接口](docs/计费与接口.md)

首页预览三种在售模型的标准报价。模型广场、模型价格、接入指南、各客户端教程和条款使用独立网址，可直接分享和刷新。生产构建为每个公开页面生成带正文的 HTML、独立标题与描述、规范网址、分享卡片和结构化数据，并生成 `/sitemap.xml` 和 `/robots.txt`。登录、客户控制台及管理端统一使用 `/app/`，标记为不收录。

## 本地体验

Linux 环境需要 Go 1.27.5、Node.js 22.23 或更新的兼容版本、Docker、Python 3、OpenSSL 和 curl。先确保当前用户能运行 Docker。项目根目录执行下列命令。

```bash
# 当前工作区已在 .tools/go 中安装校验过的本机工具链。其他环境可使用系统 Go。
if [ -x .tools/go/bin/go ]; then export PATH="$PWD/.tools/go/bin:$PATH"; fi
(cd frontend && npm ci)
tests/integration.sh demo
```

打开 [本地演示](http://127.0.0.1:15321)。可直接访问 [模型价格](http://127.0.0.1:15321/prices/)、[接入指南](http://127.0.0.1:15321/guide/) 和 [使用条款](http://127.0.0.1:15321/terms/)。[独立模型广场](http://127.0.0.1:15321/models/) 支持按来源、型号、商家、入口协议、上下文、Compact 和可用状态筛选。可直接分享[一个型号的报价](http://127.0.0.1:15321/models/?model=ts-demo)。接入指南含 Codex、Claude Code、OpenCode、CC Switch、Python SDK、curl 六篇教程。

普通账号用邮箱和密码登录。新密码按 UTF-8 计算，长度为 10–72 字节。演示中的注册、重置密码使用本机模拟邮件，邮箱验证码自动填入表单。

管理员登录需要验证器动态码（TOTP）。从启动终端指示的私有临时文件 `admin.txt` 获取演示管理员信息。在 Google Authenticator 或 Microsoft Authenticator 中手动添加 Base32 密钥，选择基于时间的验证码。进入 [登录页](http://127.0.0.1:15321/app/#login)，填写管理员邮箱和密码，展开「管理员登录」，填入验证器当前显示的 6 位数字。动态码每 30 秒更新。请勿将 Base32 密钥填入登录框或分享给他人。停止演示会清理临时数据，重启后需要绑定本轮新密钥。

1. 在管理端「兑换码管理」用唯一的模拟收款凭证生成一张兑换码，立即保存。
2. 注册另一个普通账号，进入「充值中心」兑换，再到「API 密钥」创建客户密钥。新密钥和兑换码只展示一次，保存后点「我已保存」。刷新或离开页面后无法重新查看。
3. 在「模型价格」输入 Token 数试算并排序，选择型号后进入对应教程。控制台还可为单个项目创建指定模型的密钥，已有密钥在「API 密钥 → 模型权限」调整。
4. 在「在线试调」输入刚保存的密钥，或按 curl 示例调用测试模型 `ts-demo`。模拟服务只验证协议与计费。在真实环境点击「发送并计费」会消耗密钥所属账户的余额。
5. 从试调结果查看该请求的「使用记录」，再按模型、密钥或商家查看「用量分析」并核对「账单中心」。模拟用量为输入 100、其中缓存 80、输出 10，平台标准价单笔应扣 ¥0.000060。管理员可核对余额、退款、查询诊断编号并导入合并后的上游每日 CSV。
6. 在[商家市场](http://127.0.0.1:15321/app/#providers)订阅两家演示商家。`ts-demo` 默认价格优先时，输出上限 256 优先 north，4,000 时优先 south。点击「核对可用报价」只查询目录，不发起推理或改写线路健康。用「创建比价密钥」生成项目密钥后，去试调并按商家核对使用记录。
7. 在管理端「上游调度」选择演示回环源，为每条线路选择实际的上游协议。先用 Responses 登记两条 `north` 线路，使用两个不同的虚构测试令牌（如 `fixture-north-a`、`fixture-north-b`），优先级都设为 10，权重分别为 3、1。开启线路并核对目录。可再添加优先级 20 的 Messages 或 Chat 备线，这两种协议要关闭 Compact。首条保存后该池即接管旧授权。
8. 普通客户打开[低价提醒](http://127.0.0.1:15321/app/#alerts)并开启站内提醒，再从[商家中心](http://127.0.0.1:15321/app/#merchant)提交申请。运营在独立浏览器会话进入[入驻管理](http://127.0.0.1:15321/app/#admin/merchants)，选择已有的 `north` 商家并二次确认。为体验首发，可用该池尚未报价的 `orchid-2` 模型，先保证授权线路覆盖它。
9. 刷新商家中心，将 `ts-demo` 三项零售价分别降至 0.50、0.10、0.80 元 / 百万 Token，先预览再确认。提醒记录应显示 ¥0.0132 的整笔预留。只把缓存输入改到 0.13 元，涨幅 30%，运营到[报价审核](http://127.0.0.1:15321/app/#admin/merchants?tab=listings)通过后才开始 3 小时等待。此时客户仍按 0.10 元的缓存输入价购买，商家可撤回排期。
10. 通过 `Ctrl+C` 停止演示并清理本轮临时数据。完整流程、角色与截图见[商家入驻与报价](docs/商家入驻与报价.md)。

## 正式配置

数据库按顺序升级至 012，前后端与后台任务一起切换，不混跑旧版发布者。012 为报价增加首售记录、收件资格代次和投递进度，低余额提醒独立领取。新请求单列截断，按可信用量计费。成本对账把退款计入原请求日，钱包保留实际退款时间。升级前按[运维手册](docs/运维手册.md#首次核验与轮换)配置备份专用 `GNUPGHOME` 并核对、授权两个接收者，样例见 [backup.env.example](deploy/backup.env.example)。

旧商家继续由运营管理，原账号没有新增权限。独立模式需要在所有 API 实例设置单独生成的 `UPSTREAM_MASTER_KEY`（64 位十六进制）和 `UPSTREAM_ALLOWED_ORIGINS`（HTTPS 源的 JSON 数组）。先在后台建立 `station` 标准池，再配置商家池。上游密钥在服务端加密保存，主密钥与数据库备份分开保管。仅用兼容模式可保留原 `ROUTER_URL`、`ROUTER_KEY` 和可选的 `ROUTER_PROVIDER_KEYS`。不要把真实凭据写入仓库。

## 客户端接口

Codex 与 OpenCode 的基址以 `/v1` 结尾，Claude Code 填站点根地址。各入口均支持 `Authorization: Bearer sk-ts-...`。Messages 和目录也接受单独的 `x-api-key`。客户密钥只展示一次。Codex 的 `wire_api` 设为 `responses`，关闭 WebSocket 和自动重试。完整示例由站点根据域名和上架模型生成。

| 端点 | 能力 |
| --- | --- |
| GET /v1/models | 返回商业目录、密钥授权与上游可用模型的交集 |
| POST /v1/responses | Codex。文本历史、本地函数、函数分组、JSON 和 SSE。自定义工具及前序响应需原生线路 |
| POST /v1/messages | Claude Code。系统提示、文本、本地工具、JSON 和 SSE，要求 max_tokens |
| POST /v1/chat/completions | OpenCode。单候选文本、函数调用、JSON 和含用量的 SSE |
| POST /v1/responses/compact | 仅对显式启用且上游支持的模型开放非流式压缩 |

三种入口与三种上游支持基础文本及本地函数往返。不能无损转换的请求需要匹配的原生线路，具体见[兼容矩阵](docs/客户端与协议.md)。暂未开放 Gemini 独立协议、WebSocket、独立文件存储、后台任务或另外收费的托管工具。采用人民币人工确认收款、兑换码充值和标准按量价格。支付网关及订阅套餐不在本版范围内。

## 验证

```bash
(cd backend && gofmt -l cmd internal migrations && go vet ./... && go test ./...)
(cd frontend && npm ci && npm run build)
python3 -B -m unittest discover -s tests -p test_mock.py
tests/integration.sh go
tests/integration.sh browser
tests/integration.sh soak
TS_ROUTE_SOAK=1 tests/integration.sh soak
bash tests/backup.sh
bash tests/scripts.sh
python3 -I -B tests/proxy.py
deploy/build.sh
tests/deployment.sh
```

- 普通 Go 测试只执行不依赖服务的用例。集成脚本自动创建隔离容器，go 模式开启竞态检查，browser 模式使用 Google Chrome 验证生产构建，使用真实客户与运营会话跑入驻、降价提醒、涨价审核和撤回。soak 模式使用十路并发持续 30 分钟，设置 `TS_ROUTE_SOAK=1` 可验证双商家四条独立线路的 3∶1 加权分流和逐笔核账。可用 `TS_SOAK=10s` 做短测。
- `bash tests/backup.sh` 使用真实 GnuPG 和本地导出、传输替身检查公钥授权及恢复隔离。部署演练额外需要 Docker Compose、Nginx 和 rsync，使用本机临时接收者、独立项目和高端口，两种模式分别解密、还原到 PostgreSQL 新库并核账，兼容模式还验证模拟 RouterAPI SQLite。另核对 Redis 运行身份、重启后的认证和恢复库中的模拟加密线路。脚本测试使用本地替身，代理测试使用真实 Nginx 与临时证书。
- 开发服务器可在 frontend 内运行 `npm run dev`，默认回环端口 5321，代理至本机 8210。自行运行 Go 服务时需要独立的 DATABASE_URL、REDIS_URL 和后文配置。不要把本地邮件模式发布到外网。

## 运维资料

- [单机部署、接入与恢复](docs/运维手册.md)
- [计费、接口和数据流](docs/计费与接口.md)
- [开发与中文注释规范](AGENTS.md)
- [初始架构讨论存档](docs/原始方案.md) 保留了最初的 New API 选型提案。当前实现采用独立 Go 网关。
