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
ob plan -f "$T/app.toml" | grep >/dev/null "update systemd unit" || fail "plan should show unit update"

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
ob plan -f "$T/files.toml" | grep >/dev/null "re-render from web:VERSION" || fail "plan should show pending re-render"
ob apply -f "$T/files.toml" >/dev/null
[ "$(cat "$T/etc/version.conf")" = "4" ] || fail "version.conf should follow the new release"
[ "$(count reload-version)" = 2 ] || fail "on_change after source change"

echo "--- files: drift is repaired"
echo tampered > "$T/etc/version.conf"
ob plan -f "$T/files.toml" | grep >/dev/null "update file" || fail "plan should show drift"
ob apply -f "$T/files.toml" >/dev/null
[ "$(cat "$T/etc/version.conf")" = "4" ] || fail "drift not repaired"

echo "--- files: --prune removes unmodified file (and reloads), keeps modified one"
echo "locally edited" > "$T/etc/version.conf"
WITH_SITE=0 WITH_VERSION=0 mkfilespec
ob plan -f "$T/files.toml" | grep >/dev/null "not in spec" || fail "plan should report orphan files"
ob apply -f "$T/files.toml" >/dev/null
[ -e "$T/etc/site.conf" ] || fail "orphan must be kept without --prune"
BEFORE=$(count reload)
ob apply -f "$T/files.toml" --prune >/dev/null
[ ! -e "$T/etc/site.conf" ] || fail "site.conf should be removed by --prune"
[ "$(count reload)" = $((BEFORE+1)) ] || fail "on_change should run after removal"
[ -e "$T/etc/version.conf" ] || fail "externally modified file must be left in place"
ob status | grep >/dev/null "root.conf" || fail "status should list managed files"

echo "=== tasks, conditional steps, replace, vars, templates"
mkrepo app
printf 'root=/opt/web\n' > "$T/app/config.py"; printf '#!/bin/sh\nsleep 1000\n' > "$T/app/run.sh"
git -C "$T/app" add -A; git -C "$T/app" commit -qm init
W=$T/webroot; O=$T/order.log; : > "$O"
lines() { [ -e "$1" ] && wc -l < "$1" || echo 0; }
cat > "$T/tasks.toml" <<TOML
[vars]
webroot = "$W"

[template.app]
repo  = "$T/app"
ref   = "main"
build = [{ replace = "/opt/web", with = "{{vars.webroot}}", in = ["config.py"] }]
health_timeout = "6s"

[[task]]
name = "bootstrap"                       # no guard, no watch: runs once
run  = ["echo bootstrap >> $O", "echo x >> $T/boot.log"]

[[task]]
name   = "mkroot"                        # guard only: converges on every apply
unless = "test -d {{vars.webroot}}"
run    = ["mkdir -p {{vars.webroot}}", "echo mkroot >> $O", "echo x >> $T/mk.log"]

[[service]]
name    = "app"
extends = "app"
exec    = "/bin/sh {{current}}/run.sh"
after   = ["bootstrap", "mkroot"]
pre_start = [
  { name = "init db", unless = "test -f $T/db.inited", run = "touch $T/db.inited; echo init >> $O; echo x >> $T/init.log" },
  { name = "never", when = "false", run = "echo never >> $O" },
]

[[task]]
name  = "post"                           # watch: runs after each new release of app
watch = ["app"]
run   = "echo post >> $O; echo x >> $T/post.log"
TOML

ob plan -f "$T/tasks.toml" > "$T/tp.out"
grep >/dev/null "task bootstrap" "$T/tp.out" || fail "plan should list tasks"
grep >/dev/null "run: first run" "$T/tp.out" || fail "plan should explain why the task runs"
grep >/dev/null "unless: test -d $W" "$T/tp.out" || fail "plan should show the guard that triggers"
[ ! -e "$T/boot.log" ] || fail "plan must not run tasks"
[ ! -e "$T/state/state.json" ] || ! grep >/dev/null '"bootstrap"' "$T/state/state.json" || fail "plan must not record tasks"

ob apply -f "$T/tasks.toml" > "$T/ta1.out"
[ "$(tr '\n' ' ' < "$O")" = "bootstrap mkroot init post " ] || fail "tasks/steps ran in the wrong order: $(tr '\n' ' ' < "$O")"
grep >/dev/null "skipped \"never\"" "$T/ta1.out" || fail "a step whose when-guard fails must be logged as skipped"
grep >/dev/null "root=$W" "$T/opt/app/current/config.py" || fail "replace step did not patch the release"
[ -d "$W" ] || fail "mkroot did not run"

echo "--- tasks: second apply is a no-op"
ob apply -f "$T/tasks.toml" > "$T/ta2.out"
grep >/dev/null "Nothing to do" "$T/ta2.out" || fail "second apply should be a no-op"
[ "$(lines "$T/boot.log")" = 1 ] && [ "$(lines "$T/mk.log")" = 1 ] && [ "$(lines "$T/post.log")" = 1 ] || fail "nothing should re-run"

echo "--- tasks: a guard-only task heals drift, a once task does not repeat"
rmdir "$W"
ob plan -f "$T/tasks.toml" | tee "$T/tp2.out" >/dev/null
grep >/dev/null "task mkroot:" "$T/tp2.out" || fail "plan should show the drifted task"
ob apply -f "$T/tasks.toml" >/dev/null
[ -d "$W" ] && [ "$(lines "$T/mk.log")" = 2 ] || fail "mkroot should have run again"
[ "$(lines "$T/boot.log")" = 1 ] || fail "bootstrap must stay once"

echo "--- tasks: a changed definition re-runs a once task"
sed -i 's/echo bootstrap >> /echo bootstrap2 >> /' "$T/tasks.toml"
ob apply -f "$T/tasks.toml" >/dev/null
[ "$(lines "$T/boot.log")" = 2 ] || fail "changed once-task should run again"

echo "--- steps: a new release runs watch tasks but not satisfied guards"
echo "# v2" >> "$T/app/config.py"; git -C "$T/app" commit -qam v2
ob apply -f "$T/tasks.toml" >/dev/null
[ "$(lines "$T/post.log")" = 2 ] || fail "watch task should run for the new release"
[ "$(lines "$T/init.log")" = 1 ] || fail "satisfied unless-guard must skip the init step"

echo "--- replace: loud failure keeps the old release"
BEFORE=$(readlink "$T/opt/app/current")
printf 'root=/somewhere/else\n' > "$T/app/config.py"; git -C "$T/app" commit -qam v3
if ob apply -f "$T/tasks.toml" > "$T/ta3.out" 2>&1; then fail "replace on a file without the text must fail the build"; fi
grep >/dev/null "not found in config.py" "$T/ta3.out" || fail "failure should say what was not found"
[ "$(readlink "$T/opt/app/current")" = "$BEFORE" ] || fail "old release must stay live"
[ "$(lines "$T/post.log")" = 2 ] || fail "watch task must not run for a failed release"
printf 'root=/opt/web\n' > "$T/app/config.py"; git -C "$T/app" commit -qam v4
ob apply -f "$T/tasks.toml" >/dev/null
[ "$(lines "$T/post.log")" = 3 ] || fail "watch task should run once the release succeeds"

echo "--- tasks: status lists them"
ob status | grep >/dev/null "bootstrap" || fail "status should list tasks"

echo "--- tasks: a failing task stops the apply and is retried"
cat > "$T/tfail.toml" <<TOML
[[task]]
name = "flaky"
run  = "test -f $T/flaky.ok"
TOML
if ob apply -f "$T/tfail.toml" >/dev/null 2>&1; then fail "failing task must fail the apply"; fi
touch "$T/flaky.ok"
ob apply -f "$T/tfail.toml" >/dev/null || fail "failed task should be retried and now pass"

echo "--- tasks: a task that left the spec is kept until --prune"
grep >/dev/null '"bootstrap"' "$T/state/state.json" || fail "history of a task not in the spec must be kept"
ob plan -f "$T/tfail.toml" | grep >/dev/null "task bootstrap: not in spec" || fail "plan should report orphan tasks"
ob apply -f "$T/tfail.toml" --prune >/dev/null
if grep >/dev/null '"bootstrap"' "$T/state/state.json"; then fail "--prune should forget the task"; fi
grep >/dev/null '"flaky"' "$T/state/state.json" || fail "tasks still in the spec must be kept"

echo "--- vars: an undefined variable is rejected before anything runs"
printf '[[task]]\nname = "t"\nrun = "echo {{vars.nope}}"\n' > "$T/badvar.toml"
if ob plan -f "$T/badvar.toml" >/dev/null 2>&1; then fail "undefined var must fail"; fi

if command -v dpkg-query >/dev/null; then
  echo "--- packages: --upgrade-packages shows up in plan only when asked"
  printf 'packages = ["dpkg"]\n' > "$T/pk.toml"
  ob plan -f "$T/pk.toml" | grep >/dev/null "upgrade dpkg" && fail "no upgrade without the flag"
  ob plan -f "$T/pk.toml" --upgrade-packages | grep >/dev/null "upgrade dpkg" || fail "upgrade should be planned with the flag"
fi

echo "--- paths: only the listed directories are checked out"
mkrepo mono; mkdir "$T/mono/router" "$T/mono/app"; echo r > "$T/mono/router/f"; echo a > "$T/mono/app/f"
git -C "$T/mono" add -A; git -C "$T/mono" commit -qm init
printf '[[service]]\nname = "mono"\nrepo = "%s"\nref = "main"\npaths = ["/router"]\n' "$T/mono" > "$T/mono.toml"
ob apply -f "$T/mono.toml" >/dev/null
[ -e "$T/opt/mono/current/router/f" ] || fail "listed path missing"
[ ! -e "$T/opt/mono/current/app" ] || fail "unlisted path was checked out"

echo "--- timer: job gets a .timer; only the timer is enabled and started"
job() { printf '[[service]]\nname = "job"\nrepo = "%s"\nref = "main"\nexec = "/bin/true"\n' "$T/mono"; }
{ job; printf '[service.timer]\nOnCalendar = "daily"\n'; } > "$T/job.toml"
: > "$FAKE/calls.log"
ob apply -f "$T/job.toml" >/dev/null
grep -q "OnCalendar=daily" "$T/units/deployable-job.timer" || fail "timer unit"
grep -q "Type=oneshot" "$T/units/deployable-job.service" || fail "oneshot"
grep -q "restart deployable-job.timer" "$FAKE/calls.log" || fail "timer not started"
grep -q "restart deployable-job.service" "$FAKE/calls.log" && fail "deploy must not run the job"
ob apply -f "$T/job.toml" | grep >/dev/null "Nothing to do" || fail "timer apply should be idempotent"
job > "$T/svc.toml"; ob apply -f "$T/svc.toml" >/dev/null
[ ! -e "$T/units/deployable-job.timer" ] || fail "timer should be removed"
grep -q "Type=simple" "$T/units/deployable-job.service" || fail "back to a long-running service"
ob rollback job >/dev/null
[ -e "$T/units/deployable-job.timer" ] || fail "rollback should restore the timer"
printf '[settings]\n' > "$T/none.toml"; ob apply -f "$T/none.toml" --prune >/dev/null
[ ! -e "$T/units/deployable-job.timer" ] || fail "prune should remove the timer"

echo "--- deploy key: generated, public key shown, kept across runs"
printf '[[setup_deploykey]]\n[[service]]\nname = "priv"\nrepo = "ssh://git@127.0.0.1:1/x.git"\n' > "$T/key.toml"
ob plan -f "$T/key.toml" | grep >/dev/null "deploy key default: + create" || fail "plan should announce the key"
[ ! -e "$T/state/keys" ] || fail "plan must not create a key"
if ob apply -f "$T/key.toml" </dev/null >"$T/key.out" 2>&1; then fail "unauthorized key must fail"; fi
grep -q "^ssh-ed25519 " "$T/key.out" || fail "public key not shown"
SUM=$(sha256sum "$T/state/keys/default")
if ob apply -f "$T/key.toml" </dev/null >"$T/key2.out" 2>&1; then fail "still unauthorized"; fi
[ "$SUM" = "$(sha256sum "$T/state/keys/default")" ] || fail "existing key must not be replaced"

echo "--- auto-update: off by default"
[ ! -e "$T/units/deployable_auto-update.timer" ] || fail "auto-update must be opt-in"

mkrepo auto
git -C "$T/auto" config uploadpack.allowAnySHA1InWant true
AOPT="$T/auto-opt"
ab() { local c=$1; shift; "$BIN" "$c" --opt-dir "$AOPT" --state-dir "$T/astate" --unit-dir "$T/units" --settle 1 "$@"; }
au() { "$BIN" auto-update "$1" --opt-dir "$AOPT" --state-dir "$T/astate" --unit-dir "$T/units" --settle 1; }
# spec <trigger lines>
spec() {
  printf '[auto_update]\nrepo = "%s"\nfile = "ops/app.toml"\n%b\n[[service]]\nname = "auto"\nrepo = "%s"\nhealth_timeout = "4s"\nexec = "/bin/sh {{current}}/run.sh"\n' "$T/auto" "$1" "$T/auto"
}
commit() { echo "$1" > "$T/auto/VERSION"; git -C "$T/auto" add -A; git -C "$T/auto" commit -qm "$1"; }
live() { cat "$AOPT/auto/current/VERSION"; }

mkdir "$T/auto/ops"; printf '#!/bin/sh\nsleep 1000\n' > "$T/auto/run.sh"
spec 'on = "branch"\nbranch = "main"' > "$T/auto/ops/app.toml"; commit one

echo "--- auto-update: branch"
ab plan -f "$T/auto/ops/app.toml" | grep >/dev/null "enable: branch main" || fail "plan should announce auto-update"
ab apply -f "$T/auto/ops/app.toml" >/dev/null
grep -q "auto-update run" "$T/units/deployable_auto-update.service" || fail "service unit"
grep -q "OnUnitActiveSec=300s" "$T/units/deployable_auto-update.timer" || fail "timer unit"
au run >/dev/null
au run | grep >/dev/null "up to date" || fail "unchanged branch must be a no-op"
commit two; au run >/dev/null
[ "$(live)" = two ] || fail "new commit not applied"

echo "--- auto-update: a bad commit keeps the old release and is retried three times"
touch "$T/auto/BROKEN"; commit bad
for _ in 1 2 3; do au run >/dev/null 2>&1 && fail "bad commit must fail"; done
au run | grep >/dev/null "failed 3 times" || fail "should give up"
[ "$(live)" = two ] || fail "old release lost"
ab status | grep >/dev/null "failed 3 time" || fail "status should warn"
rm "$T/auto/BROKEN"; commit three; au run >/dev/null
[ "$(live)" = three ] || fail "fixed commit not applied"

echo "--- auto-update: tags"
spec 'on = "tag"' > "$T/auto/ops/app.toml"; commit four; git -C "$T/auto" tag v1.9.0
au run >/dev/null   # the branch delivers the switch to tag mode
au run >/dev/null
commit untagged; au run >/dev/null
[ "$(live)" = four ] || fail "an untagged commit must not deploy"
commit five; git -C "$T/auto" tag -a v1.10.0 -m x; commit six; au run >/dev/null
[ "$(live)" = five ] || fail "newest tag not applied: $(live)"
ab apply -f "$T/auto/ops/app.toml" | grep >/dev/null "Nothing to do" || fail "manual apply must agree with the timer"
git -C "$T/auto" tag -d v1.10.0 >/dev/null
au run | grep >/dev/null "not downgrading" || fail "must not downgrade"

echo "--- auto-update: removing the section turns it off"
sed '/^\[auto_update\]/,/^\[\[service\]\]/{/^\[\[service\]\]/!d}' "$T/auto/ops/app.toml" > "$T/off.toml"
ab apply -f "$T/off.toml" >/dev/null
[ ! -e "$T/units/deployable_auto-update.timer" ] || fail "timer should be gone"
[ ! -e "$T/astate/auto-update.json" ] || fail "config should be gone"
au run >/dev/null 2>&1 && fail "run without opt-in must fail"
au disable >/dev/null

echo "ALL E2E CHECKS PASSED"
