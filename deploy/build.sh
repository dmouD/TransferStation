#!/usr/bin/env bash
# Linux 构建机须安装 Go、Node.js、Docker 和 ca-certificates。此脚本不改线上文件或容器。
set -euo pipefail
umask 022
cd "$(dirname "$0")/.."
tmp="$(mktemp -d)"
trap 'rm -rf -- "$tmp"' EXIT
image="${STATION_IMAGE:-transferstation:1.0.0}"
(
  cd backend
  go test ./...
  CGO_ENABLED=0 GOOS=linux go build -tags timetzdata -trimpath -ldflags='-s -w' -o "$tmp/station" ./cmd
)
(cd frontend && npm ci && npm run build)
cp /etc/ssl/certs/ca-certificates.crt "$tmp/"
cp deploy/Dockerfile "$tmp/"
# 固定权限，不继承构建账号可能设置的 077 掩码。
chmod 0555 "$tmp/station"
chmod 0444 "$tmp/ca-certificates.crt"
docker build -t "$image" "$tmp"
printf '镜像 %s 已构建。前端静态文件位于 frontend/dist/。\n' "$image"
