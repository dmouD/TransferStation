/** 注册、重置和个人设置统一遵循服务端新密码的 UTF-8 字节限制。 */
import type { FormItemProps } from "antd";

/** 限制新密码为 10 至 72 字节。不要裁剪空格、截断或归一化输入。
 * 登录与改密时的原密码仅检查必填，让服务端核验历史密码。
 */
export const newPasswordRules: FormItemProps["rules"] = [
  { required: true, message: "请输入新密码" },
  {
    async validator(_, value?: string) {
      if (!value) return;
      const length = new TextEncoder().encode(value).byteLength;
      if (length < 10 || length > 72)
        throw new Error("密码长度应为 10 至 72 字节，按 UTF-8 计算");
    },
  },
];
