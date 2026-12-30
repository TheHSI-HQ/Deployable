# deployable spec reference

Every key of `deployable.toml`, what it does, and what happens when you change it.

## Contents

1. [Overview](#1-overview)
2. [Where the spec comes from](#2-where-the-spec-comes-from)
3. [Top-level keys](#3-top-level-keys)
4. [`[[service]]` reference](#4-service-reference)
5. [`[[file]]` reference: managed files](#5-file-reference-managed-files)
5b. [Steps: conditional commands](#5b-steps-conditional-commands)
5c. [`[[task]]`: host preparation that converges](#5c-task-host-preparation-that-converges)
5d. [`[vars]` and `[template]`: writing things once](#5d-vars-and-template-writing-things-once)
5e. [`[auto_update]`: applying on push](#5e-auto_update-applying-on-push)
6. [The generated unit](#6-the-generated-unit)
7. [Environment of build and hook commands](#7-environment-of-build-and-hook-commands)
8. [What triggers what](#8-what-triggers-what)
9. [Validation errors](#9-validation-errors)
10. [Command-line reference](#10-command-line-reference)
11. [Files deployable keeps on disk](#11-files-deployable-keeps-on-disk)
12. [Recipes](#12-recipes)
13. [Things to know](#13-things-to-know)

## 1. Overview

A spec is a TOML file describing the desired state of one server. It has three kinds of top-level content, plus managed files (section 5):

```toml
packages = ["git"]            # system packages to ensure are installed

[settings]                    # global options
keep_releases = 3

[[service]]                   # one block per deployable component (repeatable)
name = "api"
# ...

[[file]]                      # one block per managed file (repeatable)
path = "/etc/example.conf"
# ...
```

Four more kinds of content (sections 5b to 5d) exist for specs that grow: `[[task]]` for host preparation, `[vars]` and `[template.x]` to avoid repetition, and *steps*, which let any command list carry conditions.

Rules that apply everywhere:

- **Unknown keys are an error.** A typo such as `helth_url` stops the run before anything changes.
- A `[[service]]` is either **files-only** (no `exec`: just fetched, built and symlinked) or a **systemd service** (has `exec`).
- `deployable plan` validates the spec and shows the diff without changing anything. `deployable apply` converges the server to it. Applying an unchanged spec does nothing.

## 2. Where the spec comes from

The `-f` flag (or the first positional argument) accepts:

| Form | Example |
|---|---|
| Local file | `deployable apply -f ./app.toml` |
| HTTP(S) URL to a TOML file | `deployable apply -f https://example.com/app.toml` |
| Git repo | `deployable apply -f https://github.com/you/infra.git//deploy/app.toml#v1.2` |

Git form: `<repo-url>.git//<path-in-repo>#<ref>`. The path defaults to `deployable.toml`; the ref (a branch or tag, **not** a commit sha) defaults to the repo's default branch. With no argument, `./deployable.toml` is used.

A remote spec is not signed or pinned. For anything important, point at a tag or a URL you control.

## 3. Top-level keys

### `packages`

*array of strings, optional.*

System packages that must exist before any service is deployed (git, a compiler, a runtime). deployable detects the package manager (apt, dnf/yum or apk), checks which packages are missing and installs only those, in a single command. On apt it runs `apt-get update` first and installs with `--no-install-recommends`.

Package names are distro-specific (`build-essential` on Debian/Ubuntu does not exist on Alpine). If packages are listed but no supported package manager is found, the run fails. `plan` shows what is missing.

`deployable apply --upgrade-packages` additionally upgrades the listed packages that are already installed (apt: `install --only-upgrade`; dnf/yum: `upgrade`; apk: `add --upgrade`). It is a command-line flag rather than a spec key so that a plain `apply` stays idempotent. `deployable plan --upgrade-packages` previews it.

### `[settings]`

| Key | Type | Default | Meaning |
|---|---|---|---|
| `keep_releases` | integer | `3` | Number of previous deployments kept on disk (in addition to the live one) so you can roll back. Older release directories are deleted after each apply. Values of 0 or less fall back to 3. |

> `deployable gc --keep N` has its own flag (default 3) and does not read the spec.

## 4. `[[service]]` reference

### Summary

| Key | Type | Required | Default |
|---|---|---|---|
| `name` | string | yes | |
| `repo` | string | one of `repo` / `artifact` | |
| `ref` | string | no | `HEAD` |
| `submodules` | bool | no | `false` |
| `paths` | array of strings | no | whole repo |
| `artifact` | string (URL) | one of `repo` / `artifact` | |
| `sha256` | string | with `artifact` | |
| `strip_components` | integer | no | `0` |
| `build` | array of strings | no | none |
| `pre_start` | array of strings | no | none |
| `exec` | string | no | files-only |
| `user` | string | no | systemd `DynamicUser` |
| `env` | table | no | none |
| `env_file` | string (path) | no | none |
| `after` | array of strings | no | none |
| `health_url` | string (URL) | no | none |
| `health_timeout` | string (duration) | no | `30s` |
| `[service.systemd]` | table | no | none |
| `[service.timer]` | table | no | none (long-running) |

### 4.1 Identity

#### `name`

Required and unique. Must match `^[a-z0-9][a-z0-9_-]*$`: lowercase letters, digits, `_` and `-`, no dots and no uppercase. The name determines every path deployable uses:

| Thing | Location |
|---|---|
| Release directories | `/opt/<name>.<id>/` |
| Live symlink | `/opt/<name>/current` |
| systemd unit | `/etc/systemd/system/deployable-<name>.service` |
| Persistent data | `/var/lib/<name>/` (via `StateDirectory=`) |

Renaming a service is treated as removing one service and adding another.

### 4.2 Source

Exactly one of `repo` or `artifact` must be set.

#### Git source: `repo`, `ref`, `submodules`

- **`repo`**: any URL git can clone (https, ssh, a local path). Private repos work if root's git credentials (deploy key, credential helper) are configured; deployable simply calls `git`.
- **`ref`**: a branch, a tag (annotated tags are resolved to their commit) or a full 40-character commit sha. Short shas are not supported. Default `HEAD` (the remote's default branch).
- **`paths`**: directories to check out, e.g. `["router", "lib"]` (a leading or trailing `/` is ignored; no wildcards). Uses git sparse checkout (git 2.25+) and, if the server supports it, downloads only the file contents it needs. **Files at the repo root are always included** (`go.mod`, `package.json`, ...). The layout is unchanged (`router/` stays `current/router/`), so `build` and `exec` use those prefixes. A listed directory that does not exist fails the deploy. With `submodules`, only submodules under `paths` are fetched. Changing `paths` produces a new release.
- **`submodules`**: if `true`, runs `git submodule update --init --recursive --depth 1` after checkout.

The ref is resolved to an immutable commit with `git ls-remote` at plan/apply time, then fetched with `--depth 1`. A moving ref such as `main` therefore produces a new release whenever the branch moves. Use a tag or a full sha for reproducible deploys.

#### Artifact source: `artifact`, `sha256`, `strip_components`

- **`artifact`**: HTTP(S) URL of a prebuilt file. This is the recommended approach for production: build in CI, deploy the result.
- **`sha256`**: required, 64 lowercase hex characters. The download is verified before anything is unpacked; a mismatch fails the deploy.
- URLs ending in `.tar.gz` or `.tgz` are extracted into the release directory. Anything else is saved as a single executable file (mode `0755`) named after the URL's last path segment.
- **`strip_components`**: number of leading path elements to drop when extracting, like `tar --strip-components`. Use `1` for archives wrapped in a single top-level folder.
- Extraction rejects entries that would escape the release directory. Only directories, regular files and symlinks are extracted.

`ref` and `submodules` are ignored for artifacts; `sha256` and `strip_components` are ignored for git sources.

### 4.3 Build and hooks

#### `build`

*array of steps* (strings, or tables with conditions: see section 5b). Shell commands run in order, inside the new release directory, after the source is fetched. Each entry runs as `sh -ec '<entry>'` (so a failing command aborts, and `sh` means dash on Debian/Ubuntu; for bash features write `bash -c '...'`). Build runs as root, and applies to artifacts too (for example, to post-process a download).

Builds happen in the final directory `/opt/<name>.<id>/`, so absolute paths baked in by tools (Python virtualenvs, for instance) remain valid after the switch. If any command fails, the half-built directory is deleted and the running release is untouched.

#### `pre_start`

*array of steps.* Commands run in the new release directory after the build and before the switch (same shell semantics and environment as `build`). This is the place for database migrations.

- Runs only when the release changes (first deploy, or a new release id). It does **not** run for unit-only changes, restarts or rollbacks.
- If a command fails, the deploy aborts and the old release keeps running.
- If the deploy fails *later* (the new service never becomes healthy), the migration has already run and is not undone. Write migrations that the old version can tolerate, and that are safe to run again on retry.
- Runs as root, not as the service user.

### 4.4 Runtime

#### `exec`

The command line of the service. If empty or absent, the service is files-only and no unit is created.

- `{{current}}` is replaced by `/opt/<name>/current`.
- A value starting with `./` is resolved under `current`: `./bin/api --port 80` becomes `/opt/<name>/current/bin/api --port 80`.
- Any other executable must be an absolute path (a systemd requirement), e.g. `/usr/bin/node {{current}}/server.js`.
- It is **not** run through a shell. systemd parses the line itself, including quoting, `$VAR` expansion and `%` specifiers (write `$$` or `%%` for literals). For pipes or redirection use `/bin/sh -c '...'`.

The working directory is `/opt/<name>/current`.

Changing `exec` from empty to set installs a unit; from set to empty stops and removes it.

#### `user`

By default the service runs under a transient `DynamicUser` (systemd allocates an unprivileged user at start). With `DynamicUser` the service can only write to its `StateDirectory` (`/var/lib/<name>`, also given as `$STATE_DIRECTORY`) and temporary files. Set `user = "someone"` to use `User=someone` instead; that user must already exist, since deployable does not create users.

#### `env`

Table of string values, written as `Environment=` lines (sorted, escaped) into the unit. The same values are also passed to `build` and `pre_start`.

```toml
[service.env]
PORT = "8080"
LOG_LEVEL = "info"
```

The unit file is world-readable and visible through `systemctl show`. **Do not put secrets here; use `env_file`.**

#### `env_file`

Path to a systemd environment file (`KEY=value` per line) for secrets. It is written as `EnvironmentFile=`. deployable checks that the file exists before deploying a service that has `exec`, and fails with a clear message if it does not. It is read by systemd as root, so mode `0600` root-owned works even with `DynamicUser`. Create it yourself and keep it out of git:

```sh
install -d -m 700 /etc/deployable/secrets
install -m 600 /dev/null /etc/deployable/secrets/api.env
```

**Important:** deployable does *not* load `env_file` for `build` or `pre_start`. If a migration needs a secret, source it explicitly:

```toml
pre_start = ["set -a; . /etc/deployable/secrets/api.env; set +a; ./bin/api migrate"]
```

#### `after`

*array of service names.* Declares dependencies:

- Services are deployed in dependency order (dependencies first). Unknown names and cycles are validation errors.
- In the unit, each dependency that has its own unit is added to `After=` and `Wants=`. Files-only dependencies only affect deploy order.
- It is `Wants=`, not `Requires=`: if a dependency fails, this service keeps running, and restarting a dependency does not restart its dependents.

#### `[service.systemd]`

Table of extra keys for the unit's `[Service]` section. A key that matches a default (see section 6) replaces it; other keys are appended.

```toml
[service.systemd]
LimitNOFILE = "65535"
RestartSec  = "5"          # overrides the default of 2
MemoryMax   = "1G"
```

Limitation: each key can appear once, so repeatable directives (several `ExecStartPre=` lines) cannot be expressed. Values are written verbatim and are not validated by deployable.

#### `[service.timer]`

Runs the service as a scheduled job instead of a long-running process. The keys are written verbatim into the `[Timer]` section of `deployable-<name>.timer`; at least one `On...` trigger is required.

```toml
[[service]]
name = "backup"
repo = "https://github.com/you/backup.git"
exec = "./backup.sh"
[service.timer]
OnCalendar = "*-*-* 03:00:00"
Persistent = "true"            # run after boot if a run was missed
```

- The service unit becomes `Type=oneshot` with `Restart=no` and no `[Install]` section (override through `[service.systemd]`). Only the timer is enabled and started: **deploying does not run the job**.
- A bad `OnCalendar` fails at plan time (when `systemd-analyze` is available).
- `health_url` and `health_timeout` are not allowed. A deploy succeeds once the timer is active, so a job that fails when it runs is **not** rolled back; check `journalctl -u deployable-<name>`.
- Services that list a job in `after` depend on its timer, so they never start the job.
- `status` shows the state of the timer.

### 4.5 Health checks

After the unit is restarted, deployable waits until the new release is healthy. If it never is, the previous release and unit are restored automatically and the apply fails.

- The unit must be continuously active for the **settle time** (CLI flag `--settle`, default 3 seconds; capped at half the timeout). This catches crash loops.
- With no `health_url`, that is the whole check.
- With `health_url`, deployable then polls it (3 s per request) until it returns a status from 200 to 399 after redirects.

#### `health_url`

HTTP(S) URL polled after the unit is stable. Requires `exec`.

#### `health_timeout`

A Go duration (`"10s"`, `"2m"`). Total time allowed for the service to become healthy, including the settle time. Default `30s`. An unparseable value is a validation error. On failure, the last 25 journal lines of the unit are printed.

## `[[setup_deploykey]]`: SSH keys for private repos

```toml
[[setup_deploykey]]            # one key for every ssh repo in the spec
```

| Key | Default | Meaning |
|---|---|---|
| `name` | `"default"` | Unique name of the key |
| `services` | every ssh repo not listed elsewhere | Services that use this key |
| `path` | `<state-dir>/keys/<name>` | Private key file (absolute). An existing key is used as is |

`apply` handles this before planning. It applies only to ssh repos (`ssh://...` or `user@host:path`); with none, nothing happens.

1. If the key file exists, it is used without asking.
2. Otherwise an ed25519 key without passphrase is created and the public key is printed. Add it to your git host, then press Enter. deployable checks access to each repo and continues, or asks again (`q` aborts).
3. Without a terminal (or with `--no-input`) the run stops after printing the key. A new key stays marked (`<key>.unconfirmed`) until it works, so the next run shows it again, or continues if you have added it in the meantime.

`plan` never creates keys; while one is missing it only says so.

GitHub accepts a given deploy key on **one repository only**. For several private repos use one entry each:

```toml
[[setup_deploykey]]
name = "api"
services = ["api"]

[[setup_deploykey]]
name = "web"
services = ["web"]
```

- Git runs `ssh` with that key only, `BatchMode=yes` (no password prompts, so an existing key needs no passphrase) and `StrictHostKeyChecking=accept-new`: an unknown host is trusted on first contact, a changed host key is refused.
- The key is used for fetching services (including submodules). It is not used by `build` steps or tasks, or to read a spec given with `-f <git url>`.

## 5. `[[file]]` reference: managed files

A `[[file]]` manages one file outside the release directories, typically configuration for software installed through `packages`: an nginx site, a sysctl drop-in, a logrotate rule. The file is written atomically, validated, and reverted if validation or the reload hook fails.

| Key | Type | Required | Default |
|---|---|---|---|
| `path` | string | yes | |
| `content` | string | one of `content` / `source` | |
| `source` | string | one of `content` / `source` | |
| `template` | bool | no | `false` |
| `mode` | string | no | `"0644"` |
| `validate` | string | no | none |
| `on_change` | string | no | none |
| `after` | array of strings | no | none |

### Keys

- **`path`**: absolute and clean (no `..`, no trailing slash) and unique across files. Missing parent directories are created with mode 0755.
- **`content`**: the file's text inline. TOML multi-line strings (three double quotes) are convenient for this.
- **`source`**: `<service>:<relative/path>`. Reads that file from the named service's release directory, so a repo can ship its own nginx config. The service must be in the spec and the path must stay inside the release. This also makes the file depend on that service (see ordering below).
- **`template`**: if `true`, `{{current.<service>}}` is replaced by `/opt/<service>/current` in the content, whether inline or from `source`. An unknown service name is an error; any other braces are left alone.
- **`mode`**: octal, three or four digits. Applied with an explicit chmod, so the umask does not interfere. Files are owned by root; deployable does not chown.
- **`validate`**: a shell command (`sh -ec`, run from `/`) that runs once the new file is in place, before `on_change`. A non-zero exit restores the previous content (a new file is removed) and stops the apply. The path is available as `$ONEBOX_FILE`. For nginx, `nginx -t` checks the whole configuration including the new file.
- **`on_change`**: a shell command that runs after validation, only when the content changed (a new file or different content; a mode-only change does not trigger it). A non-zero exit restores the previous content, runs `on_change` once more against the restored file (best effort) and stops the apply. Typical value: `systemctl reload nginx`. It also receives `$ONEBOX_FILE`.
- **`after`**: services that must be deployed before this file is applied. The service named in `source` is implied.

### Ordering

1. Packages are installed (and upgraded, if requested).
2. Files with no dependencies are applied.
3. Services are deployed in dependency order. After each service, every file whose dependencies are all deployed is applied.

So a file with `source = "api:..."` or `after = ["api"]` is written right after `api` is live, and a file with neither is written before any service starts.

### What apply does

| Situation | Plan shows | Apply does |
|---|---|---|
| File missing | `+ create file` | Write, validate, run `on_change` |
| Content on disk differs (spec changed, or someone edited it) | `~ update file` | Rewrite, validate, run `on_change` |
| Only the mode differs | `~ chmod` | Chmod and validate; no `on_change` |
| `source` service has a release that is not built yet | `~ re-render ... once release X is built` | After the deploy, compare and write if different |
| Identical to the spec | `up to date` | Nothing, so no reload |

### Removing a file

Deleting a `[[file]]` block does not touch the file by itself; `plan` reports it as not in spec. With `--prune` deployable deletes it, but only if its content still matches what deployable last wrote. A file edited by hand is left in place and forgotten. After a deletion the `on_change` recorded at the last apply runs (for example the nginx reload); if it fails the file is restored. `validate` is **not** re-run after a removal, because it checks the file's content. To get a config check there, write `on_change = "nginx -t && systemctl reload nginx"`.

### Example: a repo and its nginx config

```toml
packages = ["git", "nginx"]

[[service]]
name  = "api"
repo  = "https://github.com/you/api.git"
ref   = "main"
exec  = "./bin/api --listen 127.0.0.1:8080"
health_url = "http://127.0.0.1:8080/healthz"

[[file]]
path      = "/etc/nginx/conf.d/api.conf"
source    = "api:deploy/nginx.conf"
validate  = "nginx -t"
on_change = "systemctl reload nginx"
```

For the next deploy, edit the spec:

- **Reimplementation under the same name:** change `repo` and `ref`. The result is a new release, the data in `/var/lib/api` is kept, a failed health check restores the old implementation, and the nginx file follows because its `source` is read from the new release.
- **A different name:** delete the old `[[service]]`, add the new one and run `deployable apply --prune`. The old unit and all its releases are removed at once, so there is no rollback to it.
- **Upgrading nginx itself:** run `deployable apply --upgrade-packages`.

An inline file that serves static content from another service:

```toml
[[file]]
path      = "/etc/nginx/conf.d/static.conf"
content   = """
server {
  listen 80;
  root {{current.site}}/public;
}
"""
template  = true
after     = ["site"]
validate  = "nginx -t"
on_change = "systemctl reload nginx"
```

### Limits and validation

- A failed file change stops the apply. Services already deployed earlier in the same run stay on their new release: files and services are not rolled back together, and `deployable rollback` only affects services.
- A file's content is replaced as a whole; there is no line-level editing. Prefer drop-in directories such as `conf.d/`.
- Validation errors, reported before anything changes: path not absolute or not clean, duplicate path, not exactly one of `content` / `source`, `source` naming an unknown service or escaping the release, mode not octal, `after` naming an unknown service, an unknown `{{current.<service>}}` in inline content.

## 5b. Steps: conditional commands

`build`, `pre_start` and a task's `run` are lists of **steps**. A step is either a plain string (a shell command, as always) or an inline table that adds conditions:

```toml
pre_start = [
  "./bin/api migrate",                                                    # plain command
  { name = "init db", unless = "psql -lqt | grep -qw mydb", run = "./deploy/init_db.sh" },
  { name = "seed",    when   = "test -f deploy/seed.sql",   run = "psql mydb -f deploy/seed.sql" },
  { replace = "/opt/web", with = "/mnt/web", in = ["app/config.py"] },
]
```

A single string is also accepted where a list is expected: `pre_start = "./bin/api migrate"`.

| Key | Meaning |
|---|---|
| `run` | The shell command. Exactly one of `run` / `replace`. |
| `unless` | **Guard.** The step is skipped if this command exits 0 ("already done"). Use it for "if this check does not pass, run this". |
| `when` | **Guard.** The step runs only if this command exits 0. If both guards are given, both must allow it. |
| `name` | Label for logs and plan output. Not part of the release identity. |
| `shell` | `"sh"` (default) or `"bash"`, for the step and its guards. Use `bash` for arrays, `[[ ]]`, `pipefail`. |
| `replace`, `with`, `in`, `optional` | Built-in text patching, below. |

Guards run in the same directory and environment as the step, through the same shell with `-e`. A guard that exits non-zero is a normal "no"; a guard that cannot be started at all (for example `shell = "nosuchshell"`) is an error. Guard output is hidden because failures are expected; set `DEPLOYABLE_DEBUG=1` to see it. Skipped steps are logged (`- skipped "init db", unless: ... (already satisfied)`).

**Guards must not change anything**, because `plan` evaluates the guards of tasks to show you what would run, as the user running `plan`.

### `replace`: patching files, verified

```toml
{ replace = "/opt/web", with = "/mnt/web", in = ["nebulihost/config.py", "deploy/*.conf"] }
```

Replaces every occurrence of the literal text in each file (`in` takes paths or globs relative to the working directory, which must stay inside the release). Unlike `sed -i s#a#b#g` it **fails the step** if a pattern matches no file or if a file does not contain the text, so a path that upstream renamed cannot silently leave the old value in place. `optional = true` turns both failures into a log line. File modes are preserved.

### Where conditions apply, and what they do to identity

- Conditions work in `build`, `pre_start` and task `run` lists. File hooks (`validate`, `on_change`) stay plain strings.
- `build` steps are part of the **release id**, conditions included. A spec that uses only plain strings has exactly the ids it had before steps existed, so upgrading deployable never rebuilds anything. A step's `name` is not part of the id.
- `pre_start` still runs only when the release changes (section 4.3). If a condition must be re-checked on every apply, for example "the database exists", use a task.

## 5c. `[[task]]`: host preparation that converges

`pre_start` is tied to a release: it runs when a release changes, in that release's directory. That is wrong for host preparation (users, directories, a database) which does not belong to any one service, and which should be repaired if it drifts. A `[[task]]` is that: a command list that is re-checked on every apply.

```toml
[[task]]
name = "accounts"
run = [
  { unless = "id app", run = "useradd --system --no-create-home app" },
]

[[task]]
name   = "database"
after  = ["accounts"]
unless = "psql -lqt | cut -d'|' -f1 | grep -qw mydb"      # the existence check
run    = "createdb mydb && psql mydb -f schema.sql"       # the initialisation

[[service]]
name  = "api"
repo  = "..."
exec  = "./bin/api"
after = ["database"]            # `after` accepts tasks as well as services
```

| Key | Type | Meaning |
|---|---|---|
| `name` | string | Required. Same rules as a service name; services and tasks share one namespace. |
| `run` | steps | Required. A string, or a list of steps (section 5b). |
| `unless`, `when` | string | Task-level guards, same meaning as on a step. |
| `shell` | string | Default shell for the task's steps. |
| `after` | array | Services or tasks that must be done first. |
| `watch` | array | Services whose new release triggers the task (see below). |
| `in` | string | Run inside this service's release directory (implies `after`). Without it the working directory is `/`. |
| `env` | table | Extra environment for the commands. |

Tasks get `ONEBOX_TASK` (and, with `in`, `ONEBOX_SERVICE` and `ONEBOX_RELEASE_DIR`) in their environment, plus `HOME=/root` if unset. They run as root.

### When does a task run?

Exactly one rule applies, in this order:

| The task has | It runs |
|---|---|
| `watch` | when a watched service has a release the task has not seen, or the task definition changed. `when`/`unless` then filter. |
| task-level `when` / `unless` | whenever the guards say so, every apply. |
| `when`/`unless` on **every** step | whenever **some step** would run. This is the "self-converging" form: no extra guard needed. |
| none of the above | **once**; again only if its definition (commands, guards, env) changes. |

`plan` shows the verdict and the reason (`+ run: needed: groupadd ...`, or `up to date (every step is already satisfied)`), so a converged server plans to "Nothing to do". At apply time the decision is made again just before the task runs, since earlier tasks and services in the same apply may have changed the answer.

### Ordering

Tasks and services form one dependency graph through `after` (and `watch`/`in` for tasks). **A task with no dependencies runs before any service is deployed** (after packages and dependency-free files). A cycle through a task is a validation error. A `[[file]]` may list a task in `after`.

### State and failure

A successful run is recorded in `state.json` (definition hash, and for `watch` the release ids seen). A failed task records nothing, stops the apply, and is retried on the next one. A task that leaves the spec keeps its history until `deployable apply --prune`, so temporarily removing a "run once" task does not make it run again later. `status` lists tasks.

## 5d. `[vars]` and `[template]`: writing things once

### `[vars]`

```toml
[vars]
web_root = "/mnt/web"
repo     = "git@github.com:you/app.git"

[[service]]
name = "api"
repo = "{{vars.repo}}"
[service.systemd]
ReadWritePaths = "{{vars.web_root}}"
```

`{{vars.NAME}}` is replaced by the value **in the spec text, before parsing**, so it works in every string: keys' values, commands, guards, unit settings, file content. An undefined variable is an error. Values may not contain quotes, backslashes, braces or control characters (they could break out of a TOML string), and variables do not nest. Because it is textual, a reference after a value on the same line (a trailing `# comment`) is also replaced, and errors if undefined. Full-line comments are left alone, so they can mention the syntax. `{{current}}` and `{{current.svc}}` are unrelated and untouched.

### `[template.NAME]` and `extends`

A template holds any `[[service]]` keys except `name`. A service with `extends = "NAME"` inherits from it:

```toml
[template.pyapp]
repo  = "{{vars.repo}}"
ref   = "main"
build = ["python3 -m venv .venv"]          # shared first steps

[[service]]
name    = "web"
extends = "pyapp"
build   = [".venv/bin/pip install -r requirements.txt"]   # appended after the template's
exec    = "./.venv/bin/gunicorn app:app"
```

- **Scalars** (`repo`, `ref`, `exec`, `user`, ...): the service's value wins; unset keys are inherited. A boolean such as `submodules` can be turned on by a template but not back off by a service.
- **Tables** (`env`, `systemd`): merged, the service's keys winning.
- **Lists** (`build`, `pre_start`, `after`): concatenated, template first. `after` is de-duplicated.
- Templates cannot extend other templates and cannot set `name` or `extends`.

The merge happens before validation and before the release id is computed, so a service built from a template is identical to one written out in full.

## 5e. `[auto_update]`: applying on push

*table, optional. Without it deployable only runs when you run it.*

`apply` installs a systemd timer that checks a git repo and applies the spec file found there, either when a branch moves or when a newer tag appears.

```toml
[[setup_deploykey]]                 # for private repos

[auto_update]
on       = "branch"                 # "branch" or "tag"
repo     = "git@github.com:you/app.git"
branch   = "deploy"                 # on = "branch" only
file     = "deployable.toml"        # spec inside the repo
interval = "5m"

[[service]]
name = "app"
repo = "git@github.com:you/app.git" # same repo, no ref: follows the trigger
exec = "./run.sh"
```

| Key | Type | Default | Meaning |
|---|---|---|---|
| `on` | string | required | `"branch"`: apply when the branch has a new commit. `"tag"`: apply when a higher matching tag appears. |
| `repo` | string | required | Git repo to watch and to read the spec from. |
| `branch` | string | required for `on = "branch"` | Branch to watch. |
| `tags` | string | `"v*"` | `on = "tag"` only: glob for tag names. |
| `file` | string | `"deployable.toml"` | Path of the spec in the repo, read at the commit that triggered. |
| `interval` | duration | `"5m"` | Time between checks, at least `1m`. |
| `key` | string | see below | Name of the `[[setup_deploykey]]` entry to use. |
| `prune` | boolean | `false` | Apply with `--prune`. |

**What gets deployed.** A service whose `repo` is the watched repo and that sets no `ref` (or `"HEAD"`) is pinned to the triggering commit, so a tag deploys the tagged code. This also holds for a manual `plan` or `apply`, which look up the branch head or newest tag first. Services with their own `ref` or another repo behave as usual; they are re-resolved only when an update triggers.

**Branches.** Any new commit triggers, not only one that changes `file`. Applying is idempotent, so a commit that changes nothing deployable does nothing.

**Tags.** git does not record when a tag was pushed, so the newest tag is the highest version (`v1.9.0` < `v1.10.0-rc1` < `v1.10.0`). Deleting the newest tag does not downgrade. The default pattern `v*` includes pre-releases.

**Deploy key.** For an ssh repo the check uses the entry named by `key`, else the entry of a service on the same repo, else the entry without `services`.

**Failures.** A failed update is handled like a failed `apply`. The same commit is tried three times in total, then skipped until the branch moves or a new tag appears. A network error while checking does not count.

**Turning it off.** Remove the table and apply (a pushed spec without it does the same), or run `deployable auto-update disable` on the server. The next apply of a spec that has the table turns it on again. After `rollback`, the rolled-back commit is not redeployed by the timer; the next commit or tag is.

**Unattended runs.** Runs never prompt and get systemd's environment, not your shell's. Packages are not upgraded. The timer calls the `deployable` binary at the path it had during `apply`.

**Security.** Whoever can push to that branch, or create a matching tag, can run commands as root on the server. Protect the branch and tags.

Check it with `deployable status` and `journalctl -u deployable_auto-update.service`; `deployable auto-update run` checks immediately.

## 6. The generated unit

For a service with `exec`, deployable writes `/etc/systemd/system/deployable-<name>.service`, then runs `daemon-reload`, `enable` and `restart`. The unit is rendered deterministically, so identical specs give identical files.

```ini
# Managed by deployable. Do not edit; changes are overwritten on apply.
[Unit]
Description=api (deployable)
After=network-online.target deployable-db.service
Wants=network-online.target deployable-db.service

[Service]
Type=simple
WorkingDirectory=/opt/api/current
ExecStart=/opt/api/current/bin/api --listen :8080
Restart=on-failure
RestartSec=2
StateDirectory=api
NoNewPrivileges=yes
PrivateTmp=yes
ProtectHome=yes
ProtectSystem=full
DynamicUser=yes            # or User=<user>
EnvironmentFile=/etc/deployable/secrets/api.env
Environment="PORT=8080"

[Install]
WantedBy=multi-user.target
```

Any `[service.systemd]` key with the same name as a default line above replaces it; the rest are appended after the `Environment=` lines, sorted by key.

## 7. Environment of build and hook commands

`build` and `pre_start` run with: deployable's own environment (`HOME=/root` is added if unset), then the service's `env` table, then two extra variables:

| Variable | Value |
|---|---|
| `ONEBOX_RELEASE_DIR` | `/opt/<name>.<id>` (also the working directory) |
| `ONEBOX_SERVICE` | the service name |

`validate` and `on_change` of managed files get `ONEBOX_FILE` instead (see section 5).

> The `ONEBOX_` prefix on these variables is historical and is kept for compatibility with existing specs.

## 8. What triggers what

The **release id** is a hash of the resolved source (commit sha or artifact sha256), the `repo` or `artifact` URL, `submodules`, `strip_components` and the `build` commands. Same id means same directory, which is how idempotency works.

| You change | Effect on next apply |
|---|---|
| A branch moves; `ref`, `repo`, `artifact`, `sha256`, `strip_components`, `submodules`, `build` | New release: build, `pre_start`, switch, restart |
| `exec`, `env`, `env_file`, `user`, `after`, `[service.systemd]` | Unit rewritten and service restarted; no rebuild, no `pre_start` |
| `health_url`, `health_timeout` | Not seen as a change; used the next time that service is deployed |
| `pre_start` | Not seen as a change; used the next time the release changes |
| A step in `build` (or its conditions) | New release id: rebuild |
| A step in `pre_start` | Not seen as a change; used the next time the release changes |
| A `[[task]]` definition | A run-once task runs again; guard-driven tasks re-check every apply |
| `name` | Old service becomes an orphan, new one is deployed |
| A `[[service]]` block deleted | Left running and reported; removed only with `--prune` |
| `packages` | Missing packages installed |
| `keep_releases` | Applied to old releases at the next apply |

Also detected: if the unit is not active or `current` points somewhere unexpected, `plan` reports it and `apply` repairs it, even when the spec is unchanged.

`--prune` stops and disables the unit, deletes it, `/opt/<name>/` and all of the service's releases. It **never** deletes `/var/lib/<name>`.

Managed files follow their own change rules (section 5). `--prune` also deletes files that left the spec, provided they were not edited by hand.

## 9. Validation errors

Checked on every `plan` and `apply`, before any change is made:

| Message (abridged) | Cause |
|---|---|
| `unknown keys in spec: ...` | A misspelled or unsupported key |
| `name ... must match ...` | Bad service name |
| `duplicate service name` | Two services share a name |
| `set either repo or artifact, not both` / `one of repo or artifact is required` | Source misconfigured |
| `artifact requires a 64-hex sha256` | Missing or malformed checksum (must be lowercase) |
| `bad health_timeout` | Not a valid duration |
| `health_url needs exec` | Health check on a files-only service |
| `after references unknown service` | Dependency typo |
| `dependency cycle: a -> b -> a` | Circular `after` (services and tasks alike) |
| `step #N: unknown key ... (valid: ...)` | A misspelled key inside a step table |
| `a step needs run ... or replace ...` / `set either run or replace` | Malformed step |
| `shell "zsh" must be "sh" or "bash"` | Unsupported shell |
| `duplicate name ... (services and tasks share one namespace)` | A task named like a service |
| `task X: watch references unknown service` | `watch` and `in` take services, not tasks |
| `{{vars.x}} is used but not defined in [vars]` | Typo in a variable reference |
| `extends unknown template` | Typo in `extends` |

## 10. Command-line reference

```
deployable plan     [-f spec] [--upgrade-packages]
deployable apply    [-f spec] [--prune] [--upgrade-packages]
deployable status
deployable rollback <service>
deployable gc       [--keep N]
deployable auto-update run
deployable auto-update disable
deployable version
```

| Command | Purpose |
|---|---|
| `plan` | Diff spec vs. server; changes nothing. |
| `apply` | Converge the server to the spec. Needs root and `systemctl` (unless `--no-systemd`). |
| `status` | Live release, git revision and active/inactive state per service; managed files with their drift state. |
| `rollback <service>` | Restore the previous release and its exact unit. |
| `gc [--keep N]` | Delete old release directories not needed for rollback. |
| `auto-update run` | One check of the `[auto_update]` repo, applying if it moved. Needs root. |
| `auto-update disable` | Stop the timer and forget the configuration. Needs root. |
| `version` | Print the version. |

Flags accepted by all commands, mostly for testing or unusual layouts:

| Flag | Default | Meaning |
|---|---|---|
| `--opt-dir` | `/opt` | Directory holding releases |
| `--state-dir` | `/var/lib/deployable` | Directory for deployable's own state |
| `--unit-dir` | `/etc/systemd/system` | systemd unit directory |
| `--no-systemd` | off | Don't call `systemctl`; log what would happen |
| `--settle N` | `3` | Seconds a unit must stay active to count as healthy |

## 11. Files deployable keeps on disk

| Path | Purpose |
|---|---|
| `/var/lib/deployable/state.json` | Deployment history per service (used by `rollback` and `gc`), the content hash of every managed file it wrote, and what each task last ran. Back it up if you rely on rollback. |
| `/var/lib/deployable/auto-update.json` | Present while auto-update is on: its settings, the last applied commit and failures. |
| `/etc/systemd/system/deployable_auto-update.{service,timer}` | The auto-update units. |
| `/var/lib/deployable/lock` | Lock file that prevents two runs from overlapping. |
| `/opt/<name>.<id>/.deployable` | Marker file, written last. It contains `building` while a release is being built and `complete` afterwards. A release directory without `complete` is considered unfinished and is rebuilt. |

`gc` and `--prune` only delete directories named `<service>.<10 hex chars>` that contain this marker, so unrelated directories under `/opt` are never touched.

## 12. Recipes

### Static files from a tag (no service)

```toml
[[service]]
name = "site"
repo = "https://github.com/you/site.git"
ref  = "v3.1.0"
```

Result: `/opt/site/current` always points at the checked-out tag. Point your web server at that path.

### Prebuilt binary from CI

```toml
[[service]]
name     = "worker"
artifact = "https://github.com/you/worker/releases/download/v2.0.0/worker_linux_amd64.tar.gz"
sha256   = "<64 hex chars>"
exec     = "./worker --queue default"
env_file = "/etc/deployable/secrets/worker.env"
```

### Go service built on the server

```toml
packages = ["git", "golang"]

[[service]]
name  = "api"
repo  = "https://github.com/you/api.git"
ref   = "main"
build = ["go build -o bin/api ./cmd/api"]
exec  = "./bin/api --listen 127.0.0.1:8080"
health_url = "http://127.0.0.1:8080/healthz"
```

### Python app with a virtualenv

```toml
packages = ["git", "python3-venv"]

[[service]]
name  = "app"
repo  = "https://github.com/you/app.git"
ref   = "v1.0.0"
build = ["python3 -m venv .venv", ".venv/bin/pip install -r requirements.txt"]
pre_start = [".venv/bin/python manage.py migrate"]
exec  = "./.venv/bin/gunicorn app:app -b 127.0.0.1:8000"
health_url = "http://127.0.0.1:8000/health"
```

### Database exists? If not, initialise it

```toml
[[task]]
name   = "db"
unless = "runuser -u postgres -- psql -lqt | cut -d'|' -f1 | grep -qw mydb"
run    = "runuser -u postgres -- createdb mydb"
```

Or per release, next to the migration (runs only when the release changes):

```toml
pre_start = [
  { unless = "test -f /var/lib/app/.initialised", run = "./deploy/init_db.sh && touch /var/lib/app/.initialised" },
  "./bin/api migrate",
]
```

### Several services with ordering

```toml
[[service]]
name = "db-config"           # files-only: just config checked out
repo = "https://github.com/you/db-config.git"
ref  = "main"

[[service]]
name  = "api"
repo  = "https://github.com/you/api.git"
ref   = "main"
exec  = "./bin/api"
after = ["db-config"]

[[service]]
name  = "worker"
repo  = "https://github.com/you/worker.git"
ref   = "main"
exec  = "./bin/worker"
after = ["api"]
```

## 13. Things to know

- **Branches move.** `ref = "main"` deploys whatever `main` is when you run `apply`. Run `plan` first, or pin a tag or sha.
- **Short downtime.** A deploy restarts the unit, so there is a brief gap. Put a reverse proxy in front if you need zero downtime.
- **Failure behaviour.** A failed `build` or `pre_start` leaves the old release running. A release that fails its health check is rolled back automatically. A first-ever deploy that fails is cleaned up (unit and symlink removed).
- **Apply stops at the first failing service.** Services already deployed in that run stay deployed; fix the problem and re-run.
- **Rollback** (`deployable rollback <name>`) restores the previous release and its exact unit, so it also undoes unit-only changes. It does not run `pre_start`, and database changes are not reverted.
- **Concurrency.** A lock file prevents two deployable runs from overlapping.
- **Platform.** Linux with systemd only.
