#!/usr/bin/env bash
# Linux 构建机须安装 Go、Node.js、Docker 和 ca-certificates。此脚本不改线上文件或容器。
set -euo pipefail
umask 022
# 构建机不应因登录环境遗留集成库地址而执行外部数据库测试。保留显式的公开域名和站名。
unset TS_TEST_PG TS_TEST_REDIS TS_ROUTE_SOAK TS_MARKET_SOAK TS_SOAK
cd "$(dirname "$0")/.."
tmp="$(mktemp -d)"
trap 'rm -rf -- "$tmp"' EXIT
image="${STATION_IMAGE:-transferstation:1.0.0}"
# scratch 镜像没有系统信任库。兼容 Debian 和 RHEL 系列的系统公共 CA 路径，
# 仅复制非空的公开证书包，找不到时在运行构建和覆盖镜像前明确失败。
bundle=""
for path in /etc/ssl/certs/ca-certificates.crt /etc/pki/tls/certs/ca-bundle.crt /etc/ssl/cert.pem; do
    if [[ -f "$path" && -r "$path" && -s "$path" ]]; then
        bundle=$path
        break
    fi
done
[[ -n "$bundle" ]] || { echo "缺少系统公共 CA 证书包，请安装 ca-certificates" >&2; exit 1; }
(
  cd backend
  go test ./...
  CGO_ENABLED=0 GOOS=linux go build -tags timetzdata -trimpath -ldflags='-s -w' -o "$tmp/station" ./cmd
)
(cd frontend && npm ci && npm run build)
cp -- "$bundle" "$tmp/ca-certificates.crt"
cp deploy/Dockerfile "$tmp/"
# 固定权限，不继承构建账号可能设置的 077 掩码。
chmod 0555 "$tmp/station"
chmod 0444 "$tmp/ca-certificates.crt"
docker build -t "$image" "$tmp"
printf '镜像 %s 已构建。前端静态文件位于 frontend/dist/。\n' "$image"
