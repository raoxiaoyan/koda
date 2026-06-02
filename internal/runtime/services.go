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

	dockernetwork "github.com/docker/docker/api/types/network"
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/mount"
	dockervolume "github.com/docker/docker/api/types/volume"
	dockerclient "github.com/docker/docker/client"

	"github.com/kong/koda/internal/log"
	"gopkg.in/yaml.v3"
)

// ── PostgreSQL ────────────────────────────────────────────────────────────────

func (e *Environment) startPostgres(ctx context.Context) error {
	pgImage := e.kv.PostgresImage()
	name := e.ns.ContainerName("postgres")
	e.removeContainer(ctx, name) //nolint:errcheck

	if err := e.pullImage(ctx, pgImage); err != nil {
		return fmt.Errorf("pulling %s: %w", pgImage, err)
	}

	_, err := e.cli.ContainerCreate(ctx,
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
		&container.HostConfig{NetworkMode: container.NetworkMode(e.ns.NetworkName())},
		// Fixed alias — fixes Issue #259: no dynamic hostname dependency
		&dockernetwork.NetworkingConfig{
			EndpointsConfig: map[string]*dockernetwork.EndpointSettings{
				e.ns.NetworkName(): {Aliases: []string{"postgres"}},
			},
		},
		nil, name,
	)
	if err != nil {
		return err
	}
	return e.cli.ContainerStart(ctx, name, container.StartOptions{})
}

func (e *Environment) runMigrations(ctx context.Context) error {
	cmd := e.kv.Migrations.BootstrapCmd
	if len(cmd) == 0 {
		cmd = []string{"kong", "migrations", "bootstrap"}
	}
	name := e.ns.ContainerName("migrations")
	kongImage := e.kongImage()

	resp, err := e.cli.ContainerCreate(ctx, &container.Config{
		Image: kongImage,
		Cmd:   cmd,
		Env:   e.buildKongEnv(nil),
		// No User: run as kong to write Kong-owned dirs
	}, &container.HostConfig{
		NetworkMode: container.NetworkMode(e.ns.NetworkName()),
		// Mount the servroot volume so Kong has a writable /kong/servroot
		// regardless of how /kong is owned in the image layer.
		Mounts: []mount.Mount{{
			Type:   mount.TypeVolume,
			Source: e.runtimeVolumeName(),
			Target: defaultKongPrefix,
		}},
	}, nil, nil, name)
	if err != nil {
		return err
	}

	if err := e.cli.ContainerStart(ctx, resp.ID, container.StartOptions{}); err != nil {
		e.cli.ContainerRemove(context.Background(), resp.ID, container.RemoveOptions{Force: true}) //nolint:errcheck
		return err
	}

	statusCh, errCh := e.cli.ContainerWait(ctx, resp.ID, container.WaitConditionNotRunning)
	select {
	case err := <-errCh:
		e.cli.ContainerRemove(context.Background(), resp.ID, container.RemoveOptions{Force: true}) //nolint:errcheck
		return err
	case status := <-statusCh:
		if status.StatusCode != 0 {
			logs := e.fetchContainerLogs(resp.ID)
			e.cli.ContainerRemove(context.Background(), resp.ID, container.RemoveOptions{Force: true}) //nolint:errcheck
			return fmt.Errorf("migrations exited with code %d\n\n── migration output ──\n%s\n── end ──",
				status.StatusCode, logs)
		}
	}
	e.cli.ContainerRemove(context.Background(), resp.ID, container.RemoveOptions{Force: true}) //nolint:errcheck
	return nil
}

// ── Runtime volume ────────────────────────────────────────────────────────────

func (e *Environment) runtimeVolumeName() string {
	return e.ns.VolumeName("servroot")
}

func (e *Environment) ensureRuntimeVolume(ctx context.Context) error {
	_, err := e.cli.VolumeCreate(ctx, dockervolume.CreateOptions{
		Name: e.runtimeVolumeName(),
		Labels: map[string]string{
			"koda": "true",
			"ns":   e.ns.Base,
		},
	})
	return err
}

func (e *Environment) prepareRuntimeVolume(ctx context.Context) error {
	if err := e.ensureRuntimeVolume(ctx); err != nil {
		return err
	}
	return e.runRuntimeHelper(ctx, "runtime-init", []string{
		"bash",
		"-c",
		`mkdir -p /kong/servroot/logs /kong/servroot/pids /kong/servroot/sockets && chown -R kong:kong /kong/servroot`,
	})
}

func (e *Environment) removeRuntimeVolume(ctx context.Context) error {
	err := e.cli.VolumeRemove(ctx, e.runtimeVolumeName(), true)
	if dockerclient.IsErrNotFound(err) {
		return nil
	}
	return err
}

func (e *Environment) clearRuntimeVolume(ctx context.Context) error {
	if err := e.removeRuntimeVolume(ctx); err == nil {
		return e.prepareRuntimeVolume(ctx)
	} else {
		log.Debugf("Could not remove runtime volume %s, clearing contents instead: %v", e.runtimeVolumeName(), err)
	}

	if err := e.ensureRuntimeVolume(ctx); err != nil {
		return err
	}
	if err := e.runRuntimeHelper(ctx, "runtime-cleanup", []string{
		"bash",
		"-c",
		`find /kong/servroot -mindepth 1 -maxdepth 1 -exec rm -rf {} + 2>/dev/null || true`,
	}); err != nil {
		return err
	}
	return e.prepareRuntimeVolume(ctx)
}

func (e *Environment) runRuntimeHelper(ctx context.Context, name string, cmd []string) error {
	containerName := e.ns.ContainerName(name)
	e.removeContainer(ctx, containerName) //nolint:errcheck
	kongImage := e.kongImage()
	resp, err := e.cli.ContainerCreate(ctx, &container.Config{
		Image: kongImage,
		User:  "root",
		Cmd:   cmd,
	}, &container.HostConfig{
		Mounts: []mount.Mount{{
			Type:   mount.TypeVolume,
			Source: e.runtimeVolumeName(),
			Target: defaultKongPrefix,
		}},
	}, nil, nil, containerName)
	if err != nil {
		return err
	}
	defer e.cli.ContainerRemove(context.Background(), resp.ID, container.RemoveOptions{Force: true}) //nolint:errcheck

	if err := e.cli.ContainerStart(ctx, resp.ID, container.StartOptions{}); err != nil {
		return err
	}

	statusCh, errCh := e.cli.ContainerWait(ctx, resp.ID, container.WaitConditionNotRunning)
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

func (e *Environment) startCustomServices(ctx context.Context, projectPath string) error {
	if len(e.cfg.Services.CustomCompose) == 0 {
		return nil
	}

	log.Step("Starting compose custom services (%d)", len(e.cfg.Services.CustomCompose))
	return e.startComposeCustomServices(ctx, projectPath)
}

func (e *Environment) startComposeCustomServices(ctx context.Context, projectPath string) error {
	composeFile, err := e.writeCustomComposeFile(projectPath)
	if err != nil {
		return err
	}
	defer os.Remove(composeFile)

	cmd := exec.CommandContext(ctx, "docker", "compose", "-f", composeFile, "--project-name", e.composeProjectName(), "up", "-d", "--wait")
	cmd.Env = append(os.Environ(),
		"KODA_PROJECT="+projectPath,
		"NETWORK_NAME="+e.ns.NetworkName(),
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

func (e *Environment) composeProjectName() string {
	replacer := strings.NewReplacer(".", "-", "/", "-", " ", "-")
	return replacer.Replace(strings.ToLower(e.ns.Base))
}

func (e *Environment) writeCustomComposeFile(projectPath string) (string, error) {
	spec, err := e.customComposeSpec(projectPath)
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

func (e *Environment) customComposeSpec(projectPath string) (map[string]any, error) {
	services := map[string]any{}
	networks := map[string]any{}
	serviceNames := make([]string, 0, len(e.cfg.Services.CustomCompose))
	for name := range e.cfg.Services.CustomCompose {
		serviceNames = append(serviceNames, name)
	}
	sort.Strings(serviceNames)

	for _, serviceName := range serviceNames {
		rawService, ok := e.cfg.Services.CustomCompose[serviceName].(map[string]any)
		if !ok {
			return nil, fmt.Errorf("services.custom.%s must be a mapping", serviceName)
		}
		service := cloneComposeValue(rawService).(map[string]any)
		normalizedNetworks, err := e.normalizeComposeServiceNetworks(projectPath, service)
		if err != nil {
			return nil, fmt.Errorf("services.custom.%s.networks: %w", serviceName, err)
		}
		service["networks"] = normalizedNetworks
		registerComposeNetworks(networks, normalizedNetworks)
		services[serviceName] = service
	}

	spec := map[string]any{"services": services}
	if len(networks) > 0 {
		spec["networks"] = networks
	}
	return spec, nil
}

func (e *Environment) normalizeComposeServiceNetworks(projectPath string, service map[string]any) (any, error) {
	vars := map[string]string{"NETWORK_NAME": e.ns.NetworkName()}
	raw, ok := service["networks"]
	if !ok || raw == nil {
		return []any{e.ns.NetworkName()}, nil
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
