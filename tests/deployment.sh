#!/usr/bin/env bash
# 隔离验证 Nginx、Compose、加密备份与恢复。只在测试临时目录创建 GPG 密钥和 RouterAPI 替身库。
# 使用预先构建的镜像，需 Docker Compose、Nginx、Python、GnuPG、OpenSSL、rsync。
set -euo pipefail
cd "$(dirname "$0")/.."
umask 077
tmp=$(mktemp -d)
export GNUPGHOME="$tmp/gpg" STATION_ENV_FILE="$tmp/env" COMPOSE_PROJECT_NAME="ts-drill-$$"
mkdir -m 700 "$GNUPGHOME" "$tmp/data" "$tmp/keys" "$tmp/router"
compose(){ docker compose --env-file "$STATION_ENV_FILE" "$@"; }
cleanup(){
    # 项目名含本次 PID，卷只包含本次演练数据，不允许复用现有生产项目。
    if [[ -s "$STATION_ENV_FILE" ]]; then compose down -v >/dev/null || true; fi
    gpgconf --kill gpg-agent || true
    rm -rf -- "$tmp"
}
trap cleanup EXIT
# 从空闲端口创建回环测试环境。禁用邮件外发，不加载生产 .env 中的任何变量。
unset DATABASE_URL SMTP_HOST SMTP_USER SMTP_PASSWORD SMTP_FROM ALERT_EMAIL ROUTER_PROVIDER_KEYS ROUTER_KEY ROUTER_HOST ROUTER_URL PUBLIC_ORIGIN PG_PORT API_PORT REDIS_PORT APP_SECRET ADMIN_TOTP_SECRET POSTGRES_PASSWORD REDIS_PASSWORD LOCAL_MAIL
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
openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj '/CN=api.dcloud9.top' -keyout "$tmp/privkey.pem" -out "$tmp/fullchain.pem" 2>/dev/null
{
    echo "pid $tmp/nginx.pid; error_log stderr; events {} http { access_log off;"
    # 非特权测试进程使用高端口，避免抢占宿主机已有站点。
    sed -e "s|/etc/letsencrypt/live/api.dcloud9.top|$tmp|g" -e "s/listen 80;/listen 127.0.0.1:18980;/" -e "s/listen 443 ssl/listen 127.0.0.1:18943 ssl/" deploy/nginx.conf
    echo 'server { listen 127.0.0.1:18443;'
    cat deploy/router-access.conf
    echo '} }'
} >"$tmp/nginx.conf"
nginx -t -e stderr -p "$tmp" -c "$tmp/nginx.conf"
compose up -d --wait
curl -fsS --retry 5 --retry-connrefused "http://127.0.0.1:$api/api/public" >/dev/null
export ROUTER_DATA_DIR="$tmp/router" BACKUP_DIR="$tmp/stage" DATA_DEST="$tmp/data" KEY_DEST="$tmp/keys"
openssl rand 32 > "$tmp/router/master.key"
python3 - "$tmp/router/workspace.db" <<'PY'
import sys,sqlite3
with sqlite3.connect(sys.argv[1]) as db:
    db.execute("CREATE TABLE fixture(v INTEGER)")
    db.execute("INSERT INTO fixture VALUES(42)")
PY
# 对两个临时收件人使用本机密钥环，测试结束一并清理。生产主机只应保存公钥。
for name in data keys; do
    gpg --quiet --batch --pinentry-mode loopback --passphrase '' --quick-generate-key "$name@example.test" rsa2048 encr 1d
done
export DATA_RECIPIENT=data@example.test KEY_RECIPIENT=keys@example.test
compose exec -T db psql -U station -d station -v ON_ERROR_STOP=1 <<'SQL'
INSERT INTO users(email,password) VALUES('test@example.test','disabled');
INSERT INTO wallets(uid,balance) VALUES(1,42000000);
INSERT INTO wallet_transactions(uid,kind,amount,balance,held,reference) VALUES(1,'adjust',42000000,42000000,0,'fixture');
SQL
deploy/backup.sh
mkdir "$tmp/recovery"
for name in data keys; do
    gpg --quiet --batch -d "$tmp/$name"/*.gpg | tar -C "$tmp/recovery" -xf -
done
cmp "$tmp/router/master.key" "$tmp/recovery/master.key"
cmp "$STATION_ENV_FILE" "$tmp/recovery/station.env"
python3 - "$tmp/recovery/workspace.db" <<'PY'
import sqlite3,sys
with sqlite3.connect(sys.argv[1]) as db:
    assert db.execute("SELECT v FROM fixture").fetchone() == (42,)
PY
compose exec -T db createdb -U station recovery
compose exec -T db pg_restore -U station --exit-on-error -d recovery < "$tmp/recovery/station.dump"
check=$(compose exec -T db psql -U station -d recovery -Atc "SELECT count(*) FROM users u JOIN wallets w ON u.id=w.uid WHERE w.balance=42000000 AND w.balance=(SELECT sum(amount) FROM wallet_transactions WHERE uid=u.id)")
test "$check" = 1
echo "独立恢复库的用户、余额、流水和模拟 RouterAPI 数据一致"
# 纯独立模式仅恢复网关数据库和持有直连主密钥的独立配置包，完全不读取 RouterAPI 目录。
mkdir "$tmp/only-data" "$tmp/only-keys" "$tmp/only-recovery"
unset ROUTER_DATA_DIR
BACKUP_MODE=station DATA_DEST="$tmp/only-data" KEY_DEST="$tmp/only-keys" deploy/backup.sh
for name in only-data only-keys; do
    gpg --quiet --batch -d "$tmp/$name"/*.gpg | tar -C "$tmp/only-recovery" -xf -
done
test ! -e "$tmp/only-recovery/workspace.db"
test ! -e "$tmp/only-recovery/master.key"
cmp "$STATION_ENV_FILE" "$tmp/only-recovery/station.env"
compose exec -T db pg_restore --list < "$tmp/only-recovery/station.dump" >/dev/null
echo "纯独立部署的数据库与密钥包校验通过"
