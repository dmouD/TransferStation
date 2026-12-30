# 仅打包在隔离临时目录构建的静态二进制与公共 CA，避免把 .env 和宿主源码加入构建上下文。
FROM scratch
COPY ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY station /station
USER 65532:65532
ENTRYPOINT ["/station"]
