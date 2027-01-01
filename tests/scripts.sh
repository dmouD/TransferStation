#!/usr/bin/env bash
# Bash 脚本回归，只在临时项目放入命令替身。无需 Docker、网络或仓库前端依赖。
# 运行 bash tests/scripts.sh。真实镜像、代理与两种恢复演练另用 tests/deployment.sh。
set -euo pipefail
cd "$(dirname "$0")/.."
umask 077
sandbox=$(mktemp -d)
export sandbox
trap 'rm -rf -- "$sandbox"' EXIT
mkdir -p "$sandbox"/{backend,deploy,tests,frontend/{src,app,public,scripts,e2e,node_modules,dist}}
cp tests/integration.sh "$sandbox/tests/"
cp deploy/Dockerfile "$sandbox/deploy/"
touch "$sandbox"/frontend/{index.html,package.json,vite.config.ts,tsconfig.json,.env}
echo retained >"$sandbox/frontend/dist/existing"
# 只替换系统证书文件位置，用空 Debian 候选和非空 RHEL 候选验证回退，绝不改宿主机证书。
sed -e "s|/etc/ssl/certs/ca-certificates.crt|$sandbox/debian|g" \
    -e "s|/etc/pki/tls/certs/ca-bundle.crt|$sandbox/rhel|g" \
    -e "s|/etc/ssl/cert.pem|$sandbox/other|g" deploy/build.sh >"$sandbox/deploy/build.sh"
cd "$sandbox"
export TS_TEST_PG=sentinel TS_TEST_REDIS=sentinel PUBLIC_SITE_NAME=sentinel PUBLIC_ORIGIN=sentinel
export SMTP_HOST=sentinel SMTP_PORT=sentinel SMTP_USER=sentinel SMTP_PASSWORD=sentinel SMTP_FROM=sentinel ALERT_EMAIL=sentinel
# 所有外部服务都只允许用下面的 Bash 函数替身。每个用例独立启动脚本，确保环境清理可观察。
export BASH_ENV="$sandbox/substitutes"
cat >"$BASH_ENV" <<'SH'
docker() {
    case "$1 $2" in
        'run --rm') if [[ "$*" == *5432* ]]; then echo pg; else echo cache; fi ;;
        'exec pg') [[ "$*" == *"pg_isready -h 127.0.0.1"* && $scenario != pg_down ]] ;;
        'exec cache') if [[ $scenario == cache_down ]]; then echo LOADING; else echo PONG; fi ;;
        'port pg') echo 127.0.0.1:15211 ;;
        'port cache') echo 127.0.0.1:15212 ;;
        'rm -f') echo "$3" >>"$sandbox/cleanup" ;;
        'build -t') cmp "$sandbox/rhel" "$4/ca-certificates.crt" && touch "$sandbox/image" ;;
        *) return 1 ;;
    esac
}
go() {
    if [[ $scenario == build ]]; then
        [[ -z ${TS_TEST_PG:-}${TS_TEST_REDIS:-} && "$PUBLIC_SITE_NAME" == sentinel ]] || return 1
    else
        [[ -z ${SMTP_HOST:-}${SMTP_PORT:-}${SMTP_FROM:-}${SMTP_USER:-}${SMTP_PASSWORD:-}${ALERT_EMAIL:-}${PUBLIC_SITE_NAME:-} ]] || return 1
        [[ $TS_TEST_PG == *@127.0.0.1:15211/* && $TS_TEST_REDIS == redis://127.0.0.1:15212/2 ]] || return 1
    fi
    touch "$sandbox/go-started"
    if [[ $1 == build ]]; then
        while [[ $1 != -o ]]; do shift; done
        # 模拟初始化成功与常驻 API；只等待脚本正常回收，不监听任何端口。
        printf '%s\n' '#!/usr/bin/env bash' '[[ ${1:-} == admin ]] && exit 0' 'exec /usr/bin/sleep 20' >"$2"
        chmod +x "$2"
    fi
}
npm() {
    if [[ $scenario == demo ]]; then
        [[ $PWD != "$sandbox/frontend" && ! -e .env && -d node_modules && -f package.json ]] || return 1
        [[ $PUBLIC_ORIGIN == http://127.0.0.1:15321 && $LOCAL_MAIL == 1 ]] || return 1
        echo "$PWD" >"$sandbox/demo-dir"
    fi
}
python3() { exec /usr/bin/sleep 20; }
node() { exec /usr/bin/sleep 20; }
# 页面代理先就绪，但模拟目录始终不可用。等待耗尽时必须退出，不能发布管理员信息。
curl() {
    if [[ "$*" == *"/api/public"* ]]; then return 0; fi
    if [[ "$*" == *"Authorization: Bearer fixture-ready"*"/v1/models"* ]]; then touch "$sandbox/mock-checked"; fi
    return 1
}
sleep() { :; }
SH
bash -c '[[ $(type -t docker) == function && $(type -t go) == function ]]'

# 两个数据库任意一个未就绪，都须先失败并回收两个容器，不得启动 Go。
for fixture in pg_down cache_down; do
    : > cleanup
    if scenario=$fixture bash tests/integration.sh go >out 2>&1; then
        echo "$fixture 未就绪时意外启动" >&2
        exit 1
    fi
    grep -q '未能就绪' out
    [[ ! -e go-started && $(cat cleanup) == $'pg\ncache' ]]
done
scenario=healthy bash tests/integration.sh go
test -f go-started
if scenario=demo bash tests/integration.sh demo >out 2>&1; then
    echo '演示未就绪时意外启动' >&2
    exit 1
fi
grep -q '临时站点或模拟上游未就绪' out
[[ -f mock-checked && -s demo-dir && ! -e $(cat demo-dir) && $(cat frontend/dist/existing) == retained ]]
touch debian
if scenario=build bash deploy/build.sh >out 2>&1; then
    echo '缺少根证书包时意外构建镜像' >&2
    exit 1
fi
grep -q '缺少系统公共 CA' out
echo fixture >rhel
scenario=build bash deploy/build.sh >/dev/null
test -f image
echo '临时服务就绪、演示隔离、构建环境与 CA 回退校验通过'
