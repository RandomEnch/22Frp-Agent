#!/usr/bin/env bash
set -Eeuo pipefail
umask 077
cd "$(dirname "$0")"
die() { echo "$*" >&2; exit 1; }
command -v flock >/dev/null || die '需要 flock'
lock_file=${DEPLOY_LOCK_FILE:-/run/lock/22frp-node-deploy.lock}
lock_dir=${lock_file%/*}
[[ -n $lock_dir && -d $lock_dir ]] || install -d -m 755 "$lock_dir"
exec 9>"$lock_file"
flock -n 9 || die '部署正在进行'
[[ $(uname -s) == Linux ]] || die '请使用 Linux Docker Engine'
case $(uname -m) in x86_64|aarch64|arm64|amd64) ;; *) die '仅支持 amd64/arm64' ;; esac
command -v docker >/dev/null && docker compose version >/dev/null || die '需要 Docker 和 Compose v2+'
docker info >/dev/null || die '请启动本机 Docker'
build=0 file=
staged_credential=
rollback_image=
rollback_ready=0
cleanup() {
  status=$?
  if [[ -n $staged_credential ]]; then
    rm -f -- "$staged_credential"
  fi
  exit "$status"
}
trap cleanup EXIT
while (($#)); do
  case $1 in
    --build) build=1; shift ;;
    --credential-file) file=${2:?缺少凭据文件}; shift 2 ;;
    *) die '用法: bash deploy/docker.sh [--build] [--credential-file /绝对路径]' ;;
  esac
done
[[ -r .env ]] || die '请复制 deploy/.env.example 到 deploy/.env 并填写参数'
dc=(docker compose --env-file .env -f compose.yaml)
"${dc[@]}" config -q
image=$("${dc[@]}" config --images)
previous_container=$("${dc[@]}" ps -aq node 2>/dev/null || true)
if [[ -n ${previous_container//[[:space:]]/} ]]; then
  previous_image=$(docker inspect --format '{{.Image}}' "$previous_container") || die '无法确认当前镜像'
  requested_image=$(docker image inspect --format '{{.Id}}' "$image" 2>/dev/null || true)
  if ((build)) || [[ $previous_image != "$requested_image" ]]; then
    rollback_image="frp22-node-rollback:$(date -u +%Y%m%d%H%M%S)-${BASHPID}"
    docker image tag "$previous_image" "$rollback_image" || die '无法保存当前镜像，已停止升级'
    rollback_ready=1
    echo "已保存回滚镜像 $rollback_image"
  fi
fi
if ((build)) || ! docker image inspect "$image" >/dev/null 2>&1; then
  "${dc[@]}" build node
fi
if [[ -n $file ]]; then
  [[ $EUID == 0 && $file == /* && -s $file ]] || die '请用 root 并提供非空凭据文件的绝对路径'
  [[ ! -e bootstrap/credential && ! -L bootstrap/credential ]] || die '检测到残留 bootstrap/credential，请先核查并删除'
  install -d -o root -g 22022 -m 750 bootstrap
  install -o 22022 -g 22022 -m 400 "$file" bootstrap/credential
  staged_credential=bootstrap/credential
else
  [[ ! -e bootstrap/credential && ! -L bootstrap/credential ]] || die '检测到残留 bootstrap/credential，请先核查并删除'
  mkdir -p bootstrap
fi
if ! "${dc[@]}" up -d --no-build --pull never --wait --wait-timeout 110 node; then
  if ((rollback_ready)); then
    echo '新镜像未通过健康检查，尝试恢复旧镜像' >&2
    if NODE_IMAGE="$rollback_image" "${dc[@]}" up -d --no-build --pull never --wait --wait-timeout 110 node; then
      echo "已恢复旧镜像 $rollback_image" >&2
    else
      echo '旧镜像恢复失败，请保留现场并手工切回' >&2
    fi
  fi
  die '节点未通过就绪检查'
fi
"${dc[@]}" ps
