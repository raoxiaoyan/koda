package app

import (
	"context"
	"fmt"
	"strings"

	dockerclient "github.com/docker/docker/client"

	"github.com/kong/koda/internal/builder"
	"github.com/kong/koda/internal/config"
	"github.com/kong/koda/internal/log"
	"github.com/kong/koda/internal/runtime"
	"github.com/kong/koda/internal/trust"
	"github.com/kong/koda/internal/versions"
)

// Context is the application-level handle for one command invocation.
// It combines the immutable ResolvedConfig with runtime infrastructure
// (Docker client, version registry) that cannot be constructed during the
// pure Resolve phase.
//
// Pattern: Application Service (DDD) — orchestrates domain services and
// infrastructure for a single command lifecycle.
type Context struct {
	// Config is the merged, immutable configuration for this invocation.
	Config ResolvedConfig
	// Trust is the fully-computed trust decision (custom CA cert) for this invocation.
	// Produced once by trust.Resolve and consumed by builder and runtime executors.
	Trust trust.TrustResolution
	// ConfigMeta records which koda.yaml fields were found / set explicitly.
	// Consumed by the doctor command for display purposes.
	ConfigMeta config.LoadMetadata

	cli         *dockerclient.Client
	registry    *versions.Registry
	versionsDir string // materialized path (never empty after Setup)
}

// Setup is the main entry-point for all koda commands. It:
//  1. Calls Resolve to merge flags/env/YAML into an immutable ResolvedConfig.
//  2. Creates the Docker client.
//  3. Loads the version registry (embedded or on-disk).
//  4. Materializes the embedded versions tree when no on-disk dir is found.
//  5. Calls normalizeGateway to fill in implied edition / version defaults
//     that require the registry or Docker client to compute.
//
// Pattern: Factory Method — produces a fully-initialized *Context.
func Setup(flags Flags) (*Context, error) {
	rc, rm, err := Resolve(flags)
	if err != nil {
		return nil, err
	}

	cli, err := runtime.NewDockerClient()
	if err != nil {
		return nil, err
	}

	registry, err := versions.LoadRegistry(rc.VersionsDir)
	if err != nil {
		src := rc.VersionsDir
		if src == "" {
			src = "embedded registry"
		}
		return nil, fmt.Errorf("loading version registry from %s: %w", src, err)
	}

	versionsDir, err := versions.EnsureDir(rc.VersionsDir)
	if err != nil {
		return nil, fmt.Errorf("preparing versions directory: %w", err)
	}
	if rc.VersionsDir == "" {
		log.Debugf("Embedded versions materialized at %s", versionsDir)
	}

	if err := normalizeGateway(&rc, rm, registry, cli); err != nil {
		return nil, err
	}

	trustRes, err := trust.Resolve(rc.Trust.CustomCACertPath)
	if err != nil {
		return nil, fmt.Errorf("resolving custom CA certificate: %w", err)
	}

	return &Context{
		Config:      rc,
		Trust:       trustRes,
		ConfigMeta:  rm.configMeta,
		cli:         cli,
		registry:    registry,
		versionsDir: versionsDir,
	}, nil
}

// DockerClient returns the Docker API client.
func (c *Context) DockerClient() *dockerclient.Client {
	return c.cli
}

// Registry returns the Kong version registry.
func (c *Context) Registry() *versions.Registry {
	return c.registry
}

// ResolveVersion looks up the KongVersion for the effective gateway
// configuration. When a custom image is set it probes the image to extract
// the Kong version string.
func (c *Context) ResolveVersion() (*versions.KongVersion, error) {
	rc := c.Config
	if rc.Gateway.Image != "" {
		// Dev aliases already have a known version entry; skip the image probe.
		if rc.Gateway.Version == versions.DevelopmentVersionAlias ||
			rc.Gateway.Version == versions.DevelopmentEEVersionAlias {
			return c.registry.ResolveForEdition(rc.Gateway.Version, rc.Gateway.Edition)
		}
		license := resolveLicenseData(&rc)
		imageVersion, err := builder.ResolveImageVersion(context.Background(), c.cli, rc.Gateway.Image, license)
		if err != nil {
			return nil, fmt.Errorf("reading Kong version from gateway image %s: %w", rc.Gateway.Image, err)
		}
		kv, err := c.registry.ResolveForEdition(imageVersion, rc.Gateway.Edition)
		if err != nil {
			return nil, fmt.Errorf("gateway image %s reports unsupported Kong version %q: %w",
				rc.Gateway.Image, imageVersion, err)
		}
		log.Infof("Custom Kong image %s reports Kong %s", rc.Gateway.Image, imageVersion)
		return kv, nil
	}
	return c.registry.ResolveForEdition(rc.Gateway.Version, rc.Gateway.Edition)
}

// MakeEnvironment constructs a runtime.Environment for the given Kong version.
// It calls ResolveAssets to compute the final assets decision (including dev
// image ref auto-pinning) before passing a pre-computed AssetsResolution to
// the runtime, so the environment executes a spec rather than re-detecting.
//
// The toProjectConfig bridge is still used for fields not yet migrated to specs;
// it will shrink further in PR 4 when RuntimeSpec is introduced.
func (c *Context) MakeEnvironment(ctx context.Context, kv *versions.KongVersion) (*runtime.Environment, error) {
	ns := runtime.NewNamespace(c.Config.ProjectRoot, c.Config.Gateway.Edition, kv.Version)
	cfg := c.toProjectConfig()
	assetsRes, err := c.ResolveAssets(ctx, kv)
	if err != nil {
		return nil, fmt.Errorf("resolving assets: %w", err)
	}
	return runtime.NewEnvironment(c.cli, ns, kv, cfg, c.versionsDir, c.Config.ProjectRoot, c.Trust, assetsRes)
}

// toProjectConfig converts ResolvedConfig back to *config.ProjectConfig for
// the runtime and builder packages that still accept the raw config type.
//
// TEMPORARY: this bridge will be removed in PR 3/4 when runtime.NewEnvironment
// is updated to consume RuntimeSpec.
func (c *Context) toProjectConfig() *config.ProjectConfig {
	rc := c.Config
	cfg := config.DefaultConfig()

	cfg.Gateway.Version = rc.Gateway.Version
	cfg.Gateway.Edition = rc.Gateway.Edition
	cfg.Gateway.Image = rc.Gateway.Image
	cfg.Gateway.LicensePath = rc.Gateway.LicensePath
	cfg.Gateway.LicenseData = rc.Gateway.LicenseData
	cfg.Gateway.TargetArch = rc.Gateway.TargetArch

	// Assets fields omitted: runtime receives AssetsResolution directly via
	// MakeEnvironment and no longer reads cfg.Assets.*.

	// custom_ca_cert: kept for any remaining cfg readers; trust decisions are
	// made via the TrustResolution passed to NewEnvironment.
	cfg.Runtime.CustomCACert = rc.Trust.CustomCACertPath
	cfg.Runtime.Insecure = rc.Trust.Insecure
	cfg.Runtime.UID = rc.Runtime.UID
	cfg.Runtime.GID = rc.Runtime.GID
	cfg.Runtime.HealthTimeout = rc.Runtime.HealthTimeout

	cfg.Test.SpecDir = rc.Test.SpecDir
	cfg.Test.BustedArgs = rc.Test.BustedArgs
	cfg.Test.Timeout = rc.Test.Timeout

	cfg.Compatibility.MinVersion = rc.Compatibility.MinVersion
	cfg.Compatibility.MaxVersion = rc.Compatibility.MaxVersion

	cfg.Matrix.GatewayVersions = rc.Matrix.GatewayVersions
	cfg.Matrix.DBStrategies = rc.Matrix.DBStrategies
	cfg.Matrix.Concurrency = rc.Matrix.Concurrency
	cfg.Matrix.ContinueOnFailure = rc.Matrix.ContinueOnFailure

	cfg.Plugins = rc.Plugins

	cfg.Services.Postgres = rc.Services.Postgres
	cfg.Services.Redis = rc.Services.Redis
	cfg.Services.Cassandra = rc.Services.Cassandra
	cfg.Services.Grpcbin = rc.Services.Grpcbin
	cfg.Services.CustomCompose = rc.Services.CustomCompose

	cfg.KongConfig.Env = rc.KongEnv.Env
	cfg.KongConfig.ConfFile = rc.KongEnv.ConfFile
	cfg.KongConfig.NginxTemplate = rc.KongEnv.NginxTemplate

	cfg.Output.Format = rc.Output.Format
	cfg.Output.JUnitPath = rc.Output.JUnitPath
	cfg.Output.ShowErrorLog = rc.Output.ShowErrorLog
	cfg.Output.ErrorLogTail = rc.Output.ErrorLogTail

	return cfg
}

// LuaPlugins returns only the Lua-type plugins from the resolved config.
func (c *Context) LuaPlugins() []config.PluginConfig {
	var out []config.PluginConfig
	for _, p := range c.Config.Plugins {
		if p.Type == "lua" || p.Type == "" {
			out = append(out, p)
		}
	}
	return out
}

// AllPluginNames returns the comma-separated KONG_PLUGINS value.
func (c *Context) AllPluginNames() string {
	var sb strings.Builder
	sb.WriteString("bundled")
	for _, p := range c.Config.Plugins {
		sb.WriteByte(',')
		sb.WriteString(p.Name)
	}
	return sb.String()
}

// ResolveGatewayLicense returns the effective license string for use in
// operations that need to authenticate with a Kong Enterprise registry or image.
func (c *Context) ResolveGatewayLicense() string {
	return resolveLicenseData(&c.Config)
}

// AssetsEdition maps the resolved gateway edition to the assets.Edition type.
// This avoids a circular import between app and assets packages.
func (c *Context) AssetsEditionString() string {
	return strings.ToLower(strings.TrimSpace(c.Config.Gateway.Edition))
}
