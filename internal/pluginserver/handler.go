package pluginserver

import (
	"context"
	"fmt"

	"github.com/docker/docker/api/types/mount"

	"github.com/kong/koda/internal/config"
)

// Handler manages one external plugin-server runtime class, such as Go today
// and Python/JavaScript in the future.
type Handler interface {
	Type() string
	Spec(config.PluginConfig) Spec
	Prepare(context.Context, []config.PluginConfig) error
	RuntimeMounts([]config.PluginConfig) []mount.Mount
	TailMounts([]config.PluginConfig) []mount.Mount
}

// Registry groups plugin-server handlers by plugin type and applies them to
// the project's declared external plugins.
type Registry struct {
	handlers map[string]Handler
}

// NewRegistry registers the provided handlers by their Type().
func NewRegistry(handlers ...Handler) Registry {
	byType := make(map[string]Handler, len(handlers))
	for _, handler := range handlers {
		if handler == nil {
			continue
		}
		byType[handler.Type()] = handler
	}
	return Registry{handlers: byType}
}

// Prepare lets each runtime handler materialize any artifacts it needs before
// Kong starts.
func (r Registry) Prepare(ctx context.Context, plugins []config.PluginConfig) error {
	order, grouped := groupPluginsByType(plugins)
	for _, pluginType := range order {
		handler := r.handlers[pluginType]
		if handler == nil {
			return fmt.Errorf("plugin type %q is not supported yet (currently supports Go plugins only)", pluginType)
		}
		if err := handler.Prepare(ctx, grouped[pluginType]); err != nil {
			return err
		}
	}
	return nil
}

// Specs returns plugin-server specs in the same order plugins were declared.
func (r Registry) Specs(plugins []config.PluginConfig) []Spec {
	var specs []Spec
	for _, plugin := range plugins {
		handler := r.handlers[plugin.Type]
		if handler == nil {
			continue
		}
		specs = append(specs, handler.Spec(plugin))
	}
	return specs
}

// RuntimeMounts returns the aggregate runtime mounts for all prepared external
// plugin-server runtimes.
func (r Registry) RuntimeMounts(plugins []config.PluginConfig) []mount.Mount {
	order, grouped := groupPluginsByType(plugins)
	var mounts []mount.Mount
	for _, pluginType := range order {
		handler := r.handlers[pluginType]
		if handler == nil {
			continue
		}
		mounts = append(mounts, handler.RuntimeMounts(grouped[pluginType])...)
	}
	return mounts
}

// TailMounts returns the aggregate tail-time mounts for all external
// plugin-server runtimes.
func (r Registry) TailMounts(plugins []config.PluginConfig) []mount.Mount {
	order, grouped := groupPluginsByType(plugins)
	var mounts []mount.Mount
	for _, pluginType := range order {
		handler := r.handlers[pluginType]
		if handler == nil {
			continue
		}
		mounts = append(mounts, handler.TailMounts(grouped[pluginType])...)
	}
	return mounts
}

func groupPluginsByType(plugins []config.PluginConfig) ([]string, map[string][]config.PluginConfig) {
	grouped := map[string][]config.PluginConfig{}
	var order []string
	for _, plugin := range plugins {
		if _, ok := grouped[plugin.Type]; !ok {
			order = append(order, plugin.Type)
		}
		grouped[plugin.Type] = append(grouped[plugin.Type], plugin)
	}
	return order, grouped
}