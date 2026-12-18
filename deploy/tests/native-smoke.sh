#!/usr/bin/env bash
# Run only in a disposable Linux container. Stub systemd, do not mount host sockets.
set -euo pipefail
[[ ${1:-} == --disposable-container && -f /.dockerenv ]] || exit 2
repo=$(cd "$(dirname "$0")/../.." && pwd)
cd /tmp
mkdir -p /run/systemd/system /tmp/stubs /etc/ssl/certs
echo fixture >> /etc/ssl/certs/ca-certificates.crt
export PATH=/tmp/stubs:$PATH
cat > /tmp/stubs/systemctl <<'EOF'
#!/usr/bin/env bash
set -eu
case $1 in
    daemon-reload) if [[ -f /etc/systemd/system/22frp-node.service ]]; then ! grep -q 'reject new unit' /etc/systemd/system/22frp-node.service; fi;;
    enable) touch /tmp/enabled;;
    is-active) test -e /tmp/running;;
    start|restart) touch /tmp/running; echo restarted >> /tmp/calls;;
    stop) rm -f /tmp/running;;
    disable) rm -f /tmp/running /tmp/enabled;;
    *) exit 2;;
esac
EOF
chmod +x /tmp/stubs/systemctl
printf '#!/bin/sh\nexit 0\n' > /tmp/stubs/sleep
chmod +x /tmp/stubs/sleep
package() (
    work=$(mktemp -d)
    cd "$work"
    cat > 22frp-node <<'EOF'
#!/usr/bin/env bash
set -eu
case $1 in
    version) echo test-agent;;
    init)
        [[ $2 == --config ]]; cfg=$3; shift 3; secret=;
        while (($#)); do
            case $1 in
                --secret-file|--enroll-token-file) secret=$(cat "$2"); shift 2;;
                *) shift;;
            esac
        done
        printf 'original\nsecret = "%s"\n' "$secret" > "$cfg";;
    status) test -e /tmp/running && test ! -e /tmp/fail-health;;
    *) exit 2;;
esac
EOF
    printf '#!/bin/sh\necho 0.61.0-22frp2\n' > frps
    chmod +x 22frp-node frps
    cp "$repo/deploy/node.sh" node.sh
    chmod +x node.sh
    echo "$1" > 22frp-node.service
    touch LICENSE.frp
    mkdir -p "$2"
    tar czf "$2/22frp-node_0.2.1_linux_amd64.tar.gz" 22frp-node frps 22frp-node.service node.sh LICENSE.frp
    sha256sum "$2/22frp-node_0.2.1_linux_amd64.tar.gz" > "$2/22frp-node_0.2.1_linux_amd64.tar.gz.sha256"
)
package 'current unit' /tmp/good-package
package 'reject new unit' /tmp/broken-package
good_package=/tmp/good-package/22frp-node_0.2.1_linux_amd64.tar.gz
broken_package=/tmp/broken-package/22frp-node_0.2.1_linux_amd64.tar.gz
mkdir -p /tmp/arm-package
cp "$good_package" /tmp/arm-package/22frp-node_0.2.1_linux_arm64.tar.gz
sha256sum /tmp/arm-package/22frp-node_0.2.1_linux_arm64.tar.gz > /tmp/arm-package/22frp-node_0.2.1_linux_arm64.tar.gz.sha256

# Builder assertions intentionally run before the implementation exists (TDD RED).
rm -f /tmp/good.run /tmp/arm.run
bash "$repo/deploy/build-onboard.sh" --package "$good_package" --output /tmp/good.run --arch amd64 --version 0.2.1
test -x /tmp/good.run
bash /tmp/good.run --help | grep -Fq -- '--secret-file'
mkdir -p /tmp/same-output
same_path=/tmp/same-output/22frp-node_0.2.1_linux_amd64.tar.gz
cp "$good_package" "$same_path"
cp "$good_package.sha256" "$same_path.sha256"
if bash "$repo/deploy/build-onboard.sh" --package "$same_path" --output "$same_path" --arch amd64 --version 0.2.1; then exit 1; fi
cmp -s "$good_package" "$same_path"
bash "$repo/deploy/build-onboard.sh" --package /tmp/arm-package/22frp-node_0.2.1_linux_arm64.tar.gz --output /tmp/arm.run --arch arm64 --version 0.2.1
if bash /tmp/arm.run install --master https://test.invalid --node-id wrong-arch --secret-file /tmp/credential; then exit 1; fi
cp /tmp/good.run /tmp/corrupt.run
printf X >> /tmp/corrupt.run
if bash /tmp/corrupt.run install; then exit 1; fi
rm -f /tmp/corrupt.run
bash "$repo/deploy/build-onboard.sh" --package "$broken_package" --output /tmp/broken.run --arch amd64 --version 0.2.1
# An ambient enrollment token must be ignored; the installer must use its hidden prompt instead.
printf 'n\nprompt-secret-from-hidden-input\n' | NODE_ENROLL_TOKEN=must-not-be-used \
bash /tmp/good.run install --master https://test.invalid --node-id env-test \
  --public-key AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=
grep -qx 'secret = "prompt-secret-from-hidden-input"' /etc/22frp-node/config.toml
bash /tmp/good.run --purge
: > /tmp/calls
printf 'fixture-not-a-secret\n' > /tmp/credential
bash /tmp/good.run install --master https://test.invalid --node-id test --secret-file /tmp/credential
grep -qx 'fixture-not-a-secret' /tmp/credential
! find /tmp -type f -name '22frp-node_0.2.1_linux_amd64.tar.gz' -path '/tmp/tmp.*/*' -print -quit | grep -q .
current=$(readlink /opt/22frp-node/current)
# Legacy files must not block management of an identified current unit.
mkdir -p /etc/22frp; touch /etc/22frp/config.toml
bash /tmp/good.run stop
bash /tmp/good.run start
bash /tmp/good.run install
[[ $(wc -l < /tmp/calls) == 2 ]]
if bash /tmp/broken.run update; then exit 1; fi
[[ $(readlink /opt/22frp-node/current) == "$current" ]]
grep -qx 'current unit' /etc/systemd/system/22frp-node.service
grep -qx original /etc/22frp-node/config.toml
systemctl disable 22frp-node
if bash /tmp/broken.run update; then exit 1; fi
[[ ! -e /tmp/enabled && ! -e /tmp/running ]]
mv /etc/22frp/config.toml /tmp/legacy-config.toml
bash /tmp/good.run --purge
touch /tmp/fail-health
if bash /tmp/good.run install --master https://test.invalid --node-id test --secret-file /tmp/credential; then exit 1; fi
test ! -e /tmp/running
test -e /opt/22frp-node/.first-install-retry
rm -f /tmp/fail-health
bash /tmp/good.run install
test -e /tmp/enabled
test ! -e /opt/22frp-node/.first-install-retry
systemctl disable 22frp-node
bash /tmp/good.run install
test ! -e /tmp/enabled
test ! -e /tmp/running
mv /tmp/legacy-config.toml /etc/22frp/config.toml
bash /tmp/good.run uninstall
test -s /etc/22frp-node/config.toml
test -e /etc/22frp/config.toml
