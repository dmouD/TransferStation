/** 商家身份、报价字段和订阅确认框由运营端与客户市场共用。使用稳定编号关联价格和账单。 */
import { Store } from "lucide-react";
import type { Row } from "./api";
import type { Action } from "./forms";

/** subscribed 是登录用户的订阅状态，configured 和 subscribers 仅在运营视图返回。 */
export interface Provider {
  id: string;
  name: string;
  description: string;
  active: boolean;
  subscribed?: boolean;
  configured?: boolean;
  subscribers?: number;
}
/** 报价编号关联不可变版本，输入与输出上限取发布时标准型号的能力。 */
type Offer = Row & {
  id: number;
  provider: string;
  model: string;
  context_limit: number;
  output_limit: number;
  compact: boolean;
};
/** 同一目录在客户与运营接口的字段范围不同，后端单独授权并裁剪采购字段。 */
export interface MarketData {
  providers: Provider[];
  offers: Offer[];
  configured?: string[];
  models?: { model: string; active: boolean }[];
}
/** 将操作说明交给工作区的统一表单，成功后由父组件刷新。 */
export type Edit = (action: Action) => void;

/** 确认框明确影响范围。只提交目标状态和编号，服务端在事务里根据会话判断归属。 */
export function subscriptionAction(v: Provider): Action {
  return {
    title: v.subscribed ? "取消订阅" : "订阅商家",
    path: "subscriptions",
    fields: [],
    extra: { provider: v.id, subscribed: !v.subscribed },
    danger: v.subscribed,
    description: v.subscribed
      ? `退订「${v.name}」后，所有自动比价密钥将停止使用这家商家。已预留的请求照常结算，相关续聊需要开启新对话。`
      : `允许所有自动比价密钥使用「${v.name}」的在售模型。中选后请求会通过 RouterAPI 交给该商家处理。订阅免费，调用按当时的报价计费。`,
  };
}

/** 商家标识用于核对账单。商家名称可能变更，因此在客户和运营视图中持续显示稳定编号。 */
export function MerchantName({ v }: { v: Provider }) {
  return (
    <div className="merchantName">
      <span className="merchantIcon">
        <Store size={19} aria-hidden />
      </span>
      <div>
        <strong>{v.name}</strong>
        <small>{v.id}</small>
      </div>
    </div>
  );
}
