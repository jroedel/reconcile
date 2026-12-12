#!/usr/bin/env bash
#
# scripts/sync, against a real bare repository standing in for GitHub.
#
# It must switch to main and fast-forward it, and must never do the two things
# that lose work: switch away from uncommitted changes, or move a main that
# has commits of its own. Each is tried, and so is GitHub being unreachable.

set -uo pipefail

repo_root="$(git rev-parse --show-toplevel)"
sandbox="$(mktemp -d)"
trap 'rm -rf "$sandbox"' EXIT

failures=0
pass() { printf '  ok   %s\n' "$*"; }
nope() {
	printf '  FAIL %s\n' "$*"
	failures=$((failures + 1))
}

sync() { (cd "$sandbox/work" && bash "$repo_root/scripts/sync") >"$sandbox/out" 2>&1; }
branch() { git -C "$sandbox/work" symbolic-ref --short HEAD; }

git init -q --bare -b main "$sandbox/origin.git"
git clone -q "$sandbox/origin.git" "$sandbox/work" 2>/dev/null
git clone -q "$sandbox/origin.git" "$sandbox/other" 2>/dev/null
for d in work other; do
	git -C "$sandbox/$d" config user.email test@example.invalid
	git -C "$sandbox/$d" config user.name test
done

echo one >"$sandbox/work/file"
git -C "$sandbox/work" add file && git -C "$sandbox/work" commit -q -m one && git -C "$sandbox/work" push -q origin main 2>/dev/null

if sync; then pass "already in step is fine"; else nope "in step: $(cat "$sandbox/out")"; fi

git -C "$sandbox/work" switch -q -c feature
if sync && [ "$(branch)" = main ]; then pass "a clean branch is switched back to main"; else nope "from a branch: $(cat "$sandbox/out")"; fi

git -C "$sandbox/other" pull -q origin main 2>/dev/null
echo two >"$sandbox/other/file" && git -C "$sandbox/other" commit -q -am two && git -C "$sandbox/other" push -q origin main 2>/dev/null
if sync && [ "$(git -C "$sandbox/work" rev-parse HEAD)" = "$(git -C "$sandbox/other" rev-parse HEAD)" ]; then pass "main is fast-forwarded to GitHub's"; else nope "when behind: $(cat "$sandbox/out")"; fi

echo edited >"$sandbox/work/file"
git -C "$sandbox/work" switch -q -c elsewhere 2>/dev/null
if sync; then nope "went ahead with uncommitted changes"; else pass "uncommitted changes are refused"; fi
if [ "$(branch)" = elsewhere ] && grep -qx edited "$sandbox/work/file"; then pass "and nothing was switched, the edit kept"; else nope "touched the work it refused"; fi
git -C "$sandbox/work" checkout -q -- file && git -C "$sandbox/work" switch -q main

echo three >"$sandbox/work/file" && git -C "$sandbox/work" commit -q -am "local only"
if sync; then nope "moved a main with local commits"; else pass "a main with commits GitHub lacks is refused"; fi
git -C "$sandbox/work" reset -q --hard origin/main

git -C "$sandbox/work" remote set-url origin "$sandbox/nowhere.git"
if sync; then nope "claimed success with GitHub unreachable"; else pass "GitHub unreachable is refused"; fi

printf '\n%s\n' "$([ "$failures" -eq 0 ] && echo "all pass" || echo "$failures failed")"
[ "$failures" -eq 0 ]
