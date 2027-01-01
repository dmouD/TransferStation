/** 当前账号的低价上架提醒。通知来自已提交的公开报价，订阅开关不会改变密钥和商家范围。
 * 邮件只投递到账户已有邮箱。页面不接收收件人、客户编号或任何上游信息。
 */
import { useCallback, useEffect, useRef, useState } from "react";
import { Alert, Button, Switch } from "antd";
import { ArrowUpRight, Bell, BellRing, Mail, TrendingDown } from "lucide-react";
import { money, timedApi } from "./api";
import type { AlertStatus } from "./alertBadge";
import "./priceAlerts.css";

interface AlertOptions {
  enabled: boolean;
  email: boolean;
  revision: number;
}

interface Listing {
  price_id: number;
  unread: boolean;
  model: string;
  provider: string;
  name: string;
  created: string;
  context_limit: number;
  output_limit: number;
  /** 上架时同规格的整笔预留及前一比较基线，均为人民币微元。 */
  reserve: number;
  previous: number;
  /** 只表示这一版仍在售，不能承诺此刻价格仍最低。 */
  current: boolean;
}

interface Inbox extends AlertOptions {
  items: Listing[];
}

const shanghai = new Intl.DateTimeFormat("zh-CN", {
  timeZone: "Asia/Shanghai",
  year: "numeric",
  month: "2-digit",
  day: "2-digit",
  hour: "2-digit",
  minute: "2-digit",
  hour12: false,
});

/** 单条记录固定展示上架时的快照。只把完整公开型号编码进新链接，进入广场重新读取最新报价。 */
function AlertRow({ item }: { item: Listing }) {
  return (
    <li className="priceAlertRow">
      <div className="priceAlertProduct">
        <strong>{item.model}</strong>
        <span>
          {item.name} <code>{item.provider}</code>
          {item.unread && <b className="alertUnread">未读</b>}
        </span>
        <time dateTime={item.created}>
          {shanghai.format(new Date(item.created))}
        </time>
      </div>
      <div className="priceAlertQuote">
        <div>
          <b>{money(item.reserve)}</b>
          <span>此前最低预留 {money(item.previous)}</span>
        </div>
        <span>
          上下文 {item.context_limit.toLocaleString("zh-CN")} · 输出上限{" "}
          {item.output_limit.toLocaleString("zh-CN")} Token
        </span>
      </div>
      <div className="priceAlertAction">
        <span data-active={item.current}>
          {item.current ? "此版本在售" : "此版本当前不可售"}
        </span>
        <a href={"/models/?model=" + encodeURIComponent(item.model)}>
          查看最新报价 <ArrowUpRight size={14} aria-hidden="true" />
        </a>
      </div>
    </li>
  );
}

/** 保存和读取都应返回完整的开关、代次与收件箱。代理返回的通用成功回执不能当作最新状态。
 * 两次请求各有独立的等待上限，提交超时不影响随后核对，离开页面时则一起终止。
 */
type InboxChange = AlertOptions | { price_id: number };
async function requestInbox(
  options: InboxChange | undefined,
  signal: AbortSignal,
) {
  const path =
    options && "price_id" in options ? "price-alerts/read" : "price-alerts";
  const data = await timedApi<Inbox>(path, options, signal);
  if (
    typeof data.enabled !== "boolean" ||
    typeof data.email !== "boolean" ||
    !Number.isSafeInteger(data.revision) ||
    !Array.isArray(data.items)
  )
    throw new Error("未取得完整的提醒状态");
  return data;
}

/** 两个开关即时保存，界面只展示服务器确认的状态。写入失败或版本冲突后仅重新 GET，
 * 禁止自动重放旧页面的开启请求。离开页面时取消读取并忽略迟到响应，服务端提交结果以下次查询为准。
 */
export function PriceAlerts({
  onStatus,
}: {
  onStatus: (status: AlertStatus) => void;
}) {
  const [inbox, setInbox] = useState<Inbox>();
  const [busy, setBusy] = useState(true);
  const [warning, setWarning] = useState("");
  const pending = useRef<AbortController | null>(null);
  useEffect(() => {
    if (inbox)
      onStatus({
        alerts_enabled: inbox.enabled,
        alerts_unread: inbox.enabled && inbox.items.some((item) => item.unread),
      });
  }, [inbox, onStatus]);
  const request = useCallback(async (options?: InboxChange) => {
    if (pending.current) return;
    const controller = new AbortController();
    pending.current = controller;
    const { signal } = controller;
    setBusy(true);
    setWarning("");
    try {
      const data = await requestInbox(options, signal);
      if (!signal.aborted) setInbox(data);
    } catch (error) {
      if (signal.aborted) return;
      if (options && (error as { status?: number }).status !== 401) {
        try {
          const current = await requestInbox(undefined, signal);
          if (!signal.aborted) {
            setInbox(current);
            setWarning(
              (error as { status?: number }).status === 409
                ? "提醒设置已在别处修改，已重新读取。"
                : "保存结果未确认，已重新读取当前设置。",
            );
          }
          return;
        } catch {
          if (signal.aborted) return;
          setWarning("保存结果未确认，请重新加载后核对提醒设置。");
        }
      }
      setInbox(undefined);
    } finally {
      if (pending.current === controller) {
        pending.current = null;
        setBusy(false);
      }
    }
  }, []);
  useEffect(() => {
    void request();
    return () => {
      pending.current?.abort();
      pending.current = null;
    };
  }, [request]);
  if (!inbox)
    return (
      <section className="panel empty" role="status">
        {busy ? (
          "正在读取低价提醒…"
        ) : (
          <div>
            {warning && <p>{warning}</p>}
            <Button onClick={() => void request()}>
              低价提醒读取失败，重新加载
            </Button>
          </div>
        )}
      </section>
    );
  const { enabled, email, revision, items } = inbox;
  return (
    <div className="priceAlerts">
      {warning && <Alert type="warning" title={warning} showIcon />}
      <section className="panel" aria-labelledby="alert-head" aria-busy={busy}>
        <h3 id="alert-head">最低预留提醒</h3>
        <p>
          当同一型号的最高预留低于平台标准价、其他在售商家及该商家上次实际可售的同规格报价时提醒你。暂停期间录入的报价在恢复可售后才比较，同一版本只提醒一次。
        </p>
        <div className="priceAlertControls">
          <div>
            <Bell size={18} aria-hidden="true" />
            <div>
              <b>站内提醒</b>
              <p id="alert-station-note">
                关注全部公开商家。开启后仅接收新提醒，不会自动订阅商家。
              </p>
            </div>
            <Switch
              aria-label="站内提醒"
              aria-describedby="alert-station-note"
              checked={enabled}
              disabled={busy}
              onChange={(next) =>
                void request({ enabled: next, email: false, revision })
              }
            />
          </div>
          <div>
            <Mail size={18} aria-hidden="true" />
            <div>
              <b>邮件摘要</b>
              <p id="alert-mail-note">
                发送到账号邮箱，每 30 分钟最多一封。关闭站内提醒后邮件也会关闭。
              </p>
            </div>
            <Switch
              aria-label="邮件摘要"
              aria-describedby="alert-mail-note"
              checked={email}
              disabled={busy || !enabled}
              onChange={(next) =>
                void request({ enabled, email: next, revision })
              }
            />
          </div>
        </div>
        <div className="priceAlertFormula">
          <TrendingDown size={17} aria-hidden="true" />
          <p>
            按标准倍率、全上下文未缓存输入和最大输出计算，合计后向上取整到微元。实际扣费取决于用量、缓存命中和密钥倍率，最低预留不保证实付最低。
          </p>
        </div>
      </section>
      <section className="panel" aria-labelledby="alerts-feed">
        <div className="priceAlertHeading">
          <h3 id="alerts-feed">提醒记录</h3>
          <div className="priceAlertFeedActions">
            <span>近 30 天最多 50 条 · 北京时间</span>
            {items.some((item) => item.unread) && (
              <Button
                size="small"
                disabled={busy}
                onClick={() => void request({ price_id: items[0].price_id })}
              >
                全部标为已读
              </Button>
            )}
          </div>
        </div>
        {items.length > 0 ? (
          <ul className="priceAlertList">
            {items.map((item) => (
              <AlertRow key={item.price_id} item={item} />
            ))}
          </ul>
        ) : (
          <div className="priceAlertEmpty" role="status">
            <BellRing size={24} aria-hidden="true" />
            <b>{enabled ? "暂时没有新的低价提醒" : "站内提醒尚未开启"}</b>
            <a href="/models/">
              浏览模型广场 <ArrowUpRight size={14} aria-hidden="true" />
            </a>
          </div>
        )}
      </section>
    </div>
  );
}
