#!/usr/bin/env bash
# 每日离线恢复材料。默认沿用含 RouterAPI 的完整备份。独立部署显式选择 station 模式。
# 由已获数据库备份权限的主机账号执行，禁止打开 shell 跟踪。
# 工作目录应为私有加密卷或容量足够的 tmpfs。密钥包使用不同接收者，分别同步到两个异地目录。
set -euo pipefail
umask 077
cd "$(dirname "$0")/.."
: "${BACKUP_DIR:?指定备份暂存目录}"
: "${DATA_RECIPIENT:?指定数据库加密公钥指纹}" "${KEY_RECIPIENT:?指定密钥加密公钥指纹}"
: "${DATA_DEST:?指定数据库异地目标}" "${KEY_DEST:?指定密钥异地目标}"
[[ "$DATA_RECIPIENT" != "$KEY_RECIPIENT" && "$DATA_DEST" != "$KEY_DEST" ]] || { echo "备份与主密钥须分离保管" >&2; exit 1; }
src="${STATION_ENV_FILE:-.env}"
test -s "$src"
# 不根据路径是否存在自动推测模式。避免兼容部署误删变量后产出缺少上游私有数据的成功备份。
mode="${BACKUP_MODE:-combined}"
case "$mode" in
    combined)
        : "${ROUTER_DATA_DIR:?指定 RouterAPI 数据目录，纯独立部署使用 BACKUP_MODE=station}"
        test -s "$ROUTER_DATA_DIR/workspace.db"
        master="${ROUTER_MASTER_FILE:-$ROUTER_DATA_DIR/master.key}"
        test -s "$master"
        ;;
    station) ;;
    *) echo "BACKUP_MODE 只能是 station 或 combined" >&2; exit 1 ;;
esac
mkdir -p "$BACKUP_DIR"
tmp=$(mktemp -d "$BACKUP_DIR/.stage.XXXXXXXX")
trap 'rm -rf -- "$tmp"' EXIT
stamp=$(date -u +%Y%m%dT%H%M%SZ)
docker compose --env-file "$src" exec -T db pg_dump -U station -d station -Fc > "$tmp/station.dump"
docker compose --env-file "$src" exec -T db pg_restore --list < "$tmp/station.dump" >/dev/null
mkdir "$tmp/secrets"
cp "$src" "$tmp/secrets/station.env"
files=(station.dump)
if [[ "$mode" == combined ]]; then
    # SQLite 在线备份 API 会合并已提交的 WAL 内容；不能直接复制运行中的 workspace.db。
python3 - "$ROUTER_DATA_DIR/workspace.db" "$tmp/workspace.db" <<'PY'
import pathlib, sqlite3, sys
source = sqlite3.connect(pathlib.Path(sys.argv[1]).resolve().as_uri()+"?mode=ro",uri=True)
target = sqlite3.connect(sys.argv[2])
with target:
    source.backup(target,pages=512)
if target.execute("pragma integrity_check").fetchone() != ("ok",):
    raise SystemExit("SQLite 备份校验失败")
target.close()
source.close()
PY
    files+=(workspace.db)
    cp "$master" "$tmp/secrets/master.key"
    if [[ -f "$ROUTER_DATA_DIR/config.toml" ]]; then cp "$ROUTER_DATA_DIR/config.toml" "$tmp/secrets/"; fi
    if [[ -n "${ROUTER_ENV_FILE:-}" ]]; then cp "$ROUTER_ENV_FILE" "$tmp/secrets/router.env"; fi
fi
# 两个包均先完成加密再同步。任一失败返回非零，定时任务应监测退出码，禁止自动删除上一批备份。
tar -C "$tmp" -cf - "${files[@]}" | gpg --batch --encrypt -r "$DATA_RECIPIENT" -o "$tmp/$stamp-data.tar.gpg"
tar -C "$tmp/secrets" -cf - . | gpg --batch --encrypt -r "$KEY_RECIPIENT" -o "$tmp/$stamp-keys.tar.gpg"
rsync -a -- "$tmp/$stamp-data.tar.gpg" "$DATA_DEST/"
rsync -a -- "$tmp/$stamp-keys.tar.gpg" "$KEY_DEST/"
echo "备份校验及传输成功 $stamp 模式 $mode"
