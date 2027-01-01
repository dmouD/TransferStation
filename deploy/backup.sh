#!/usr/bin/env bash
# 每日离线恢复材料。默认沿用含 RouterAPI 的完整备份。独立部署显式选择 station 模式。
# 由已获数据库备份权限的主机账号执行，禁止打开 shell 跟踪。
# 工作目录应为私有加密卷或容量足够的 tmpfs。密钥包使用不同接收者，分别同步到两个异地目录。
# GNUPGHOME 只存离线核实过用途的公钥。运维按手册在专用环设置直接信任，脚本绝不自动授信。
set -euo pipefail
umask 077
# 外部配置的相对路径均相对调用目录。只给 Compose 指定项目根目录，避免定时任务从其他
# 目录运行时，导出或传输与人工核对不同的文件。省略 STATION_ENV_FILE 才使用项目根 .env。
root=$(cd -- "$(dirname -- "$0")/.." && pwd -P)
: "${BACKUP_DIR:?指定备份暂存目录}"
: "${GNUPGHOME:?指定备份专用 GPG 公钥目录}"
: "${DATA_RECIPIENT:?指定数据库加密公钥指纹}" "${KEY_RECIPIENT:?指定密钥加密公钥指纹}"
: "${DATA_DEST:?指定数据库异地目标}" "${KEY_DEST:?指定密钥异地目标}"
[[ "$GNUPGHOME" = /* && -d "$GNUPGHOME" ]] || { echo "GNUPGHOME 须是已有公钥目录的绝对路径" >&2; exit 1; }
DATA_RECIPIENT=${DATA_RECIPIENT^^}
KEY_RECIPIENT=${KEY_RECIPIENT^^}

# destination_id 只生成比对标识，不改写真实 rsync 目标。解析本机符号链接，远端仅做
# 主机名和路径的词法规范化，无法判断远端别名、挂载及权限，仍需两个保管角色独立核实。
destination_id() {
    local value=$1 host path identity=""
    if [[ $value =~ ^rsync://([^@/]+@)?([^/]+)/(.*)$ ]]; then
        host=${BASH_REMATCH[2]}
        path=${BASH_REMATCH[3]}
        identity=daemon
    elif [[ $value =~ ^([^@:/]+@)?(\[[^]]+\]|[^/:]+)(::?)(.*)$ ]]; then
        host=${BASH_REMATCH[2]}
        path=${BASH_REMATCH[4]}
        if [[ ${BASH_REMATCH[3]} == :: ]]; then
            identity=daemon
        elif [[ $path == /* ]]; then
            # 同一主机上的绝对目录不因 SSH 登录账号不同而天然隔离。
            identity=ssh
        else
            identity="home:${BASH_REMATCH[1]}"
        fi
    else
        path=$(realpath -m -- "$value") || return 1
        printf 'local:%s\n' "$path"
        return
    fi
    [[ -n $path ]] || { echo "请填写完整的远端备份目录" >&2; return 1; }
    host=${host,,}
    path=$(realpath -ms -- "/$path") || return 1
    printf '%s:%s:%s\n' "$identity" "${host%.}" "$path"
}
data_target=$(destination_id "$DATA_DEST")
key_target=$(destination_id "$KEY_DEST")
[[ "$DATA_RECIPIENT" != "$KEY_RECIPIENT" && "$data_target" != "$key_target" ]] || { echo "备份与主密钥须分离保管" >&2; exit 1; }

# 禁用个人配置里可能附加的加密接收者和网络寻钥。direct 仅使用管理员在本环中
# 对指定主钥确认的有效性，不从其他用户签名推导信任，也不改变其他密钥环。
gpg_cmd=(gpg --no-options --homedir "$GNUPGHOME" --batch --no-tty --no-auto-key-locate --trust-model direct)
# check_recipient 只接受专用环中直接标为完全或最终有效的主钥，并核对当前的加密能力。
check_recipient() {
    local role=$1 fingerprint=$2
    # GnuPG 查询子钥时也会返回整把主钥。只比较 pub 对应的首个 fpr，避免把同一
    # 接收者的主钥、子钥或邮箱当作两个身份。大写 E 表示主钥或其可用子钥支持加密。
    if [[ ! "$fingerprint" =~ ^([0-9A-F]{40}|[0-9A-F]{64})$ ]] ||
        ! "${gpg_cmd[@]}" --with-colons --with-fingerprint --list-keys "$fingerprint" |
            awk -F: -v expected="$fingerprint" '
                $1 == "pub" { count++; valid = ($2 == "f" || $2 == "u") && $12 ~ /E/ && $12 !~ /D/ }
                $1 == "fpr" && !seen { seen = 1; primary = $10 }
                END { exit !(count == 1 && valid && ("x" primary) == ("x" expected)) }
            '; then
        echo "$role 接收者无效，请核对完整主钥指纹、直接信任和加密能力" >&2
        exit 1
    fi
}
# 必须在导出数据库或复制主密钥之前检查两个接收者。误用恢复密钥环也应立即终止。
if ! "${gpg_cmd[@]}" --with-colons --list-secret-keys | awk -F: '$1 == "sec" { found = 1 } END { exit found }'; then
    echo "无法确认备份专用密钥环只含公钥" >&2
    exit 1
fi
check_recipient 数据包 "$DATA_RECIPIENT"
check_recipient 密钥包 "$KEY_RECIPIENT"
# check_source 在首次导出前检查所有选择纳入恢复包的文件。拒绝空文件、目录和失效链接，
# 日志只说明角色，不输出配置值或实际文件名。
check_source() {
    [[ -f $2 && -s $2 && -r $2 ]] || { echo "缺少可读且非空的 $1 文件" >&2; exit 1; }
}
src="${STATION_ENV_FILE:-$root/.env}"
check_source STATION_ENV_FILE "$src"
src=$(realpath -e -- "$src")
# 不根据路径是否存在自动推测模式。避免兼容部署误删变量后产出缺少上游私有数据的成功备份。
mode="${BACKUP_MODE:-combined}"
case "$mode" in
    combined)
        : "${ROUTER_DATA_DIR:?指定 RouterAPI 数据目录，纯独立部署使用 BACKUP_MODE=station}"
        check_source workspace.db "$ROUTER_DATA_DIR/workspace.db"
        master="${ROUTER_MASTER_FILE:-$ROUTER_DATA_DIR/master.key}"
        check_source ROUTER_MASTER_FILE "$master"
        config="$ROUTER_DATA_DIR/config.toml"
        if [[ -e $config || -L $config ]]; then check_source config.toml "$config"; else config=""; fi
        if [[ -n ${ROUTER_ENV_FILE:-} ]]; then check_source ROUTER_ENV_FILE "$ROUTER_ENV_FILE"; fi
        ;;
    station) ;;
    *) echo "BACKUP_MODE 只能是 station 或 combined" >&2; exit 1 ;;
esac
mkdir -p -- "$BACKUP_DIR"
tmp=$(mktemp -d -- "$BACKUP_DIR/.stage.XXXXXXXX")
trap 'rm -rf -- "$tmp"' EXIT
stamp=$(date -u +%Y%m%dT%H%M%SZ)
db=(docker compose --project-directory "$root" --env-file "$src" exec -T db)
"${db[@]}" pg_dump -U station -d station -Fc > "$tmp/station.dump"
"${db[@]}" pg_restore --list < "$tmp/station.dump" >/dev/null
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
    cp -- "$master" "$tmp/secrets/master.key"
    if [[ -n $config ]]; then cp -- "$config" "$tmp/secrets/config.toml"; fi
    if [[ -n "${ROUTER_ENV_FILE:-}" ]]; then cp -- "$ROUTER_ENV_FILE" "$tmp/secrets/router.env"; fi
fi
# 两个包均先完成加密再同步。任一失败返回非零，定时任务应监测退出码，禁止自动删除上一批备份。
tar -C "$tmp" -cf - "${files[@]}" | "${gpg_cmd[@]}" --encrypt -r "$DATA_RECIPIENT" -o "$tmp/$stamp-data.tar.gpg"
tar -C "$tmp/secrets" -cf - . | "${gpg_cmd[@]}" --encrypt -r "$KEY_RECIPIENT" -o "$tmp/$stamp-keys.tar.gpg"
rsync -a -- "$tmp/$stamp-data.tar.gpg" "$DATA_DEST/"
rsync -a -- "$tmp/$stamp-keys.tar.gpg" "$KEY_DEST/"
echo "备份校验及传输成功 $stamp 模式 $mode"
