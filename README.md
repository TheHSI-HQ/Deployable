# deployable

[![CI](https://github.com/TheHSI-HQ/Deployable/actions/workflows/ci.yml/badge.svg)](https://github.com/TheHSI-HQ/Deployable/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/TheHSI-HQ/Deployable)](https://github.com/TheHSI-HQ/Deployable/releases/latest)

Deploy an application onto **one server** with **one command**. A static Go binary
that runs on the server itself (no SSH, no agent, no runtime to install).

```sh
curl -fsSL https://github.com/TheHSI-HQ/Deployable/releases/latest/download/install.sh | sh   # 1. get the binary
deployable apply -f https://github.com/you/infra.git//deployable.toml   # 2. deploy
```

`deployable plan` shows what would change; `apply` does it. Applying twice is a no-op.

## What it does

For each `[[service]]` in the spec:

1. Pins the source to an immutable identity (git ref → commit sha, or artifact sha256).
2. Builds it into `/opt/<name>.<id>/` (`id` = hash of source + build recipe). The running release is never touched.
3. Runs `pre_start` hooks (migrations) in the new release. Failure aborts; the old release keeps running.
4. Writes `/etc/systemd/system/deployable-<name>.service`, atomically repoints `/opt/<name>/current`, restarts.
5. Waits for the unit to stay active (and `health_url` to return 2xx/3xx). **If that fails, the previous release and unit are restored automatically.**
6. Records the deployment in `/var/lib/deployable/state.json` and garbage-collects old releases.

Units run `/opt/<name>/current/...`, so rollback is a symlink flip: `deployable rollback <name>`.

## Commands

| Command | Purpose |
|---|---|
| `plan [-f spec]` | Diff spec vs. server; changes nothing |
| `apply [-f spec] [--prune] [--upgrade-packages]` | Converge. `--prune` removes services and managed files no longer in the spec; `--upgrade-packages` also upgrades the spec's packages |
| `status` | Live release, git rev, active/inactive per service |
| `rollback <service>` | Back to the previous deployment (unit included) |
| `gc [--keep N]` | Delete old releases |
| `auto-update run\|disable` | Check the watched repo now, or turn auto-update off |

Spec source (`-f`): local file, `https://` URL, or `https://host/org/repo.git//path/file.toml#ref`
(path defaults to `deployable.toml`). Default is `./deployable.toml`. See [`examples/example.toml`](examples/example.toml) for a commented example and **[SPEC.md](SPEC.md)** for the full reference of every key.

**Interactive prompts.** When `apply` is started from a terminal, `run` steps, tasks and file hooks get that terminal as stdin, so scripts can prompt (`read`, `[ -t 0 ]` checks, etc.) and prompt text shows up immediately. Guards (`when` / `unless`) never receive stdin. With no terminal (CI, cron, `</dev/null`), `--no-input`, or `DEPLOYABLE_NO_INPUT=1`, steps run with no stdin as before, so `[ -t 0 ]` is false. Step output still goes through a pipe, so `[ -t 1 ]` stays false.

**Colors and errors.** Output is colored when stdout/stderr is a terminal: step headers, `+`/`-`/`~` in plans, state words in `status`, and dimmed command and output prefixes. Colors switch off automatically when piped, with `--no-color`, `NO_COLOR=1` or `TERM=dumb`; `FORCE_COLOR=1` forces them on. A failed command is reported as a block with the failing step, the command, its exit status, the last lines of its output and, where one applies, a hint:

```
error: task env-files failed
  command:  ./deploy/scripts/setup_env.sh
  result:   exited with status 1
  output:   (last lines)
    | the env files need answers: run in a terminal
  hint:     this step wants a terminal and deployable has none ...
```

Flags for testing / odd layouts: `--opt-dir`, `--state-dir`, `--unit-dir`, `--no-systemd` (log only), `--settle N`.

## Spec essentials

- `repo` + `ref` (tag/branch/sha), optional `build = [...]`, **or** `artifact` + `sha256` (+ `strip_components`).
- `exec` makes it a systemd service; without it the service is files-only. Relative `exec` (`./bin/x`) resolves under `current`; `{{current}}` also works. `exec` is not run through a shell.
- Defaults: `DynamicUser=yes`, `StateDirectory=<name>` (persistent data in `/var/lib/<name>`, exposed as `$STATE_DIRECTORY`), `NoNewPrivileges`, `PrivateTmp`, `ProtectHome`, `ProtectSystem=full`, `Restart=on-failure`. Set `user = "..."` to use a fixed user instead. Override or add keys with `[service.systemd]`.
- `after = ["other"]` orders both deploys and units (`After=`/`Wants=`).
- `env` for plain values, `env_file` for secrets (must exist; keep it out of git, mode 0600).
- `packages = [...]` installed first via apt, dnf/yum, or apk.

## Partial clones and scheduled jobs

```toml
[[setup_deploykey]]                       # SSH key for private repos (see SPEC.md)

[[service]]
name  = "router"
repo  = "git@github.com:you/mono.git"
paths = ["router", "lib"]                 # only these directories, plus root files
exec  = "./router/run.sh"

[[service]]
name = "cleanup"
repo = "https://github.com/you/tools.git"
exec = "./cleanup.sh"
[service.timer]                           # run on a schedule instead of continuously
OnCalendar = "daily"
```

## Auto-update (opt-in)

Add this to a spec and `apply` installs a timer that re-applies the spec from the repo:

```toml
[auto_update]
on   = "tag"                              # or "branch" with branch = "deploy"
repo = "git@github.com:you/app.git"
file = "deployable.toml"
```

Services from the same repo without a `ref` deploy the tagged (or branch head) commit. Anyone who can push there can run commands as root on the server, so protect it. See SPEC.md section 5e.

## Conditional steps, tasks, vars and templates

`build`, `pre_start` and task `run` lists accept plain strings **or** tables with conditions, so "if this check fails, run that" needs no shell gymnastics:

```toml
pre_start = [
  { name = "init db", unless = "psql -lqt | grep -qw mydb", run = "./deploy/init_db.sh" },
  "./bin/api migrate",
  { replace = "/opt/web", with = "/mnt/web", in = ["app/config.py"] },   # like sed, but fails if nothing matched
]
```

`[[task]]` is host preparation (users, directories, a database) that is re-checked on every apply, ordered with `after` like a service, and shown in `plan`. `[vars]` (`{{vars.x}}` anywhere in the spec) and `[template.x]` + `extends = "x"` remove copy-paste between services. See SPEC.md sections 5b to 5d.

## Managed files (`[[file]]`)

For config that lives outside `/opt` (nginx sites, sysctl drop-ins, logrotate rules):

```toml
packages = ["nginx"]

[[file]]
path      = "/etc/nginx/conf.d/api.conf"
source    = "api:deploy/nginx.conf"   # a file from the api service's release, or `content = "..."`
validate  = "nginx -t"                # after writing; failure restores the old file
on_change = "systemctl reload nginx"  # when content changed; failure restores the old file
```

- Written atomically (tmp + rename), mode `mode` (default `0644`). Content is compared with what is on disk, so drift is detected and repaired.
- `validate` and `on_change` get `$ONEBOX_FILE`. If either fails, the previous content is restored (a new file is removed) and the apply stops.
- Ordering: files with no dependencies are applied first; a file with `source = "svc:path"` or `after = [...]` is applied right after those services deploy.
- `template = true` expands `{{current.<service>}}` to `/opt/<service>/current`.
- A file removed from the spec is deleted by `--prune`, but only if it still matches what deployable wrote (hand-edited files are left alone). `on_change` runs after removal; `validate` does not.

Replacing a repo is just editing the spec: change `repo`/`ref` (same `name` keeps data and gets automatic rollback) or delete the block and use `--prune`.

`deployable apply --upgrade-packages` also upgrades the packages listed in `packages` (it's a flag, not a spec key, so a plain apply stays idempotent).

## Behaviors worth knowing

- **Release identity = source + build recipe.** Changing only `env`, `exec`, `health_*` or `[service.systemd]` updates the unit and restarts, with no rebuild.
- Builds happen in the final directory (so baked-in absolute paths such as Python venvs stay valid); a `.deployable` marker is written last, and unmarked dirs are rebuilt.
- GC only deletes directories named `<service>.<10 hex>` that contain deployable's marker file.
- `--prune` never deletes `/var/lib/<name>` data.
- A lock file prevents concurrent runs. Linux only.
- Private repos: add `[[setup_deploykey]]` and `apply` creates an SSH key, shows the public half and waits for you to authorize it. Or configure root's own key / credential helper.

## Not included (deliberately)

Zero-downtime switching (restart has a short gap; put Caddy/socket activation in front if you need more), secrets management beyond `env_file`, multi-server, and managing anything beyond releases, units, packages and files. A failed file change does not roll back services deployed earlier in the same run.

## Develop

```sh
go test ./...
go build -o deployable ./cmd/deployable
sudo test/e2e.sh ./deployable # (needs root) full flow against a fake systemctl: deploy, idempotency, failed-release rollback, prune
```

CI (`.github/workflows/ci.yml`) runs gofmt, `go vet`, the unit tests, the e2e script and shellcheck on every push and pull request.

## Layout

```
cmd/deployable/    command-line parsing
internal/spec/     the TOML format: types, loading, validation
internal/engine/   plan, apply, releases, tasks, files, state, auto-update
internal/system/   systemd and package managers
internal/shell/    running commands
internal/ui/       output, colors, error formatting
internal/fsutil/   small file helpers
examples/          example spec
scripts/           installer
test/              end-to-end test
```

## Release

Releases are automatic. Push a version tag and `.github/workflows/release.yml` tests the code, then runs [GoReleaser](https://goreleaser.com) to publish a GitHub release with `deployable_linux_amd64.tar.gz`, `deployable_linux_arm64.tar.gz`, `checksums.txt`, `install.sh` and a generated changelog:

```sh
git tag v1.0.0
git push origin v1.0.0
```

Tags with a suffix (`v1.1.0-rc1`) are published as pre-releases. Install a specific version with `ONEBOX_VERSION=v1.0.0 sh install.sh`; `install.sh` verifies the download against `checksums.txt` before installing anything.

To try the release build locally: `goreleaser release --snapshot --clean`.
