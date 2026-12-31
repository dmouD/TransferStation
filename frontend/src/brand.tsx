/** 品牌链接始终返回公开首页。 */
export function Brand({ site }: { site: string }) {
  return (
    <a className="brand" href="/">
      <img width="35" height="35" alt="" src="/mark.svg" />
      {site}
    </a>
  );
}
