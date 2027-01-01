#!/usr/bin/env bash
# 独立运行时仅用临时目录、GnuPG、tar 和本地替身验证备份边界，不启动数据库或传输到外部。
# deployment.sh 复用前四个函数，用真正的 Compose 备份和恢复检验同一套公私钥隔离流程。

# prepare_backup_recipients 在两个独立恢复环生成临时私钥，只把公钥传给备份环。
# 数据包使用可加密的主钥，密钥包使用认证主钥和加密子钥，覆盖 GnuPG 的两种选钥路径。
prepare_backup_recipients() {
    local base=$1 role usage fingerprint
    export GNUPGHOME="$base/gpg"
    mkdir "$GNUPGHOME" "$base/offline-data" "$base/offline-keys"
    for role in data keys; do
        local -a offline=(gpg --no-options --homedir "$base/offline-$role" --quiet --batch --pinentry-mode loopback --passphrase '')
        usage=encr
        if [[ $role == keys ]]; then usage=cert; fi
        "${offline[@]}" --quick-generate-key "$role@example.test" rsa2048 "$usage" 1d
        fingerprint=$("${offline[@]}" --with-colons --list-keys | awk -F: '$1=="fpr" {print $10}')
        if [[ $role == keys ]]; then
            KEY_RECIPIENT=$fingerprint
            "${offline[@]}" --quick-add-key "$fingerprint" rsa2048 encr 1d
        else
            DATA_RECIPIENT=$fingerprint
        fi
        "${offline[@]}" --export "$fingerprint" | gpg --no-options --quiet --batch --import
    done
    export DATA_RECIPIENT KEY_RECIPIENT
}

# approve_backup_recipients 模拟独立核对。在实验中指纹取自对应恢复环，不从待验证的公钥环中选取。
approve_backup_recipients() {
    printf '%s:5:\n' "$@" | gpg --no-options --batch --quiet --trust-model direct --import-ownertrust
}

# extract_backup 确认另一接收者无法解密，再由对应恢复环解包。多份同名归档也不能悄悄跳过。
extract_backup() {
    local base=$1 role=$2 dest=$3 archive=$4 other=data
    [[ $# == 4 && -s "$archive" ]] || { echo "$role 归档缺失或不唯一" >&2; return 1; }
    if [[ $role == data ]]; then other=keys; fi
    if GNUPGHOME="$base/offline-$other" gpg --no-options --batch -d "$archive" >/dev/null 2>&1; then
        echo "$role 归档意外允许另一恢复环解密" >&2
        return 1
    fi
    GNUPGHOME="$base/offline-$role" gpg --no-options --quiet --batch -d "$archive" | tar -C "$dest" -xf -
}

# stop_backup_agents 只停止本轮创建的代理，失败或提前退出时也不接触宿主机的默认环。
stop_backup_agents() {
    local home
    for home in "$1/gpg" "$1/offline-data" "$1/offline-keys"; do
        if [[ -d "$home" ]]; then GNUPGHOME="$home" gpgconf --kill gpg-agent || true; fi
    done
}

if [[ ${BASH_SOURCE[0]} != "$0" ]]; then return; fi
set -euo pipefail
cd "$(dirname "$0")/.."
umask 077
tmp=$(mktemp -d)
trap 'stop_backup_agents "$tmp"; rm -rf -- "$tmp"' EXIT
mkdir "$tmp/bin" "$tmp/data" "$tmp/keys" "$tmp/recovery"
export PROJECT_ROOT=$PWD
export BACKUP_MODE=station BACKUP_DIR="$tmp/stage" STATION_ENV_FILE="$tmp/env"
export DATA_DEST="$tmp/data" KEY_DEST="$tmp/keys" FIXTURE="$tmp"
printf '虚构的配置\n' > "$STATION_ENV_FILE"
printf '模拟数据\0\xff\n' > "$tmp/fixture.dump"

# 替身只读写本轮临时目录。预检失败后不能导出明文或发出任一包，所有外部操作均留痕。
cat > "$tmp/bin/docker" <<'SH'
#!/usr/bin/env bash
set -eu
echo docker >> "$FIXTURE/actions"
[[ "$2" == --project-directory && "$3" == "$PROJECT_ROOT" && "$4" == --env-file && "$5" == "$FIXTURE/env" ]]
case "$*" in
    *' pg_dump '*) cat "$FIXTURE/fixture.dump" ;;
    *' pg_restore --list') cmp "$FIXTURE/fixture.dump" - ;;
    *) exit 1 ;;
esac
SH
cat > "$tmp/bin/rsync" <<'SH'
#!/usr/bin/env bash
set -eu
echo rsync >> "$FIXTURE/actions"
[[ "$1" == -a && "$2" == -- && $(realpath -m -- "$4") == "$FIXTURE/"* ]]
cp "$3" "$4"
SH
chmod +x "$tmp/bin/docker" "$tmp/bin/rsync"
export PATH="$tmp/bin:$PATH"
[[ $(command -v docker) == "$tmp/bin/docker" && $(command -v rsync) == "$tmp/bin/rsync" ]]

# reject_backup 要求错误发生在首次外部操作之前，防止其他命令碰巧失败导致误判。
reject_backup() {
    local label=$1
    shift
    if env "$@" bash deploy/backup.sh > "$tmp/result" 2>&1 || [[ -s "$tmp/actions" ]]; then
        echo "备份未在导出前拒绝 $label" >&2
        exit 1
    fi
}

prepare_backup_recipients "$tmp"
reject_backup 两把未经核对的公钥
approve_backup_recipients "$DATA_RECIPIENT"
reject_backup 未经核对的第二接收者
approve_backup_recipients "$KEY_RECIPIENT"
reject_backup 非专用密钥环 GNUPGHOME=
reject_backup 邮箱 DATA_RECIPIENT=data@example.test
reject_backup 短标识 DATA_RECIPIENT="${DATA_RECIPIENT: -16}"
reject_backup 同一接收者的不同大小写 KEY_RECIPIENT="${DATA_RECIPIENT,,}"
reject_backup 同目录尾斜线 KEY_DEST="$DATA_DEST/"
reject_backup 同目录相对路径 KEY_DEST="$DATA_DEST/subfolder/.."
reject_backup 同远端目录 DATA_DEST='a@Vault.Example.test:/srv/backup/' KEY_DEST='b@vault.example.test:/srv/./backup'
reject_backup 同远端模块 DATA_DEST='vault.example.test::archive/backup' KEY_DEST='rsync://vault.example.test/archive/backup/'
if ln -s "$DATA_DEST" "$tmp/alias" 2>/dev/null && [[ -L $tmp/alias ]]; then
    reject_backup 同目录符号链接 KEY_DEST="$tmp/alias"
fi
# 即使 combined 已配置必需材料，空的可选配置也必须在首次导出前发现。
mkdir "$tmp/router"
printf 'fixture' > "$tmp/router/workspace.db"
printf 'fixture' > "$tmp/router/master.key"
: > "$tmp/empty"
reject_backup 空站点环境文件 STATION_ENV_FILE="$tmp/empty"
reject_backup 空上游环境文件 BACKUP_MODE=combined ROUTER_DATA_DIR="$tmp/router" ROUTER_ENV_FILE="$tmp/empty"
: > "$tmp/router/config.toml"
reject_backup 空上游配置 BACKUP_MODE=combined ROUTER_DATA_DIR="$tmp/router"
reject_backup 缺失的公钥 KEY_RECIPIENT=0123456789ABCDEF0123456789ABCDEF01234567
subkey=$(gpg --no-options --batch --trust-model direct --with-colons --with-subkey-fingerprint --list-keys "$KEY_RECIPIENT" |
    awk -F: '$1=="sub" {subkey=1} $1=="fpr" && subkey {print $10}')
[[ -n "$subkey" ]]
reject_backup 用加密子钥替代主钥 KEY_RECIPIENT="$subkey"

# 即使接收者身份已确认，也不能使用没有加密能力或已过期的主钥。
offline=(gpg --no-options --homedir "$tmp/offline-keys" --batch --quiet)
"${offline[@]}" --pinentry-mode loopback --passphrase '' --quick-generate-key cert@example.test rsa2048 cert 1d
cert=$("${offline[@]}" --with-colons --list-keys cert@example.test | awk -F: '$1=="fpr" {print $10}')
# 仅对生成测试公钥的 GPG 进程指定过去的时间，备份脚本始终按真实时钟检查有效期。
"${offline[@]}" --faked-system-time 1609459200 --pinentry-mode loopback --passphrase '' --quick-generate-key expired@example.test rsa2048 encr 1d
expired=$("${offline[@]}" --with-colons --list-keys expired@example.test | awk -F: '$1=="fpr" {print $10}')
"${offline[@]}" --export "$cert" "$expired" | gpg --no-options --batch --quiet --import
approve_backup_recipients "$cert" "$expired"
reject_backup 无加密能力 KEY_RECIPIENT="$cert"
reject_backup 已过期 KEY_RECIPIENT="$expired"

# 模拟把同时拥有两把公钥和其中一把私钥的恢复环误用在备份机上。
gpg --no-options --batch --export "$DATA_RECIPIENT" | "${offline[@]}" --import
GNUPGHOME="$tmp/offline-keys" approve_backup_recipients "$DATA_RECIPIENT" "$KEY_RECIPIENT"
reject_backup 持有私钥的恢复环 GNUPGHOME="$tmp/offline-keys"

# 用户配置里的额外接收者不能改变包归属。小写指纹须精确解析，成功后暂存目录须清空。
echo "encrypt-to $KEY_RECIPIENT" > "$GNUPGHOME/gpg.conf"
# 从仓库外使用相对路径调用，以确认 Compose 使用项目配置，数据包和密钥包落在调用者指定目录。
(
    cd "$tmp"
    DATA_RECIPIENT="${DATA_RECIPIENT,,}" DATA_DEST=./data KEY_DEST=keys STATION_ENV_FILE=env BACKUP_DIR=stage \
        bash "$PROJECT_ROOT/deploy/backup.sh"
)
# 导入本次演练专属的吊销证书。第二轮必须在导出前停止，第一轮的两个包仍可恢复。
: > "$tmp/actions"
sed -n '/^:-----BEGIN PGP PUBLIC KEY BLOCK-----/,$ { s/^://; p; }' "$tmp/offline-keys/openpgp-revocs.d/$KEY_RECIPIENT.rev" |
    gpg --no-options --batch --quiet --trust-model direct --import
reject_backup 已吊销
for role in data keys; do
    mkdir "$tmp/recovery/$role"
    extract_backup "$tmp" "$role" "$tmp/recovery/$role" "$tmp/$role"/*.gpg
done
# 内容也必须隔离。把两个包解到同一目录再比对会漏掉任一包夹带另一包文件的错误。
cmp "$tmp/fixture.dump" "$tmp/recovery/data/station.dump"
cmp "$STATION_ENV_FILE" "$tmp/recovery/keys/station.env"
[[ ! -e "$tmp/recovery/data/station.env" && ! -e "$tmp/recovery/keys/station.dump" ]]
[[ -z $(find "$BACKUP_DIR" -mindepth 1 -print -quit) ]]
echo "公钥预检、分离加密和独立解密比对通过"
