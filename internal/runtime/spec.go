package runtime

// RuntimeSpec is the frozen set of inputs consumed by the runtime executor.
// It is produced once by internal/app and passed directly to runtime.NewEnvironment,
// replacing the raw *config.ProjectConfig dependency so the runtime executes a
// spec rather than re-interpreting raw configuration.
type RuntimeSpec struct {
	// BaseImage is the effective Kong base image (pre-resolved from gateway.image
	// or the version registry). Never empty after successful factory construction.
	BaseImage string
	// Edition is the Kong edition: "oss" or "enterprise".
	Edition string

	// LicenseData is the inline Kong Enterprise license JSON.
	LicenseData string
	// LicensePath is the absolute path to a Kong Enterprise license file.
	LicensePath string

	// Postgres indicates whether a PostgreSQL service should be started.
	Postgres bool
	// Redis indicates whether a Redis service should be started.
	Redis bool
	// CustomCompose is the raw Compose service map for user-defined backing services.
	CustomCompose map[string]any
	// ComposeFiles holds absolute paths to external Docker Compose files declared
	// via services.compose_files in koda.yaml. Each file is passed as a -f flag
	// to docker compose alongside any inline CustomCompose services.
	ComposeFiles []string

	// KongEnvOverrides holds user-configured KONG_* environment variable overrides.
	KongEnvOverrides map[string]string
	// KongPlugins is the pre-computed KONG_PLUGINS value (e.g. "bundled,my-plugin").
	// Empty means no user plugins are configured.
	KongPlugins string

	// SpecDir is the path (relative to project root) where busted looks for test specs.
	SpecDir string

	// UID and GID are the host user/group IDs used for volume ownership.
	UID int
	GID int
	// HealthTimeout is the duration string for container health check timeout.
	HealthTimeout string
}
