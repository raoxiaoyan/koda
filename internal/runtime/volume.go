package runtime

import (
	"context"
	"fmt"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/mount"
	dockervolume "github.com/docker/docker/api/types/volume"
	dockerclient "github.com/docker/docker/client"

	"github.com/kong/koda/internal/log"
)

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
