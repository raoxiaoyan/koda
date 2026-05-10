# Koda

Koda is a Go-based workbench for Kong plugin development. It follows the same core workflow that Pongo popularized: build a Kong test image, start supporting services, run Busted specs, and tear the environment down, while adding native binaries, version-aware OSS and Enterprise resolution, matrix testing, and better support for local images.

## Table of contents

- [Requirements](#requirements)
- [Installation](#installation)
- [Update](#update)
- [Configuration](#configuration)
- [Do a test run](#do-a-test-run)
- [Command reference](#command-reference)
- [Migrating from Pongo](#migrating-from-pongo)
- [Version and edition selection](#version-and-edition-selection)
- [Custom Kong images](#custom-kong-images)
- [Test dependencies and custom services](#test-dependencies-and-custom-services)
- [Debugging](#debugging)
- [Using Koda in kong-ee](#using-koda-in-kong-ee)
- [Windows](#windows)
- [koda.yaml reference](#kodayaml-reference)
- [Environment variables](#environment-variables)
- [Roadmap](#roadmap)

## Requirements

- Docker reachable from the host
- Kong plugin project directory
- Git only when building Koda from source, using `koda build --pongo`, or working with `dev` and `dev-ee` source flows
- Go only when building Koda from source

Docker detection:

- macOS and Linux: Docker Desktop, Colima, OrbStack, Rancher Desktop, standard Unix socket
- Windows: Docker Desktop named pipe

## Installation

### Homebrew

```bash
brew install raoxiaoyan/koda/koda
```

or

```bash
brew tap raoxiaoyan/koda
brew install koda
```

### Install script

```bash
curl -fsSL https://raw.githubusercontent.com/raoxiaoyan/koda/main/install.sh | sh
```

Specific version:

```bash
curl -fsSL https://raw.githubusercontent.com/raoxiaoyan/koda/main/install.sh | KODA_VERSION=v0.2.0 sh
```

Release archives:

- `koda_darwin_amd64.tar.gz`
- `koda_darwin_arm64.tar.gz`
- `koda_linux_amd64.tar.gz`
- `koda_linux_arm64.tar.gz`
- `koda_windows_amd64.zip`
- `koda_windows_arm64.zip`

### Build from source

```bash
git clone git@github.com:raoxiaoyan/koda.git
cd koda
sh build.sh
```

## Update

- Homebrew: `brew upgrade koda`
- Install script: rerun the install command
- Source checkout:

```bash
git pull
sh build.sh
```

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

## Do a test run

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

Project selection:

- use `-C /path/to/plugin`
- or `KODA_PROJECT=/path/to/plugin`

Path handling after `--`:

- `spec/opa`
- `spec/01-smoke_spec.lua`

Koda rewrites those project-local paths to the mounted container path automatically.

## Command reference

```text
Usage: koda <command> [options...] [-- busted-args...]

Global flags:
  -C, --project        plugin project directory
  --kong-version       Kong version or alias
  --kong-image         custom Kong base image
  --edition            oss or enterprise
  -v, --verbose        debug logging
  --no-color           disable ANSI colour output
```

Project actions:

| Command | Description |
|------|------|
| `koda init` | Generate `koda.yaml` and `spec/` scaffolding |
| `koda run [-- busted-args...]` | Run tests inside the Kong container |
| `koda test run [--matrix] [--mode parallel|serial] [-- busted-args...]` | Run tests once or across a matrix |
| `koda exec` / `koda shell` | Open a shell inside the Kong container |
| `koda tail [file-or-dir-or-glob]` | Read logs or another file from the environment |

Environment actions:

| Command | Description |
|------|------|
| `koda doctor` | Check Docker, config loading, and version resolution |
| `koda build [--force|-f] [--dockerfile PATH] [--no-cache] [--pongo]` | Build or rebuild the test image |
| `koda up` | Start the environment |
| `koda down` | Stop and remove containers, network, and runtime volume |

Maintenance:

| Command | Description |
|------|------|
| `koda version` | Print Koda version |
| `koda completion <bash|zsh|fish|powershell>` | Generate shell completion |

Common recipes:

```bash
# rebuild generated Dockerfile flow
koda build --force

# build with a custom Dockerfile
koda build --dockerfile ./Dockerfile.test --no-cache

# build against OSS development image
koda build --kong-version dev

# matrix test, serial mode
koda test run --matrix --mode serial

# follow the whole log directory
koda tail -f /kong/servroot/logs

# follow a single log file
koda tail -f /kong/servroot/logs/access.log

# quote globs so the shell does not expand them first
koda tail -f '/kong/servroot/logs/*'

# generate zsh completion
koda completion zsh
```

## Migrating from Pongo

| Pongo | Koda |
|------|------|
| `pongo run` | `koda run` |
| `pongo up` | `koda up` |
| `pongo down` | `koda down` |
| `KONG_IMAGE=... pongo run` | `KONG_IMAGE=... koda run` or `koda run --kong-image ...` |
| `.pongo/pongorc` | `koda.yaml` |
| `.pongo/<service>.yml` | `services.custom` in `koda.yaml` |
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

- released image: Koda probes the image to discover the effective Kong version and selects matching helpers and test assets
- `dev` and `dev-ee`: Koda reads `org.opencontainers.image.revision` and builds commit-matched development assets
- `dev-ee`: requires a local `kong-ee` checkout, auto-detected or provided with `KODA_KONG_EE_SOURCE_DIR`

Build test assets from a local `kong-pongo` checkout first:

```bash
koda build --pongo
```

## Test dependencies and custom services

- Postgres is enabled by default
- Redis is available through `services.redis`
- custom services live under `services.custom`

`services.custom` fields:

- `image`
- `command`
- `ports`
- `mounts`
- `alias`
- `healthcheck.http`

Example:

```yaml
services:
  postgres: true
  redis: true
  custom:
    - name: "opa"
      image: "openpolicyagent/opa:0.44.0-dev-static"
      alias: "opa"
      command:
        - "run"
        - "--server"
        - "--addr=http://0.0.0.0:8181"
        - "/fixture.rego"
      ports:
        - "127.0.0.1::8181"
      mounts:
        - source: "spec/opa/fixtures/fixture.rego"
          target: "/fixture.rego"
          read_only: true
```

Relative mount paths are resolved from the plugin project root.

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

### Test against a released Enterprise image

```bash
export KONG_LICENSE_DATA="$(tr -d '\n' < /path/to/license.json)"
koda run -C /path/to/kong-ee/plugins-ee/opa --kong-version 3.14.0.0 --edition enterprise
```

### Test against your local kong-ee image

```bash
export KONG_LICENSE_DATA="$(tr -d '\n' < /path/to/license.json)"
koda run -C /path/to/kong-ee/plugins-ee/opa --kong-image kong-ee:local --edition enterprise
```

### Test against development images

```bash
export KODA_KONG_EE_SOURCE_DIR=/path/to/kong-ee
export KONG_LICENSE_DATA="$(tr -d '\n' < /path/to/license.json)"

koda build -C /path/to/kong-ee/plugins-ee/opa --kong-version dev-ee --edition enterprise
koda run -C /path/to/kong-ee/plugins-ee/opa --kong-version dev-ee --edition enterprise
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

compatibility:
  min_version: "2.8.0"     # used by koda test run --matrix

matrix:
  concurrency: 4
  continue_on_failure: true

plugins:
  - name: "my-plugin"
    type: "lua"
    path: "."

services:
  postgres: true
  redis: false
  custom:
    - name: "opa"
      image: "openpolicyagent/opa:0.44.0-dev-static"
      alias: "opa"
      command:
        - "run"
        - "--server"
        - "--addr=http://0.0.0.0:8181"
        - "/fixture.rego"
      ports:
        - "127.0.0.1::8181"
      mounts:
        - source: "spec/opa/fixtures/fixture.rego"
          target: "/fixture.rego"
          read_only: true

kong_config:
  env:
    KONG_LOG_LEVEL: "debug"
    KONG_PLUGINS: "bundled,my-plugin"

output:
  junit_path: "test-results/junit.xml"
```

## Environment variables

| Variable | Description |
|------|------|
| `KODA_PROJECT` | Plugin project directory, used when `-C` is not provided |
| `KODA_VERSIONS_DIR` | Override path to an external `versions/` directory |
| `KODA_KONG_EE_SOURCE_DIR` | Local `kong-ee` checkout for `dev-ee` workflows |
| `KONG_IMAGE` | Custom Kong base image, equivalent to `--kong-image` |
| `KONG_LICENSE_DATA` | Enterprise license data |
| `DOCKER_HOST` | Explicit Docker endpoint override |

## Roadmap

| Phase | Deliverables |
|-------|--------|
| **Phase 1 MVP** | up, run, down, exec, tail, doctor, init; version registry; charmbracelet/log |
| **Phase 2 Stabilization** | concurrent matrix testing; JUnit XML; stronger error classification |
| **Phase 3 Multi-language** | Go, Python, and JS sidecars; multi-architecture support; GoReleaser release flow |
| **Phase 4 GA** | richer `koda init` scaffolding; Pongo migration tooling; polished distribution story |
