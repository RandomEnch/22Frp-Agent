#!/usr/bin/env bash
set -Eeuo pipefail

root=$(cd "$(dirname "$0")/.." && pwd -P)
tmp=$(mktemp -d "${TMPDIR:-/tmp}/22frp-docker-test.XXXXXX")
trap 'rm -rf -- "$tmp"' EXIT

fail() { echo "FAIL: $*" >&2; exit 1; }
assert_file_absent() { [[ ! -e $1 ]] || fail "expected absent: $1"; }
assert_file_present() { [[ -e $1 ]] || fail "expected present: $1"; }
assert_log_contains() { grep -Fq -- "$1" "$2" || fail "missing log entry '$1'"; }

make_fixture() {
  rm -rf "$tmp/work" "$tmp/bin" "$tmp/log" "$tmp/state"
  mkdir -p "$tmp/work/deploy" "$tmp/bin" "$tmp/state"
  cp "$root/docker.sh" "$tmp/work/deploy/docker.sh"
  cp "$root/compose.yaml" "$tmp/work/deploy/compose.yaml"
  printf 'MASTER_URL=https://example.test\nNODE_ID=test-node\n' > "$tmp/work/deploy/.env"
  cat > "$tmp/bin/docker" <<'MOCK'
#!/usr/bin/env bash
set -u
log=${MOCK_LOG:?}
printf '%q ' "$@" >> "$log"
[[ ${1:-} != compose || -z ${NODE_IMAGE:-} ]] || printf 'with NODE_IMAGE=%s' "$NODE_IMAGE" >> "$log"
printf '\n' >> "$log"
if [[ ${1:-} == compose ]]; then
  shift
  [[ ${1:-} == version ]] && exit 0
  command=''
  for arg in "$@"; do
    case $arg in config|build|ps|up) command=$arg; break ;; esac
  done
  case $command in
    config) [[ ${MOCK_CONFIG_FAIL:-0} == 1 ]] && exit 1; [[ ${*: -1} == --images ]] && { echo "frp22-node:0.2.0"; }; exit 0 ;;
    build) exit 0 ;;
    ps)
      [[ ${MOCK_PREVIOUS:-0} == 1 ]] && printf 'old-container\n'
      exit 0 ;;
    up)
      if [[ ${MOCK_UP_FAIL_ONCE:-0} == 1 && ! -e ${MOCK_ONCE_FILE:?} ]]; then
        : > "$MOCK_ONCE_FILE"
        exit 1
      fi
      [[ ${MOCK_UP_FAIL:-0} == 1 ]] && exit 1
      exit 0 ;;
  esac
  exit 0
fi
if [[ ${1:-} == image && ${2:-} == inspect ]]; then
  [[ ${MOCK_IMAGE_PRESENT:-0} == 1 ]] && exit 0
  exit 1
fi
if [[ ${1:-} == image && ${2:-} == tag ]]; then exit 0; fi
if [[ ${1:-} == inspect ]]; then
  [[ $3 == '{{.Image}}' ]] || exit 1
  printf 'sha256:old-running-image\n'
  exit 0
fi
if [[ ${1:-} == info ]]; then
  if [[ ${MOCK_INFO_STARTED:-} != '' ]]; then : > "$MOCK_INFO_STARTED"; fi
  if [[ ${MOCK_BLOCK_FILE:-} != '' ]]; then while [[ -e $MOCK_BLOCK_FILE ]]; do sleep 0.05; done; fi
  exit 0
fi
exit 0
MOCK
  chmod 755 "$tmp/bin/docker"
  chmod 755 "$tmp/work/deploy/docker.sh"
}

run_deploy() {
  (cd "$tmp/work/deploy" && env \
    PATH="$tmp/bin:$PATH" \
    MOCK_LOG="$tmp/log" \
    DEPLOY_LOCK_FILE="$tmp/deploy.lock" \
    COMPOSE_PROJECT_NAME="test-project" \
    NODE_VOLUME="test-volume" \
    "$@")
}

test_success_removes_only_staged_credential() {
  make_fixture
  printf 'secret\n' > "$tmp/source.secret"
  run_deploy bash ./docker.sh --credential-file "$tmp/source.secret"
  assert_file_absent "$tmp/work/deploy/bootstrap/credential"
  assert_file_present "$tmp/source.secret"
  assert_log_contains 'up' "$tmp/log"
}

test_failure_cleans_credential_and_rolls_back_image() {
  make_fixture
  printf 'secret\n' > "$tmp/source.secret"
  # A first failed health/start attempt is followed by a successful rollback.
  set +e
  (cd "$tmp/work/deploy" && env PATH="$tmp/bin:$PATH" MOCK_LOG="$tmp/log" \
    MOCK_IMAGE_PRESENT=1 MOCK_PREVIOUS=1 MOCK_UP_FAIL_ONCE=1 MOCK_ONCE_FILE="$tmp/once" \
    DEPLOY_LOCK_FILE="$tmp/deploy.lock" "$tmp/work/deploy/docker.sh" \
    --credential-file "$tmp/source.secret")
  status=$?
  set -e
  [[ $status -ne 0 ]] || fail 'expected deployment failure'
  assert_file_absent "$tmp/work/deploy/bootstrap/credential"
  assert_file_present "$tmp/source.secret"
  assert_log_contains 'image tag sha256:old-running-image' "$tmp/log"
  assert_log_contains 'with NODE_IMAGE=frp22-node-rollback:' "$tmp/log"
  [[ $(grep -c '^image tag ' "$tmp/log") -eq 1 ]] || fail 'rollback must not overwrite target image tag'
  [[ $(grep -c 'up' "$tmp/log") -ge 2 ]] || fail 'expected rollback compose up'
}

test_overlap_is_rejected() {
  make_fixture
  : > "$tmp/block"
  (cd "$tmp/work/deploy" && env PATH="$tmp/bin:$PATH" MOCK_LOG="$tmp/log" \
    MOCK_BLOCK_FILE="$tmp/block" MOCK_INFO_STARTED="$tmp/info.started" DEPLOY_LOCK_FILE="$tmp/deploy.lock" \
    "$tmp/work/deploy/docker.sh" >/dev/null 2>"$tmp/first.err") &
  first=$!
  for _ in {1..50}; do [[ -e "$tmp/info.started" ]] && break; sleep 0.05; done
  set +e
  second=$(run_deploy bash ./docker.sh 2>&1)
  status=$?
  set -e
  rm -f "$tmp/block"
  wait "$first" || true
  [[ $status -ne 0 ]] || fail 'expected overlap to fail'
  grep -Fq '部署正在进行' <<<"$second" || fail 'missing overlap error'
}

test_stale_credential_requires_explicit_cleanup() {
  make_fixture
  mkdir -p "$tmp/work/deploy/bootstrap"
  printf 'stale\n' > "$tmp/work/deploy/bootstrap/credential"
  set +e
  output=$(run_deploy bash ./docker.sh 2>&1)
  status=$?
  set -e
  [[ $status -ne 0 ]] || fail 'expected stale credential rejection'
  grep -Fq 'credential' <<<"$output" || fail 'missing stale credential error'
  assert_file_present "$tmp/work/deploy/bootstrap/credential"
}

test_compose_supports_unique_project_and_volume() {
  grep -Fq 'COMPOSE_PROJECT_NAME' "$root/compose.yaml" || fail 'project name is fixed'
  grep -Fq 'NODE_VOLUME' "$root/compose.yaml" || fail 'volume name is fixed'
}

test_success_removes_only_staged_credential
test_failure_cleans_credential_and_rolls_back_image
test_overlap_is_rejected
test_stale_credential_requires_explicit_cleanup
test_compose_supports_unique_project_and_volume
echo 'PASS: docker deployment tests'
