/** 公开页面从服务端加载可售型号。所有接入示例都用占位密钥，避免复制配置时泄露客户凭证。 */
import { useState } from "react";
import { Alert, App, Button, Form, Input, Modal, Segmented } from "antd";
import {
  ArrowRight,
  BookOpen,
  ChevronRight,
  Terminal,
  Layers,
  ShieldCheck,
  Activity,
} from "lucide-react";
import { api, hold, money, type PublicInfo } from "./api";
import { CopyButton } from "./common";
import { StackArt } from "./art";

/** HTML 锚点由路由切换后滚动定位，同一套价目表同时用于控制台与官网。 */
export function Prices({ info }: { info: PublicInfo }) {
  return (
    <section className="prices" id="prices">
      <div className="sectionTop">
        <div>
          <h2>模型价格</h2>
          <p>按实际用量计费，单位为人民币元 / 百万 Token</p>
        </div>
        <span className="capsule">
          <Layers size={14} />
          标准档
        </span>
      </div>
      {info.prices.length ? (
        <div className="tableWrap">
          <table>
            <thead>
              <tr>
                {[
                  "模型",
                  "未缓存输入",
                  "缓存输入",
                  "输出",
                  "最高预留 / 次",
                  "上下文 / 输出上限",
                ].map((x) => (
                  <th key={x}>{x}</th>
                ))}
              </tr>
            </thead>
            <tbody>
              {info.prices.map((p) => (
                <tr key={String(p.model)}>
                  <td>
                    <strong>{p.model}</strong>
                    {p.compact && <span className="chip">Compact</span>}
                  </td>
                  <td>{money(p.input)}</td>
                  <td>{money(p.cached)}</td>
                  <td>{money(p.output)}</td>
                  <td>{money(hold(p))}</td>
                  <td>
                    {Number(p.context_limit).toLocaleString()} /{" "}
                    {Number(p.output_limit).toLocaleString()}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      ) : (
        <div className="empty">暂未开放模型，请稍后再来。</div>
      )}
      <p className="note">
        请求前按完整上下文和输出上限冻结余额，结算后释放差额。未报告缓存明细时按未缓存输入计费。用量不明时最多待核约
        30 分钟。
      </p>
    </section>
  );
}

/** 接入指南禁用客户端自动重试，避免在长推理断开后再次发起计费请求。 */
export function Guide({ info }: { info: PublicInfo }) {
  const [tab, setTab] = useState("Codex");
  const url = location.origin + "/v1",
    model = String(info.prices[0]?.model ?? "MODEL_ID");
  const snippets: Record<string, string> = {
    Codex: [
      'model_provider = "station"',
      'model = "' + model + '"',
      "",
      "[model_providers.station]",
      'name = "TransferStation"',
      'base_url = "' + url + '"',
      'env_key = "OPENAI_API_KEY"',
      'wire_api = "responses"',
      "supports_websockets = false",
      "request_max_retries = 0",
      "stream_max_retries = 0",
    ].join("\n"),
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
      "from openai import OpenAI",
      "",
      'client = OpenAI(base_url="' + url + '", max_retries=0)',
      "response = client.responses.create(",
      '    model="' + model + '", input="Hello" ',
      ")",
      "print(response.output_text)",
    ].join("\n"),
    curl: [
      "curl -N " + url + "/responses",
      '-H "Authorization: Bearer $OPENAI_API_KEY"',
      '-H "Content-Type: application/json"',
      "-d '" + JSON.stringify({ model, input: "Hello", stream: true }) + "'",
    ].join(" "),
  };
  return (
    <section id="guide">
      <h2>接入指南</h2>
      <p>
        创建 API 密钥后，将它设为本机环境变量 <code>OPENAI_API_KEY</code>
        。只通过受信任的客户端使用。
      </p>
      <Segmented
        options={Object.keys(snippets)}
        value={tab}
        onChange={setTab}
      />
      <p>
        {tab === "Codex"
          ? "将以下配置合并到 ~/.codex/config.toml，重启 Codex 后生效。"
          : tab === "CC Switch"
            ? "在 CC Switch 中添加供应商，保存后切换至此配置。"
            : tab === "Python SDK"
              ? "安装 openai 包后运行以下代码。"
              : "在终端执行以下命令测试流式输出。"}
      </p>
      <div className="code">
        <CopyButton text={snippets[tab]} />
        <pre>{snippets[tab]}</pre>
      </div>
      <p className="note">
        支持 Responses 和 SSE 流式输出。仅已标注 Compact
        的模型支持远程压缩。首次测试会消耗余额。
      </p>
    </section>
  );
}

/** 首页在未发布价格时明确展示空状态，避免伪造可用模型、吞吐量或服务承诺。 */
export function Home({ info, logged }: { info: PublicInfo; logged: boolean }) {
  return (
    <main className="site">
      {info.settings.announcement && (
        <Alert type="info" title={info.settings.announcement} showIcon />
      )}
      <div className="hero">
        <div className="intro">
          <div className="eyebrow">
            <Terminal size={16} /> CODEX · RESPONSES API
          </div>
          <h1>
            一个密钥，
            <br />
            接入 <em>Codex</em>
          </h1>
          <p>
            为开发者提供统一的 Responses API 入口。
            <br />
            按量付费，每次调用的用量和费用都清晰可查。
          </p>
          <div className="actions">
            <Button
              type="primary"
              size="large"
              href={logged ? "#overview" : "#register"}
            >
              {logged ? "进入控制台" : "开始使用"}
              <ArrowRight size={17} />
            </Button>
            <Button size="large" href="#guide">
              <BookOpen size={17} />
              接入指南
            </Button>
          </div>
        </div>
        <StackArt />
      </div>
      <div className="features">
        {[
          [Terminal, "原生 Responses", "流式输出与本地工具调用"],
          [Activity, "透明计费", "区分输入、缓存和输出用量"],
          [ShieldCheck, "额度可控", "独立设置每把密钥的消费上限"],
        ].map(([Icon, x, y]) => {
          const Item = Icon as typeof Terminal;
          return (
            <div key={String(x)}>
              <i>
                <Item size={21} />
              </i>
              <div>
                <b>{String(x)}</b>
                <small>{String(y)}</small>
              </div>
            </div>
          );
        })}
      </div>
      <Prices info={info} />
      <Guide info={info} />
      <footer>
        <b>{info.settings.site}</b>
        <span>
          {
            {
              recent: "过去 15 分钟有成功调用",
              unknown: "近 15 分钟暂无成功记录",
              paused: "服务暂停",
              unlisted: "模型暂未开放",
            }[info.settings.service]
          }
        </span>
        <a href="#terms">
          使用条款与隐私 <ChevronRight size={14} />
        </a>
      </footer>
    </main>
  );
}

/** 服务规则同时告知用户异常扣费窗口、信息保留边界及争议处理所需的最小信息。 */
export function Terms({ info }: { info: PublicInfo }) {
  return (
    <main className="site terms">
      <h1>使用条款与隐私</h1>
      <h2>服务范围</h2>
      <p>
        本服务提供按量计费的开发工具接口。仅限合法、获得授权的用途。禁止欺诈、恶意自动化、侵权或滥用资源。异常请求可能被限流或暂停服务。
      </p>
      <h2>计费与退款</h2>
      <p>
        预付余额经兑换码入账，按请求发出时的价目表和上游报告用量扣费。断线、失败或取消仍可能计费。无法核实用量时，冻结金额在约
        30 分钟后释放。账单有误请在 30
        日内提供请求编号申请核查，核实后按原消费金额退回余额。
      </p>
      <h2>信息处理</h2>
      <p>
        请求内容经服务和上游供应商处理，请勿提交未获授权的敏感信息。本站默认不保存对话正文。账号、账务、审计数据用于履约与核查，请求明细保存
        30 天。会话使用必要 Cookie。请妥善保管 API 密钥。
      </p>
      <h2>购买、申诉与隐私联系</h2>
      <p>{info.settings.purchase || "请联系向您发放兑换码的管理员。"}</p>
      <Button href="#home">返回首页</Button>
    </main>
  );
}

/** 登录、注册与找回密码共用入口。仅在本地邮件替身模式下，接口才会把验证码直接填入表单。 */
export function Auth({
  mode,
  info,
  done,
}: {
  mode: string;
  info: PublicInfo;
  done: () => Promise<void>;
}) {
  const { message } = App.useApp();
  const [form] = Form.useForm();
  const [busy, setBusy] = useState(false);
  const [sending, setSending] = useState(false);
  const login = mode === "login",
    register = mode === "register",
    title = login ? "登录" : register ? "注册" : "重置密码";
  const send = async () => {
    setSending(true);
    try {
      await form.validateFields(["email"]);
      const res = await api("auth/code", {
        email: form.getFieldValue("email"),
      });
      if (res.local_code) form.setFieldValue("code", res.local_code);
      message.success(
        res.local_code ? "本机验证码已填入" : "验证码已发送，有效期为 10 分钟",
      );
    } catch (e) {
      if (e instanceof Error) message.error(e.message);
    } finally {
      setSending(false);
    }
  };
  const submit = async (values: object) => {
    if (busy) return;
    setBusy(true);
    try {
      await api("auth/" + mode, values);
      if (login) {
        await done();
        location.hash = "overview";
      } else {
        message.success(title + "成功，请登录");
        location.hash = "login";
      }
    } catch (e) {
      message.error((e as Error).message);
    } finally {
      setBusy(false);
    }
  };
  return (
    <Modal
      title={title}
      open
      onCancel={() => (location.hash = "home")}
      width={430}
      footer={null}
    >
      {register && info.settings.registration !== "open" && (
        <Alert
          title={
            info.settings.registration === "invite"
              ? "目前仅限已邀请的邮箱注册"
              : "暂停注册"
          }
          type="info"
        />
      )}
      <Form layout="vertical" form={form} onFinish={submit} size="large">
        <Form.Item
          label="邮箱"
          name="email"
          rules={[
            { required: true, type: "email", message: "请输入正确的邮箱" },
          ]}
        >
          <Input autoComplete="email" />
        </Form.Item>
        <Form.Item
          label={login ? "密码" : "新密码"}
          name="password"
          rules={[{ required: true, min: 10, message: "密码至少 10 位" }]}
        >
          <Input.Password
            autoComplete={login ? "current-password" : "new-password"}
          />
        </Form.Item>
        <div className="inline">
          <Form.Item
            label={login ? "管理员动态码（普通用户留空）" : "邮箱验证码"}
            name="code"
            rules={[{ required: !login, message: "请输入验证码" }]}
          >
            <Input autoComplete="one-time-code" inputMode="numeric" />
          </Form.Item>
          {!login && (
            <Button loading={sending} onClick={send}>
              发送验证码
            </Button>
          )}
        </div>
        {register && (
          <p className="note">
            注册即表示同意<a href="#terms">使用条款与隐私政策</a>
          </p>
        )}
        <Button
          block
          type="primary"
          htmlType="submit"
          loading={busy}
          disabled={register && info.settings.registration === "closed"}
        >
          {title}
        </Button>
      </Form>
      <div className="authLinks">
        <a href={login ? "#register" : "#login"}>
          {login ? "注册账号" : "返回登录"}
        </a>
        {login && <a href="#reset">忘记密码</a>}
      </div>
    </Modal>
  );
}
