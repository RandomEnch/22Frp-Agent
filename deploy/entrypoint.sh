#!/bin/sh
set -eu
umask 077
state=/var/lib/22frp
cfg=$state/config.toml
# Keep the lock through exec. Only one writer may use this identity.
exec 9>"$state/node.lock"
flock -n 9 || { echo "数据卷已有节点运行" >&2; exit 1; }
if [ ! -f "$cfg" ]; then
  [ ! -f "$state/node.db" ] && [ ! -f "$state/node.identity" ] || { echo "请恢复原有配置，禁止重复入网" >&2; exit 1; }
  credential=/bootstrap/credential
  [ -r "$credential" ] && [ -s "$credential" ] || { echo "首次入网需要非空凭据文件" >&2; exit 1; }
  set -- init --config "$cfg" --master "${MASTER_URL:?缺少后端地址}" --node-id "${NODE_ID:?缺少节点代号}" \
    --control-port "${CONTROL_PORT:-7000}" --port-range "${PORT_RANGE:-55000-55999}"
  [ -z "${NODE_NAME:-}" ] || set -- "$@" --name "$NODE_NAME"
  [ -z "${PLAN_PUBLIC_KEY:-}" ] || set -- "$@" --public-key "$PLAN_PUBLIC_KEY"
  [ "${INSECURE_DEBUG:-0}" != 1 ] || set -- "$@" --insecure-skip-verify
  case ${CREDENTIAL_KIND:-secret} in
    secret) set -- "$@" --secret-file "$credential" ;;
    enroll) set -- "$@" --enroll-token-file "$credential" ;;
    *) echo "CREDENTIAL_KIND 只支持 secret 或 enroll" >&2; exit 1 ;;
  esac
  22frp-node "$@"
fi
exec 22frp-node run --config "$cfg"
