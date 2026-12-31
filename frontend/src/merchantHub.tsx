/** 商家中心与运营审核使用不同的会话接口。切换标签时卸载旧内容，避免把上一次
 * 审批表单带到新的商家。客户只有在读取到当前有效授权后才挂载自助报价。
 */
import { useState } from "react";
import { MerchantAccess, type MerchantAccessInfo } from "./merchantAccess";
import { deferredView } from "./deferred";
import "./merchantHub.css";

const Listings = deferredView(
  async () => (await import("./merchantListings")).MerchantListings,
  () => (
    <div className="pageLoading" role="status">
      正在载入报价…
    </div>
  ),
);

/** 入驻与报价分别按需加载。标签切换使用普通站内链接，可直接收藏审核队列。 */
export function MerchantHub({
  admin,
  listings,
}: {
  admin: boolean;
  listings: boolean;
}) {
  const [access, setAccess] = useState<MerchantAccessInfo | null>(null);
  if (!admin)
    return (
      <>
        <MerchantAccess admin={false} onAccess={setAccess} />
        {access && (
          <Listings
            key={access.id}
            admin={false}
            provider={access.provider}
            applicationId={access.id}
          />
        )}
      </>
    );
  return (
    <>
      <nav aria-label="审核类型" className="reviewTabs">
        <a
          href="#admin/merchants"
          aria-current={!listings ? "page" : undefined}
        >
          入驻管理
        </a>
        <a
          href="#admin/merchants?tab=listings"
          aria-current={listings ? "page" : undefined}
          onFocus={Listings.preload}
          onPointerEnter={Listings.preload}
        >
          报价审核
        </a>
      </nav>
      {listings ? (
        <Listings admin />
      ) : (
        <MerchantAccess admin onAccess={setAccess} />
      )}
    </>
  );
}
