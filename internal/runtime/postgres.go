package runtime

import (
	"context"
	"fmt"
	"time"

	dockernetwork "github.com/docker/docker/api/types/network"
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/mount"
)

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
