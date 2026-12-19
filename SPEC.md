# deployable spec reference

Every key of `deployable.toml`, what it does, and what happens when you change it.

## Contents

1. [Overview](#1-overview)
2. [Where the spec comes from](#2-where-the-spec-comes-from)
3. [Top-level keys](#3-top-level-keys)
4. [`[[service]]` reference](#4-service-reference)
5. [`[[file]]` reference: managed files](#5-file-reference-managed-files)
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

*array of strings.* Shell commands run in order, inside the new release directory, after the source is fetched. Each entry runs as `sh -ec '<entry>'` (so a failing command aborts, and `sh` means dash on Debian/Ubuntu; for bash features write `bash -c '...'`). Build runs as root, and applies to artifacts too (for example, to post-process a download).

Builds happen in the final directory `/opt/<name>.<id>/`, so absolute paths baked in by tools (Python virtualenvs, for instance) remain valid after the switch. If any command fails, the half-built directory is deleted and the running release is untouched.

#### `pre_start`

*array of strings.* Commands run in the new release directory after the build and before the switch (same shell semantics and environment as `build`). This is the place for database migrations.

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

### 4.5 Health checks

After the unit is restarted, deployable waits until the new release is healthy. If it never is, the previous release and unit are restored automatically and the apply fails.

- The unit must be continuously active for the **settle time** (CLI flag `--settle`, default 3 seconds; capped at half the timeout). This catches crash loops.
- With no `health_url`, that is the whole check.
- With `health_url`, deployable then polls it (3 s per request) until it returns a status from 200 to 399 after redirects.

#### `health_url`

HTTP(S) URL polled after the unit is stable. Requires `exec`.

#### `health_timeout`

A Go duration (`"10s"`, `"2m"`). Total time allowed for the service to become healthy, including the settle time. Default `30s`. An unparseable value is a validation error. On failure, the last 25 journal lines of the unit are printed.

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
| `dependency cycle: a -> b -> a` | Circular `after` |

## 10. Command-line reference

```
deployable plan     [-f spec] [--upgrade-packages]
deployable apply    [-f spec] [--prune] [--upgrade-packages]
deployable status
deployable rollback <service>
deployable gc       [--keep N]
deployable version
```

| Command | Purpose |
|---|---|
| `plan` | Diff spec vs. server; changes nothing. |
| `apply` | Converge the server to the spec. Needs root and `systemctl` (unless `--no-systemd`). |
| `status` | Live release, git revision and active/inactive state per service; managed files with their drift state. |
| `rollback <service>` | Restore the previous release and its exact unit. |
| `gc [--keep N]` | Delete old release directories not needed for rollback. |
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
| `/var/lib/deployable/state.json` | Deployment history per service (used by `rollback` and `gc`) and the content hash of every managed file it wrote. Back it up if you rely on rollback. |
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
