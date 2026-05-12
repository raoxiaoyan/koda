# Assets configuration

Status: **Draft, for review**
Owner: @raoxiaoyan
Last updated: 2026-05-12

> All examples below pin the same target: **Kong Gateway Enterprise 3.9.1.0**.

## Goal

A single, consistent way to tell koda where the `/kong` spec tree (helpers, fixtures, `bin/busted`) should come from. Three source kinds, one `local` source with four self-evident behaviours, and a single-string CLI shortcut that mirrors the YAML.

## The three sources

| Source | What it does | When to pick it |
|---|---|---|
| `registry` | Pulls `kong/kong-test-assets:<version>` from a Docker registry and extracts `/kong` | You want Kong's official blessed image; offline / no GitHub egress |
| `pongo` (default) | Downloads the `Kong/kong-pongo` tarball and uses `kong-versions/<v>/kong/` | Plugin author default; no local Kong checkout needed |
| `local` | Local Kong git checkout (OSS only: falls back to GitHub codeload); behaviour is determined by whether `ref` / `path` are set | Integrate koda inside kong-ee CI; matrix testing; live editing of spec helpers |

## The `local` behaviour matrix

| `path` | `ref` | Mode | What koda does |
|---|---|---|---|
| set | set | **snapshot** | `cd <path> && git archive --format=tar -- <ref>` → selector → cache → bind-mount |
| set | — | **live** | Run the selector against `<path>` and re-sync the result into the Docker-managed assets volume on every `koda run`. No `git archive`, so uncommitted edits are picked up. Stays compatible with VM-backed Docker daemons (Colima) because containers never see a host bind-mount. |
| — | set | **remote** (OSS only) | `GET codeload.github.com/Kong/kong/tar.gz/<ref>` → selector → cache → assets volume; **kong-ee errors out** because the private repo can't be reached via codeload |
| — | — | **auto** | Auto-detect a sibling Kong checkout that matches `gateway.edition`; if found, fall through to `live` mode |

> **Why the assets volume, not a host bind-mount?** Earlier iterations bind-mounted the host cache directly at `/kong`. That breaks on VM-backed daemons (Colima, Docker Desktop on macOS in certain modes) because the daemon's VM cannot see arbitrary host paths. The runtime (see `internal/runtime/environment.go:kongMounts`) now consumes a Docker-managed volume populated over the API; all four modes above share that volume. "live" simply means the volume is refreshed from the worktree on every `koda run` instead of from a `git archive` tar.

`path` auto-detection priority (highest first), per edition:

| Edition | Env var | Sibling fallback |
|---|---|---|
| `enterprise` | `KODA_KONG_EE_SOURCE_DIR` | `<project>/../kong-ee/.git` |
| `oss` | `KODA_KONG_SOURCE_DIR` | `<project>/../kong/.git` |

## Auto-detection when `koda build` / `koda run` is called with no flags

When you type just `koda build` (or `koda run`), koda still has to decide every axis. Each axis follows the same precedence:

```
CLI flag  >  env var (where applicable)  >  koda.yaml  >  built-in default / auto-detect
```

### Defaults for the assets axis

| `assets.source` in `koda.yaml` | `gateway.version` | Effective source | Effective ref | Effective path |
|---|---|---|---|---|
| unset | released version (e.g. `3.9.1.0`) | `pongo` | `master` | — |
| unset | `dev` alias | `local` (snapshot) | image's `org.opencontainers.image.revision` | `KODA_KONG_SOURCE_DIR` → `../kong` |
| unset | `dev-ee` alias | `local` (snapshot) | image's `org.opencontainers.image.revision` | `KODA_KONG_EE_SOURCE_DIR` → `../kong-ee` |
| `local` (declared) | any | `local`; mode picked by ref/path matrix above | (see matrix) | (see matrix) |
| `registry` / `pongo` (declared) | any | as declared | as declared | n/a |

> Sibling kong-ee detection only kicks in **after** `source: local` is in play (either user-declared or implied by a dev alias). A minimal `koda.yaml` with only `gateway.version: "3.9.1.0"` always goes to `pongo`, even if `../kong-ee` happens to exist — this prevents the "I thought I was running pongo but koda silently picked up a stale local clone" footgun.

### Walk-through 1: minimal `koda.yaml`, Kong Enterprise 3.9.1.0

**`koda.yaml`:**
```yaml
gateway:
  version: "3.9.1.0"
```

**CLI:**
```bash
koda build
# or
koda run
```

**Decision chain:**
1. Project path: cwd.
2. Load `koda.yaml` from cwd.
3. `gateway.version` = `3.9.1.0` (from yaml).
4. `gateway.edition`: not in yaml, no flag → infer from the 4-segment version → `enterprise`.
5. `gateway.image`: not set → version registry resolves to `kong/kong-gateway:3.9.1.0`.
6. Test image tag: `koda-b1-ee:3.9.1.0`.
7. `assets.source`: no flag, no env, not in yaml, version is not a dev alias → default **`pongo`**.
8. `assets.ref`: not set → default **`master`**.
9. `assets.path`: not used by `pongo`.
10. Cache materialised at `~/.cache/koda/assets/3.9.1.0/pongo/master/kong/`.
11. `koda build` produces the test image; `koda run` syncs that cache entry into a Docker-managed assets volume and mounts that volume at `/kong`.

### Walk-through 2: declared `source: local` with a sibling kong-ee checkout

**Layout:**
```
~/code/
├── kong-ee/                # on release/3.9.1.x
│   └── .git/
└── my-plugin/              # cwd
    └── koda.yaml
```

**`koda.yaml`:**
```yaml
gateway:
  version: "3.9.1.0"
assets:
  source: local
```

**CLI:**
```bash
koda build
```

**Decision chain:**
1. … (steps 1–6 as above; edition is `enterprise`).
2. `assets.source` = `local` (declared).
3. `assets.ref` = unset, `assets.path` = unset → enter `local` **auto** mode.
4. Probe `KODA_KONG_EE_SOURCE_DIR` (unset) → probe sibling `../kong-ee/.git` (found).
5. Resolve `~/code/kong-ee` as the effective path.
6. Drop into **live** mode: on each `koda run`, koda re-evaluates `~/code/kong-ee/` through the selector and refreshes the assets volume mounted at `/kong` when the selected tree changes. No host bind-mount, so Colima users are not affected.

If neither the env var nor a sibling exists, koda fails fast with `set --assets-path or KODA_KONG_EE_SOURCE_DIR`.

### Walk-through 3: `dev-ee` alias, nothing else declared

**`koda.yaml`:**
```yaml
gateway:
  version: dev-ee
```

**CLI:**
```bash
koda build
```

**Decision chain:**
1. `gateway.edition` = `enterprise` (implied by `dev-ee`).
2. `gateway.image` resolves to the dev kong-ee image from the registry.
3. `assets.source`: `dev-ee` alias overrides the default to **`local`** — the dev workflow is meaningless against pongo or registry.
4. `assets.path`: probe env (`KODA_KONG_EE_SOURCE_DIR`) → sibling `../kong-ee/.git`. Missing → fail with the same message as Walk-through 2.
5. `assets.ref`: not set → koda inspects the dev image's `org.opencontainers.image.revision` label and **auto-pins** ref to that commit SHA.
6. Both `ref` and `path` now resolved → **snapshot** mode at the pinned SHA.

Result: spec assets are extracted from the exact commit kong-ee was built from, so helpers and the binary stay in lock-step.

## Detailed examples

### Example 1 — `registry`

**Scenario.** Internal CI without GitHub egress; pin to Kong Enterprise 3.9.1.0's blessed prebuilt assets image.

**`koda.yaml`:**
```yaml
gateway:
  version: "3.9.1.0"
  edition: enterprise
assets:
  source: registry
```

**CLI:**
```bash
koda up --kong-version 3.9.1.0 --edition enterprise --assets registry
```

**What koda does.**
1. `docker pull kong/kong-test-assets:3.9.1.0`
2. Create a stopped helper container, `docker cp <container>:/kong -` to stream `/kong` out as a tar.
3. Run the selector to drop `spec/01-unit/`, `spec-ee/kong-api-tests/`, etc.
4. Materialize into the host cache `~/.cache/koda/assets/3.9.1.0/registry/default/kong/`.

**Result inside the container.** Kong's official blessed `/kong` tree for 3.9.1.0.

---

### Example 2 — `pongo` (the default)

**Scenario.** Plugin author working on `my-plugin` for Kong Enterprise 3.9.1.0 with no Kong checkout on disk.

**Layout:**
```
~/code/my-plugin/
├── koda.yaml
├── kong/plugins/my-plugin/
└── spec/01-smoke_spec.lua
```

**`koda.yaml`:**
```yaml
gateway:
  version: "3.9.1.0"
  edition: enterprise
```

**Explicit CLI form:**
```bash
koda up --kong-version 3.9.1.0 --edition enterprise --assets pongo@master
```

**What koda does.**
1. `GET https://codeload.github.com/Kong/kong-pongo/tar.gz/master`
2. Locate `kong-pongo-master/kong-versions/3.9.1.0/kong/` in the tarball.
3. Selector + cache to `~/.cache/koda/assets/3.9.1.0/pongo/master/kong/`.

**Result inside the container.** The 3.9.1.0 spec tree as curated by kong-pongo at `master`.

---

### Example 3a — `local` snapshot (path + ref)

**Scenario.** kong-ee's own CI runs plugin specs that live inside the kong-ee repo for the 3.9.1.0 release branch. The CI must test only committed content at the current commit.

**Layout (on the CI runner):**
```
$GITHUB_WORKSPACE = /home/runner/work/kong-ee/kong-ee/
├── kong/                         # Kong Lua sources
├── spec/
├── spec-ee/
├── plugins-ee/my-plugin/         # plugin under test
└── .git/
```

**CI workflow:**
```yaml
- uses: actions/checkout@v4
  with:
    ref: release/3.9.1.x
- run: |
    koda up --edition enterprise --kong-version 3.9.1.0 \
            --assets local@${{ github.sha }} \
            --assets-path "$GITHUB_WORKSPACE" \
            -C "$GITHUB_WORKSPACE/plugins-ee/my-plugin"
- run: koda run -C "$GITHUB_WORKSPACE/plugins-ee/my-plugin"
```

**What koda does.**
1. `ref` set + `path` set → snapshot mode.
2. `cd $GITHUB_WORKSPACE && git archive --format=tar -- <sha>` streams a tar.
3. Selector filters Kong's own integration tests, `.git/`, build artifacts, `plugins-ee/`, etc.
4. Caches at `~/.cache/koda/assets/3.9.1.0/local/<sha>/kong/`.

**Result inside the container.** Pure committed snapshot for 3.9.1.0 — no dirty edits, no `.git/`, no build artifacts.

---

### Example 3b — `local` live (path set, ref unset)

**Scenario.** A plugin author is editing `spec/helpers.lua` in a local kong-ee checkout and wants every save to be picked up by the next `koda run` against Kong Enterprise 3.9.1.0.

**Layout:**
```
~/code/
├── kong-ee/                      # local kong-ee clone, on release/3.9.1.x
│   ├── spec/helpers.lua          # ← being edited
│   └── .git/
└── my-plugin/                    # cwd
    └── koda.yaml
```

**`koda.yaml`:**
```yaml
gateway:
  edition: enterprise
  version: "3.9.1.0"
assets:
  source: local
  path: ../kong-ee                # could also be omitted; sibling auto-detection picks it up
```

**CLI:**
```bash
koda up --assets local --assets-path ../kong-ee
# Or the shortest form, relying on sibling auto-detection:
koda up --assets local
```

**What koda does.**
1. `ref` unset + `path` resolves → live mode.
2. Skip `git archive` entirely. On each `koda run`, re-evaluate `~/code/kong-ee/` through the selector and refresh the Docker-managed assets volume mounted at `/kong` when the selected tree changes. Direct host bind-mount is intentionally avoided so VM-backed daemons (Colima) keep working.
3. The selector controls what lands in the volume — `Makefile`, `bin/`, `spec/`, `spec-ee/` are kept; `docs/`, `.git/`, build artifacts are dropped. A host-side pre-flight refuses to proceed if `<path>` does not look Kong-shaped, to avoid silent mismounts.

**Result inside the container.** The container sees a filtered view of `~/code/kong-ee/`. After saving `spec/helpers.lua`, the next `koda run` re-evaluates the worktree and refreshes the assets volume when needed, so the edit is picked up without restarting the Kong container.

---

### Example 3c — `local` remote (kong-ee fails fast)

**Scenario.** A user attempts to drive Kong Enterprise 3.9.1.0 with only a ref, expecting koda to fetch the source like it does for OSS.

**`koda.yaml`:**
```yaml
gateway:
  edition: enterprise
  version: "3.9.1.0"
assets:
  source: local
  ref: release/3.9.1.x
```

**CLI:**
```bash
koda up --edition enterprise --kong-version 3.9.1.0 --assets local@release/3.9.1.x
```

**What koda does.**
1. `ref` set + `path` unset + `edition=enterprise` → remote fallback is **not allowed**.
2. kong-ee is a private repo; codeload requires authentication that koda does not handle.
3. koda errors out immediately with an actionable message:
   ```
   Error: kong-ee assets require a local checkout
          (set --assets-path or KODA_KONG_EE_SOURCE_DIR)
   ```

**Fix.** Supply `--assets-path` pointing at a local kong-ee clone (see Example 3a).

> For reference, the symmetric OSS scenario (`edition: oss` + `ref` only) **does** succeed: koda pulls `https://codeload.github.com/Kong/kong/tar.gz/<ref>` automatically because the OSS repo is public.

---

### Example 3d — `local` auto (path unset, ref unset)

**Scenario.** Local development for Kong Enterprise 3.9.1.0 with the canonical sibling layout — nothing to declare beyond gateway version + edition.

**Layout:**
```
~/code/
├── kong-ee/                      # auto-detect target
│   └── .git/
└── my-plugin/                    # cwd
    └── koda.yaml
```

**`koda.yaml`:**
```yaml
gateway:
  edition: enterprise
  version: "3.9.1.0"
assets:
  source: local
```

**CLI:**
```bash
koda up
```

**What koda does.**
1. `ref` unset + `path` unset → auto mode.
2. Resolve `KODA_KONG_EE_SOURCE_DIR` (unset) → check sibling `../kong-ee/.git` (found).
3. Treat the resolved path as if the user had supplied `--assets-path`; drop into live mode (re-evaluate the worktree on each run and refresh the assets volume when needed — see Example 3b for the mechanism).

**Result inside the container.** `/kong` reflects the state of `~/code/kong-ee/` as of the latest `koda run`.

> **Design note.** Auto mode always picks `live`, never `snapshot`. Rationale: if the user didn't pin a ref, they almost certainly want the worktree they currently have, not a synthetic snapshot of HEAD.

---

## CLI shortcut

Main flag: `--assets <source>[@<ref>]`

| Long form | Sugar |
|---|---|
| `--assets-source registry` | `--assets registry` |
| `--assets-source pongo` | `--assets pongo` |
| `--assets-source pongo --assets-ref master` | `--assets pongo@master` |
| `--assets-source local` | `--assets local` |
| `--assets-source local --assets-ref release/3.9.1.x` | `--assets local@release/3.9.1.x` |
| `--assets-source local --assets-path ../kong-ee` | `--assets local --assets-path ../kong-ee` |
| `--assets-source local --assets-ref X --assets-path Y` | `--assets local@X --assets-path Y` |

Rules:
- `--assets` and `--assets-source` are mutually exclusive (parsing errors when both are present).
- `--assets-path` is always a standalone flag — paths can contain `@`, `:` (Windows drive letters), and other characters that would make a packed locator fragile.
- `--assets-ref` remains independently settable; passing both `--assets foo@x` and `--assets-ref y` is an error.

## `koda.yaml` cheatsheet (Kong Enterprise 3.9.1.0)

```yaml
# 1) Default: nothing to declare beyond gateway
gateway:
  version: "3.9.1.0"
  edition: enterprise
# → pongo at master

# 2) Pinned registry image (offline CI / blessed builds)
gateway: { version: "3.9.1.0", edition: enterprise }
assets:
  source: registry

# 3) Pongo at a specific kong-pongo tag
gateway: { version: "3.9.1.0", edition: enterprise }
assets:
  source: pongo
  ref: 3.9.1.0

# 4) local snapshot (CI single commit)
#    NOTE: koda.yaml does not interpolate env vars today (see Open questions §1).
#    In CI, pass the moving values on the command line instead:
#      koda up --assets local@$GITHUB_SHA --assets-path "$GITHUB_WORKSPACE"
#    The literal example below is just to show shape — replace with real values
#    or omit and rely on the CLI flags.
gateway: { version: "3.9.1.0", edition: enterprise }
assets:
  source: local
  ref: a1b2c3d4e5f6
  path: /home/runner/work/kong-ee/kong-ee

# 5) local live (plugin author hacking on spec helpers)
gateway: { version: "3.9.1.0", edition: enterprise }
assets:
  source: local
  path: ../kong-ee   # or omit and let auto-detection find it

# 6) local auto (sibling layout)
gateway: { version: "3.9.1.0", edition: enterprise }
assets:
  source: local
```

## Open questions

1. **Environment-variable interpolation in `koda.yaml`** — Example 3a shows `ref: ${SHA}`, but the loader does not currently expand env vars. Worth adding? Without it, CI users must pass `--assets-ref` via the command line.
2. **Hard fail vs silent fallback when `local` auto can't find a sibling.** Two choices:
    - **Fail loudly** with `set --assets-path or KODA_KONG_EE_SOURCE_DIR`. Predictable; prevents the "I thought I was testing local kong-ee but it ran pongo" footgun.
    - **Silently fall back to `pongo`.** Friendlier for fresh checkouts, but masks misconfiguration.
    Recommendation: **fail loudly**.
3. **Resync cost in `live` mode.** Because live mode goes through the same Docker-managed assets volume as snapshot/remote, each `koda run` re-evaluates the filtered worktree and refreshes the volume when the selected tree changes. For a kong-ee checkout post-selector that is usually only a few MB and well below the cost of a Kong restart, but on very large worktrees or slow filesystems the refresh could become noticeable. If it does, we can:
    - Hash the selector's output and skip the copy when unchanged (cheap, default-on).
    - Offer an opt-in direct host bind-mount for users who know their Docker daemon is local (e.g. native Linux), falling back to volume-sync on remote/VM daemons. The detection knob would live in `runtime`, not in `assets`.
