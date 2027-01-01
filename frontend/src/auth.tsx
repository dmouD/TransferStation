/** 登录和邮箱验证仅在不收录的账户入口加载，管理员动态码由服务端独立核验。 */
import { useLayoutEffect, useRef, useState } from "react";
import { Alert, App, Button, Form, Input, Modal } from "antd";
import { ShieldCheck, ChevronDown, LockKeyhole, Mail } from "lucide-react";
import { api, type PublicInfo } from "./api";
import { StackArt } from "./art";
import { Brand } from "./brand";
import { newPasswordRules } from "./password";

interface AuthProps {
  mode: string;
  info: PublicInfo;
  done: () => Promise<void>;
  destination: string;
}

/** 保留弹窗和遮罩，仅替换表单。切换后聚焦新标题，避免键盘焦点随旧链接丢失。 */
export function Auth(props: AuthProps) {
  const { mode } = props;
  const title =
    mode === "login" ? "登录" : mode === "register" ? "注册" : "重置密码";
  const heading = useRef<HTMLHeadingElement>(null);
  useLayoutEffect(() => {
    heading.current?.focus({ preventScroll: true });
  }, [mode]);
  return (
    <Modal
      title={
        <h1 ref={heading} tabIndex={-1}>
          {title}
        </h1>
      }
      className="authDialog"
      classNames={{ mask: "authBackdrop" }}
      transitionName=""
      maskTransitionName=""
      modalRender={(panel) => (
        <div className="authLayout">
          <div className="authBrand">
            <Brand site={props.info.settings.site} />
            <StackArt />
            <p>Codex · Claude Code · OpenCode</p>
          </div>
          {panel}
        </div>
      )}
      open
      onCancel={() => location.assign("/")}
      width={860}
      footer={null}
    >
      <div className="authFrame">
        <AuthStep key={mode} {...props} title={title} />
      </div>
    </Modal>
  );
}

/** 只测量内容的自然高度，动画施加在外层网格。切换表单或收起动态码时，
 * 旧字段可以立即销毁，按钮仍能从当前位置平滑移动，不必保留密码或验证码做离场动画。
 */
function measureFields(node: HTMLDivElement | null) {
  const frame = node?.closest<HTMLElement>(".authFrame");
  if (!node || !frame || typeof ResizeObserver === "undefined") return;
  const observer = new ResizeObserver(([entry]) => {
    frame.style.gridTemplateRows = `${entry.contentRect.height}px auto`;
  });
  observer.observe(node);
  return () => observer.disconnect();
}

/** 每种模式使用独立表单实例。仅本地邮件替身会返回可直接填入表单的验证码。 */
function AuthStep({
  mode,
  info,
  done,
  title,
  destination,
}: AuthProps & { title: string }) {
  const { message } = App.useApp();
  const [form] = Form.useForm();
  // 切换模式后丢弃迟到的通知、验证码和跳转。已提交的写操作仍由服务端决定结果，不自动重放。
  const active = useRef(true);
  useLayoutEffect(() => {
    active.current = true;
    return () => {
      active.current = false;
    };
  }, []);
  const [busy, setBusy] = useState(false);
  // 发码和表单提交共用同步锁。按钮状态更新前的双击、回车和表单校验回调也要互斥。
  const pending = useRef(false);
  // 普通登录不显示、不提交管理员凭据。只有服务端核实密码并要求动态码，或用户主动选择时展开。
  const [admin, setAdmin] = useState(false);
  const [sending, setSending] = useState(false);
  const login = mode === "login",
    register = mode === "register";
  const send = async () => {
    if (!active.current || pending.current) return;
    pending.current = true;
    setSending(true);
    try {
      const { email } = await form.validateFields(["email"]);
      if (!active.current || form.getFieldValue("email") !== email) return;
      const res = await api("auth/code", { email });
      // 请求途中改了邮箱时，不能把上一邮箱的本机验证码填到新邮箱下。
      if (!active.current || form.getFieldValue("email") !== email) return;
      if (res.local_code) form.setFieldValue("code", res.local_code);
      message.success(
        res.local_code ? "本机验证码已填入" : "验证码已发送，有效期为 10 分钟",
      );
    } catch (e) {
      if (active.current && e instanceof Error) message.error(e.message);
    } finally {
      pending.current = false;
      if (active.current) setSending(false);
    }
  };
  const submit = async (values: object) => {
    if (!active.current || pending.current) return;
    pending.current = true;
    setBusy(true);
    try {
      await api("auth/" + mode, values);
      if (!active.current) return;
      if (login) {
        await done();
        if (active.current) location.hash = destination;
      } else {
        message.success(title + "成功，请登录");
        location.hash = "login";
      }
    } catch (e) {
      if (!active.current) return;
      if (login && e instanceof Error && e.message.includes("动态码"))
        setAdmin(true);
      message.error((e as Error).message);
    } finally {
      pending.current = false;
      if (active.current) setBusy(false);
    }
  };
  return (
    <>
      <div className="authClip">
        <div className="authStep" ref={measureFields}>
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
          <Form
            id="authForm"
            layout="vertical"
            form={form}
            onFinish={submit}
            size="large"
          >
            <Form.Item
              label="邮箱"
              name="email"
              rules={[
                { required: true, type: "email", message: "请输入正确的邮箱" },
              ]}
            >
              <Input autoComplete="email" prefix={<Mail size={17} />} />
            </Form.Item>
            <Form.Item
              label={login ? "密码" : "新密码"}
              name="password"
              rules={
                login
                  ? [{ required: true, message: "请输入密码" }]
                  : newPasswordRules
              }
            >
              <Input.Password
                prefix={<LockKeyhole size={17} />}
                placeholder={login ? undefined : "10 至 72 字节，按 UTF-8 计算"}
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
                <Button loading={sending} disabled={busy} onClick={send}>
                  发送验证码
                </Button>
              </div>
            )}
            {register && (
              <p className="note">
                注册即表示同意<a href="/terms/">使用条款与隐私政策</a>
              </p>
            )}
          </Form>
        </div>
      </div>
      <div className="authControls">
        <Button
          form="authForm"
          size="large"
          block
          type="primary"
          htmlType="submit"
          loading={busy}
          disabled={
            sending || (register && info.settings.registration === "closed")
          }
        >
          {title}
        </Button>
        <div className="authLinks">
          <a href={login ? "#register" : "#login"}>
            {login ? "注册账号" : "返回登录"}
          </a>
          {login && <a href="#reset">忘记密码</a>}
        </div>
      </div>
    </>
  );
}
