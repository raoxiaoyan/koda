# Command Resolution And Execution Architecture

Status: **Draft, for review**
Owner: @raoxiaoyan
Last updated: 2026-06-02

## Goal

Restructure koda around a single decision pipeline:

1. resolve user intent once
2. derive stable resource decisions once
3. execute command-specific steps without re-deciding configuration

This design replaces the current pattern where `cmd/koda`, `internal/runtime`, `internal/builder`, and `koda doctor` each reinterpret overlapping parts of the same config.

## Why this change

The current refactor improved some local areas, especially assets detection, but the overall flow still has four structural problems:

1. the same inputs are interpreted multiple times in different packages
2. `runtime.Environment` still owns too many unrelated concerns
3. `internal/cacert` affects build identity and runtime behavior, but is modeled as a low-level runtime option
4. large file splits have started before the owning abstractions are stable, which is how partially-migrated surfaces such as plugin server support ended up in a broken state

The design below fixes the decision boundaries first. File and package extraction should follow those boundaries, not lead them.

## Naming rules

Do not use `Plan` as the default suffix.

Use the following vocabulary consistently:

| Suffix | Meaning | Example |
|---|---|---|
| `ResolvedConfig` | fully merged user input; no side effects | `ResolvedConfig` |
| `Resolution` | decision result for one resource axis | `AssetsResolution`, `TrustResolution` |
| `Spec` | frozen execution input consumed by one executor | `ImageSpec`, `RuntimeSpec` |
| `ExecutionPlan` | ordered steps for one command | `RunExecutionPlan`, `BuildExecutionPlan` |

`Plan` is reserved for top-level command orchestration objects only.

## Core principles

1. Resolve once. No package after `resolve` may reinterpret flags, env vars, or raw YAML.
2. Separate decisions from effects. `Resolution` objects are pure data; executors perform I/O.
3. Keep `internal/cacert` as a primitive package, not an orchestration owner.
4. Make `doctor` show the same decisions that `build` and `run` will execute.
5. Prefer narrow executors over a large stateful `Environment` god object.

## Target pipeline

```mermaid
flowchart LR
  CLI[CLI flags] --> R[Resolve]
  ENV[Environment variables] --> R
  YAML[koda.yaml] --> R

  R --> RC[ResolvedConfig]
  RC --> AD[AssetsResolution]
  RC --> TD[TrustResolution]
  RC --> IS[ImageSpec]
  RC --> RS[RuntimeSpec]

  AD --> BP[BuildExecutionPlan]
  TD --> BP
  IS --> BP

  AD --> RP[RunExecutionPlan]
  TD --> RP
  IS --> RP
  RS --> RP

  BP --> B[builder executor]
  RP --> X[runtime executor]
  RC --> D[doctor reporter]
  AD --> D
  TD --> D
  IS --> D
  RS --> D
```

## Package layout

### `cmd/koda`

Responsibilities:

- define cobra commands and flags
- call one app-layer entrypoint per command
- map returned errors to exit codes and terminal output

Must not:

- decide assets source
- decide custom CA behavior
- assemble docker mounts directly
- implement matrix orchestration logic

### `internal/app`

Responsibilities:

- merge CLI, env, YAML, and built-in defaults into `ResolvedConfig`
- build command-specific `ExecutionPlan` objects
- expose command entrypoints such as `PrepareBuild`, `PrepareRun`, `PrepareDoctor`

Suggested internal files:

- `resolve.go`
- `gateway.go`
- `build.go`
- `run.go`
- `doctor.go`
- `matrix.go`

### `internal/assets`

Responsibilities:

- own `AssetsResolution`
- own provider implementations and materialization
- expose a pure resolver and a pure validator

Must not:

- inspect runtime state outside declared resolver inputs
- mutate config
- log as a side effect of deciding

### `internal/cacert`

Responsibilities:

- PEM validation
- digest calculation
- constants for mount paths, labels, and build args

Must not:

- decide whether build/runtime injection should happen
- read app config directly
- mutate config paths

### `internal/trust`

Responsibilities:

- own `TrustResolution`
- adapt `internal/cacert` primitives into build-facing and runtime-facing decisions
- validate compatibility between input config and trust injection

This package is the orchestration home for custom CA behavior.

### `internal/builder`

Responsibilities:

- consume `ImageSpec`
- build or reuse the test image
- compare image identity metadata such as custom CA digest labels

Must not:

- resolve custom CA config from raw strings beyond what is embedded in `ImageSpec`
- re-read project configuration for assets or runtime options

### `internal/runtime`

Responsibilities:

- consume `RuntimeSpec`
- execute start/stop/test/shell/tail operations
- manage containers, volumes, and networks

Must not:

- reinterpret flags or raw config
- decide assets mode from `path` and `ref`
- resolve custom CA from raw config strings

### `internal/matrix`

Responsibilities:

- expand matrix versions
- manage concurrency
- aggregate results
- return a structured summary to `cmd/koda`

## Core data model

### `ResolvedConfig`

`ResolvedConfig` is the only merged configuration object. It is immutable after construction.

```go
type ResolvedConfig struct {
	ProjectRoot string
	ConfigFile  string

	Gateway GatewayInput
	Assets  AssetsInput
	Trust   TrustInput
	Runtime RuntimeInput
	Test    TestInput
	Matrix  MatrixInput
	Plugins PluginInput
	Output  OutputInput

	VersionsDir string
	DockerHost  string
}
```

Rules:

- paths are normalized to absolute paths during resolve
- deprecated aliases are normalized here
- raw CLI/env/YAML precedence ends here

### `AssetsResolution`

```go
type AssetsResolution struct {
	Source       assets.Source
	Mode         assets.LocalMode
	KongVersion  string
	Ref          string
	Path         string
	AutoDetected bool
	Reason       string
}
```

Rules:

- this object contains the final effective assets decision
- runtime does not alter it
- doctor prints it directly

### `TrustResolution`

```go
type TrustResolution struct {
	Enabled      bool
	ResolvedPath string
	Digest       string

	Build BuildTrustSpec
	Run   RuntimeTrustSpec

	Reason string
}

type BuildTrustSpec struct {
	ContextPath string
	StagePath   string
	BuildArgs   map[string]string
	Labels      map[string]string
}

type RuntimeTrustSpec struct {
	MountPath string
	Env       map[string]string
}
```

Rules:

- `internal/cacert` still validates and hashes the PEM
- `internal/trust` owns whether build and runtime injection are enabled
- runtime and builder consume only the derived specs

### `ImageSpec`

```go
type ImageSpec struct {
	BaseImage       string
	ResolvedVersion string
	Edition         string
	TestImage       string
	DockerfilePath  string
	Trust           BuildTrustSpec
}
```

Rules:

- image reuse identity includes custom CA digest
- build executor must not re-resolve trust from config

### `RuntimeSpec`

```go
type RuntimeSpec struct {
	Namespace Namespace
	ProjectRoot string

	Assets AssetsResolution
	Trust  RuntimeTrustSpec

	KongEnv    map[string]string
	Mounts     []MountSpec
	Volumes    []VolumeSpec
	Services   []ServiceSpec
	Operations RuntimeOperationsSpec
}
```

Rules:

- runtime can derive container API structs from this spec
- runtime does not inspect raw config to decide mounts or env

## Command plans

### `BuildExecutionPlan`

```go
type BuildExecutionPlan struct {
	Config ResolvedConfig
	Image  ImageSpec
	Trust  TrustResolution
	Checks []BuildCheck
}
```

This plan is intentionally small. `koda build` does not need runtime volume orchestration.

### `RunExecutionPlan`

```go
type RunExecutionPlan struct {
	Config  ResolvedConfig
	Assets  AssetsResolution
	Trust   TrustResolution
	Image   ImageSpec
	Runtime RuntimeSpec
	Checks  []RunCheck
}
```

This is the main orchestration object. `up`, `run`, `shell`, and `tail` should all be reducible to subsets of this plan or variants with fewer operations enabled.

### `DoctorExecutionPlan`

```go
type DoctorExecutionPlan struct {
	Config  ResolvedConfig
	Assets  AssetsResolution
	Trust   TrustResolution
	Image   ImageSpec
	Runtime RuntimeSpec
	Checks  []DoctorCheck
}
```

`doctor` must report the same effective decisions that `build` and `run` would use.

## Custom CA design

Custom CA handling should move from `runtime.RuntimeConfig.CustomCACert` toward a first-class trust surface.

Target user-facing model:

```yaml
trust:
  custom_ca_cert: ./certs/internal-root.pem
```

Migration policy:

1. support `runtime.custom_ca_cert` as a deprecated alias
2. normalize both inputs into `ResolvedConfig.Trust`
3. log deprecation in `doctor` and command execution paths
4. remove the old field only after a dedicated compatibility window

Why this matters:

- the value changes image identity through build args and labels
- the value changes runtime mounts and environment variables
- it is not a narrow runtime-only concern

## Assets design

Assets remain in `internal/assets`, but the resolution contract changes slightly.

Current direction to keep:

- explicit `DetectInput` / `DetectResult`
- local mode matrix
- sibling checkout auto-detection

Required tightening:

1. move all effective `ref` and `path` completion into the resolver layer
2. make `AssetsResolution` contain the final executable values
3. keep `buildLocalProvider` as an executor adapter, not a second decision maker

That means the dev alias auto-pin logic should no longer silently convert partial state inside runtime. The resolution layer should produce the pinned outcome explicitly.

## Runtime decomposition

`runtime.Environment` should shrink into a thin executor facade over narrower services.

Suggested internal services:

- `NetworkExecutor`
- `VolumeExecutor`
- `ServiceExecutor`
- `ImageExecutor`
- `OperationExecutor`

Example:

- `prepare runtime volume` belongs to `VolumeExecutor`
- `start postgres` belongs to `ServiceExecutor`
- `run busted` belongs to `OperationExecutor`

`Environment` may remain as a compatibility wrapper during migration, but it should delegate to these components rather than continue growing.

## Matrix decomposition

Move matrix orchestration out of `cmd/koda/run.go` into `internal/matrix`.

Target API shape:

```go
type Runner interface {
	RunVersion(ctx context.Context, version string) (Result, error)
}

type Coordinator struct {
	Concurrency int
	Runner      Runner
}
```

Responsibilities that must leave cobra command code:

- version expansion from compatibility range
- concurrency limiting
- prefixed result aggregation
- exit code decision

## Migration sequence

### Phase 0: stop the bleeding

- restore compile health for plugin server and current runtime splits
- avoid new abstraction moves until the build is green

### Phase 1: introduce `ResolvedConfig`

- centralize CLI/env/YAML merging in `internal/app`
- normalize project path, versions dir, gateway defaults, assets shortcut, and trust input
- remove config mutation from runtime

### Phase 2: introduce `TrustResolution`

- add `internal/trust`
- move custom CA orchestration out of runtime and builder entrypoints
- keep `internal/cacert` as the primitive layer

### Phase 3: introduce `AssetsResolution`

- keep provider implementations in `internal/assets`
- move all effective path/ref completion into resolution
- change runtime to consume a completed resolution object

### Phase 4: introduce `ImageSpec` and `RuntimeSpec`

- make builder consume `ImageSpec`
- make runtime consume `RuntimeSpec`
- stop passing raw config into low-level executors when only derived specs are needed

### Phase 5: move command orchestration into `ExecutionPlan`

- add build/run/doctor execution plans
- make cobra command handlers thin wrappers

### Phase 6: extract matrix and shrink `Environment`

- move matrix logic into `internal/matrix`
- replace direct `Environment` orchestration with narrow executors

## Testing strategy

Each phase should add tests at the new abstraction boundary.

1. `ResolvedConfig` tests for precedence and path normalization
2. `TrustResolution` tests for deprecated alias normalization, PEM validation, digest propagation, and runtime/build spec generation
3. `AssetsResolution` tests for explicit and implicit source selection, including dev alias pinning
4. `ImageSpec` tests for rebuild identity when custom CA changes
5. `RuntimeSpec` tests for mount/env/service assembly
6. `ExecutionPlan` tests for command-specific step selection
7. `internal/matrix` tests for concurrency and summary behavior

## Non-goals

- introducing a generic workflow framework
- changing user-visible assets semantics in the same phase as the architecture move
- redesigning plugin server behavior before compile health is restored
- removing compatibility aliases immediately

## First files to touch

In order:

1. `cmd/koda/main.go` -> begin extracting `ResolvedConfig` creation into `internal/app`
2. `internal/runtime/config.go` -> stop mutating config and consuming raw custom CA strings
3. `internal/builder/builder.go` -> switch to `ImageSpec` / build trust spec input
4. `internal/assets/detect.go` and `internal/runtime/assets.go` -> converge on one final `AssetsResolution`
5. `cmd/koda/run.go` -> remove matrix orchestration into `internal/matrix`

## Success criteria

The refactor is complete when all of the following are true:

1. `build`, `run`, and `doctor` share the same effective assets and custom CA decisions
2. builder and runtime execute specs instead of re-reading config
3. `runtime.Environment` no longer owns all orchestration logic directly
4. matrix behavior is testable outside cobra commands
5. adding a new resource axis requires a new `Resolution` or `Spec`, not another round of duplicated setup logic