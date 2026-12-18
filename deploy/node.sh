#!/usr/bin/env bash
# 与 make package 生成的本地发布包一起使用。凭据不通过子进程参数传递。
set -Eeuo pipefail
umask 077
die() { printf '22frp-node: %s\n' "$*" >&2; exit 1; }
usage() {
  cat <<'EOF'
bash node.sh [install|update] [--package FILE] [--version 0.2.1]
  [--master https://HOST] [--node-id ID] [--name NAME] [--public-key BASE64]
  [--enroll-token-file FILE | --secret-file FILE] [--control-port 7000]
  [--port-range 55000-55999] [--no-start] [--insecure-skip-verify]
bash node.sh status|doctor|logs|start|stop|restart|uninstall|--purge
install 可交互，重装保留配置。uninstall 保留身份和数据，--purge 删除全部节点数据。
EOF
}
service=22frp-node
root=/opt/22frp-node
etc=/etc/22frp-node
cfg=$etc/config.toml
state=/var/lib/22frp-node
retry_marker=$root/.first-install-retry
unit=/etc/systemd/system/$service.service
bin=$root/current/22frp-node
version=${NODE_VERSION:-0.2.1}
action=install
master= id= name= pub= package= credential= kind= work=
control=7000 pool=55000-55999
skip=0 insecure=0
case ${1:-} in
  install|update|status|doctor|logs|start|stop|restart|uninstall|--purge) action=$1; shift ;;
esac
while (($#)); do
  case $1 in
    -h|--help) usage; exit 0 ;;
    --no-start) skip=1; shift; continue ;;
    --insecure-skip-verify) insecure=1; shift; continue ;;
  esac
  (($# >= 2)) || die "参数缺值: $1"
  case $1 in
    --master) master=$2 ;;
    --node-id) id=$2 ;;
    --name) name=$2 ;;
    --public-key) pub=$2 ;;
    --control-port) control=$2 ;;
    --port-range) pool=$2 ;;
    --version) version=$2 ;;
    --package) package=$2 ;;
    --secret-file|--enroll-token-file)
      [[ -z $kind ]] || die '请只提供一种凭据'
      kind=$1; credential=$2 ;;
    *) die "不支持 $1，请用 --help，凭据请用文件或交互输入" ;;
  esac
  shift 2
done
[[ $EUID -eq 0 && $(uname -s) == Linux && -f /etc/os-release ]] || die '请用 Linux root 终端'
[[ -d /run/systemd/system ]] || die '需要正在运行的 systemd'
for tool in systemctl flock readlink cmp; do command -v "$tool" >/dev/null || die "缺少 $tool"; done
exec 9> /run/22frp-node-install.lock
flock -n 9 || die '另一安装任务正在运行'
previous=
if [[ -e $root/current || -L $root/current ]]; then
  [[ -L $root/current ]] || die '当前版本不是安装器管理的链接，请先核对'
  previous=$(readlink -f "$root/current") || die '无法解析当前版本'
  [[ $previous == "$root/releases/"* && ${previous#"$root/releases/"} =~ ^[a-f0-9]{64}$ &&
      -x $previous/22frp-node && -f $previous/22frp-node.service ]] || die '当前版本链接损坏或不受管理，请先恢复原版本'
fi
retry=0
if [[ -e $retry_marker ]]; then
  [[ ! -L $retry_marker && -n $previous ]] || die '首装恢复标记无效，请先核对当前版本链接'
  retry=1
fi
if [[ -e $unit || -L $unit ]]; then
  [[ -n $previous && ! -L $unit ]] && cmp -s "$unit" "$previous/22frp-node.service" ||
    die '同名 systemd 单元不受安装器管理，请使用 systemctl 停止旧服务并先核对迁移'
elif [[ -z $previous && ( $action == install || $action == update ) &&
        ( -f /etc/22frp/config.toml || -e /var/lib/22frp/node.db ) ]]; then
  die '检测到旧版节点，请先停机核对并迁移配置和数据'
fi
case $action in
  logs) exec 9>&-; exec journalctl -u "$service" -f ;;
  status) exec 9>&-; systemctl is-active "$service" || true; exec "$bin" status --config "$cfg" ;;
  doctor) exec 9>&-; exec runuser -u "$service" -- "$bin" doctor --config "$cfg" ;;
  start|restart|stop) [[ -f $unit ]] || die '未安装原生服务'; systemctl "$action" "$service"; exit ;;
  uninstall|--purge)
    if [[ -f $unit ]]; then systemctl disable --now "$service"; rm -f "$unit"; systemctl daemon-reload; fi
    rm -rf -- "$root"
    if [[ $action == --purge ]]; then
      rm -rf -- "$etc" "$state"
      if id -u "$service" >/dev/null 2>&1; then userdel "$service"; fi
    fi
    exit ;;
esac
for tool in tar gzip sha256sum install awk useradd runuser getent mktemp nologin; do
  command -v "$tool" >/dev/null || die "缺少 $tool，请安装对应系统包"
done
[[ -s /etc/ssl/certs/ca-certificates.crt || -s /etc/pki/tls/certs/ca-bundle.crt || -s /etc/ssl/ca-bundle.pem ]] || die '请安装 ca-certificates'
case $(uname -m) in
  x86_64|amd64) arch=amd64 ;;
  aarch64|arm64) arch=arm64 ;;
  *) die '仅支持 Linux amd64/arm64' ;;
esac
[[ $action != update || -s $cfg ]] || die '没有原配置，请使用 install'
[[ ( ! -e $state/node.db && ! -e $state/node.identity ) || -s $cfg ]] || die '已有数据库，缺少配置，请先恢复原配置'
[[ ! -f $cfg || ! -f $state/node.identity || -s $state/node.db ]] || die '节点数据库丢失，请先核查和恢复'
if [[ -z $package ]]; then
  package="$(dirname "$0")/22frp-node_${version}_linux_${arch}.tar.gz"
  if [[ ! -e $package && -e "$(dirname "$0")/../dist/$(basename "$package")" ]]; then
    package="$(dirname "$0")/../dist/$(basename "$package")"
  fi
fi
[[ -s $package && -s $package.sha256 ]] || die '需要本地发布包及同名 .sha256 文件，参见 make package'
digest=$(sha256sum "$package" | awk '{print $1}')
[[ $digest == "$(awk 'NR==1 {print $1}' "$package.sha256")" ]] || die '发布包 SHA-256 不匹配'
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
tar -xzf "$package" --no-same-owner -C "$work" 22frp-node frps 22frp-node.service LICENSE.frp
"$work/22frp-node" version
[[ $("$work/frps" -v) == 0.61.0-22frp2 ]] || die 'frps 版本或架构不符'
if ! id -u "$service" >/dev/null 2>&1; then
  useradd --system --user-group --home-dir "$state" --shell "$(command -v nologin)" "$service"
fi
[[ $(getent passwd "$service" | cut -d: -f6) == "$state" ]] || die '系统用户已被其他程序使用'
install -d -m 755 "$root" "$root/releases"
install -d -o root -g "$service" -m 750 "$etc"
install -d -o "$service" -g "$service" -m 700 "$state"
dest="$root/releases/$digest"
if [[ ! -d $dest ]]; then
  stage=$(mktemp -d "$root/releases/.stage.XXXXXX")
  install -m 755 "$work/22frp-node" "$work/frps" "$stage/"
  install -m 644 "$work/22frp-node.service" "$work/LICENSE.frp" "$stage/"
  chmod 755 "$stage"
  mv -T "$stage" "$dest"
fi
if [[ ! -e $cfg ]]; then
  [[ -n $master ]] || read -rp '后端 https:// 地址: ' master
  [[ -n $id ]] || read -rp '节点代号: ' id
  [[ -n $id && -n $master ]] || die '请提供后端地址和节点代号'
  if [[ -z $kind ]]; then
    if [[ -n ${NODE_ENROLL_TOKEN:-} ]]; then
      value=$NODE_ENROLL_TOKEN; unset NODE_ENROLL_TOKEN
      kind=--enroll-token-file
    else
      read -rp '使用安装令牌？[y/N，默认节点密钥] ' choice
      kind=--secret-file
      if [[ $choice == [yY] ]]; then kind=--enroll-token-file; fi
      read -rsp '请输入凭据: ' value
      echo
    fi
    credential=$work/credential
    printf '%s' "$value" > "$credential"
    unset value
  fi
  args=(init --config "$cfg" --data-dir "$state" --master "$master" --node-id "$id"
        --frps-bin "$root/current/frps" --control-port "$control" --port-range "$pool" "$kind" "$credential")
  [[ -z $name ]] || args+=(--name "$name")
  [[ -z $pub ]] || args+=(--public-key "$pub")
  ((insecure == 0)) || args+=(--insecure-skip-verify)
  "$dest/22frp-node" "${args[@]}"
else
  echo "保留 $cfg 和原有身份，忽略初始化参数"
fi
chown root:"$service" "$cfg"
chmod 640 "$cfg"
activate() {
  ln -sfn "$1" "$root/.next" &&
  mv -Tf "$root/.next" "$root/current" &&
  install -m 644 "$1/22frp-node.service" "$unit" &&
  systemctl daemon-reload
}
wait_ready() {
  local i
  for ((i=0;i<65;i++)); do
    if "$bin" status --config "$cfg" --health >/dev/null 2>&1; then return 0; fi
    sleep 1
  done
  return 1
}
if [[ $previous == "$dest" ]] && cmp -s "$unit" "$dest/22frp-node.service" && systemctl is-active --quiet "$service"; then
  echo '相同版本已在运行，跳过重启'
  "$bin" status --health --config "$cfg"
  exit
fi
if [[ -n $previous && $previous != "$dest" && $skip == 1 ]] && systemctl is-active --quiet "$service"; then
  die '服务正在运行，不能使用 --no-start 切换版本'
fi
was_active=0
if systemctl is-active --quiet "$service"; then was_active=1; fi
# Updating a managed unit reuses its existing systemd enablement links.
if activate "$dest" && { [[ -n $previous && $retry == 0 ]] || systemctl enable "$service"; }; then
  if ((skip)); then exit 0; fi
  if systemctl restart "$service" && wait_ready; then
    if ((retry)); then rm -f -- "$retry_marker"; fi
    echo "已就绪。状态和日志请用 bash $0 status 或 bash $0 logs"
    exit 0
  fi
fi
if [[ -n $previous && $previous != "$dest" ]]; then
  echo '更新未就绪，尝试切回原程序，保留数据库' >&2
  if ! activate "$previous"; then
    die '回滚单元失败，请停止服务并核对当前版本链接及单元文件'
  fi
  if ((was_active)); then
    systemctl restart "$service" || die '已恢复旧版本，但旧服务未能重启'
    wait_ready || die '已恢复旧版本文件并启动旧服务，但旧服务未通过就绪检查'
  else
    systemctl stop "$service" || die '已恢复旧版本，但未能恢复原停机状态'
  fi
  echo '已恢复旧版本及原启动状态' >&2
elif [[ -z $previous ]]; then
  systemctl disable --now "$service" || true
  : > "$retry_marker"
  chmod 600 "$retry_marker"
  echo "首装未就绪：保留 $cfg 和 $state，已尝试停止并禁用；排查后重试，勿重新入网" >&2
elif ((!was_active)); then
  systemctl stop "$service" || die '同版本启动失败且无法恢复原停机状态'
fi
die "未通过就绪检查，使用 journalctl -u $service -n 60 排查"
