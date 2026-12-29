#!/usr/bin/env bash
set -euo pipefail

LOCAL_VERSION_FILE="${LOCAL_VERSION_FILE:-backend/cmd/server/VERSION}"
PEER_REPO="${PEER_REPO:?PEER_REPO is required (e.g. huangxp1977-web/accton-customer-portal)}"
PEER_VERSION_FILE="${PEER_VERSION_FILE:?PEER_VERSION_FILE is required (e.g. .upstream-version)}"
PEER_DEFAULT_BRANCH="${PEER_DEFAULT_BRANCH:?PEER_DEFAULT_BRANCH is required (e.g. main)}"
CURRENT_BRANCH="${CURRENT_BRANCH:-${GITHUB_HEAD_REF:-${GITHUB_REF_NAME:-}}}"
EVENT_NAME="${EVENT_NAME:-${GITHUB_EVENT_NAME:-push}}"
GITHUB_API_BASE="${GITHUB_API_BASE:-https://api.github.com}"
CURL_BIN="${CURL_BIN:-curl}"

VERSION_REGEX='^[0-9]+\.[0-9]+\.[0-9]+([-.][0-9A-Za-z.]+)?$'

if [[ -z "${CROSS_REPO_READ_TOKEN:-}" ]]; then
  echo "::error::CROSS_REPO_READ_TOKEN secret is required for cross-repo version parity check (fail-closed)." >&2
  exit 1
fi

if [[ ! -f "${LOCAL_VERSION_FILE}" ]]; then
  echo "::error::Local version file not found: ${LOCAL_VERSION_FILE}" >&2
  exit 1
fi

LOCAL_VERSION="$(cat "${LOCAL_VERSION_FILE}")"
LOCAL_VERSION="${LOCAL_VERSION%$'\r'}"
if [[ ! "${LOCAL_VERSION}" =~ ${VERSION_REGEX} ]]; then
  echo "::error::Local version file '${LOCAL_VERSION_FILE}' has invalid version format: '${LOCAL_VERSION}' (expected e.g. 0.2.33 without leading 'v')" >&2
  exit 1
fi

if [[ "${CURRENT_BRANCH}" =~ ^upgrade/v(.+)$ ]]; then
  BRANCH_EXPECTED_VERSION="${BASH_REMATCH[1]}"
  if [[ "${LOCAL_VERSION}" != "${BRANCH_EXPECTED_VERSION}" ]]; then
    echo "::error::Local version '${LOCAL_VERSION}' does not match branch '${CURRENT_BRANCH}' (expected '${BRANCH_EXPECTED_VERSION}')" >&2
    exit 1
  fi
fi

FETCHED_VERSION=""
FETCH_STATUS=""

fetch_peer_version() {
  local ref="$1"
  local url="${GITHUB_API_BASE}/repos/${PEER_REPO}/contents/${PEER_VERSION_FILE}?ref=${ref}"
  local response http_code body

  response="$("${CURL_BIN}" -sS -w '\n%{http_code}' \
    -H "Authorization: Bearer ${CROSS_REPO_READ_TOKEN}" \
    -H "Accept: application/vnd.github.raw+json" \
    -H "X-GitHub-Api-Version: 2022-11-28" \
    "${url}")"

  http_code="${response##*$'\n'}"
  body="${response%$'\n'*}"
  FETCH_STATUS="${http_code}"

  if [[ "${http_code}" == "200" ]]; then
    body="${body%$'\n'}"
    body="${body%$'\r'}"
    if [[ ! "${body}" =~ ${VERSION_REGEX} ]]; then
      echo "::error::Peer version file '${PEER_REPO}/${PEER_VERSION_FILE}@${ref}' has invalid version format: '${body}'" >&2
      exit 1
    fi
    FETCHED_VERSION="${body}"
    return 0
  elif [[ "${http_code}" == "404" ]]; then
    FETCHED_VERSION=""
    return 1
  else
    echo "::error::Failed to fetch ${PEER_REPO}/${PEER_VERSION_FILE}@${ref}: HTTP ${http_code}" >&2
    exit 1
  fi
}

PEER_DEFAULT_VER=""
if fetch_peer_version "${PEER_DEFAULT_BRANCH}"; then
  PEER_DEFAULT_VER="${FETCHED_VERSION}"
  if [[ "${PEER_DEFAULT_VER}" == "${LOCAL_VERSION}" ]]; then
    echo "Version parity OK: local=${LOCAL_VERSION} matches ${PEER_REPO}@${PEER_DEFAULT_BRANCH} (${PEER_DEFAULT_VER})"
    exit 0
  fi
fi

UPGRADE_BRANCH="upgrade/v${LOCAL_VERSION}"
PEER_UPGRADE_VER=""
if fetch_peer_version "${UPGRADE_BRANCH}"; then
  PEER_UPGRADE_VER="${FETCHED_VERSION}"
  if [[ "${PEER_UPGRADE_VER}" == "${LOCAL_VERSION}" ]]; then
    if [[ "${EVENT_NAME}" == "pull_request" || "${CURRENT_BRANCH}" == upgrade/* ]]; then
      echo "Version parity OK: local=${LOCAL_VERSION} matches ${PEER_REPO}@${UPGRADE_BRANCH} (${PEER_UPGRADE_VER})"
      exit 0
    else
      echo "::warning::${PEER_REPO}@${PEER_DEFAULT_BRANCH} is '${PEER_DEFAULT_VER:-missing}', while ${PEER_REPO}@${UPGRADE_BRANCH} is aligned at '${PEER_UPGRADE_VER}'. Merge the peer upgrade PR promptly."
      echo "Version parity OK (peer upgrade branch ready): local=${LOCAL_VERSION}"
      exit 0
    fi
  fi
fi

echo "::error::Version parity check failed: local=${LOCAL_VERSION}, ${PEER_REPO}@${PEER_DEFAULT_BRANCH}=${PEER_DEFAULT_VER:-missing}, ${PEER_REPO}@${UPGRADE_BRANCH}=${PEER_UPGRADE_VER:-missing}" >&2
exit 1
