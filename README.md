# Koda

Koda is a Go-based workbench for Kong plugin development. It follows the same core workflow that Pongo popularized: build a Kong test image, start supporting services, run Busted specs, and tear the environment down, while adding native binaries, version-aware OSS and Enterprise resolution, matrix testing, and better support for local images.

## Table of contents

- [Requirements](#requirements)
- [Installation](#installation)
- [Quick Start](#quick-start)
- [Configuration](#configuration)
- [Command reference](#command-reference)
- [Migrating from Pongo](#migrating-from-pongo)
- [Version and edition selection](#version-and-edition-selection)
- [Custom Kong images](#custom-kong-images)
- [Test dependencies and custom services](#test-dependencies-and-custom-services)
- [Go plugins](#go-plugins)
- [Spec assets and cache](#spec-assets-and-cache)
- [Debugging](#debugging)
- [Using Koda in kong-ee](#using-koda-in-kong-ee)
- [Windows](#windows)
- [koda.yaml reference](#kodayaml-reference)
- [Environment variables](#environment-variables)
- [Roadmap](#roadmap)

## Requirements

- Docker reachable from the host
- Kong plugin project directory
- Git only when building Koda from source, or when development asset flows use a local `kong` or `kong-ee` checkout
- Go only when building Koda from source

Docker detection:

- macOS and Linux: Docker Desktop, Colima, OrbStack, Rancher Desktop, standard Unix socket
- Windows: Docker Desktop named pipe

## Installation

### Homebrew

```bash
brew install raoxiaoyan/koda/koda
```

### Install script

```bash
curl -fsSL https://raw.githubusercontent.com/raoxiaoyan/koda/main/install.sh | sh
```

Specific version:

```bash
curl -fsSL https://raw.githubusercontent.com/raoxiaoyan/koda/main/install.sh | KODA_VERSION=v0.2.0 sh
```

### Build from source

```bash
git clone git@github.com:raoxiaoyan/koda.git
cd koda
sh build.sh
```

## Quick Start

Inside a plugin repository:

```bash
koda init
koda doctor
koda up --kong-version 3.9.0
koda run
koda down
```

Explicit example:

```bash
git clone https://github.com/Kong/kong-plugin.git
cd kong-plugin

koda init
koda doctor
koda up --kong-version 3.9.0
koda run
koda run -- --output=gtest spec/01-smoke_spec.lua
koda down
```

If the plugin lives somewhere else, point Koda at it with `-C` or `KODA_PROJECT`:

```bash
koda run -C /path/to/plugin
KODA_PROJECT=/path/to/plugin koda run
```

Path handling after `--`:

- `spec/opa`
- `spec/01-smoke_spec.lua`

Koda rewrites those project-local paths to the mounted container path automatically.

## Configuration

Project root precedence:

1. `-C, --project`
2. `KODA_PROJECT`
3. current working directory

Config file lookup:

1. `<project>/koda.yaml`
2. if `KODA_PROJECT` is set and that directory has no `koda.yaml`, fallback to `<cwd>/koda.yaml`

Override precedence:

1. CLI flags
2. environment variables used as integration inputs
3. `koda.yaml`

Common inputs:

| Input | Meaning |
|------|------|
| `--kong-version`, `gateway.version` | Kong release spec or alias |
| `--edition`, `gateway.edition` | `oss` or `enterprise` |
| `--kong-image`, `KONG_IMAGE` | custom Kong base image |
| `KONG_LICENSE_DATA`, `gateway.license_path`, `gateway.license_data` | Enterprise license |
| `KODA_KONG_SOURCE_DIR` | Local OSS Kong checkout used by asset auto-detection |
| `KODA_KONG_EE_SOURCE_DIR` | Local Kong Enterprise checkout used by asset auto-detection |
| `KODA_CACHE_DIR` | Override the host-side asset cache root |

## Command reference

```text
Usage: koda <command> [options...] [-- busted-args...]

Global flags:
  -C, --project        plugin project directory
  --kong-version       Kong version or alias
  --kong-image         custom Kong base image
  --edition            oss or enterprise
  --assets             shortcut: <source>[@<ref>] (e.g. pongo, pongo@master,
                       local@release/3.9.1.x)
  --assets-path        local Kong checkout path for the local source
  -v, --verbose        debug logging
  --no-color           disable ANSI colour output
```

Project actions:

| Command | Description |
|------|------|
| `koda init` | Generate `koda.yaml` and `spec/` scaffolding |
| `koda run [-- busted-args...]` | Run tests inside the Kong container |
| `koda test run [--matrix] [-- busted-args...]` | Run tests once or across a matrix |
| `koda exec` / `koda shell` | Open a shell inside the Kong container |
| `koda tail [file-or-dir-or-glob]` | Read logs or another file from the environment |

Environment actions:

| Command | Description |
|------|------|
| `koda doctor` | Check Docker, config loading, version resolution, license configuration, and spec assets |
| `koda build [--force|-f] [--dockerfile PATH] [--no-cache]` | Build or rebuild the test image; warn if configured spec assets are invalid |
| `koda up` | Start the environment |
| `koda down` | Stop and remove containers, network, and runtime volume |

Maintenance:

| Command | Description |
|------|------|
| `koda cache list` | List cached spec-asset entries |
| `koda cache clear [--kong-version V] [--source S] [--yes]` | Remove cached spec-asset entries |
| `koda cache path` | Print the cache root directory |
| `koda cache orphans [--prune] [--yes]` | Show / remove docker resources left over from older koda releases |
| `koda completion <bash|zsh|fish|powershell>` | Generate shell completion |
| `koda version` | Print Koda version |

Common recipes:

```bash
# rebuild the test image and refresh the generated Dockerfile
koda build --force

# build with a custom Dockerfile
koda build --dockerfile ./Dockerfile.test --no-cache

# build against OSS development image
koda build --kong-version dev

# run tests; image is auto-built once if missing
koda run

# matrix test
koda test run --matrix

# generate zsh completion
koda completion zsh

# follow the whole log directory
koda tail -f /kong/servroot/logs

# follow a single log file
koda tail -f /kong/servroot/logs/access.log

# quote globs so the shell does not expand them first
koda tail -f '/kong/servroot/logs/*'
```

Use `koda build --force` when you need to rebuild the image. To refresh spec assets independently, run `koda cache clear` then `koda up`. `koda up` does not have a `--rebuild` flag — use `koda build`.

### Image and container naming

`koda build` produces a docker image with the following format:

```text
koda-<buildSpec>-<edition>:<kongVersion>
```

For example `koda-b1-ee:3.9.1.0` (enterprise) or `koda-b1-ce:3.9.0` (oss). `<buildSpec>` is an internal version of the koda build recipe — bug-fix releases of the koda CLI do not bump it, so upgrading the CLI does not invalidate your cached test images. Every docker resource (network, containers, volumes) created by koda is also prefixed with `koda-<buildSpec>-`. To find resources left over from older koda releases, run `koda cache orphans`.

## Migrating from Pongo

| Pongo | Koda |
|------|------|
| `pongo run` | `koda run` |
| `pongo up` | `koda up` |
| `pongo down` | `koda down` |
| `KONG_IMAGE=... pongo run` | `KONG_IMAGE=... koda run` or `koda run --kong-image ...` |
| `.pongo/pongorc` | `koda.yaml` |
| `.pongo/<service>.yml` | `services.custom.<name>` in `koda.yaml` |
| `KONG_VERSION=dev-ee pongo run` | `koda run --kong-version dev-ee --edition enterprise` |
| `KONG_TEST_LICENSE_DATA` setup | Koda mirrors `KONG_LICENSE_DATA` automatically |

## Version and edition selection

Rules:

- 3-part release versions are OSS
- 4-part release versions are Enterprise
- `dev` is OSS
- `dev-ee` is Enterprise
- empty version defaults to the latest OSS release

Examples:

| Spec | Result |
|------|------|
| `3.9.0` | OSS release |
| `3.9.x` | latest OSS patch in `3.9` |
| `3.9.1.2` | Enterprise release |
| `3.9.1.x` | latest Enterprise patch in `3.9.1` |
| `dev` | OSS development image |
| `dev-ee` | Enterprise development image |

Typical commands:

```bash
koda run --kong-version 3.9.0
koda run --kong-version 3.9.x
koda run --kong-version 3.9.1.2
koda run --kong-version dev
koda run --kong-version dev-ee --edition enterprise
```

Use `--edition` when you want the command line to stay explicit, or when a custom image makes the intended mode easier to read.

## Custom Kong images

Set a custom base image with `--kong-image` or `KONG_IMAGE`.

```bash
KONG_IMAGE=kong-ee:local koda run --edition enterprise
koda run --kong-image my-kong-image:dev --edition oss
```

Image handling:

- released image: Koda probes the image to discover the effective Kong version and uses the auto-detected asset source (see [Spec assets and cache](#spec-assets-and-cache)) — `pongo` by default, or `kong/kong-test-assets:<version>` when `--assets registry` is set
- `dev` and `dev-ee`: Koda reads `org.opencontainers.image.revision` and auto-pins a matching git ref for the local Kong / kong-ee checkout
- `dev-ee`: requires a local `kong-ee` checkout via `assets_path` or `KODA_KONG_EE_SOURCE_DIR`

To switch the spec-asset source explicitly, set `assets` in `koda.yaml` or pass `--assets` on the CLI — see [Spec assets and cache](#spec-assets-and-cache).

## Test dependencies and custom services

- Postgres is enabled by default
- Redis is available through `services.redis`
- custom services live under `services.custom` as named Docker Compose service definitions

Example:

```yaml
services:
  postgres: true
  redis: true
  custom:
    opa:
      image: "openpolicyagent/opa:0.44.0-dev-static"
      command:
        - "run"
        - "--server"
        - "--addr=http://0.0.0.0:8181"
        - "/fixture.rego"
      ports:
        - "127.0.0.1::8181"
      volumes:
        - "${KODA_PROJECT}/spec/opa/fixtures/fixture.rego:/fixture.rego:ro"
      networks:
        - "${NETWORK_NAME}"
```

Each `services.custom.<name>` entry is passed through to `docker compose` as a standard Compose service definition. Use normal Compose service fields such as `image`, `build`, `command`, `environment`, `volumes`, `ports`, `restart`, `healthcheck`, and `networks`.

Use `${KODA_PROJECT}` for host-side paths inside `volumes`; plain relative paths are not rewritten to the plugin root.

## Go plugins

Koda can build and run Kong plugins written in Go with [github.com/Kong/go-pdk](https://github.com/Kong/go-pdk). A Go plugin is **not** a separate container: go-pdk compiles it to a standalone binary that Kong launches as an embedded *plugin server* and talks to over a unix socket. Koda automates the build-and-wire steps.

Declare the plugin with `type: go`:

```yaml
plugins:
  - name: "go-hello"      # must match the plugin server name Kong expects
    type: "go"
    path: "."             # directory containing the plugin's go.mod / main.go
    # build_cmd: "..."    # optional: override the default `go build`
```

What happens on `koda up` / `koda run`:

1. Koda reads the plugin's `go.mod` `go` directive to choose a matching `golang:<version>` build image (falls back to `golang:1.22`).
2. It compiles the source inside that container as a static `linux/<arch>` binary (`CGO_ENABLED=0`; arch follows `gateway.target_arch` or the host), caching the Go module/build cache in a shared `koda-go-build-cache` volume so rebuilds stay fast.
3. The binary is seeded into a Docker volume that Kong mounts read-only at `/koda/pluginservers/<name>`.
4. Koda sets the plugin-server environment so Kong launches it:
   - `KONG_PLUGINSERVER_NAMES=<name>`
  - `KONG_PLUGINSERVER_<NAME>_START_CMD=/bin/sh -c 'mkdir -p /koda/logs && status_file=$(mktemp) && { /koda/pluginservers/<name> -kong-prefix /kong/servroot 2>&1; printf "%s" $? >"$status_file"; } | tee -a /kong/servroot/logs/error.log /koda/logs/<name>.log >/dev/null; status=$(cat "$status_file"); rm -f "$status_file"; exit "$status"'`
   - `KONG_PLUGINSERVER_<NAME>_QUERY_CMD=/koda/pluginservers/<name> -kong-prefix /kong/servroot -dump`
   - `KONG_PLUGINSERVER_<NAME>_SOCKET=/kong/servroot/<name>.socket`
   - the plugin name is added to `KONG_PLUGINS` automatically.

This means logs written by the Go plugin process itself (for example via the Go standard library logger or `fmt.Println`) are appended to Kong's `error.log`, so `koda tail` can show them alongside Kong-side logs. Koda also writes the same stream to a persistent per-plugin file under `/koda/logs/<name>.log`, which survives `spec.helpers.stop_kong()` cleanup, so after a successful run you can still inspect it with `koda tail --file /koda/logs/<name>.log`. During `koda run`, Koda also writes the matching `pluginserver_*` settings into the temporary `kong_tests.conf` used by `spec.helpers.start_kong`, so specs normally only need `plugins = "bundled,<name>"`. Logs emitted through `kong.Log.*` already flow back through the PDK bridge.

Rebuilds are skipped when the sources and target arch are unchanged. No Go toolchain is required on the host — the build runs entirely in Docker. Set `build_cmd` to customize the build; the target output path is exported to it as `$KODA_PLUGIN_OUTPUT` with `GOOS`/`GOARCH`/`CGO_ENABLED` pre-set.

> Python and JavaScript plugin servers are planned; declaring them today produces a clear "not supported yet" error.

## Spec assets and cache

The Kong spec tree (`helpers`, `fixtures`, `bin/busted`) is not baked into the test image. Koda materializes it into a host-side cache at runtime, syncs that cache into a Docker-managed assets volume, and mounts that volume at `/kong` inside containers. This keeps the test image small, makes it easy to swap which spec sources you test against, and lets you edit a local Kong checkout and rerun tests without rebuilding.

Sources (set `assets` in `koda.yaml` or pass `--assets`):

| Source | Description | Required fields |
|------|------|------|
| `pongo` (default for released versions) | Download `kong-pongo` at a given ref and use its bundled `kong-versions/<v>/kong/` tree | `assets: pongo` or `assets: pongo@<ref>` |
| `registry` | Pull `kong/kong-test-assets:<version>` from a Docker registry and extract `/kong` | — |
| `local` | A Kong source checkout. The mode is picked from whether `assets` carries a ref and whether `assets_path` is set; see the table below | varies by mode |

`local` has four sub-modes, picked from the (`assets`, `assets_path`) matrix:

| `assets` | `assets_path` | Mode | What koda does |
|---|---|---|---|
| `local@<ref>` | set | `snapshot` | `git archive <ref>` from the checkout, frozen content |
| `local` | set | `live` | Re-evaluate the worktree on every `koda run`, apply the selector, and refresh the assets volume when the selected tree changes |
| `local@<ref>` | — | `remote` | OSS only — pull `codeload.github.com/Kong/kong/tar.gz/<ref>`. Enterprise (`kong-ee`) errors fast because codeload requires auth |
| `local` | — | `auto` | Probe `KODA_KONG[_EE]_SOURCE_DIR` / `<project>/../{kong,kong-ee}/.git` by edition, then fall through to `live` |

**Auto-detection priority** when `assets` is unset and no `--assets` flag is given (highest first):

1. `gateway.version: dev` → `local` snapshot, ref auto-pinned to the dev image's `org.opencontainers.image.revision` label. Path comes from `KODA_KONG_SOURCE_DIR` or `<project>/../kong`.
2. `gateway.version: dev-ee` → `local` snapshot, same auto-pin. Path comes from `KODA_KONG_EE_SOURCE_DIR` or `<project>/../kong-ee`.
3. Otherwise → `pongo` at `master`.

`registry` is supported but is never the silent default — set it explicitly when you want to pin to a pre-built `kong/kong-test-assets:<version>` image. The selected source/mode is logged at the start of every `koda build` / `koda run` so you can verify which path koda picked.

Example: pin spec assets to the kong-pongo `master` branch.

```yaml
assets: "pongo@master"
```

Example: develop spec changes against a local Kong checkout with live edits.

```yaml
assets: "local"
assets_path: ../kong       # assets left unpinned → live mode
```

Example: kong-ee CI testing the exact commit under build.

```yaml
assets: "local@a1b2c3d4e5f6" # together with assets_path → snapshot mode
assets_path: /home/runner/work/kong-ee/kong-ee
```

CLI overrides take precedence over `koda.yaml`:

```bash
koda run --assets pongo@master
koda run --assets local@release/3.9.1.x --assets-path ../kong-ee
```

When `gateway.version` is `dev` or `dev-ee` and `assets` is not set, Koda picks `local` automatically and auto-pins the ref portion to the dev image's `org.opencontainers.image.revision` label, so the spec tree always matches the binary in the base image. For released versions, Koda falls back to `pongo` unless you choose another source explicitly — see the auto-detection priority above.

### Cache management

Cache entries are keyed by Kong version, source, and ref. They live under `$XDG_CACHE_HOME/koda/assets` on Linux/macOS (`%LOCALAPPDATA%\koda\assets` on Windows), or under `$KODA_CACHE_DIR/assets` when set.

```bash
koda cache list                          # show every cached entry
koda cache clear --kong-version 3.9.0    # remove a specific version
koda cache clear --source pongo          # remove every pongo entry (registry | pongo | local)
koda cache clear --yes                   # wipe the whole cache
koda cache path                          # print the cache root directory
koda cache orphans                       # list docker resources from older koda releases
koda cache orphans --prune --yes         # remove them after confirmation
```

## Debugging

```bash
# verify Docker and config resolution
koda doctor

# show the default Kong error log
koda tail

# follow a specific log file
koda tail -f /kong/servroot/logs/error.log

# follow the whole log directory
koda tail -f /kong/servroot/logs

# open an interactive shell inside the Kong container
koda shell

# skip auto bootstrap if the environment is already running
koda run --auto-up=false -- --output=gtest spec/01-smoke_spec.lua

# force a clean environment
koda down
```

## Custom CA certificates

Koda supports custom CA certificates for use in environments with MITM (Man-in-the-Middle) proxies. This is useful when your network infrastructure requires certificate inspection.

### Usage

Specify a custom CA certificate via:

**CLI flag:**
```bash
koda up --custom-ca-cert /path/to/ca-cert.pem
koda run --custom-ca-cert /path/to/ca-cert.pem
```

**Environment variable:**
```bash
KODA_CUSTOM_CA_CERT=/path/to/ca-cert.pem koda up
KODA_CUSTOM_CA_CERT=/path/to/ca-cert.pem koda run
```

**koda.yaml:**
```yaml
runtime:
  custom_ca_cert: "/path/to/ca-cert.pem"
```

Priority: CLI flag > environment variable > koda.yaml

### Certificate format

The certificate must exist on disk and be a valid PEM certificate bundle. If you need to bundle multiple certificates, concatenate them in a single PEM file:

```bash
cat ca1.pem ca2.pem > combined-ca.pem
koda up --custom-ca-cert combined-ca.pem
```

### How it works

When configured, Koda will:
1. Validate the configured certificate path and PEM contents before build or runtime startup
2. Add the certificate to the test-image build context and install it into the container trust store during `koda build`
3. Mount the certificate file into the test container at `/etc/ssl/certs/koda-custom-ca.crt`
4. Set environment variables (`SSL_CERT_FILE`, `CURL_CA_BUNDLE`, `NODE_EXTRA_CA_CERTS`) so tools can find the mounted certificate

This allows image builds, Kong, and test plugins to make HTTPS requests through MITM proxies without certificate verification errors.

## Using Koda in kong-ee

Typical layout:

```text
/path/to/
  koda/
  kong-ee/
    plugins-ee/
      opa/
        koda.yaml
        spec/
        kong/
```

Point Koda at the plugin root with `-C` or `KODA_PROJECT`.

### Basic setup

```bash
export KODA_PROJECT=/path/to/kong-ee/plugins-ee/opa

koda doctor
```

For enterprise plugin work, one of these license flows is usually enough:

- set `gateway.license_path` in `koda.yaml`
- set `gateway.license_data` in `koda.yaml`
- export `KONG_LICENSE_DATA` before invoking `koda`

Koda mirrors `KONG_LICENSE_DATA` into `KONG_TEST_LICENSE_DATA` automatically, so the same license value works for both Gateway startup and Kong's test helpers. `koda doctor` validates the resolved license source too, including `gateway.license_path` file contents when that path is configured.

With `KODA_PROJECT` set, the common `kong-ee` workflows look like this.

### 1. Test Against A Released EE Image

Use this when you want to validate plugin compatibility against a published Kong Gateway Enterprise release.

```yaml
gateway:
  version: "3.14.0.0"
  edition: "enterprise"
  license_path: "/path/to/license.json"
```

```bash
koda run
```

### 2. Test Against A Local EE Image

Use this when you already have a local Enterprise image such as `kong-ee:local`.

```bash
export KONG_LICENSE_DATA="$(tr -d '\n' < /path/to/license.json)"
koda run --kong-image kong-ee:local --edition enterprise
```

### 3. Test Against Development Images

```bash
export KODA_KONG_EE_SOURCE_DIR=/path/to/kong-ee
export KONG_LICENSE_DATA="$(tr -d '\n' < /path/to/license.json)"

koda build --kong-version dev-ee --edition enterprise
koda run --kong-version dev-ee --edition enterprise
```

Matrix testing:

Range-based matrix:

```yaml
compatibility:
  min_version: "2.8.0"
  max_version: "3.9.0"

matrix:
  concurrency: 4
```

```bash
koda test run --matrix
```

Explicit version list:

```yaml
matrix:
  gateway_versions:
    - "3.4.3"
    - "3.7.1"
    - "3.9.0"
  concurrency: 2
```

```bash
koda test run --matrix -- --output=gtest spec/opa
```

Selection rules:

- `matrix.gateway_versions` wins when it is set
- otherwise Koda uses `compatibility.min_version` and `compatibility.max_version`
- if neither yields a range, Koda falls back to all versions in the registry
- `matrix.concurrency` defaults to `4` when unset or non-positive

Use plain `koda run` for one version, and `koda test run --matrix` when you want the configured version set.

## Windows

- Windows binaries are published
- Docker Desktop named pipe is auto-detected
- set `DOCKER_HOST` if Docker is not on the default endpoint
- PowerShell, Git Bash, and WSL2 all work as long as Docker Desktop can access the project directory
- run `koda doctor` first on a new machine

## koda.yaml reference

Here is a representative project config:

```yaml
version: "2.0"
project: "my-plugin"

gateway:
  version: "3.9.x"         # OSS: 3-part; Enterprise: 4-part; also dev/dev-ee
  edition: "oss"           # optional when version already implies the edition

assets: "pongo@master"    # pongo (default) | registry | local[@ref]
# assets_path: "../kong"  # local Kong checkout path (local source only)

compatibility:
  min_version: "2.8.0"     # used by koda test run --matrix

matrix:
  concurrency: 4

plugins:
  - name: "my-plugin"
    type: "lua"             # lua (default) | go (see "Go plugins")
    path: "."
    # build_cmd: "..."      # go plugins only: override the default `go build`

services:
  postgres: true
  redis: false
  custom:
    opa:
      image: "openpolicyagent/opa:0.44.0-dev-static"
      command:
        - "run"
        - "--server"
        - "--addr=http://0.0.0.0:8181"
        - "/fixture.rego"
      ports:
        - "127.0.0.1::8181"
      volumes:
        - "${KODA_PROJECT}/spec/opa/fixtures/fixture.rego:/fixture.rego:ro"
      networks:
        - "${NETWORK_NAME}"

kong_config:
  env:
    KONG_LOG_LEVEL: "debug"
    KONG_PLUGINS: "bundled,my-plugin"

runtime:
  custom_ca_cert: "/path/to/ca-cert.pem"  # optional: custom CA certificate for MITM proxies

output:
  junit_path: "test-results/junit.xml"
```

Custom services live under `services.custom` as named Docker Compose service definitions.

Each `services.custom.<name>` entry is passed through to `docker compose` as a standard Compose service definition. Use normal Compose service fields such as `image`, `build`, `command`, `environment`, `volumes`, `ports`, `restart`, `healthcheck`, and `networks`.

Koda injects two variables into that compose run:

- `${KODA_PROJECT}` resolves to the plugin project root
- `${NETWORK_NAME}` resolves to the Koda namespace network created for the current environment


## Environment Variables

| Variable | Description |
|------|------|
| `KODA_PROJECT` | Plugin project directory, used when `-C` is not provided |
| `KODA_VERSIONS_DIR` | Override path to an external `versions/` directory |
| `KODA_CACHE_DIR` | Override the spec-assets cache root (defaults to XDG cache) |
| `KODA_KONG_EE_SOURCE_DIR` | Local `kong-ee` checkout for `dev-ee` workflows |
| `KODA_CUSTOM_CA_CERT` | Path to custom CA certificate in PEM format (equivalent to `--custom-ca-cert`) |
| `KONG_IMAGE` | Custom Kong base image, equivalent to `--kong-image` |
| `KONG_LICENSE_DATA` | Enterprise license data |
| `DOCKER_HOST` | Explicit Docker endpoint override |

## Roadmap

| Phase | Deliverables |
|-------|--------|
| **Phase 1 MVP** | up, run, down, exec, tail, doctor, init; version registry; charmbracelet/log |
| **Phase 2 Stabilization** | concurrent matrix testing; JUnit XML; stronger error classification |
| **Phase 3 Multi-language** | ✅ Go plugin servers (go-pdk); Python and JS sidecars; multi-architecture support; GoReleaser release flow |
| **Phase 4 GA** | richer `koda init` scaffolding; Pongo migration tooling; polished distribution story |
