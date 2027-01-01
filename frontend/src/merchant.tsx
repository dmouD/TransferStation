/** 商家身份、报价字段和订阅确认框由运营端与客户市场共用。使用稳定编号关联价格和账单。 */
import { Store } from "lucide-react";
import type { Row } from "./api";
import type { Action } from "./forms";
import type { Protocol } from "./protocols";

/** subscribed 是登录用户的订阅状态，configured 和 subscribers 仅在运营视图返回。 */
export interface Provider {
  id: string;
  name: string;
  description: string;
  active: boolean;
  subscribed?: boolean;
  configured?: boolean;
  /** 仅运营可见。有效属主的零售价必须通过商家中心提交。 */
  managed?: boolean;
  /** 运营修改采购时回传有效经营代次，避免归属变化后沿用旧页面。 */
  application_id?: number | null;
  subscribers?: number;
}
/** missing 表示没有线路具备对应能力。unavailable 表示线路具备能力但已停用或冷却。 */
type Availability = "available" | "missing" | "unavailable";

/** Compact 只对应 Responses 的压缩端点，不能和其他协议同时选中。 */
export type OfferEndpoint = Protocol | "compact";

/** 最近一小时的同一型号、同一接口样本。成功率为万分比，耗时为整次成功响应中位数（毫秒）。 */
interface Quality {
  availability?: Availability;
  available?: boolean;
  samples?: number;
  success_bps?: number | null;
  latency_ms?: number | null;
}
type Prefix = "" | `${Exclude<OfferEndpoint, "responses">}_`;

/** 报价编号关联不可变版本。只有普通 Responses 使用无前缀字段；旧目录可能缺少其他接口的统计。 */
export type Offer = Row & {
  id: number;
  provider: string;
  model: string;
  context_limit: number;
  output_limit: number;
  compact: boolean;
} & {
  [Field in keyof Quality as `${Prefix}${Field}`]: Quality[Field];
};
/** 同一目录在客户与运营接口的字段范围不同，后端单独授权并裁剪采购字段。 */
export interface MarketData {
  providers: Provider[];
  offers: Offer[];
  /** 仅运营目录返回。全局暂停时仍可维护报价，恢复可售后才参与提醒比较。 */
  channel_active?: boolean;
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
      ? `退订「${v.name}」后，所有密钥都将停止使用这家商家。限定商家的规则仍会保留，仅允许这家商家的项目将无法调用。已预留的请求照常结算，相关续聊需要开启新对话。`
      : `订阅后，路由规则允许使用「${v.name}」的密钥可以调用这家商家的在售模型。订阅免费，请求由中选商家处理并按当时报价计费。`,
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
