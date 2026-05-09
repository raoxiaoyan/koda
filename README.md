# Koda - Kong Plugin Development Workbench

A modern replacement for [kong-pongo](https://github.com/Kong/kong-pongo), written in Go.

## What's Fixed vs Pongo

| pongo Issue | Koda Fix |
|-------------|-----------|
| #231 UID/GID mismatch | Mount the plugin directory read-only and run Kong as the in-container kong user |
| #259 PostgreSQL hostname | Use a fixed NetworkAlias via the Docker SDK instead of relying on dynamic hostnames |
| #359 Slow builds | Build and cache the test image per Kong version; support `koda build --force`, `koda build --pongo`, and custom Dockerfiles |
| #360 Apple Silicon hangs | Configurable `health_timeout` plus context-based timeouts |
| #236 Root-owned CI leftovers | Clean everything up via the Docker API without writing root-owned files to the host |
| #558 No custom kong.conf | Declarative `koda.yaml` configuration that survives upgrades |
| pongo only supports Lua | Automatic sidecar injection (Phase 3) for `type: go/py/js` plugins |

## Installation

### Homebrew

Once a release is published, macOS and Linux users can install koda from the tap:

```bash
brew install raoxiaoyan/koda/koda
```

If you prefer to add the tap first:

```bash
brew tap raoxiaoyan/koda
brew install koda
```

### Prebuilt Binary

Users do not need Go installed if they download a prebuilt release.

For macOS and Linux, install the latest release directly:

```bash
curl -fsSL https://raw.githubusercontent.com/raoxiaoyan/koda/main/install.sh | sh
```

This installs `koda` into `~/.local/bin` by default and verifies the downloaded archive against the release `checksums.txt` file.

You can target a specific release with `KODA_VERSION`:

```bash
curl -fsSL https://raw.githubusercontent.com/raoxiaoyan/koda/main/install.sh | KODA_VERSION=v0.2.0 sh
```

You can also download release archives manually from GitHub Releases:

- `koda_darwin_amd64.tar.gz`
- `koda_darwin_arm64.tar.gz`
- `koda_linux_amd64.tar.gz`
- `koda_linux_arm64.tar.gz`
- `koda_windows_amd64.zip`
- `koda_windows_arm64.zip`

### Build from Source

```bash
git clone git@github.com:raoxiaoyan/koda.git
cd koda
sh build.sh
```

Project metadata used by local builds and release automation lives in `.koda.env`.
If you change the repository owner, repository name, tap repository, or default local version there, `build.sh`, the release workflow, and `koda version` will pick it up.
The built-in `versions/` registry and per-version assets are embedded into the binary; set `KODA_VERSIONS_DIR` only if you want to override them with an external directory.

## Quick Start

```bash
# Point to your plugin project
export KODA_PROJECT=/path/to/my-kong-plugin

# Check your environment
./koda doctor

# Start the test environment (network, Postgres, test image, runtime volume)
./koda up --kong-version 3.9.1.0

# Force a full test-image rebuild if needed, then start the environment
./koda build --force
./koda up

# Run tests
./koda run
./koda run -- --filter='/myplugin/'

# Inspect Kong log files
./koda tail
./koda tail -f
./koda tail /kong/servroot/logs
./koda tail /kong/servroot/logs/access.log
./koda tail '/kong/servroot/logs/*'
./koda tail --file /kong/servroot/logs/error.log -n 200

# Open a debug shell (`exec` is an alias for `shell`)
./koda shell

# Run matrix tests
./koda test run --matrix

# Build or rebuild the test image directly
./koda build --no-cache
./koda build --pongo

# Tear everything down
./koda down
```

## Commands

Most commands share these global flags: `-C, --project`, `--kong-version`, `--edition`, `-v, --verbose`, and `--no-color`.

| Command | Usage | Description |
|------|------|------|
| `koda up` | `koda up [--uid UID]` | Start the network, Postgres, test image, and runtime volume |
| `koda build` | `koda build [--force\|-f] [--dockerfile PATH] [--no-cache]` | Build or rebuild the test image for the current Kong version |
| `koda run` | `koda run [-- busted-args...]` | Run plugin tests inside the Kong container; auto-starts the environment by default |
| `koda test run` | `koda test run [--matrix] [--mode parallel\|serial] [-- busted-args...]` | Run tests for one version or across a multi-version matrix |
| `koda tail` | `koda tail [file-or-dir-or-glob] [-f] [-n N]` | Show `/kong/servroot/logs/error.log` by default; directories tail all files inside them, and globs must be quoted or escaped |
| `koda shell` / `koda exec` | `koda shell` | Open an interactive bash shell; `exec` is an alias |
| `koda down` | `koda down` | Stop and remove containers, networks, and the runtime volume |
| `koda doctor` | `koda doctor` | Run environment checks |
| `koda init` | `koda init` | Generate `koda.yaml` and test scaffolding |
| `koda version` | `koda version` | Print the version |
| `koda completion` | `koda completion <bash\|zsh\|fish\|powershell>` | Generate shell completion scripts |

### Common Examples

```bash
# Rebuild the test image with a custom Dockerfile
./koda build --dockerfile ./Dockerfile.test --no-cache

# Refresh the exported Dockerfile and force a full rebuild when using the default template
./koda build --force

# Build a local kong/kong-test-assets:<version> from kong-pongo first, then build the test image
./koda build --pongo

# Pass busted arguments through
./koda run -- --filter='/myplugin/'

# Run matrix tests serially
./koda test run --matrix --mode serial

# Follow the whole logs directory
./koda tail -f /kong/servroot/logs

# Follow access.log
./koda tail -f /kong/servroot/logs/access.log

# When using a glob, quote it or escape the `*`
./koda tail -f '/kong/servroot/logs/*'

# Generate a zsh completion script
./koda completion zsh
```

## koda.yaml

```yaml
version: "2.0"
project: "my-plugin"

gateway:
  version: "3.7.x"          # 3.7.1 / 3.7.x / 3.x / latest
  edition: "oss"            # oss or enterprise

compatibility:
  min_version: "2.8.0"      # Used by koda test run --matrix

matrix:
  concurrency: 4
  continue_on_failure: true

plugins:
  - name: "my-plugin"
    type: "lua"
    path: "."
  # - name: "go-plugin"
  #   type: "go"             # Phase 3: automatic sidecar injection
  #   path: "./go-plugin"

services:
  postgres: true
  redis: false

kong_config:
  env:
    KONG_LOG_LEVEL: "debug"
    KONG_PLUGINS: "bundled,my-plugin"

output:
  junit_path: "test-results/junit.xml"
```

## Version Wildcards

| Pattern | Resolution |
|------|---------|
| `3.7.1` | Exact version |
| `3.7.x` | Latest 3.7.* patch |
| `3.x` | Latest 3.* minor+patch |
| `latest` | Latest version in the registry |

## Environment Variables

| Variable | Description |
|------|------|
| `KODA_PROJECT` | Plugin project directory (alternative to `-C`) |
| `KODA_VERSIONS_DIR` | Optional override path to an external `versions/` directory |
| `KONG_LICENSE_DATA` | Enterprise license |
| `DOCKER_HOST` | Docker socket (auto-detected) |

## Architecture

```
cmd/koda/main.go              CLI (cobra) - build/up/run/test/down/exec/tail/doctor/init/version/completion
internal/
  config/
    types.go                  ProjectConfig structure (`koda.yaml` schema)
    loader.go                 Viper loader + ApplyFlags
  log/
    logger.go                 charmbracelet/log wrapper + pull progress + error classification
  runtime/
    docker.go                 Docker socket auto-detection
    uid.go                    Host UID/GID resolution
    network.go                Fixed-alias isolated network
    health.go                 Configurable timeout-based health checks
    environment.go            Core Up/Run/Down/Shell/TailFile lifecycle
  sidecar/
    manager.go                Multi-language sidecar lifecycle (Phase 3 scaffold)
  versions/
    types.go                  KongVersion structure
    loader.go                 Registry loader + semver wildcard resolution
versions/
  3.7.1.yaml / 3.4.3.yaml / 2.8.1.yaml
```

## Roadmap

| Phase | Deliverables |
|-------|--------|
| **Phase 1 MVP** | up/run/down/exec/tail/doctor/init; version YAML; charmbracelet/log |
| **Phase 2 Stabilization** | Concurrent matrix testing; JUnit XML; complete error classification |
| **Phase 3 Multi-language** | Go/Python/JS sidecars; multi-architecture `target_arch`; GoReleaser release flow |
| **Phase 4 GA** | `koda init` scaffolding; pongo migration tool; Homebrew tap |
