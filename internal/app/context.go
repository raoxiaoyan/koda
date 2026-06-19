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
func (c *Context) MakeEnvironment(ctx context.Context, kv *versions.KongVersion) (*runtime.Environment, error) {
	ns := runtime.NewNamespace(c.Config.ProjectRoot, c.Config.Gateway.Edition, kv.Version)
	spec := c.buildRuntimeSpec(kv)
	assetsRes, err := c.ResolveAssets(ctx, kv)
	if err != nil {
		return nil, fmt.Errorf("resolving assets: %w", err)
	}
	return runtime.NewEnvironment(c.cli, ns, kv, spec, c.versionsDir, c.Config.ProjectRoot, c.Trust, assetsRes)
}

// buildRuntimeSpec assembles a RuntimeSpec from the resolved config and the
// Kong version, pre-computing all fields the runtime executor needs so it
// does not re-interpret raw configuration.
func (c *Context) buildRuntimeSpec(kv *versions.KongVersion) runtime.RuntimeSpec {
	rc := c.Config

	baseImage := rc.Gateway.Image
	if baseImage == "" {
		baseImage = kv.ImageRef(rc.Gateway.Edition)
	}

	kongPlugins := ""
	if len(rc.Plugins) > 0 {
		kongPlugins = c.AllPluginNames()
	}

	return runtime.RuntimeSpec{
		BaseImage:        baseImage,
		Edition:          rc.Gateway.Edition,
		LicenseData:      rc.Gateway.LicenseData,
		LicensePath:      rc.Gateway.LicensePath,
		Postgres:         rc.Services.Postgres,
		Redis:            rc.Services.Redis,
		CustomCompose:    rc.Services.CustomCompose,
		ComposeFiles:     rc.Services.ComposeFiles,
		KongEnvOverrides: rc.KongEnv.Env,
		KongPlugins:      kongPlugins,
		SpecDir:          rc.Test.SpecDir,
		UID:              rc.Runtime.UID,
		GID:              rc.Runtime.GID,
		HealthTimeout:    rc.Runtime.HealthTimeout,
	}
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
