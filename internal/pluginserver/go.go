package pluginserver

import (
	"context"
	"fmt"
	"os"
	"path"
	"regexp"
	"strings"

	"github.com/docker/docker/api/types/mount"

	"github.com/kong/koda/internal/config"
	"github.com/kong/koda/internal/log"
)

// DefaultGoImage is used when a plugin's go.mod has no parseable go directive.
const DefaultGoImage = "golang:1.22"

// Match the go directive itself. This intentionally does not match a
// toolchain directive such as "toolchain go1.22.3".
var goDirectiveRe = regexp.MustCompile(`(?m)^\s*go\s+(\d+)\.(\d+)(?:\.\d+)?\s*$`)

// VolumeInfo is the subset of volume inspection metadata the Go handler needs.
type VolumeInfo struct {
	Labels map[string]string
}

// GoHost provides the runtime-owned callbacks the Go plugin-server handler
// needs for artifact preparation.
type GoHost struct {
	PrepareLogVolume    func(context.Context) error
	Descriptor          func([]config.PluginConfig) (string, error)
	InspectServerVolume func(context.Context) (VolumeInfo, bool, error)
	SeedServerVolume    func(context.Context, string, func(context.Context) error) error
	BuildPlugins        func(context.Context, []config.PluginConfig) error
	ServerVolumeName    func() string
	LogVolumeName       func() string
	DescriptorLabel     string
}

type goHandler struct {
	host   GoHost
	prefix string
}

// NewGoHandler returns the plugin-server handler for Go plugins.
func NewGoHandler(host GoHost, prefix string) Handler {
	return &goHandler{host: host, prefix: prefix}
}

func (h *goHandler) Type() string {
	return "go"
}

func (h *goHandler) Spec(plugin config.PluginConfig) Spec {
	bin := BinDir + "/" + plugin.Name
	return Spec{
		Name:     plugin.Name,
		StartCmd: GoStartCmd(bin, h.prefix),
		QueryCmd: GoQueryCmd(bin, h.prefix),
		Socket:   h.prefix + "/" + plugin.Name + ".socket",
	}
}

func (h *goHandler) Prepare(ctx context.Context, plugins []config.PluginConfig) error {
	if len(plugins) == 0 {
		return nil
	}
	if err := h.host.PrepareLogVolume(ctx); err != nil {
		return fmt.Errorf("preparing plugin log volume: %w", err)
	}

	descriptor, err := h.host.Descriptor(plugins)
	if err != nil {
		return err
	}
	if existing, ok, err := h.host.InspectServerVolume(ctx); err == nil && ok &&
		existing.Labels[h.host.DescriptorLabel] == descriptor {
		log.Debugf("plugin-server volume %s already in sync (descriptor=%s)", h.host.ServerVolumeName(), descriptor)
		return nil
	}

	log.Step("Building %d Go plugin server(s)", len(plugins))
	return h.host.SeedServerVolume(ctx, descriptor, func(ctx context.Context) error {
		return h.host.BuildPlugins(ctx, plugins)
	})
}

func (h *goHandler) RuntimeMounts(plugins []config.PluginConfig) []mount.Mount {
	if len(plugins) == 0 {
		return nil
	}
	return []mount.Mount{{
		Type:     mount.TypeVolume,
		Source:   h.host.ServerVolumeName(),
		Target:   BinDir,
		ReadOnly: true,
	}, {
		Type:   mount.TypeVolume,
		Source: h.host.LogVolumeName(),
		Target: LogDir,
	}}
}

func (h *goHandler) TailMounts(plugins []config.PluginConfig) []mount.Mount {
	if len(plugins) == 0 {
		return nil
	}
	return []mount.Mount{{
		Type:   mount.TypeVolume,
		Source: h.host.LogVolumeName(),
		Target: LogDir,
	}}
}

// GoImageFromGoMod reads the go directive from goModPath and returns the
// matching golang Docker image, falling back to DefaultGoImage.
func GoImageFromGoMod(goModPath string) string {
	data, err := os.ReadFile(goModPath)
	if err != nil {
		return DefaultGoImage
	}
	m := goDirectiveRe.FindSubmatch(data)
	if m == nil {
		return DefaultGoImage
	}
	return fmt.Sprintf("golang:%s.%s", m[1], m[2])
}

// GoBuildArgs returns the build command for a Go plugin build container.
func GoBuildArgs(plugin config.PluginConfig, goarch, outPath string) []string {
	if strings.TrimSpace(plugin.BuildCmd) != "" {
		script := fmt.Sprintf(
			"export KODA_PLUGIN_OUTPUT=%s GOOS=linux GOARCH=%s CGO_ENABLED=0 && cd /src && %s",
			shellQuote(outPath), goarch, plugin.BuildCmd,
		)
		return []string{"sh", "-c", script}
	}
	script := fmt.Sprintf(
		"cd /src && CGO_ENABLED=0 GOOS=linux GOARCH=%s go build -o %s .",
		goarch, shellQuote(outPath),
	)
	return []string{"sh", "-c", script}
}

// GoStartCmd returns the plugin server start command for a built Go plugin.
func GoStartCmd(bin, prefix string) string {
	name := path.Base(bin)
	errorLogPath := path.Join(prefix, "logs", "error.log")
	persistentLogPath := LogPath(name)
	script := fmt.Sprintf("mkdir -p %s && status_file=$(mktemp) && { %s -kong-prefix %s 2>&1; printf '%%s' $? >\"$status_file\"; } | tee -a %s %s >/dev/null; status=$(cat \"$status_file\"); rm -f \"$status_file\"; exit \"$status\"",
		shellQuote(LogDir),
		shellQuote(bin),
		shellQuote(prefix),
		shellQuote(errorLogPath),
		shellQuote(persistentLogPath),
	)
	return "/bin/sh -c " + shellQuote(script)
}

// GoQueryCmd returns the plugin server query command for a built Go plugin.
func GoQueryCmd(bin, prefix string) string {
	return bin + " -kong-prefix " + prefix + " -dump"
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
