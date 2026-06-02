package app

import (
	"context"
	"fmt"

	dockerclient "github.com/docker/docker/client"

	"github.com/kong/koda/internal/builder"
	"github.com/kong/koda/internal/config"
	"github.com/kong/koda/internal/log"
	"github.com/kong/koda/internal/runtime"
	"github.com/kong/koda/internal/versions"
)

type CommandContext struct {
	Docker      *dockerclient.Client
	Config      *config.ProjectConfig
	Resolved    *ResolvedConfig
	ConfigMeta  config.LoadMetadata
	Registry    *versions.Registry
	ProjectPath string
	VersionsDir string
}

func SetupCommandContext(in ResolveInput) (*CommandContext, error) {
	resolved, err := ResolveConfig(in)
	if err != nil {
		return nil, err
	}

	registry, err := versions.LoadRegistry(resolved.VersionsDir)
	if err != nil {
		source := resolved.VersionsDir
		if source == "" {
			source = "embedded registry"
		}
		return nil, fmt.Errorf("loading version registry from %s: %w", source, err)
	}

	runtimeVersionsDir, err := versions.EnsureDir(resolved.VersionsDir)
	if err != nil {
		return nil, fmt.Errorf("preparing versions directory: %w", err)
	}
	if resolved.VersionsDir == "" {
		log.Debugf("Embedded versions materialized at %s", runtimeVersionsDir)
	}

	cli, err := runtime.NewDockerClient()
	if err != nil {
		return nil, err
	}

	if err := NormalizeGatewayConfig(GatewayNormalizeInput{
		FlagKongVersion: in.FlagKongVersion,
		FlagEdition:     in.FlagEdition,
		FlagKongImage:   in.FlagKongImage,
		EnvKongImage:    in.EnvKongImage,
		Config:          resolved.Config,
		Meta:            resolved.ConfigMeta,
		Registry:        registry,
		Docker:          cli,
	}); err != nil {
		return nil, err
	}

	return &CommandContext{
		Docker:      cli,
		Config:      resolved.Config,
		Resolved:    resolved,
		ConfigMeta:  resolved.ConfigMeta,
		Registry:    registry,
		ProjectPath: resolved.ProjectPath,
		VersionsDir: runtimeVersionsDir,
	}, nil
}

func (c *CommandContext) ResolveVersion() (*versions.KongVersion, error) {
	if c.Config.Gateway.Image != "" {
		if c.Config.Gateway.Version == versions.DevelopmentVersionAlias || c.Config.Gateway.Version == versions.DevelopmentEEVersionAlias {
			return c.Registry.ResolveForEdition(c.Config.Gateway.Version, c.Config.Gateway.Edition)
		}

		imageVersion, err := builder.ResolveImageVersion(context.Background(), c.Docker, c.Config.Gateway.Image, ResolveGatewayLicense(c.Config))
		if err != nil {
			return nil, fmt.Errorf("reading Kong version from gateway image %s: %w", c.Config.Gateway.Image, err)
		}
		kv, err := c.Registry.ResolveForEdition(imageVersion, c.Config.Gateway.Edition)
		if err != nil {
			return nil, fmt.Errorf("gateway image %s reports unsupported Kong version %q: %w", c.Config.Gateway.Image, imageVersion, err)
		}
		log.Infof("Custom Kong image %s reports Kong %s", c.Config.Gateway.Image, imageVersion)
		return kv, nil
	}
	return c.Registry.ResolveForEdition(c.Config.Gateway.Version, c.Config.Gateway.Edition)
}

func (c *CommandContext) RuntimeEnvironment(kv *versions.KongVersion) (*runtime.Environment, error) {
	return runtime.NewEnvironment(
		c.Docker,
		runtime.NewNamespace(c.ProjectPath, c.Config.Gateway.Edition, kv.Version),
		kv,
		c.Config,
		c.VersionsDir,
		c.ProjectPath,
	)
}

func (c *CommandContext) ResolveRuntimeEnvironment() (*versions.KongVersion, *runtime.Environment, error) {
	kv, err := c.ResolveVersion()
	if err != nil {
		return nil, nil, err
	}
	env, err := c.RuntimeEnvironment(kv)
	if err != nil {
		return nil, nil, err
	}
	return kv, env, nil
}
