package runtime

import (
	"context"

	"github.com/docker/docker/api/types/mount"

	"github.com/kong/koda/internal/config"
	"github.com/kong/koda/internal/pluginserver"
)

func (e *Environment) externalPlugins() []config.PluginConfig {
	if e.cfg == nil {
		return nil
	}
	return e.cfg.ExternalPlugins()
}

func (e *Environment) pluginServerRegistry() pluginserver.Registry {
	e.pluginRegistryOnce.Do(func() {
		e.pluginRegistry = pluginserver.NewRegistry(pluginserver.NewGoHandler(pluginserver.GoHost{
			PrepareLogVolume: e.preparePluginLogVolume,
			Descriptor:       e.pluginServerDescriptor,
			InspectServerVolume: func(ctx context.Context) (pluginserver.VolumeInfo, bool, error) {
				volume, ok, err := e.inspectPluginServerVolume(ctx)
				return pluginserver.VolumeInfo{Labels: volume.Labels}, ok, err
			},
			SeedServerVolume: func(ctx context.Context, descriptor string, build func(context.Context) error) error {
				return seedPluginServerVolume(ctx, descriptor, e.removePluginServerVolume, e.createPluginServerVolume, build)
			},
			BuildPlugins: func(ctx context.Context, plugins []config.PluginConfig) error {
				return e.buildGoPlugins(ctx, plugins)
			},
			ServerVolumeName: e.pluginServerVolumeName,
			LogVolumeName:    e.pluginLogVolumeName,
			DescriptorLabel:  pluginServerDescriptorLabel,
		}, defaultKongPrefix))
	})
	return e.pluginRegistry
}

func (e *Environment) preparePluginServers(ctx context.Context) error {
	return e.pluginServerRegistry().Prepare(ctx, e.externalPlugins())
}

func (e *Environment) pluginServerSpecs() []pluginserver.Spec {
	return e.pluginServerRegistry().Specs(e.externalPlugins())
}

func (e *Environment) pluginRuntimeMounts() []mount.Mount {
	return e.pluginServerRegistry().RuntimeMounts(e.externalPlugins())
}

func (e *Environment) pluginTailMounts() []mount.Mount {
	return e.pluginServerRegistry().TailMounts(e.externalPlugins())
}
