// Package app is the application service layer.
//
// It owns the single configuration merge pass (CLI flags > env vars > koda.yaml
// > built-in defaults) and exposes the result as an immutable ResolvedConfig.
// Downstream packages (runtime, builder, assets) must not re-read flags, env
// vars, or raw YAML — they consume the already-resolved types from this package.
//
// Layered architecture:
//
//	cmd/koda        ← Presentation (flag wiring, exit codes)
//	internal/app    ← Application service (resolve, plan, orchestrate)
//	internal/trust  ← Domain service (CA cert decisions)    [PR 2]
//	internal/assets ← Domain service (assets decisions)     [PR 3]
//	internal/runtime ← Infrastructure (Docker I/O)
//	internal/builder ← Infrastructure (Docker build)
package app

import "github.com/kong/koda/internal/config"

// ResolvedConfig is the single source of truth produced by merging CLI flags,
// environment variables, and koda.yaml. It is constructed once per command
// invocation and treated as immutable thereafter.
//
// Pattern: Value Object (DDD) — compared by value, carries no identity.
//
// Rules:
//   - All filesystem paths are absolute.
//   - All deprecated aliases are unified here.
//   - CLI / env / YAML priority ordering terminates here.
type ResolvedConfig struct {
	ProjectRoot string // absolute path to the plugin project root
	ConfigFile  string // absolute path to koda.yaml; empty when not found

	Gateway       GatewayInput
	Assets        AssetsInput
	Trust         TrustInput
	Runtime       RuntimeInput
	Test          TestInput
	Compatibility CompatibilityInput
	Matrix        MatrixInput
	Plugins       []config.PluginConfig
	Services      ServicesInput
	KongEnv       KongEnvInput
	Output        OutputInput

	// VersionsDir is the raw configured path to koda's versions/ directory.
	// Empty means "use embedded registry". Context.versionsDir holds the
	// materialized path after versions.EnsureDir.
	VersionsDir string

	// DockerHost is the effective DOCKER_HOST value (for display in doctor).
	DockerHost string
}

// GatewayInput is the resolved gateway configuration after merging all sources.
type GatewayInput struct {
	Version     string // resolved Kong version spec e.g. "3.9.0", "dev", "dev-ee"
	Edition     string // "oss" or "enterprise"
	Image       string // custom base image; empty when using version registry
	LicensePath string // absolute path to license file; empty when unused
	LicenseData string // inline license JSON; empty when unused
	TargetArch  string // e.g. "amd64"; empty = native
}

// AssetsInput is the resolved assets configuration.
type AssetsInput struct {
	Source string // "registry" | "pongo" | "local" | "" (runtime picks default)
	Ref    string // git ref for pongo or local-snapshot mode
	Path   string // absolute path to a local Kong checkout; "" when unused
}

// TrustInput is the resolved trust / custom-CA configuration.
// It serves as the foundation for TrustResolution in PR 2.
type TrustInput struct {
	// CustomCACertPath is the absolute, validated path to the PEM file.
	// Empty when no custom CA is configured.
	CustomCACertPath string
	Insecure         bool
}

// RuntimeInput is the resolved container runtime configuration.
type RuntimeInput struct {
	UID           int
	GID           int
	HealthTimeout string
}

// TestInput is the resolved test-runner configuration.
type TestInput struct {
	SpecDir    string
	BustedArgs []string
	Timeout    string
}

// CompatibilityInput is the resolved version-range for matrix testing.
type CompatibilityInput struct {
	MinVersion string
	MaxVersion string
}

// MatrixInput is the resolved matrix configuration.
type MatrixInput struct {
	GatewayVersions   []string
	DBStrategies      []string
	Concurrency       int
	ContinueOnFailure bool
}

// ServicesInput is the resolved backing-services configuration.
type ServicesInput struct {
	Postgres      bool
	Redis         bool
	Cassandra     bool
	Grpcbin       bool
	CustomCompose map[string]any
	ComposeFiles  []string
}

// KongEnvInput holds extra Kong environment variables and config file paths.
type KongEnvInput struct {
	Env           map[string]string
	ConfFile      string
	NginxTemplate string
}

// OutputInput is the resolved terminal / file output configuration.
type OutputInput struct {
	Format       string
	JUnitPath    string
	ShowErrorLog bool
	ErrorLogTail int
}
