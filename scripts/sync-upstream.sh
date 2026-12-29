#!/usr/bin/env bash
# Bring a newer version of the original ARTEX into this fork, keeping the
# Claude-plan changes. Works on a new branch: it never changes your current
# branch, pushes, or touches the running containers or your data.
#
# Usage:
#   scripts/sync-upstream.sh --check [VERSION]   show what an update involves, change nothing
#   scripts/sync-upstream.sh [VERSION]           merge it on a new update/VERSION branch
#   scripts/sync-upstream.sh --verify            build and test the branch you are on
#
# VERSION is a release such as v0.7.0, or main for unreleased code.
# The default is the newest release.
set -euo pipefail
cd "$(dirname "$0")/.."

UPSTREAM_URL="${ARTEX_UPSTREAM_URL:-https://github.com/BaaRai/ARTEX}"
PLAN_DIR="../artex-claude-plan"

info(){ printf '[*] %s\n' "$*"; }
ok(){   printf '[+] %s\n' "$*"; }
warn(){ printf '[!] %s\n' "$*" >&2; }
die(){  printf '[x] %s\n' "$*" >&2; exit 1; }
usage(){ sed -n '2,12p' "$0" | sed 's/^# \{0,1\}//'; }

verify(){
  command -v go >/dev/null 2>&1 || {
    warn "Go is not installed, so nothing was built or tested here. The Docker build will compile the code."
    return 0
  }
  [ -f "$PLAN_DIR/go.mod" ] || die "missing $PLAN_DIR: clone R-Tex's main branch there first, then run --verify"
  info "Building and testing (this can take several minutes)..."
  go build ./... || die "the build failed: do not deploy this branch"
  go vet ./... || die "go vet found problems: do not deploy this branch"
  go test -p 1 ./... || die "tests failed: do not deploy this branch"
  ok "Build and tests passed."
}

MODE=merge
TARGET=""
while [ $# -gt 0 ]; do
  case "$1" in
    --check) MODE=check ;;
    --verify) MODE=verify ;;
    -h|--help) usage; exit 0 ;;
    -*) usage >&2; die "unknown option: $1" ;;
    *) [ -z "$TARGET" ] || die "give only one version"; TARGET="$1" ;;
  esac
  shift
done

git rev-parse --git-dir >/dev/null 2>&1 || die "this is not a git checkout"
if [ -n "$(git ls-files --unmerged)" ]; then
  die "a merge has unresolved conflicts. Finish it, or undo it with: git merge --abort"
fi
if [ "$MODE" = verify ]; then verify; exit 0; fi

# ── Find the version ────────────────────────────────
if [ -z "$TARGET" ]; then
  tags=$(git ls-remote --tags --refs "$UPSTREAM_URL") || die "could not reach $UPSTREAM_URL"
  TARGET=$(sed -nE 's#.*refs/tags/(v[0-9]+\.[0-9]+\.[0-9]+)$#\1#p' <<<"$tags" | sort -V | tail -1)
  [ -n "$TARGET" ] || die "no releases found at $UPSTREAM_URL"
fi
case "$TARGET" in
  main) src=refs/heads/main ;;
  v[0-9]*) src="refs/tags/$TARGET" ;;
  *) die "VERSION must look like v0.7.0, or be main" ;;
esac

if [ "$(git rev-parse --is-shallow-repository)" = true ]; then
  info "Fetching this repo's full history (needed to merge)..."
  git fetch -q --unshallow origin
fi
info "Fetching ARTEX $TARGET..."
git fetch -q --no-tags "$UPSTREAM_URL" "+$src:refs/upstream/$TARGET" || die "could not fetch $TARGET"
new=$(git rev-parse "refs/upstream/$TARGET^{commit}")

if git merge-base --is-ancestor "$new" HEAD; then
  ok "Already up to date: this branch contains ARTEX $TARGET."
  exit 0
fi
base=$(git merge-base HEAD "$new") \
  || die "this branch shares no history with ARTEX. Switch to the claude-plan branch first."

# ── Report ──────────────────────────────────────────
info "ARTEX $TARGET adds $(git rev-list --count "HEAD..$new") commits."
rc=0
preview=$(git merge-tree --write-tree --name-only --no-messages HEAD "$new") || rc=$?
[ "$rc" -le 1 ] || die "git could not preview the merge (git 2.38 or newer is needed)"
conflicts=$(sed 1d <<<"$preview")
if [ -n "$conflicts" ]; then
  warn "These files need merging by hand:"
  sed 's/^/      /' <<<"$conflicts" >&2
else
  ok "No conflicts expected."
fi

# Settings that docker compose will refuse to start without. Names only.
required(){ git show "$1:docker-compose.yml" 2>/dev/null | grep -v '^ *#' | grep -oE '\$\{[A-Z0-9_]+:\?' | tr -d '${:?' | sort -u || true; }
missing=$(comm -13 <(required "$base") <(required "$new"))
if [ -n "$missing" ]; then
  warn "This version needs new settings in .env before it will start (see .env.example):"
  sed 's/^/      /' <<<"$missing" >&2
fi
if ! git diff --quiet "$base" "$new" -- docker-compose.yml; then
  warn "docker-compose.yml changed. Read the upgrade notes in README.md and CHANGELOG.md before deploying."
fi
if [ "$MODE" = check ]; then ok "Check only: nothing was changed."; exit 0; fi

# ── Merge on a new branch ───────────────────────────
[ -z "$(git status --porcelain --untracked-files=no)" ] \
  || die "you have uncommitted changes. Commit them first, so the update cannot lose them."
start=$(git symbolic-ref --quiet --short HEAD) || die "check out a branch first, such as claude-plan"
branch="update/$TARGET"
if git show-ref --verify --quiet "refs/heads/$branch"; then
  die "branch $branch already exists. Switch to it with: git switch $branch"
fi
git switch -q --no-track -c "$branch"
info "Merging on $branch ($start is unchanged)..."
if ! git merge --no-ff -q -m "Merge ARTEX $TARGET from BaaRai/ARTEX" "$new"; then
  if [ -z "$(git ls-files --unmerged)" ]; then
    git merge --abort 2>/dev/null || true
    git switch -q "$start"
    git branch -q -D "$branch"
    die "the merge could not run (see the message above). You are back on $start."
  fi
  cat >&2 <<EOF

[!] The merge stopped for you to settle the conflicts. Your $start branch is safe.
    See them:   git diff --name-only --diff-filter=U
    Finish:     edit each file, git add it, then: git commit --no-edit
                scripts/sync-upstream.sh --verify
    Or cancel:  git merge --abort && git switch $start && git branch -D $branch
EOF
  exit 2
fi
ok "Merged ARTEX $TARGET on $branch."
verify
cat <<EOF

Next steps:
  1. Back up first:  scripts/backup.sh --with-data
  2. Deploy:         ./update.sh   (answer n when it offers to pull the latest code)
  3. Once it works:  git switch $start && git merge --ff-only $branch && git push
EOF
