#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
TARGET_SCRIPT="${SCRIPT_DIR}/verify-version-parity.sh"

TMP_DIR="$(mktemp -d)"
trap 'rm -rf "${TMP_DIR}"' EXIT

FAKE_CURL="${TMP_DIR}/fake-curl"
cat <<'EOF' > "${FAKE_CURL}"
#!/usr/bin/env bash
set -euo pipefail
# Expected invocation from verify-version-parity.sh:
#   curl -sS -w '\n%{http_code}' -H ... <URL>
URL=""
for arg in "$@"; do
  URL="$arg"
done

case "${FAKE_MODE:-}" in
  match_default)
    if [[ "${URL}" == *"ref=main"* ]]; then
      printf '0.2.34\n\n200\n'
    else
      printf '{"message":"Not Found"}\n404\n'
    fi
    ;;
  match_default_crlf)
    if [[ "${URL}" == *"ref=main"* ]]; then
      printf '0.2.34\r\n\n200\n'
    else
      printf '{"message":"Not Found"}\n404\n'
    fi
    ;;
  match_upgrade_branch)
    if [[ "${URL}" == *"ref=main"* ]]; then
      printf '0.2.33\n\n200\n'
    elif [[ "${URL}" == *"ref=upgrade/v0.2.34"* ]]; then
      printf '0.2.34\n\n200\n'
    else
      printf '{"message":"Not Found"}\n404\n'
    fi
    ;;
  mismatch_all)
    if [[ "${URL}" == *"ref=main"* ]]; then
      printf '0.2.33\n\n200\n'
    else
      printf '{"message":"Not Found"}\n404\n'
    fi
    ;;
  http_401)
    printf '{"message":"Bad credentials"}\n401\n'
    ;;
  http_500)
    printf '{"message":"Internal Server Error"}\n500\n'
    ;;
  *)
    printf 'unknown FAKE_MODE\n500\n'
    ;;
esac
EOF
chmod +x "${FAKE_CURL}"

PASSED=0
FAILED=0

assert_fail_contains() {
  local name="$1"
  local expected="$2"
  shift 2
  local out rc
  set +e
  out="$("$@" 2>&1)"
  rc=$?
  set -e
  if [[ ${rc} -eq 0 ]]; then
    echo "FAIL [${name}]: expected non-zero exit, got 0. Output: ${out}"
    FAILED=$((FAILED + 1))
    return
  fi
  if [[ "${out}" != *"${expected}"* ]]; then
    echo "FAIL [${name}]: output did not contain '${expected}'. Output: ${out}"
    FAILED=$((FAILED + 1))
    return
  fi
  echo "PASS [${name}]"
  PASSED=$((PASSED + 1))
}

assert_pass_contains() {
  local name="$1"
  local expected="$2"
  shift 2
  local out rc
  set +e
  out="$("$@" 2>&1)"
  rc=$?
  set -e
  if [[ ${rc} -ne 0 ]]; then
    echo "FAIL [${name}]: expected exit 0, got ${rc}. Output: ${out}"
    FAILED=$((FAILED + 1))
    return
  fi
  if [[ -n "${expected}" && "${out}" != *"${expected}"* ]]; then
    echo "FAIL [${name}]: output did not contain '${expected}'. Output: ${out}"
    FAILED=$((FAILED + 1))
    return
  fi
  echo "PASS [${name}]"
  PASSED=$((PASSED + 1))
}

VER_OK="${TMP_DIR}/VERSION_OK"
printf '0.2.34\n' > "${VER_OK}"

VER_BAD="${TMP_DIR}/VERSION_BAD"
printf 'v0.2.34\n' > "${VER_BAD}"

# 1. Missing CROSS_REPO_READ_TOKEN must fail-closed
assert_fail_contains "missing-token-fail-closed" "CROSS_REPO_READ_TOKEN" \
  env -u CROSS_REPO_READ_TOKEN \
    LOCAL_VERSION_FILE="${VER_OK}" \
    PEER_REPO="huangxp1977-web/accton-customer-portal" \
    PEER_VERSION_FILE=".upstream-version" \
    PEER_DEFAULT_BRANCH="main" \
    CURRENT_BRANCH="upgrade/v0.2.34" \
    EVENT_NAME="pull_request" \
    CURL_BIN="${FAKE_CURL}" \
    FAKE_MODE="match_default" \
    bash "${TARGET_SCRIPT}"

# 2. Invalid version format (leading 'v') must fail
assert_fail_contains "invalid-version-format" "invalid version format" \
  env CROSS_REPO_READ_TOKEN="dummy-token" \
    LOCAL_VERSION_FILE="${VER_BAD}" \
    PEER_REPO="huangxp1977-web/accton-customer-portal" \
    PEER_VERSION_FILE=".upstream-version" \
    PEER_DEFAULT_BRANCH="main" \
    CURRENT_BRANCH="upgrade/v0.2.34" \
    EVENT_NAME="pull_request" \
    CURL_BIN="${FAKE_CURL}" \
    FAKE_MODE="match_default" \
    bash "${TARGET_SCRIPT}"

# 3. PR on upgrade/v0.2.34 matches peer upgrade/v0.2.34 -> PASS
assert_pass_contains "pr-matches-peer-upgrade-branch" "Version parity OK" \
  env CROSS_REPO_READ_TOKEN="dummy-token" \
    LOCAL_VERSION_FILE="${VER_OK}" \
    PEER_REPO="huangxp1977-web/accton-customer-portal" \
    PEER_VERSION_FILE=".upstream-version" \
    PEER_DEFAULT_BRANCH="main" \
    CURRENT_BRANCH="upgrade/v0.2.34" \
    EVENT_NAME="pull_request" \
    CURL_BIN="${FAKE_CURL}" \
    FAKE_MODE="match_upgrade_branch" \
    bash "${TARGET_SCRIPT}"

# 4. PR on upgrade/v0.2.34 when peer has neither upgrade branch nor default match -> FAIL
assert_fail_contains "pr-mismatch-fails" "Version parity check failed" \
  env CROSS_REPO_READ_TOKEN="dummy-token" \
    LOCAL_VERSION_FILE="${VER_OK}" \
    PEER_REPO="huangxp1977-web/accton-customer-portal" \
    PEER_VERSION_FILE=".upstream-version" \
    PEER_DEFAULT_BRANCH="main" \
    CURRENT_BRANCH="upgrade/v0.2.34" \
    EVENT_NAME="pull_request" \
    CURL_BIN="${FAKE_CURL}" \
    FAKE_MODE="mismatch_all" \
    bash "${TARGET_SCRIPT}"

# 5. Push on default branch while peer default is older but peer upgrade/v0.2.34 matches -> PASS with warning
assert_pass_contains "push-default-warns-when-peer-upgrade-ready" "::warning::" \
  env CROSS_REPO_READ_TOKEN="dummy-token" \
    LOCAL_VERSION_FILE="${VER_OK}" \
    PEER_REPO="huangxp1977-web/accton-customer-portal" \
    PEER_VERSION_FILE=".upstream-version" \
    PEER_DEFAULT_BRANCH="main" \
    CURRENT_BRANCH="custom" \
    EVENT_NAME="push" \
    CURL_BIN="${FAKE_CURL}" \
    FAKE_MODE="match_upgrade_branch" \
    bash "${TARGET_SCRIPT}"

# 6. Peer API 401/500 must fail with HTTP status diagnostic
assert_fail_contains "api-401-fails-loudly" "HTTP 401" \
  env CROSS_REPO_READ_TOKEN="dummy-token" \
    LOCAL_VERSION_FILE="${VER_OK}" \
    PEER_REPO="huangxp1977-web/accton-customer-portal" \
    PEER_VERSION_FILE=".upstream-version" \
    PEER_DEFAULT_BRANCH="main" \
    CURRENT_BRANCH="custom" \
    EVENT_NAME="push" \
    CURL_BIN="${FAKE_CURL}" \
    FAKE_MODE="http_401" \
    bash "${TARGET_SCRIPT}"

assert_fail_contains "api-500-fails-loudly" "HTTP 500" \
  env CROSS_REPO_READ_TOKEN="dummy-token" \
    LOCAL_VERSION_FILE="${VER_OK}" \
    PEER_REPO="huangxp1977-web/accton-customer-portal" \
    PEER_VERSION_FILE=".upstream-version" \
    PEER_DEFAULT_BRANCH="main" \
    CURRENT_BRANCH="custom" \
    EVENT_NAME="push" \
    CURL_BIN="${FAKE_CURL}" \
    FAKE_MODE="http_500" \
    bash "${TARGET_SCRIPT}"

# 7. Peer version with CRLF (\r\n) passes cleanly
assert_pass_contains "peer-crlf-passes" "Version parity OK" \
  env CROSS_REPO_READ_TOKEN="dummy-token" \
    LOCAL_VERSION_FILE="${VER_OK}" \
    PEER_REPO="huangxp1977-web/accton-customer-portal" \
    PEER_VERSION_FILE=".upstream-version" \
    PEER_DEFAULT_BRANCH="main" \
    CURRENT_BRANCH="custom" \
    EVENT_NAME="push" \
    CURL_BIN="${FAKE_CURL}" \
    FAKE_MODE="match_default_crlf" \
    bash "${TARGET_SCRIPT}"

# 8. upgrade/v0.2.35 branch with unbumped 0.2.34 local version must fail
assert_fail_contains "upgrade-branch-unbumped-local-fails" "does not match branch" \
  env CROSS_REPO_READ_TOKEN="dummy-token" \
    LOCAL_VERSION_FILE="${VER_OK}" \
    PEER_REPO="huangxp1977-web/accton-customer-portal" \
    PEER_VERSION_FILE=".upstream-version" \
    PEER_DEFAULT_BRANCH="main" \
    CURRENT_BRANCH="upgrade/v0.2.35" \
    EVENT_NAME="pull_request" \
    CURL_BIN="${FAKE_CURL}" \
    FAKE_MODE="match_default" \
    bash "${TARGET_SCRIPT}"

echo "Summary: ${PASSED} passed, ${FAILED} failed"
[[ ${FAILED} -eq 0 ]]
