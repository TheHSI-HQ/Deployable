#!/usr/bin/env bash
# End-to-end test using a fake systemctl (no real systemd needed).
# Usage: test/e2e.sh /path/to/deployable
set -euo pipefail
BIN=${1:?path to deployable binary}
T=$(mktemp -d); trap 'rm -rf "$T"' EXIT
export FAKE=$T/fake; mkdir -p "$FAKE/active" "$T/bin" "$T/opt" "$T/units" "$T/state"
export PATH=$T/bin:$PATH
export GIT_AUTHOR_NAME=t GIT_AUTHOR_EMAIL=t@t GIT_COMMITTER_NAME=t GIT_COMMITTER_EMAIL=t@t

# fake systemctl: "restart" only succeeds if the release has no BROKEN file
cat > "$T/bin/systemctl" <<FAKEEOF
#!/bin/sh
echo "\$@" >> "$FAKE/calls.log"
case "\$1" in
  restart)
    wd=\$(sed -n 's/^WorkingDirectory=//p' "$T/units/\$2")
    if [ -e "\$(readlink -f "\$wd")/BROKEN" ]; then rm -f "$FAKE/active/\$2"; else touch "$FAKE/active/\$2"; fi ;;
  stop) rm -f "$FAKE/active/\$2" ;;
  is-active) [ -e "$FAKE/active/\$3" ]; exit \$? ;;
esac
exit 0
FAKEEOF
chmod +x "$T/bin/systemctl"

ob() { local c=$1; shift; "$BIN" "$c" --opt-dir "$T/opt" --state-dir "$T/state" --unit-dir "$T/units" --settle 1 "$@"; }
fail() { echo "FAIL: $*"; exit 1; }

# --- two local "repos"
mkrepo() { git init -q "$T/$1"; git -C "$T/$1" checkout -q -b main; }
mkrepo web; mkrepo cfg
echo 1 > "$T/web/VERSION"; printf '#!/bin/sh\nsleep 1000\n' > "$T/web/run.sh"
echo cfg > "$T/cfg/conf"
for r in web cfg; do git -C "$T/$r" add -A; git -C "$T/$r" commit -qm init; done

cat > "$T/app.toml" <<TOML
[settings]
keep_releases = 2

[[service]]
name = "cfg"
repo = "$T/cfg"
ref  = "main"

[[service]]
name  = "web"
repo  = "$T/web"
ref   = "main"
build = ["cat VERSION > built.txt"]
pre_start = ["echo migrating >> \$ONEBOX_RELEASE_DIR/migrated.txt"]
exec  = "/bin/sh {{current}}/run.sh"
after = ["cfg"]
health_timeout = "6s"
[service.env]
PORT = "8080"
TOML

echo "--- plan"; ob plan -f "$T/app.toml" | tee "$T/plan.out"
grep -q "deploy new service" "$T/plan.out" || fail "plan"
[ ! -e "$T/state/state.json" ] || fail "plan must not write state"

echo "--- apply #1"; ob apply -f "$T/app.toml"
V1=$(readlink "$T/opt/web/current"); [ -e "$V1/built.txt" ] || fail "build did not run"
[ -e "$V1/migrated.txt" ] || fail "pre_start did not run"
grep -q 'Environment="PORT=8080"' "$T/units/deployable-web.service" || fail "env in unit"
grep -q 'After=network-online.target deployable-cfg' "$T/units/deployable-web.service" && fail "files-only dep must not be in After"
[ ! -e "$T/units/deployable-cfg.service" ] || fail "files-only service must have no unit"

echo "--- apply #2 (idempotent)"; ob apply -f "$T/app.toml" | tee "$T/a2.out"
grep -q "Nothing to do" "$T/a2.out" || fail "second apply should be a no-op"

echo "--- v2 is broken: must fail and keep v1 running"
echo 2 > "$T/web/VERSION"; touch "$T/web/BROKEN"
git -C "$T/web" add -A; git -C "$T/web" commit -qm v2
if ob apply -f "$T/app.toml"; then fail "broken release should fail"; fi
[ "$(readlink "$T/opt/web/current")" = "$V1" ] || fail "symlink not restored to v1"
[ -e "$FAKE/active/deployable-web.service" ] || fail "v1 should be active again"
ob status

echo "--- v3 fixes it"
git -C "$T/web" rm -q BROKEN; echo 3 > "$T/web/VERSION"; git -C "$T/web" commit -qam v3
ob apply -f "$T/app.toml"
V3=$(readlink "$T/opt/web/current"); [ "$V3" != "$V1" ] || fail "should have switched"
[ -d "$V1" ] || fail "v1 kept for rollback"

echo "--- rollback"
ob rollback web
[ "$(readlink "$T/opt/web/current")" = "$V1" ] || fail "rollback target"

echo "--- unit change only (no rebuild)"
sed -i 's/PORT = "8080"/PORT = "9090"/' "$T/app.toml"
ob plan -f "$T/app.toml" | grep -q "update systemd unit" || fail "plan should show unit update"

echo "--- prune orphan"
cat > "$T/min.toml" <<TOML
[[service]]
name = "cfg"
repo = "$T/cfg"
ref  = "main"
TOML
ob apply -f "$T/min.toml" --prune
[ ! -e "$T/units/deployable-web.service" ] || fail "unit should be removed"
[ ! -e "$T/opt/web" ] || fail "web dir should be removed"
compgen -G "$T/opt/web.*" >/dev/null && fail "web releases should be removed"


echo "=== managed files ([[file]])"
mkdir -p "$T/etc"; R=$T/reloads; : > "$R"
count() { grep -c "^$1\$" "$R" || true; }
mkfilespec() {  # env: SITE_CONTENT SITE_ONCHANGE WITH_SITE WITH_VERSION
  cat > "$T/files.toml" <<TOML
[[service]]
name = "web"
repo = "$T/web"
ref  = "main"
exec = "/bin/sh {{current}}/run.sh"

[[file]]
path = "$T/etc/root.conf"
content = "root {{current.web}}/public;\n"
template = true
mode = "0600"
TOML
  if [ "${WITH_SITE:-1}" = 1 ]; then cat >> "$T/files.toml" <<TOML

[[file]]
path = "$T/etc/site.conf"
content = "${SITE_CONTENT:-ok v1}\n"
validate = "grep -q ok \$ONEBOX_FILE"
on_change = "${SITE_ONCHANGE:-echo reload >> $R}"
TOML
  fi
  if [ "${WITH_VERSION:-1}" = 1 ]; then cat >> "$T/files.toml" <<TOML

[[file]]
path = "$T/etc/version.conf"
source = "web:VERSION"
on_change = "echo reload-version >> $R"
TOML
  fi
}

mkfilespec
ob plan -f "$T/files.toml" | tee "$T/fplan.out" >/dev/null
grep -q "re-render from web:VERSION" "$T/fplan.out" || fail "plan should mark source-based file as pending"
ob apply -f "$T/files.toml" >/dev/null
grep -q "^ok v1" "$T/etc/site.conf" || fail "site.conf not written"
[ "$(cat "$T/etc/version.conf")" = "3" ] || fail "source file content: $(cat "$T/etc/version.conf")"
grep -q "root $T/opt/web/current/public;" "$T/etc/root.conf" || fail "template placeholder not expanded"
[ "$(stat -c %a "$T/etc/root.conf")" = 600 ] || fail "mode not applied"
[ "$(count reload)" = 1 ] && [ "$(count reload-version)" = 1 ] || fail "on_change should run once per new file"

echo "--- files: second apply is a no-op"
ob apply -f "$T/files.toml" | tee "$T/f2.out" >/dev/null
grep -q "Nothing to do" "$T/f2.out" || fail "files second apply should be a no-op"
[ "$(count reload)" = 1 ] || fail "no reload expected when nothing changed"

echo "--- files: failing validate restores old content, no reload"
SITE_CONTENT="bad v2" mkfilespec
if ob apply -f "$T/files.toml" >/dev/null 2>&1; then fail "invalid file must fail the apply"; fi
grep -q "^ok v1" "$T/etc/site.conf" || fail "old content not restored after failed validate"
[ "$(count reload)" = 1 ] || fail "no reload after failed validation"

echo "--- files: valid change triggers reload"
SITE_CONTENT="ok v2" mkfilespec
ob apply -f "$T/files.toml" >/dev/null
grep -q "^ok v2" "$T/etc/site.conf" || fail "update not applied"
[ "$(count reload)" = 2 ] || fail "reload expected after change"

echo "--- files: failing on_change restores old content"
SITE_CONTENT="ok boom" SITE_ONCHANGE='! grep -q boom $ONEBOX_FILE' mkfilespec
if ob apply -f "$T/files.toml" >/dev/null 2>&1; then fail "failing on_change must fail the apply"; fi
grep -q "^ok v2" "$T/etc/site.conf" || fail "old content not restored after failed on_change"

echo "--- files: source updates when the service release changes"
mkfilespec
echo 4 > "$T/web/VERSION"; git -C "$T/web" commit -qam v4
ob plan -f "$T/files.toml" | grep -q "re-render from web:VERSION" || fail "plan should show pending re-render"
ob apply -f "$T/files.toml" >/dev/null
[ "$(cat "$T/etc/version.conf")" = "4" ] || fail "version.conf should follow the new release"
[ "$(count reload-version)" = 2 ] || fail "on_change after source change"

echo "--- files: drift is repaired"
echo tampered > "$T/etc/version.conf"
ob plan -f "$T/files.toml" | grep -q "update file" || fail "plan should show drift"
ob apply -f "$T/files.toml" >/dev/null
[ "$(cat "$T/etc/version.conf")" = "4" ] || fail "drift not repaired"

echo "--- files: --prune removes unmodified file (and reloads), keeps modified one"
echo "locally edited" > "$T/etc/version.conf"
WITH_SITE=0 WITH_VERSION=0 mkfilespec
ob plan -f "$T/files.toml" | grep -q "not in spec" || fail "plan should report orphan files"
ob apply -f "$T/files.toml" >/dev/null
[ -e "$T/etc/site.conf" ] || fail "orphan must be kept without --prune"
BEFORE=$(count reload)
ob apply -f "$T/files.toml" --prune >/dev/null
[ ! -e "$T/etc/site.conf" ] || fail "site.conf should be removed by --prune"
[ "$(count reload)" = $((BEFORE+1)) ] || fail "on_change should run after removal"
[ -e "$T/etc/version.conf" ] || fail "externally modified file must be left in place"
ob status | grep -q "root.conf" || fail "status should list managed files"

if command -v dpkg-query >/dev/null; then
  echo "--- packages: --upgrade-packages shows up in plan only when asked"
  printf 'packages = ["dpkg"]\n' > "$T/pk.toml"
  ob plan -f "$T/pk.toml" | grep -q "upgrade dpkg" && fail "no upgrade without the flag"
  ob plan -f "$T/pk.toml" --upgrade-packages | grep -q "upgrade dpkg" || fail "upgrade should be planned with the flag"
fi

echo "ALL E2E CHECKS PASSED"
