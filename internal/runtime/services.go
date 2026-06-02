package runtime

// services.go manages the background infrastructure services that Up() requires:
// PostgreSQL, custom compose services, runtime volume, and migrations.

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strings"
	"time"

	"github.com/docker/docker/api/types/container"
	dockernetwork "github.com/docker/docker/api/types/network"
	dockervolume "github.com/docker/docker/api/types/volume"
	dockerclient "github.com/docker/docker/client"

	"github.com/kong/koda/internal/log"
	"gopkg.in/yaml.v3"
)

func composeProjectName(ns Namespace) string {
	replacer := strings.NewReplacer(".", "-", "/", "-", " ", "-")
	return replacer.Replace(strings.ToLower(ns.Base))
}

func writeCustomComposeFile(ns Namespace, services map[string]any, projectPath string) (string, error) {
	spec, err := customComposeSpec(ns, services, projectPath)
	if err != nil {
		return "", err
	}

	contents, err := yaml.Marshal(spec)
	if err != nil {
		return "", fmt.Errorf("encoding custom compose file: %w", err)
	}

	file, err := os.CreateTemp("", "koda-custom-compose-*.yaml")
	if err != nil {
		return "", fmt.Errorf("creating custom compose file: %w", err)
	}
	defer file.Close()

	if _, err := file.Write(contents); err != nil {
		return "", fmt.Errorf("writing custom compose file: %w", err)
	}
	return file.Name(), nil
}

func customComposeSpec(ns Namespace, services map[string]any, projectPath string) (map[string]any, error) {
	resolvedServices := map[string]any{}
	networks := map[string]any{}
	serviceNames := make([]string, 0, len(services))
	for name := range services {
		serviceNames = append(serviceNames, name)
	}
	sort.Strings(serviceNames)

	for _, serviceName := range serviceNames {
		rawService, ok := services[serviceName].(map[string]any)
		if !ok {
			return nil, fmt.Errorf("services.custom.%s must be a mapping", serviceName)
		}
		service := cloneComposeValue(rawService).(map[string]any)
		normalizedNetworks, err := normalizeComposeServiceNetworks(ns, projectPath, service)
		if err != nil {
			return nil, fmt.Errorf("services.custom.%s.networks: %w", serviceName, err)
		}
		service["networks"] = normalizedNetworks
		registerComposeNetworks(networks, normalizedNetworks)
		resolvedServices[serviceName] = service
	}

	spec := map[string]any{"services": resolvedServices}
	if len(networks) > 0 {
		spec["networks"] = networks
	}
	return spec, nil
}

func normalizeComposeServiceNetworks(ns Namespace, projectPath string, service map[string]any) (any, error) {
	vars := map[string]string{"NETWORK_NAME": ns.NetworkName()}
	raw, ok := service["networks"]
	if !ok || raw == nil {
		return []any{ns.NetworkName()}, nil
	}

	switch typed := raw.(type) {
	case []any:
		out := make([]any, 0, len(typed))
		for _, item := range typed {
			name, ok := item.(string)
			if !ok {
				return nil, fmt.Errorf("network entries must be strings")
			}
			out = append(out, expandCustomServiceValue(projectPath, vars, name))
		}
		return out, nil
	case map[string]any:
		out := make(map[string]any, len(typed))
		for key, value := range typed {
			out[expandCustomServiceValue(projectPath, vars, key)] = value
		}
		return out, nil
	default:
		return nil, fmt.Errorf("must be a list or mapping")
	}
}

func registerComposeNetworks(networks map[string]any, normalized any) {
	add := func(name string) {
		if strings.TrimSpace(name) == "" {
			return
		}
		if _, exists := networks[name]; exists {
			return
		}
		networks[name] = map[string]any{
			"external": true,
			"name":     name,
		}
	}

	switch typed := normalized.(type) {
	case []any:
		for _, item := range typed {
			if name, ok := item.(string); ok {
				add(name)
			}
		}
	case map[string]any:
		for key := range typed {
			add(key)
		}
	}
}

func cloneComposeValue(raw any) any {
	switch typed := raw.(type) {
	case map[string]any:
		out := make(map[string]any, len(typed))
		for key, value := range typed {
			out[key] = cloneComposeValue(value)
		}
		return out
	case []any:
		out := make([]any, len(typed))
		for i, value := range typed {
			out[i] = cloneComposeValue(value)
		}
		return out
	default:
		return raw
	}
}

func expandCustomServiceValue(projectPath string, vars map[string]string, value string) string {
	return os.Expand(value, func(key string) string {
		switch key {
		case "PWD", "KODA_PROJECT":
			return projectPath
		}
		if vars != nil {
			if resolved, ok := vars[key]; ok {
				return resolved
			}
		}
		return os.Getenv(key)
	})
}

// ── PostgreSQL ────────────────────────────────────────────────────────────────

func (x *ServiceExecutor) startPostgres(ctx context.Context) error {
	pgImage := x.kv.PostgresImage()
	name := x.ns.ContainerName("postgres")
	x.removeContainer(ctx, name) //nolint:errcheck

	if err := x.images.pullImage(ctx, pgImage); err != nil {
		return fmt.Errorf("pulling %s: %w", pgImage, err)
	}

	_, err := x.cli.ContainerCreate(ctx,
		&container.Config{
			Image: pgImage,
			Env:   []string{"POSTGRES_USER=kong", "POSTGRES_PASSWORD=kong", "POSTGRES_DB=kong"},
			Healthcheck: &container.HealthConfig{
				Test:     []string{"CMD-SHELL", "pg_isready -U kong -d kong"},
				Interval: 2 * time.Second,
				Timeout:  5 * time.Second,
				Retries:  15,
			},
		},
		&container.HostConfig{NetworkMode: container.NetworkMode(x.ns.NetworkName())},
		// Fixed alias — fixes Issue #259: no dynamic hostname dependency
		&dockernetwork.NetworkingConfig{
			EndpointsConfig: map[string]*dockernetwork.EndpointSettings{
				x.ns.NetworkName(): {Aliases: []string{"postgres"}},
			},
		},
		nil, name,
	)
	if err != nil {
		return err
	}
	return x.cli.ContainerStart(ctx, name, container.StartOptions{})
}

func (x *ServiceExecutor) runMigrations(ctx context.Context, runtimeSpec RuntimeSpec) error {
	cmd := x.kv.Migrations.BootstrapCmd
	if len(cmd) == 0 {
		cmd = []string{"kong", "migrations", "bootstrap"}
	}
	name := x.ns.ContainerName("migrations")
	helperSpec := ResolveMigrationHelperSpec(runtimeSpec)

	resp, err := x.cli.ContainerCreate(ctx, &container.Config{
		Image: helperSpec.KongImage,
		Cmd:   cmd,
		Env:   helperSpec.KongEnv,
		// No User: run as kong to write Kong-owned dirs
	}, &container.HostConfig{
		NetworkMode: helperSpec.NetworkMode,
		Mounts:      helperSpec.Mounts,
	}, nil, nil, name)
	if err != nil {
		return err
	}

	if err := x.cli.ContainerStart(ctx, resp.ID, container.StartOptions{}); err != nil {
		x.cli.ContainerRemove(context.Background(), resp.ID, container.RemoveOptions{Force: true}) //nolint:errcheck
		return err
	}

	statusCh, errCh := x.cli.ContainerWait(ctx, resp.ID, container.WaitConditionNotRunning)
	select {
	case err := <-errCh:
		x.cli.ContainerRemove(context.Background(), resp.ID, container.RemoveOptions{Force: true}) //nolint:errcheck
		return err
	case status := <-statusCh:
		if status.StatusCode != 0 {
			logs := x.fetchContainerLogs(resp.ID)
			x.cli.ContainerRemove(context.Background(), resp.ID, container.RemoveOptions{Force: true}) //nolint:errcheck
			return fmt.Errorf("migrations exited with code %d\n\n── migration output ──\n%s\n── end ──",
				status.StatusCode, logs)
		}
	}
	x.cli.ContainerRemove(context.Background(), resp.ID, container.RemoveOptions{Force: true}) //nolint:errcheck
	return nil
}

// ── Runtime volume ────────────────────────────────────────────────────────────

func (x *VolumeExecutor) runtimeVolumeName() string {
	return x.ns.VolumeName("servroot")
}

func (x *VolumeExecutor) ensureRuntimeVolume(ctx context.Context) error {
	_, err := x.cli.VolumeCreate(ctx, dockervolume.CreateOptions{
		Name: x.runtimeVolumeName(),
		Labels: map[string]string{
			"koda": "true",
			"ns":   x.ns.Base,
		},
	})
	return err
}
func (x *VolumeExecutor) prepareRuntimeVolume(ctx context.Context) error {
	panic("prepareRuntimeVolume requires RuntimeSpec")
}

func (x *VolumeExecutor) prepareRuntimeVolumeSpec(ctx context.Context, runtimeSpec RuntimeSpec) error {
	if err := x.ensureRuntimeVolume(ctx); err != nil {
		return err
	}
	helperSpec := ResolveRuntimeHelperSpec(runtimeSpec)
	return x.services.runRuntimeHelper(ctx, helperSpec, "runtime-init", []string{
		"bash",
		"-c",
		`mkdir -p /kong/servroot/logs /kong/servroot/pids /kong/servroot/sockets && chown -R kong:kong /kong/servroot`,
	})
}

func (x *VolumeExecutor) removeRuntimeVolume(ctx context.Context) error {
	err := x.cli.VolumeRemove(ctx, x.runtimeVolumeName(), true)
	if dockerclient.IsErrNotFound(err) {
		return nil
	}
	return err
}

func (x *VolumeExecutor) clearRuntimeVolume(ctx context.Context) error {
	panic("clearRuntimeVolume requires RuntimeSpec")
}

func (x *VolumeExecutor) clearRuntimeVolumeSpec(ctx context.Context, runtimeSpec RuntimeSpec) error {
	if err := x.removeRuntimeVolume(ctx); err == nil {
		return x.prepareRuntimeVolumeSpec(ctx, runtimeSpec)
	} else {
		log.Debugf("Could not remove runtime volume %s, clearing contents instead: %v", x.runtimeVolumeName(), err)
	}

	if err := x.ensureRuntimeVolume(ctx); err != nil {
		return err
	}
	helperSpec := ResolveRuntimeHelperSpec(runtimeSpec)
	if err := x.services.runRuntimeHelper(ctx, helperSpec, "runtime-cleanup", []string{
		"bash",
		"-c",
		`find /kong/servroot -mindepth 1 -maxdepth 1 -exec rm -rf {} + 2>/dev/null || true`,
	}); err != nil {
		return err
	}
	return x.prepareRuntimeVolumeSpec(ctx, runtimeSpec)
}

func (x *ServiceExecutor) runRuntimeHelper(ctx context.Context, helperSpec RuntimeHelperSpec, name string, cmd []string) error {
	containerName := x.ns.ContainerName(name)
	x.removeContainer(ctx, containerName) //nolint:errcheck
	resp, err := x.cli.ContainerCreate(ctx, &container.Config{
		Image: helperSpec.KongImage,
		User:  "root",
		Cmd:   cmd,
	}, &container.HostConfig{
		Mounts: helperSpec.Mounts,
	}, nil, nil, containerName)
	if err != nil {
		return err
	}
	defer x.cli.ContainerRemove(context.Background(), resp.ID, container.RemoveOptions{Force: true}) //nolint:errcheck

	if err := x.cli.ContainerStart(ctx, resp.ID, container.StartOptions{}); err != nil {
		return err
	}

	statusCh, errCh := x.cli.ContainerWait(ctx, resp.ID, container.WaitConditionNotRunning)
	select {
	case err := <-errCh:
		if err != nil {
			return err
		}
	case status := <-statusCh:
		if status.StatusCode != 0 {
			return fmt.Errorf("%s exited with code %d", name, status.StatusCode)
		}
	}
	return nil
}

// ── Custom compose services ───────────────────────────────────────────────────

func (x *ServiceExecutor) startCustomServices(ctx context.Context, projectPath string) error {
	services := x.cfg.Services.CustomCompose
	if len(services) == 0 {
		return nil
	}

	log.Step("Starting compose custom services (%d)", len(services))
	return x.startComposeCustomServices(ctx, projectPath)
}

func (x *ServiceExecutor) startComposeCustomServices(ctx context.Context, projectPath string) error {
	composeFile, err := writeCustomComposeFile(x.ns, x.cfg.Services.CustomCompose, projectPath)
	if err != nil {
		return err
	}
	defer os.Remove(composeFile)

	cmd := exec.CommandContext(ctx, "docker", "compose", "-f", composeFile, "--project-name", composeProjectName(x.ns), "up", "-d", "--wait")
	cmd.Env = append(os.Environ(),
		"KODA_PROJECT="+projectPath,
		"NETWORK_NAME="+x.ns.NetworkName(),
	)
	output, err := cmd.CombinedOutput()
	trimmed := strings.TrimSpace(string(output))
	if trimmed != "" {
		log.Debugf("docker compose output:\n%s", trimmed)
	}
	if err != nil {
		if trimmed == "" {
			return fmt.Errorf("docker compose up: %w", err)
		}
		return fmt.Errorf("docker compose up: %w\n%s", err, trimmed)
	}
	return nil
}
