#!/usr/bin/env bash
set -euo pipefail

usage() {
  cat <<'EOF'
Usage: scripts/upgrade-upstream.sh [--portal-only] <tag>

Examples:
  scripts/upgrade-upstream.sh v0.2.34
  scripts/upgrade-upstream.sh --portal-only v0.2.33

Environment variables:
  PORTAL_DIR  Path to accton-customer-portal repo (default: ../accton-customer-portal)
EOF
}

PORTAL_ONLY=0
if [[ "${1:-}" == "--portal-only" ]]; then
  PORTAL_ONLY=1
  shift
fi

if [[ $# -ne 1 ]]; then
  usage >&2
  exit 1
fi

TAG="$1"
if [[ ! "${TAG}" =~ ^v[0-9]+\.[0-9]+\.[0-9]+([-.][0-9A-Za-z.]+)?$ ]]; then
  echo "ERROR: Invalid tag '${TAG}' (expected format like v0.2.34)" >&2
  exit 1
fi
VERSION_NO_V="${TAG#v}"

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
SUB2API_DIR="$(cd "${SCRIPT_DIR}/.." && pwd)"
PORTAL_DIR="${PORTAL_DIR:-$(cd "${SUB2API_DIR}/.." && pwd)/accton-customer-portal}"

if [[ ! -d "${PORTAL_DIR}/.git" ]]; then
  echo "ERROR: Portal repo not found at ${PORTAL_DIR}" >&2
  exit 1
fi

require_clean() {
  local dir="$1"
  local name="$2"
  if [[ -n "$(git -C "${dir}" status --porcelain)" ]]; then
    echo "ERROR: ${name} (${dir}) has uncommitted changes. Commit or stash before running upgrade." >&2
    exit 1
  fi
}

require_clean "${PORTAL_DIR}" "accton-customer-portal"
if [[ "${PORTAL_ONLY}" -eq 0 ]]; then
  require_clean "${SUB2API_DIR}" "sub2api"
fi

if ! git -C "${PORTAL_DIR}" show-ref --verify --quiet refs/heads/upstream-frontend; then
  echo "ERROR: Portal repo is missing 'upstream-frontend' baseline branch." >&2
  echo "Initialize it once from the last aligned sub2api tag before running this script." >&2
  exit 1
fi

if [[ "${PORTAL_ONLY}" -eq 0 ]]; then
  echo "==> [sub2api] Fetching upstream tags..."
  git -C "${SUB2API_DIR}" fetch upstream --tags
fi

if ! git -C "${SUB2API_DIR}" rev-parse --verify --quiet "refs/tags/${TAG}" >/dev/null; then
  echo "ERROR: Tag '${TAG}' not found in ${SUB2API_DIR}" >&2
  exit 1
fi

if ! git -C "${SUB2API_DIR}" cat-file -e "${TAG}:frontend" 2>/dev/null; then
  echo "ERROR: Tag '${TAG}' does not contain a 'frontend' directory in ${SUB2API_DIR}" >&2
  exit 1
fi

if [[ "${PORTAL_ONLY}" -eq 0 ]]; then
  echo "==> [sub2api] Preparing branch upgrade/${TAG}..."
  if git -C "${SUB2API_DIR}" show-ref --verify --quiet "refs/heads/upgrade/${TAG}"; then
    git -C "${SUB2API_DIR}" switch "upgrade/${TAG}"
  else
    git -C "${SUB2API_DIR}" switch -c "upgrade/${TAG}" custom
  fi

  if ! git -C "${SUB2API_DIR}" merge-base --is-ancestor "${TAG}" HEAD; then
    echo "==> [sub2api] Merging ${TAG} into upgrade/${TAG}..."
    if ! git -C "${SUB2API_DIR}" merge --no-edit "${TAG}"; then
      echo ""
      echo "CONFLICT in sub2api! Conflicted files:"
      git -C "${SUB2API_DIR}" diff --name-only --diff-filter=U
      echo "Resolve backend conflicts, commit, verify 'git diff ${TAG}..HEAD -- frontend/' is empty, then re-run:"
      echo "  scripts/upgrade-upstream.sh --portal-only ${TAG}"
      exit 2
    fi
  else
    echo "==> [sub2api] Already contains ${TAG}."
  fi

  if [[ -n "$(git -C "${SUB2API_DIR}" diff "${TAG}..HEAD" -- frontend/)" ]]; then
    echo "ERROR: sub2api/frontend/ differs from ${TAG}! Official frontend must remain 100% pure." >&2
    exit 1
  fi
  echo "==> [sub2api] Official frontend/ verified 0-diff against ${TAG}."
fi

echo "==> [portal] Updating upstream-frontend snapshot to ${TAG}..."
git -C "${PORTAL_DIR}" switch upstream-frontend
git -C "${PORTAL_DIR}" rm -rf --quiet --ignore-unmatch .
git -C "${SUB2API_DIR}" archive "${TAG}" frontend | tar -x --strip-components=1 -C "${PORTAL_DIR}"

git -C "${PORTAL_DIR}" add -A
if ! git -C "${PORTAL_DIR}" diff --cached --quiet; then
  git -C "${PORTAL_DIR}" commit -m "chore(upstream): snapshot sub2api frontend ${TAG}"
else
  echo "==> [portal] upstream-frontend already matches ${TAG}."
fi

echo "==> [portal] Preparing branch upgrade/${TAG}..."
if git -C "${PORTAL_DIR}" show-ref --verify --quiet "refs/heads/upgrade/${TAG}"; then
  git -C "${PORTAL_DIR}" switch "upgrade/${TAG}"
else
  git -C "${PORTAL_DIR}" switch -c "upgrade/${TAG}" main
fi

echo "==> [portal] Merging upstream-frontend (${TAG}) into upgrade/${TAG}..."
if ! git -C "${PORTAL_DIR}" merge --no-edit upstream-frontend -m "feat(upgrade): align customer portal to upstream sub2api ${TAG}"; then
  echo ""
  echo "CONFLICT in accton-customer-portal! Conflicted files:"
  git -C "${PORTAL_DIR}" diff --name-only --diff-filter=U
  echo ""
  echo "Next steps in ${PORTAL_DIR}:"
  echo "  1. Resolve conflicts while preserving all custom features"
  echo "  2. printf '%s\\n' '${VERSION_NO_V}' > .upstream-version"
  echo "  3. pnpm install && pnpm run build"
  echo "  4. git add -A && git commit"
  exit 2
fi

printf '%s\n' "${VERSION_NO_V}" > "${PORTAL_DIR}/.upstream-version"
git -C "${PORTAL_DIR}" add .upstream-version
if ! git -C "${PORTAL_DIR}" diff --cached --quiet; then
  git -C "${PORTAL_DIR}" commit -m "chore(upstream): bump .upstream-version to ${VERSION_NO_V}"
fi

echo ""
echo "Dual-repo upgrade to ${TAG} completed cleanly!"
echo "Next steps:"
echo "  1. Run backend & portal tests"
echo "  2. Push portal 'upstream-frontend' and 'upgrade/${TAG}' + sub2api 'upgrade/${TAG}'"
echo "  3. Open PRs in both repos so verify-version-parity passes together"
