#!/usr/bin/env bash
# 隔离验证 Nginx、Compose、加密备份与恢复。只在测试临时目录创建 GPG 密钥和 RouterAPI 替身库。
# 使用预先构建的镜像，需 Docker Compose、Nginx、Python、GnuPG、OpenSSL、rsync。
set -euo pipefail
cd "$(dirname "$0")/.."
source tests/backup.sh
umask 077
tmp=$(mktemp -d)
project=$(openssl rand -hex 8)
# 显式限制演练使用的模板和独立卷，避免加载调用者的项目、覆盖文件和已有服务。
export STATION_ENV_FILE="$tmp/env" COMPOSE_PROJECT_NAME="ts-drill-$project" COMPOSE_FILE="$PWD/compose.yaml"
mkdir -m 700 "$tmp/data" "$tmp/keys" "$tmp/router"
compose(){ docker compose --env-file "$STATION_ENV_FILE" "$@"; }
cleanup(){
    # 项目名含本次随机标识，卷只包含本次演练数据，不允许复用现有生产项目。
    if [[ -s "$STATION_ENV_FILE" ]]; then compose down -v >/dev/null || true; fi
    stop_backup_agents "$tmp"
    rm -rf -- "$tmp"
}
trap cleanup EXIT
# 从空闲端口创建回环测试环境。禁用邮件外发，不加载生产 .env 中的任何变量。
unset COMPOSE_PROFILES COMPOSE_ENV_FILES ADMIN_EMAIL ADMIN_PASSWORD DATABASE_URL REDIS_URL SMTP_HOST SMTP_PORT SMTP_USER SMTP_PASSWORD SMTP_FROM ALERT_EMAIL
unset ROUTER_PROVIDER_KEYS ROUTER_KEY ROUTER_HOST ROUTER_URL PUBLIC_ORIGIN PG_PORT API_PORT REDIS_PORT APP_SECRET ADMIN_TOTP_SECRET POSTGRES_PASSWORD REDIS_PASSWORD LOCAL_MAIL
unset UPSTREAM_MASTER_KEY UPSTREAM_ALLOWED_ORIGINS BACKUP_MODE ROUTER_MASTER_FILE ROUTER_ENV_FILE
read -r pg redis api < <(python3 - <<'PY'
import socket
s=[socket.socket() for _ in range(3)]
for x in s: x.bind(("127.0.0.1",0))
print(*(x.getsockname()[1] for x in s))
PY
)
cat > "$STATION_ENV_FILE" <<ENV
PG_PORT=$pg
REDIS_PORT=$redis
API_PORT=$api
POSTGRES_PASSWORD=$(openssl rand -hex 32)
REDIS_PASSWORD=$(openssl rand -hex 32)
APP_SECRET=$(openssl rand -hex 32)
ADMIN_TOTP_SECRET=$(openssl rand 20 | base32)
UPSTREAM_MASTER_KEY=$(openssl rand -hex 32)
UPSTREAM_ALLOWED_ORIGINS='["http://127.0.0.1:1"]'
PUBLIC_ORIGIN=http://127.0.0.1:5321
LOCAL_MAIL=1
ENV
compose config --quiet
python3 -I -B tests/proxy.py

# verify_cache 同时核验进程实际身份、只读数据目录、租约淘汰策略和带认证的健康检查。
# 重启前后都检查，镜像升级时不能依赖首次启动的匿名卷权限。
verify_cache() {
    compose exec -T cache sh -ec '
        test "$(id -u)" != 0
        test "$(id -u)" = "$(id -u redis)"
        redis-cli --raw INFO server | grep -Eq "^process_id:1[[:space:]]*$"
        grep -Eq "^Uid:[[:space:]]+$(id -u)[[:space:]]" /proc/1/status
        grep -Eq "^NoNewPrivs:[[:space:]]+1$" /proc/1/status
        grep -Eq "^CapEff:[[:space:]]+0+$" /proc/1/status
        test ! -w /data
        test "$(redis-cli --raw ping)" = PONG
        test "$(redis-cli --raw CONFIG GET maxmemory-policy | tail -n1)" = noeviction
        test "$(redis-cli --raw CONFIG GET appendonly | tail -n1)" = no
        test -z "$(redis-cli --raw CONFIG GET save | tail -n1)"
    ' || { echo '演练 Redis 进程身份、权限或内存策略不符' >&2; exit 1; }
}
compose up -d --wait --wait-timeout 120
verify_cache
# 写入仅属于演练项目的标记，确保重启不会从匿名卷恢复本应失效的租约。
[[ $(compose exec -T cache redis-cli --raw SET ts:drill:restart fixture EX 600) == OK ]]
compose restart --no-deps cache
compose up -d --wait --wait-timeout 120
verify_cache
[[ $(compose exec -T cache redis-cli --raw EXISTS ts:drill:restart) == 0 ]] ||
    { echo '演练 Redis 重启后意外保留旧数据' >&2; exit 1; }
curl --noproxy '*' -fsS --max-time 5 --retry 5 --retry-connrefused "http://127.0.0.1:$api/api/public" >/dev/null
export ROUTER_DATA_DIR="$tmp/router" BACKUP_DIR="$tmp/stage" DATA_DEST="$tmp/data" KEY_DEST="$tmp/keys"
openssl rand 32 > "$tmp/router/master.key"
python3 - "$tmp/router/workspace.db" <<'PY'
import sys,sqlite3
with sqlite3.connect(sys.argv[1]) as db:
    db.execute("CREATE TABLE fixture(v INTEGER)")
    db.execute("INSERT INTO fixture VALUES(42)")
PY
# 仅在一次性演练库创建管理员。通过正式接口写入停用的模拟线路，使用业务代码加密。
# 密码只在子进程环境内传递，禁止向终端、命令行参数和测试日志输出。
(
    ADMIN_PASSWORD=$(openssl rand -hex 24)
    export ADMIN_EMAIL=drill@example.test ADMIN_PASSWORD
    compose run --rm -T --no-deps -e ADMIN_EMAIL -e ADMIN_PASSWORD api admin
    python3 -I -B tests/restore_route.py "$api" "$STATION_ENV_FILE"
)

# verify_station_restore 每种模式都新建独立目标，核对账户、冻结、余额流水和完整迁移清单。
# 先检查再执行应用启动，避免自动迁移掩盖备份缺表。创建空库失败时立即停止，禁止覆盖旧库。
verify_station_restore() (
    local target=$1 dump=$2 recovered=$3 check expected actual dbpass wrong file
    compose exec -T db createdb -U station "$target"
    compose exec -T db pg_restore -U station --exit-on-error -d "$target" < "$dump"
    check=$(compose exec -T db psql -U station -d "$target" -v ON_ERROR_STOP=1 -Atc "
        SELECT count(*) FROM users u JOIN wallets w ON u.id=w.uid
        WHERE u.email='test@example.test' AND w.balance=42000000 AND w.held=0
          AND w.balance=(SELECT sum(amount) FROM wallet_transactions WHERE uid=u.id)
          AND EXISTS(SELECT FROM upstream_routes WHERE id='recovery-route'
                     AND generation=1 AND NOT active AND octet_length(key_ciphertext)>0)")
    [[ "$check" == 1 ]] || { echo "$target 的余额、流水或加密线路不符" >&2; exit 1; }
    expected=$(for file in backend/migrations/*.sql; do basename "$file"; done | LC_ALL=C sort)
    actual=$(compose exec -T db psql -U station -d "$target" -v ON_ERROR_STOP=1 -Atc 'SELECT version FROM schema_migrations' | LC_ALL=C sort)
    [[ "$expected" == "$actual" ]] || { echo "$target 的迁移记录不匹配当前源码" >&2; exit 1; }

    # 只读取本脚本生成的十六进制密码，绝不执行还原文件。子进程从同批密钥包加载其余配置。
    # admin 会先调用与 API 相同的启动校验。错误主密钥必须因线路校验而失败，正确配对后
    # 在新库创建演练管理员，证明命令未误连原库。生产恢复不能执行这里的新增管理员操作。
    export STATION_ENV_FILE="$recovered"
    dbpass=$(sed -n 's/^POSTGRES_PASSWORD=//p' "$recovered")
    [[ "$dbpass" =~ ^[0-9a-f]{64}$ ]] || { echo '演练数据库口令格式不符' >&2; exit 1; }
    export DATABASE_URL="postgres://station:$dbpass@127.0.0.1:$pg/$target?sslmode=disable"
    ADMIN_PASSWORD=$(openssl rand -hex 24)
    export ADMIN_EMAIL=restored@example.test ADMIN_PASSWORD
    local -a run=(run --rm -T --no-deps -e DATABASE_URL -e ADMIN_EMAIL -e ADMIN_PASSWORD)
    wrong=$(openssl rand -hex 32)
    if UPSTREAM_MASTER_KEY="$wrong" compose "${run[@]}" -e UPSTREAM_MASTER_KEY api admin >"$tmp/rejected" 2>&1 ||
        ! grep -Fq '独立线路授权校验失败' "$tmp/rejected"; then
        echo "$target 未按预期拒绝错配的主密钥" >&2
        exit 1
    fi
    compose "${run[@]}" api admin
    check=$(compose exec -T db psql -U station -d "$target" -v ON_ERROR_STOP=1 -Atc "
        SELECT count(*) FROM users WHERE email='restored@example.test' AND admin")
    [[ "$check" == 1 ]] || { echo "$target 未通过恢复启动检查" >&2; exit 1; }
)

# 备份环只有已核实的两把公钥。两个离线恢复环分别持有私钥，测试结束一并清理。
prepare_backup_recipients "$tmp"
approve_backup_recipients "$DATA_RECIPIENT" "$KEY_RECIPIENT"
compose exec -T db psql -U station -d station -v ON_ERROR_STOP=1 <<'SQL'
INSERT INTO users(email,password) VALUES('test@example.test','disabled');
INSERT INTO wallets(uid,balance) SELECT id,42000000 FROM users WHERE email='test@example.test';
INSERT INTO wallet_transactions(uid,kind,amount,balance,held,reference)
    SELECT id,'adjust',42000000,42000000,0,'fixture' FROM users WHERE email='test@example.test';
SQL
deploy/backup.sh
mkdir "$tmp/recovery"
for name in data keys; do
    mkdir "$tmp/recovery/$name"
    extract_backup "$tmp" "$name" "$tmp/recovery/$name" "$tmp/$name"/*.gpg
done
cmp "$tmp/router/master.key" "$tmp/recovery/keys/master.key"
cmp "$STATION_ENV_FILE" "$tmp/recovery/keys/station.env"
[[ ! -e "$tmp/recovery/data/station.env" && ! -e "$tmp/recovery/data/master.key" ]]
[[ ! -e "$tmp/recovery/keys/station.dump" && ! -e "$tmp/recovery/keys/workspace.db" ]]
python3 - "$tmp/recovery/data/workspace.db" <<'PY'
import sqlite3,sys
with sqlite3.connect(sys.argv[1]) as db:
    assert db.execute("SELECT v FROM fixture").fetchone() == (42,)
PY
verify_station_restore recovery "$tmp/recovery/data/station.dump" "$tmp/recovery/keys/station.env"
echo "独立恢复库的用户、余额、流水、加密线路和模拟 RouterAPI 数据一致"
# 纯独立模式仅恢复网关数据库和持有直连主密钥的独立配置包，完全不读取 RouterAPI 目录。
mkdir "$tmp/only-data" "$tmp/only-keys" "$tmp/only-recovery"
unset ROUTER_DATA_DIR
BACKUP_MODE=station DATA_DEST="$tmp/only-data" KEY_DEST="$tmp/only-keys" deploy/backup.sh
for name in data keys; do
    mkdir "$tmp/only-recovery/$name"
    extract_backup "$tmp" "$name" "$tmp/only-recovery/$name" "$tmp/only-$name"/*.gpg
    test ! -e "$tmp/only-recovery/$name/workspace.db"
    test ! -e "$tmp/only-recovery/$name/master.key"
done
cmp "$STATION_ENV_FILE" "$tmp/only-recovery/keys/station.env"
[[ ! -e "$tmp/only-recovery/data/station.env" && ! -e "$tmp/only-recovery/keys/station.dump" ]]
verify_station_restore station_recovery "$tmp/only-recovery/data/station.dump" "$tmp/only-recovery/keys/station.env"
echo "纯独立部署的数据库与密钥包校验通过"
