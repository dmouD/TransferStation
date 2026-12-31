/** 账户独立入口。并行读取会话、公开目录和工作区脚本，登录与控制台共用这次读取。 */
import { createRoot } from "react-dom/client";
import { prepareAccount } from "./accountSession";
import { AccountLoading, deferredView } from "./deferred";
import "./styles.css";
import "./prices.css";
import "./motion.css";

const request = prepareAccount();
const Account = deferredView(
  async () => (await import("./app")).Account,
  AccountLoading,
);
void Account.preload();
createRoot(document.getElementById("root")!).render(
  <Account request={request} />,
);
