#!/usr/bin/env bash
# 创建临时数据库、独立 Redis 和一次性测试凭据。无需当前目录的 .env，不连接真实 RouterAPI。
# 运行前安装 Go 与 Docker，演示和浏览器模式额外需要 Python 3 和 frontend 中 npm ci 安装的依赖。
# 浏览器测试默认使用 Chrome。服务仅监听回环地址，端口冲突或任一服务未就绪时清理并退出。
set -euo pipefail
cd "$(dirname "$0")/.."
# 测试进程只使用本次生成的依赖地址、身份与授权，禁止读取宿主机的邮件、运营或真实上游设置。
unset TS_TEST_PG TS_TEST_REDIS DATABASE_URL REDIS_URL PUBLIC_ORIGIN PUBLIC_SITE_NAME
unset APP_SECRET ADMIN_EMAIL ADMIN_PASSWORD ADMIN_TOTP_SECRET LOCAL_MAIL ALERT_EMAIL
unset SMTP_HOST SMTP_PORT SMTP_USER SMTP_PASSWORD SMTP_FROM UPSTREAM_MASTER_KEY UPSTREAM_ALLOWED_ORIGINS
unset ROUTER_HOST ROUTER_KEY ROUTER_URL ROUTER_PROVIDER_KEYS
case "${1:-go}" in
  go|soak|browser|demo) ;;
  *) echo "用法：tests/integration.sh [go|soak|browser|demo]" >&2; exit 2 ;;
esac
tmp=$(mktemp -d)
pg="" cache="" app="" mock="" web=""
cleanup(){
    # 只回收本轮记录的子进程和临时容器，不停止其他项目或沿用现有卷。
    for pid in "$web" "$app" "$mock"; do
        if [[ -n "$pid" ]]; then kill "$pid" 2>/dev/null || true; fi
    done
    for id in "$pg" "$cache"; do
        if [[ -n "$id" ]]; then docker rm -f "$id" >/dev/null || true; fi
    done
    rm -rf -- "$tmp"
}
trap cleanup EXIT
pw=$(openssl rand -hex 24)
pg=$(docker run --rm -d -e POSTGRES_PASSWORD="$pw" -p 127.0.0.1::5432 postgres:18-alpine@sha256:10a5c69a83035ab5239f5620d708520e8b28f5aa1f2b20143e6024532edadfb5)
cache=$(docker run --rm -d -p 127.0.0.1::6379 redis:8-alpine@sha256:21090af93f8324db2f0f0f4f38a7c60369d47d917e000c3423d89d2ae2883537)
# 初始化时仅套接字可用的临时 PostgreSQL 与尚未完成加载的 Redis 都不能当成就绪。
# 超过重试上限即终止，避免把依赖启动失败错误归类为应用回归。
wait_datastores() {
    local i reply
    for i in {1..60}; do
        if docker exec "$pg" pg_isready -h 127.0.0.1 -U postgres -t 1 >/dev/null &&
           reply=$(docker exec "$cache" redis-cli --raw ping) && [[ $reply == PONG ]]; then
            return 0
        fi
        sleep 0.5
    done
    echo "临时 PostgreSQL 或 Redis 未能就绪" >&2
    return 1
}
wait_datastores
pg_addr=$(docker port "$pg" 5432)
cache_addr=$(docker port "$cache" 6379)
[[ $pg_addr =~ ^127\.0\.0\.1:[0-9]+$ && $cache_addr =~ ^127\.0\.0\.1:[0-9]+$ ]] ||
    { echo '临时容器未映射到独立回环端口' >&2; exit 1; }
export TS_TEST_PG="postgres://postgres:$pw@$pg_addr/postgres?sslmode=disable"
redis="redis://$cache_addr"
export TS_TEST_REDIS="$redis/2"
case "${1:-go}" in
  go) (cd backend && go test -count=1 -race -timeout=3m ./...) ;;
  soak) (cd backend && TS_SOAK="${TS_SOAK:-30m}" go test -count=1 -timeout=40m -run '^TestSoak$' -v ./internal) ;;
  browser|demo)
    # 禁止使用继承的管理员、邮件配置和真实上游地址。端口已占用时必须退出，避免连到现有服务。
    if [[ "$1" == browser ]]; then
        export TS_API_PORT=18211 TS_WEB_PORT=15322 TS_MOCK_PORT=18325
    else
        export TS_API_PORT=18210 TS_WEB_PORT=15321 TS_MOCK_PORT=18324
    fi
    export PORT="$TS_API_PORT" PUBLIC_ORIGIN="http://127.0.0.1:$TS_WEB_PORT" LOCAL_MAIL=1
    export DATABASE_URL="$TS_TEST_PG" REDIS_URL="$redis/3" APP_SECRET="$(openssl rand -hex 32)"
    export ADMIN_EMAIL=admin@example.test ADMIN_PASSWORD="$(openssl rand -hex 16)" ADMIN_TOTP_SECRET="$(openssl rand 20 | base32)"
    # 浏览器测试保持最小目录，演示模式单独扩展为六款虚构模型。
    export TS_MOCK_EXTRA_MODELS=0
    # 隔离的允许清单只有回环替身。浏览器用例从没有 RouterAPI 的空库开始，在后台建立独立上游。
    export UPSTREAM_MASTER_KEY="$(openssl rand -hex 32)"
    export UPSTREAM_ALLOWED_ORIGINS="[\"http://127.0.0.1:$TS_MOCK_PORT\"]"
    if [[ "$1" == demo ]]; then
        # 演示先提供兼容池，允许使用模拟授权在后台体验直连线路接管。
        export TS_MOCK_EXTRA_MODELS=1
        export ROUTER_PROVIDER_KEYS='{"north":"rp-mock-north","south":"rp-mock-south"}'
        export ROUTER_KEY=rp-mock ROUTER_URL="http://127.0.0.1:$TS_MOCK_PORT"
    fi
    (cd backend && go build -o "$tmp/station" ./cmd)
    "$tmp/station" admin
    "$tmp/station" & app=$!
    python3 tests/mock.py & mock=$!
    cd frontend
    # 演示和浏览器验收各用独立的构建目录及 Vite 项目锁，避免覆盖开发者的 frontend/dist。
    # 只复用已安装依赖，不复制 .env、旧产物或登录资料。退出时随本轮临时目录回收。
    mkdir "$tmp/frontend"
    cp -R src app public scripts e2e index.html package*.json *.config.ts tsconfig.json "$tmp/frontend/"
    ln -s "$PWD/node_modules" "$tmp/frontend/node_modules"
    cd "$tmp/frontend"
    npm run build
    node node_modules/vite/bin/vite.js preview --host 127.0.0.1 --port "$TS_WEB_PORT" --strictPort & web=$!
    # 同时检查模拟目录和经页面代理到达的 API，不能借用已占用测试端口的其他进程。
    ready=false
    for i in {1..30}; do
        sleep 0.4
        for pid in "$web" "$app" "$mock"; do kill -0 "$pid"; done
        if curl --noproxy '*' -fs --max-time 2 "$PUBLIC_ORIGIN/api/public" >/dev/null &&
           curl --noproxy '*' -fs --max-time 2 -H 'Authorization: Bearer fixture-ready' "http://127.0.0.1:$TS_MOCK_PORT/v1/models" >/dev/null; then
            ready=true
            break
        fi
    done
    [[ $ready == true ]] || { echo "本轮临时站点或模拟上游未就绪" >&2; exit 1; }
    if [[ "$1" == demo ]]; then
        # 仅临时演示库预置模拟价格，绝不在正常迁移中写入虚构业务数据或默认管理员。
        docker exec -i "$pg" psql -U postgres -v ON_ERROR_STOP=1 <<'SQL'
UPDATE settings SET registration='open',purchase='本地演示环境。使用测试管理员确认一笔模拟收款后生成兑换码。';
-- 型号与 tests/mock.py 的扩展目录一致。未上架的 internal/demo 只用于验证别名。
CREATE TEMP TABLE demo_prices(model text, i bigint, c bigint, o bigint, ctx int, max_out int, compact boolean);
INSERT INTO demo_prices VALUES
 ('ts-demo',1000000,250000,2000000,20000,4000,true),
 ('ts-code-mini',680000,140000,2400000,128000,8000,false),
 ('ts-reasoner',3600000,900000,14000000,256000,32000,true),
 ('lab/atlas-2.3',1400000,350000,5600000,128000,16000,true),
 ('claude-demo',5600000,560000,22000000,200000,32000,false),
 ('orchid-2',900000,180000,3600000,64000,8192,false);
INSERT INTO models SELECT model,true FROM demo_prices;
INSERT INTO channel_models SELECT 'router',model FROM demo_prices;
INSERT INTO model_prices(model,input,cached,output,buy_input,buy_cached,buy_output,currency,fx,context_limit,output_limit,compact)
 SELECT model,i,c,o,600000,150000,1000000,'CNY',1000000,ctx,max_out,compact FROM demo_prices;
-- 两家演示报价在不同输出长度下各有优势，便于检查自动比价与退订。正式库不执行这些语句。
INSERT INTO providers(id,name,description,active) VALUES
 ('north','北辰算力','本地模拟商家，输入价较低，支持 Compact。',true),
 ('south','南星模型','本地模拟商家，输出价较低。',true);
INSERT INTO model_prices(provider,model,input,cached,output,buy_input,buy_cached,buy_output,currency,fx,context_limit,output_limit,compact)
 VALUES ('north','ts-demo',1000000,250000,10000000,500000,100000,800000,'CNY',1000000,20000,4000,true),
 ('south','ts-demo',2000000,250000,1000000,500000,100000,800000,'CNY',1000000,20000,4000,false);
-- 故意给两家不同的覆盖范围。广场筛选商家、长上下文和 Compact 时结果应有区别。
INSERT INTO model_prices(provider,model,input,cached,output,buy_input,buy_cached,buy_output,currency,fx,context_limit,output_limit,compact)
 SELECT 'north',model,i*86/100,c*92/100,o*115/100,500000,100000,800000,'CNY',1000000,ctx,max_out,compact
 FROM demo_prices WHERE model NOT IN ('ts-demo','orchid-2')
 UNION ALL
 SELECT 'south',model,i*116/100,c,o*78/100,500000,100000,800000,'CNY',1000000,ctx,max_out,false
 FROM demo_prices WHERE model NOT IN ('ts-demo','claude-demo');
SQL
        # 终端和日志不显示密码与种子。把一次性演示环境账号写入权限 0600 的临时文件。
        (umask 077; printf '邮箱 %s\n密码 %s\n验证器 Base32 密钥 %s\n' "$ADMIN_EMAIL" "$ADMIN_PASSWORD" "$ADMIN_TOTP_SECRET" > "$tmp/admin.txt")
        echo "打开 $PUBLIC_ORIGIN ，本机临时管理员信息保存在 $tmp/admin.txt"
        echo "按 Ctrl+C 停止演示并清理本轮数据。"
        wait -n "$app" "$mock" "$web"
    else
        TS_BROWSER_TEST=1 TS_DIRECT_TEST=1 npm test
    fi
    ;;
esac
