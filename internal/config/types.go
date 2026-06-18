// Package config handles loading and validation of koda.yaml.
package config

// ProjectConfig is the top-level structure of koda.yaml.
type ProjectConfig struct {
	Version string `yaml:"version" mapstructure:"version"`
	Project string `yaml:"project" mapstructure:"project"`

	// KodaProject sets the plugin project directory.
	// Equivalent to KODA_PROJECT env var or -C flag.
	// Priority: CLI flag -C > env KODA_PROJECT > koda.yaml > CWD
	KodaProject string `yaml:"koda_project" mapstructure:"koda_project"`

	// KodaVersionsDir sets the path to koda's versions/ directory.
	// Equivalent to KODA_VERSIONS_DIR env var.
	// Priority: env KODA_VERSIONS_DIR > koda.yaml > auto-detect > embedded
	KodaVersionsDir string `yaml:"koda_versions_dir" mapstructure:"koda_versions_dir"`

	// AssetsShortcut is the public koda.yaml surface matching the --assets flag:
	// <source>[@<ref>]. It is normalized into the internal Assets field after
	// loading.
	AssetsShortcut string `yaml:"assets" mapstructure:"assets"`

	// AssetsPath is the public koda.yaml surface matching --assets-path. It is
	// normalized into Assets.Path after loading.
	AssetsPath string `yaml:"assets_path" mapstructure:"assets_path"`

	Gateway       GatewayConfig       `yaml:"gateway"       mapstructure:"gateway"`
	Assets        AssetsConfig        `yaml:"-"             mapstructure:"-"`
	Compatibility CompatibilityConfig `yaml:"compatibility" mapstructure:"compatibility"`
	Matrix        MatrixConfig        `yaml:"matrix"        mapstructure:"matrix"`
	Plugins       []PluginConfig      `yaml:"plugins"       mapstructure:"plugins"`
	Services      ServicesConfig      `yaml:"services"      mapstructure:"services"`
	KongConfig    KongEnvConfig       `yaml:"kong_config"   mapstructure:"kong_config"`
	Test          TestConfig          `yaml:"test"          mapstructure:"test"`
	Runtime       RuntimeConfig       `yaml:"runtime"       mapstructure:"runtime"`
	Output        OutputConfig        `yaml:"output"        mapstructure:"output"`
}

// AssetsConfig declares how to materialize the Kong /kong test-asset tree
// (helpers, fixtures, bin/busted) that koda mounts at runtime.
//
// Use values:
//
//	pongo           — download kong-pongo's kong-versions/<v>/kong/ tree
//	pongo@<ref>     — same, pinned to an explicit pongo branch / tag / commit
//	registry        — extract /kong from kong/kong-test-assets:<kong_version>
//	local           — a Kong source checkout in auto mode (see path/ref matrix)
//	local@<ref>     — local snapshot/remote modes depending on whether path is set
//
// assets_path stays separate because filesystem paths contain characters that
// would make a packed locator ambiguous.
type AssetsConfig struct {
	// Use is the normalized shortcut form parsed from top-level koda.yaml
	// `assets` or the --assets flag. Empty resolves to "pongo" for released
	// versions and to "local" for dev / dev-ee aliases — see
	// runtime.Environment.detectAssetsSource for the full priority list.
	Use string `yaml:"use" mapstructure:"use"`

	// Source is the normalized source parsed from Use.
	Source string `yaml:"-" mapstructure:"-"`

	// Ref is the normalized ref parsed from Use. For pongo it
	// is a kong-pongo branch / tag / commit; for local it is a git ref
	// understood by `git archive` (or a github ref for the OSS codeload
	// fallback).
	Ref string `yaml:"-" mapstructure:"-"`

	// Path points at a local Kong checkout. Ignored for registry / pongo.
	// For local, the edition (oss / enterprise) is taken from gateway.edition;
	// koda picks kong vs kong-ee accordingly when auto-detecting.
	Path string `yaml:"path" mapstructure:"path"`
}

// GatewayConfig describes which Kong to run.
type GatewayConfig struct {
	// Version: 3.7.1 / 3.7.x / 3.x / latest / dev / dev-ee
	Version string `yaml:"version" mapstructure:"version"`

	// Edition: oss or enterprise
	Edition string `yaml:"edition" mapstructure:"edition"`

	// LicensePath: path to a license.json file (enterprise only).
	// Koda reads the file and sets KONG_LICENSE_DATA automatically.
	LicensePath string `yaml:"license_path" mapstructure:"license_path"`

	// LicenseData: inline Kong Enterprise license JSON string.
	// Equivalent to setting KONG_LICENSE_DATA env var.
	// Priority: env KONG_LICENSE_DATA > koda.yaml license_data > license_path
	LicenseData string `yaml:"license_data" mapstructure:"license_data"`

	// Image: override the registry image (skips version registry lookup)
	Image string `yaml:"image" mapstructure:"image"`

	// TargetArch: force a specific CPU arch for cross-arch testing
	// e.g. "amd64" on an Apple Silicon Mac
	TargetArch string `yaml:"target_arch" mapstructure:"target_arch"`
}

// CompatibilityConfig declares the supported Kong version range for matrix tests.
type CompatibilityConfig struct {
	MinVersion string `yaml:"min_version" mapstructure:"min_version"`
	MaxVersion string `yaml:"max_version" mapstructure:"max_version"`
}

// MatrixConfig declares the test matrix dimensions.
type MatrixConfig struct {
	// GatewayVersions: explicit list; empty = inferred from Compatibility + versions/
	GatewayVersions []string `yaml:"gateway_versions" mapstructure:"gateway_versions"`

	// DBStrategies: postgres / cassandra / off
	DBStrategies []string `yaml:"db_strategies" mapstructure:"db_strategies"`

	// Concurrency: max parallel variants (0 = unlimited)
	Concurrency int `yaml:"concurrency" mapstructure:"concurrency"`

	// ContinueOnFailure: keep running other variants if one fails
	ContinueOnFailure bool `yaml:"continue_on_failure" mapstructure:"continue_on_failure"`
}

// PluginConfig declares one plugin to load.
type PluginConfig struct {
	Name string `yaml:"name" mapstructure:"name"`

	// Type: lua / go / python / javascript
	Type string `yaml:"type" mapstructure:"type"`

	// Path: local directory containing the plugin source
	Path string `yaml:"path" mapstructure:"path"`

	// BuildCmd: optional override for the build command (go/py/js types)
	BuildCmd string `yaml:"build_cmd" mapstructure:"build_cmd"`
}

// ServicesConfig declares which backing services to start.
type ServicesConfig struct {
	Postgres      bool           `yaml:"postgres"  mapstructure:"postgres"`
	Redis         bool           `yaml:"redis"     mapstructure:"redis"`
	Cassandra     bool           `yaml:"cassandra" mapstructure:"cassandra"`
	Grpcbin       bool           `yaml:"grpcbin"   mapstructure:"grpcbin"`
	CustomCompose map[string]any `yaml:"-"         mapstructure:"-"`
	// ComposeFiles holds absolute paths to external Docker Compose files loaded
	// via services.compose_files in koda.yaml. Paths are resolved relative to
	// the koda.yaml directory at parse time.
	ComposeFiles []string `yaml:"-" mapstructure:"-"`
}

// KongEnvConfig holds extra environment variables injected into Kong containers.
type KongEnvConfig struct {
	Env           map[string]string `yaml:"env"             mapstructure:"env"`
	ConfFile      string            `yaml:"conf_file"       mapstructure:"conf_file"`
	NginxTemplate string            `yaml:"nginx_template"  mapstructure:"nginx_template"`
}

// TestConfig describes how to run the test suite.
type TestConfig struct {
	SpecDir    string   `yaml:"spec_dir"    mapstructure:"spec_dir"`
	BustedArgs []string `yaml:"busted_args" mapstructure:"busted_args"`
	Timeout    string   `yaml:"timeout"     mapstructure:"timeout"`
}

// RuntimeConfig holds low-level container runtime options.
type RuntimeConfig struct {
	UID           int    `yaml:"uid"            mapstructure:"uid"`
	GID           int    `yaml:"gid"            mapstructure:"gid"`
	HealthTimeout string `yaml:"health_timeout" mapstructure:"health_timeout"`
	CustomCACert  string `yaml:"custom_ca_cert" mapstructure:"custom_ca_cert"`
	Insecure      bool   `yaml:"insecure"       mapstructure:"insecure"`
}

// OutputConfig controls what Koda writes to the terminal and disk.
type OutputConfig struct {
	// Format: pretty / json / ci
	Format       string `yaml:"format"         mapstructure:"format"`
	JUnitPath    string `yaml:"junit_path"     mapstructure:"junit_path"`
	ShowErrorLog bool   `yaml:"show_error_log" mapstructure:"show_error_log"`
	ErrorLogTail int    `yaml:"error_log_tail" mapstructure:"error_log_tail"`
}
