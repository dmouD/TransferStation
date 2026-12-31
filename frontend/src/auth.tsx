/** 登录和邮箱验证仅在不收录的账户入口加载，管理员动态码由服务端独立核验。 */
import { useState } from "react";
import { Alert, App, Button, Form, Input, Modal } from "antd";
import { ShieldCheck, ChevronDown } from "lucide-react";
import { api, type PublicInfo } from "./api";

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
  // 普通登录不显示、不提交管理员凭据。只有服务端核实密码并要求动态码，或用户主动选择时展开。
  const [admin, setAdmin] = useState(false);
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
      if (login && e instanceof Error && e.message.includes("动态码"))
        setAdmin(true);
      message.error((e as Error).message);
    } finally {
      setBusy(false);
    }
  };
  return (
    <Modal
      title={title}
      open
      onCancel={() => location.assign("/")}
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
        {login ? (
          <div className="adminOtp">
            <button
              type="button"
              className="otpToggle"
              onClick={() => setAdmin(!admin)}
              aria-expanded={admin}
            >
              <ShieldCheck size={16} />
              管理员登录 <ChevronDown size={15} />
            </button>
            {admin && (
              <Form.Item
                name="code"
                preserve={false}
                label="验证器动态码"
                extra="打开绑定的验证器 App，填写当前的 6 位数字。每 30 秒更新一次，普通账号无需填写。"
                rules={[
                  {
                    required: true,
                    pattern: /^[0-9]{6}$/,
                    message: "请输入 6 位验证器动态码",
                  },
                ]}
              >
                <Input
                  autoComplete="one-time-code"
                  inputMode="numeric"
                  maxLength={6}
                  placeholder="6 位动态码"
                />
              </Form.Item>
            )}
          </div>
        ) : (
          <div className="inline">
            <Form.Item
              label="邮箱验证码"
              name="code"
              rules={[{ required: true, message: "请输入验证码" }]}
            >
              <Input
                autoComplete="one-time-code"
                inputMode="numeric"
                maxLength={6}
              />
            </Form.Item>
            <Button loading={sending} onClick={send}>
              发送验证码
            </Button>
          </div>
        )}
        {register && (
          <p className="note">
            注册即表示同意<a href="/terms/">使用条款与隐私政策</a>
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
