// Package sidecar manages external Plugin Server containers (Go/Python/JS).
// Phase 1 MVP: lifecycle skeleton; Go sidecar is stubbed for Phase 3.
package sidecar

import (
	"context"
	"fmt"

	"github.com/docker/docker/api/types/container"
	dockerclient "github.com/docker/docker/client"
	"github.com/kong/koda/internal/config"
	"github.com/kong/koda/internal/log"
)

// Manager handles the lifecycle of all sidecar containers for a test environment.
type Manager struct {
	cli         *dockerclient.Client
	networkName string
	sidecars    []*Sidecar
}

// Sidecar represents one running Plugin Server container.
type Sidecar struct {
	Plugin      config.PluginConfig
	ContainerID string
	SocketPath  string
}

// New creates a Manager for the given Docker network.
func New(cli *dockerclient.Client, networkName string) *Manager {
	return &Manager{cli: cli, networkName: networkName}
}

// StartAll starts a sidecar for each external plugin and returns env vars
// that must be injected into the Kong container.
func (m *Manager) StartAll(ctx context.Context, cfg *config.ProjectConfig, projectPath string) (map[string]string, error) {
	env := map[string]string{}
	external := cfg.ExternalPlugins()
	if len(external) == 0 {
		return env, nil
	}

	log.Step("Starting %d external plugin sidecar(s)", len(external))
	for _, p := range external {
		sc, pluginEnv, err := m.startOne(ctx, p, projectPath)
		if err != nil {
			return nil, fmt.Errorf("starting sidecar for %s: %w", p.Name, err)
		}
		m.sidecars = append(m.sidecars, sc)
		for k, v := range pluginEnv {
			env[k] = v
		}
		log.Success("Sidecar ready: %s (%s)", p.Name, p.Type)
	}
	return env, nil
}

// StopAll removes all sidecar containers.
func (m *Manager) StopAll(ctx context.Context) {
	for _, sc := range m.sidecars {
		if sc.ContainerID != "" {
			m.cli.ContainerRemove(ctx, sc.ContainerID, container.RemoveOptions{Force: true}) //nolint:errcheck
		}
	}
	m.sidecars = nil
}

func (m *Manager) startOne(ctx context.Context, p config.PluginConfig, projectPath string) (*Sidecar, map[string]string, error) {
	switch p.Type {
	case "go":
		return m.startGo(ctx, p, projectPath)
	case "python":
		return m.startPython(p)
	case "javascript":
		return m.startJavaScript(p)
	default:
		return nil, nil, fmt.Errorf("unsupported plugin type %q", p.Type)
	}
}

// startGo is a Phase 3 stub.
func (m *Manager) startGo(_ context.Context, p config.PluginConfig, _ string) (*Sidecar, map[string]string, error) {
	log.Debugf("Go plugin %s: sidecar injection planned for Phase 3", p.Name)
	socketPath := fmt.Sprintf("/tmp/%s.sock", p.Name)
	env := map[string]string{
		"KONG_PLUGIN_SERVER_NAMES": p.Name,
		fmt.Sprintf("KONG_PLUGINSERVER_%s_SOCKET", envKey(p.Name)): socketPath,
	}
	return &Sidecar{Plugin: p, SocketPath: socketPath}, env, nil
}

func (m *Manager) startPython(p config.PluginConfig) (*Sidecar, map[string]string, error) {
	log.Warnf("Python plugin %s: sidecar support planned for Phase 3", p.Name)
	return &Sidecar{Plugin: p}, map[string]string{}, nil
}

func (m *Manager) startJavaScript(p config.PluginConfig) (*Sidecar, map[string]string, error) {
	log.Warnf("JavaScript plugin %s: sidecar support planned for Phase 3", p.Name)
	return &Sidecar{Plugin: p}, map[string]string{}, nil
}

func envKey(name string) string {
	result := ""
	for _, c := range name {
		switch {
		case c == '-' || c == '.':
			result += "_"
		case c >= 'a' && c <= 'z':
			result += string(c - 32)
		default:
			result += string(c)
		}
	}
	return result
}
