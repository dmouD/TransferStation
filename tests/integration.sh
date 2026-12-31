#!/usr/bin/env bash
# 创建临时数据库、独立 Redis 和一次性测试凭据。无需当前目录的 .env，不连接真实 RouterAPI。
# 运行前安装 Go 与 Docker，浏览器模式额外需要 Python 3、Chrome 和 frontend 中 npm ci 安装的依赖。
set -euo pipefail
cd "$(dirname "$0")/.."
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
for i in {1..60}; do
    if docker exec "$pg" pg_isready -h 127.0.0.1 -U postgres >/dev/null; then break; fi
    sleep 0.5
done
export TS_TEST_PG="postgres://postgres:$pw@$(docker port "$pg" 5432)/postgres?sslmode=disable"
redis="redis://$(docker port "$cache" 6379)"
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
    export ROUTER_HOST="" ROUTER_KEY="" ROUTER_URL="" ROUTER_PROVIDER_KEYS="" ALERT_EMAIL=""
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
    if [[ "$1" == browser ]]; then
        # 浏览器验收使用独立的构建目录和 Vite 项目锁，避免用测试端口改写演示站的规范网址和静态资源。
        # 只复用已安装依赖，不复制开发者的 .env、旧产物或登录资料。退出时随本轮临时目录回收。
        mkdir "$tmp/frontend"
        cp -R src app public scripts e2e index.html package*.json *.config.ts tsconfig.json "$tmp/frontend/"
        ln -s "$PWD/node_modules" "$tmp/frontend/node_modules"
        cd "$tmp/frontend"
    fi
    npm run build
    node node_modules/vite/bin/vite.js preview --host 127.0.0.1 --port "$TS_WEB_PORT" --strictPort & web=$!
    for i in {1..30}; do
        sleep 0.4
        for pid in "$web" "$app" "$mock"; do kill -0 "$pid"; done
        if curl -fs "$PUBLIC_ORIGIN/api/public" >/dev/null; then break; fi
    done
    curl -fsS "$PUBLIC_ORIGIN/api/public" >/dev/null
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
  *) echo "用法：tests/integration.sh [go|soak|browser|demo]" >&2; exit 2 ;;
esac
