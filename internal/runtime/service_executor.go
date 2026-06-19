package runtime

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
	dockerclient "github.com/docker/docker/client"
	"gopkg.in/yaml.v3"

	"github.com/kong/koda/internal/log"
	"github.com/kong/koda/internal/trust"
	"github.com/kong/koda/internal/versions"
)

// ServiceExecutor manages postgres and user-defined compose service lifecycle
// for one test environment namespace.
type ServiceExecutor struct {
	cli          *dockerclient.Client
	ns           Namespace
	kv           *versions.KongVersion
	spec         RuntimeSpec
	trust        trust.TrustResolution
	kongImageRef string
	vol          VolumeExecutor
}

// NewServiceExecutor creates a ServiceExecutor for one environment.
func NewServiceExecutor(
	cli *dockerclient.Client,
	ns Namespace,
	kv *versions.KongVersion,
	spec RuntimeSpec,
	tr trust.TrustResolution,
	kongImageRef string,
	vol VolumeExecutor,
) ServiceExecutor {
	return ServiceExecutor{
		cli: cli, ns: ns, kv: kv, spec: spec, trust: tr,
		kongImageRef: kongImageRef, vol: vol,
	}
}

// ── PostgreSQL ────────────────────────────────────────────────────────────────

// StartPostgres starts the PostgreSQL container for this namespace.
func (s *ServiceExecutor) StartPostgres(ctx context.Context) error {
	pgImage := s.kv.PostgresImage()
	name := s.ns.ContainerName("postgres")
	removeContainer(ctx, s.cli, name) //nolint:errcheck

	if err := pullImage(ctx, s.cli, pgImage); err != nil {
		return fmt.Errorf("pulling %s: %w", pgImage, err)
	}

	_, err := s.cli.ContainerCreate(ctx,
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
		&container.HostConfig{NetworkMode: container.NetworkMode(s.ns.NetworkName())},
		&dockernetwork.NetworkingConfig{
			EndpointsConfig: map[string]*dockernetwork.EndpointSettings{
				s.ns.NetworkName(): {Aliases: []string{"postgres"}},
			},
		},
		nil, name,
	)
	if err != nil {
		return err
	}
	return s.cli.ContainerStart(ctx, name, container.StartOptions{})
}

// ── Redis ─────────────────────────────────────────────────────────────────────

// StartRedis starts a Redis container for this namespace.
func (s *ServiceExecutor) StartRedis(ctx context.Context) error {
	redisImage := s.kv.RedisImage()
	name := s.ns.ContainerName("redis")
	removeContainer(ctx, s.cli, name) //nolint:errcheck

	if err := pullImage(ctx, s.cli, redisImage); err != nil {
		return fmt.Errorf("pulling %s: %w", redisImage, err)
	}

	_, err := s.cli.ContainerCreate(ctx,
		&container.Config{
			Image: redisImage,
			Healthcheck: &container.HealthConfig{
				Test:     []string{"CMD-SHELL", "redis-cli ping | grep -q PONG"},
				Interval: 2 * time.Second,
				Timeout:  5 * time.Second,
				Retries:  15,
			},
		},
		&container.HostConfig{NetworkMode: container.NetworkMode(s.ns.NetworkName())},
		&dockernetwork.NetworkingConfig{
			EndpointsConfig: map[string]*dockernetwork.EndpointSettings{
				s.ns.NetworkName(): {Aliases: []string{"redis"}},
			},
		},
		nil, name,
	)
	if err != nil {
		return err
	}
	return s.cli.ContainerStart(ctx, name, container.StartOptions{})
}

// RunMigrations runs Kong migrations bootstrap in a temporary container.
func (s *ServiceExecutor) RunMigrations(ctx context.Context) error {
	cmd := s.kv.Migrations.BootstrapCmd
	if len(cmd) == 0 {
		cmd = []string{"kong", "migrations", "bootstrap"}
	}
	name := s.ns.ContainerName("migrations")

	resp, err := s.cli.ContainerCreate(ctx, &container.Config{
		Image: s.kongImageRef,
		Cmd:   cmd,
		Env:   buildKongEnv(s.spec, s.kv, s.trust, nil),
	}, &container.HostConfig{
		NetworkMode: container.NetworkMode(s.ns.NetworkName()),
		Mounts: []mount.Mount{{
			Type:   mount.TypeVolume,
			Source: s.vol.VolumeName(),
			Target: defaultKongPrefix,
		}},
	}, nil, nil, name)
	if err != nil {
		return err
	}

	if err := s.cli.ContainerStart(ctx, resp.ID, container.StartOptions{}); err != nil {
		s.cli.ContainerRemove(context.Background(), resp.ID, container.RemoveOptions{Force: true}) //nolint:errcheck
		return err
	}

	statusCh, errCh := s.cli.ContainerWait(ctx, resp.ID, container.WaitConditionNotRunning)
	select {
	case err := <-errCh:
		s.cli.ContainerRemove(context.Background(), resp.ID, container.RemoveOptions{Force: true}) //nolint:errcheck
		return err
	case status := <-statusCh:
		if status.StatusCode != 0 {
			logs := fetchContainerLogs(s.cli, resp.ID)
			s.cli.ContainerRemove(context.Background(), resp.ID, container.RemoveOptions{Force: true}) //nolint:errcheck
			return fmt.Errorf("migrations exited with code %d\n\n── migration output ──\n%s\n── end ──",
				status.StatusCode, logs)
		}
	}
	s.cli.ContainerRemove(context.Background(), resp.ID, container.RemoveOptions{Force: true}) //nolint:errcheck
	return nil
}

// ── Custom compose services ───────────────────────────────────────────────────

// StartCustomServices starts user-defined services via docker compose.
// It supports both inline services (services.custom) and external compose files
// (services.compose_files); both are passed to a single docker compose invocation.
func (s *ServiceExecutor) StartCustomServices(ctx context.Context, projectPath string) error {
	if len(s.spec.ComposeFiles) == 0 && len(s.spec.CustomCompose) == 0 {
		return nil
	}
	total := len(s.spec.ComposeFiles) + len(s.spec.CustomCompose)
	log.Step("Starting compose custom services (%d)", total)
	return s.startComposeCustomServices(ctx, projectPath)
}

func (s *ServiceExecutor) startComposeCustomServices(ctx context.Context, projectPath string) error {
	args := []string{"compose"}

	// When loading external compose files, prepend a generated base file that
	// declares the koda namespace network as external. This lets external files
	// reference ${NETWORK_NAME} without defining the network themselves (e.g.
	// pongo-style .pongo/*.yml files).
	if len(s.spec.ComposeFiles) > 0 {
		baseFile, err := s.writeNetworkBaseFile()
		if err != nil {
			return err
		}
		defer os.Remove(baseFile)
		args = append(args, "-f", baseFile)
	}

	for _, f := range s.spec.ComposeFiles {
		args = append(args, "-f", f)
	}

	if len(s.spec.CustomCompose) > 0 {
		composeFile, err := s.writeCustomComposeFile(projectPath)
		if err != nil {
			return err
		}
		defer os.Remove(composeFile)
		args = append(args, "-f", composeFile)
	}

	args = append(args, "--project-name", s.composeProjectName(), "up", "-d", "--wait")
	cmd := exec.CommandContext(ctx, "docker", args...)
	cmd.Env = append(os.Environ(),
		"KODA_PROJECT="+projectPath,
		"NETWORK_NAME="+s.ns.NetworkName(),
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

// writeNetworkBaseFile writes a minimal compose file that declares the koda
// namespace network as external. It is prepended to all -f arguments so that
// external compose files can reference ${NETWORK_NAME} without needing their
// own top-level networks definition.
func (s *ServiceExecutor) writeNetworkBaseFile() (string, error) {
	networkName := s.ns.NetworkName()
	spec := map[string]any{
		"networks": map[string]any{
			networkName: map[string]any{
				"external": true,
				"name":     networkName,
			},
		},
	}
	contents, err := yaml.Marshal(spec)
	if err != nil {
		return "", fmt.Errorf("encoding network base file: %w", err)
	}
	file, err := os.CreateTemp("", "koda-network-base-*.yaml")
	if err != nil {
		return "", fmt.Errorf("creating network base file: %w", err)
	}
	defer file.Close()
	if _, err := file.Write(contents); err != nil {
		return "", fmt.Errorf("writing network base file: %w", err)
	}
	return file.Name(), nil
}

func (s *ServiceExecutor) composeProjectName() string {
	replacer := strings.NewReplacer(".", "-", "/", "-", " ", "-")
	return replacer.Replace(strings.ToLower(s.ns.Base))
}

func (s *ServiceExecutor) writeCustomComposeFile(projectPath string) (string, error) {
	spec, err := s.customComposeSpec(projectPath)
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

func (s *ServiceExecutor) customComposeSpec(projectPath string) (map[string]any, error) {
	services := map[string]any{}
	networks := map[string]any{}
	serviceNames := make([]string, 0, len(s.spec.CustomCompose))
	for name := range s.spec.CustomCompose {
		serviceNames = append(serviceNames, name)
	}
	sort.Strings(serviceNames)

	for _, serviceName := range serviceNames {
		rawService, ok := s.spec.CustomCompose[serviceName].(map[string]any)
		if !ok {
			return nil, fmt.Errorf("services.custom.%s must be a mapping", serviceName)
		}
		service := cloneComposeValue(rawService).(map[string]any)
		normalizedNetworks, err := s.normalizeComposeServiceNetworks(projectPath, service)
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

func (s *ServiceExecutor) normalizeComposeServiceNetworks(projectPath string, service map[string]any) (any, error) {
	vars := map[string]string{"NETWORK_NAME": s.ns.NetworkName()}
	raw, ok := service["networks"]
	if !ok || raw == nil {
		return []any{s.ns.NetworkName()}, nil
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
