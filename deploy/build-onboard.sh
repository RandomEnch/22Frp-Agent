#!/usr/bin/env bash
# Build one architecture-specific self-extracting Agent onboarding installer.
set -Eeuo pipefail

usage() {
  cat <<'EOF'
Usage: bash deploy/build-onboard.sh --package FILE --output FILE --arch amd64|arm64 --version VERSION

The input FILE must be a make package archive with a matching .sha256 sidecar.
EOF
}
die() { printf 'build-onboard: %s\n' "$*" >&2; exit 1; }

package=
output=
arch=
version=
while (($#)); do
  case $1 in
    -h|--help) usage; exit 0 ;;
    --package|--output|--arch|--version)
      (($# >= 2)) || die "missing value for $1"
      case $1 in
        --package) package=$2 ;;
        --output) output=$2 ;;
        --arch) arch=$2 ;;
        --version) version=$2 ;;
      esac
      shift 2 ;;
    *) die "unsupported option: $1" ;;
  esac
done
[[ -n $package && -n $output && -n $arch && -n $version ]] || { usage >&2; exit 2; }
[[ $version =~ ^[0-9A-Za-z._+-]+$ ]] || die 'version contains unsupported characters'
case $arch in
  amd64|arm64) ;;
  *) die "unsupported architecture: $arch" ;;
esac
[[ -f $package && -s $package ]] || die "package not found or empty: $package"
sidecar=$package.sha256
[[ -f $sidecar && -s $sidecar ]] || die "checksum sidecar not found or empty: $sidecar"
base=$(basename "$package")
expected_base="22frp-node_${version}_linux_${arch}.tar.gz"
[[ $base == "$expected_base" ]] || die "package name must be $expected_base"
expected=$(awk 'NR == 1 { print $1; exit }' "$sidecar")
[[ $expected =~ ^[0-9a-fA-F]{64}$ ]] || die "invalid SHA-256 sidecar: $sidecar"
actual=$(sha256sum "$package" | awk '{print $1}')
[[ $actual == "$expected" ]] || die 'package SHA-256 does not match sidecar'
for member in 22frp-node frps 22frp-node.service node.sh LICENSE.frp; do
  tar -tzf "$package" -- "$member" >/dev/null 2>&1 || die "package missing $member"
done
out_dir=$(dirname "$output")
mkdir -p "$out_dir"
[[ ! -e $output || ! $package -ef $output ]] || die 'output must not overwrite the input package'

cat > "$output" <<'HEADER'
#!/usr/bin/env bash
# 22frp-node self-extracting onboarding installer; payload is appended below.
set -Eeuo pipefail
umask 077
expected_arch='__ARCH__'
payload_name='__PAYLOAD_NAME__'
payload_digest='__PAYLOAD_DIGEST__'

die() { printf '22frp-node-onboard: %s\n' "$*" >&2; exit 1; }
usage() {
  cat <<'USAGE'
Usage: installer [install|update] [existing node.sh options]
       installer status|doctor|logs|start|stop|restart|uninstall|--purge

The embedded package is checked for SHA-256 and host architecture before install.
Credential options are --secret-file or --enroll-token-file; omit both for hidden prompt input.
USAGE
}
case ${1:-} in
  -h|--help) usage; exit 0 ;;
esac
case $(uname -m) in
  x86_64|amd64) host_arch=amd64 ;;
  aarch64|arm64) host_arch=arm64 ;;
  *) die 'only Linux amd64/arm64 hosts are supported' ;;
esac
[[ $host_arch == "$expected_arch" ]] || die "installer architecture $expected_arch does not match host $host_arch"
for tool in awk sha256sum mktemp tail grep rm; do
  command -v "$tool" >/dev/null || die "missing required tool: $tool"
done
work=$(mktemp -d)
cleanup() { rm -rf -- "$work"; }
trap cleanup EXIT
on_signal() { cleanup; trap - EXIT; exit 130; }
trap on_signal HUP INT TERM
marker=$(grep -a -n '^__22FRP_PAYLOAD_BELOW__$' "$0" | tail -n 1 | cut -d: -f1)
[[ $marker =~ ^[0-9]+$ ]] || die 'embedded payload marker not found'
payload=$work/$payload_name
tail -n +$((marker + 1)) "$0" > "$payload"
actual=$(sha256sum "$payload" | awk '{print $1}')
[[ $actual == "$payload_digest" ]] || die 'embedded package SHA-256 does not match'
printf '%s  %s\n' "$payload_digest" "$payload_name" > "$payload.sha256"
tar -xzf "$payload" --no-same-owner -C "$work" node.sh
[[ -x $work/node.sh ]] || die 'embedded node.sh is not executable'

case ${1:-} in
  install|update|status|doctor|logs|start|stop|restart|uninstall|--purge)
    action=$1; shift ;;
  '') action=install ;;
  *) action=install ;;
esac
for arg in "$@"; do
  [[ $arg != --package && $arg != --package=* ]] || die '--package is managed by the self-extractor'
done
if bash "$work/node.sh" "$action" --package "$payload" "$@"; then
  exit 0
else
  rc=$?
  exit "$rc"
fi
__22FRP_PAYLOAD_BELOW__
HEADER
sed -i \
  -e "s/__ARCH__/$arch/g" \
  -e "s/__PAYLOAD_NAME__/$base/g" \
  -e "s/__PAYLOAD_DIGEST__/$actual/g" \
  "$output"
cat "$package" >> "$output"
chmod 755 "$output"
printf '%s\n' "$output"
